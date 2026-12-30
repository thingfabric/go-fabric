// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
)

// blockingMover holds the first MoveTo until release and counts the
// calls inside it at once.
type blockingMover struct {
	mu      sync.Mutex
	inside  int
	most    int
	calls   int
	entered chan struct{}
	release chan struct{}
	targets []closuredef.TargetPositionEnum
}

func (m *blockingMover) MoveTo(_ context.Context, p closuredef.TargetPositionEnum) error {
	m.mu.Lock()
	m.inside++
	m.most = max(m.most, m.inside)
	m.calls++
	first := m.calls == 1
	m.targets = append(m.targets, p)
	m.mu.Unlock()
	if first {
		close(m.entered)
		<-m.release
	}
	m.mu.Lock()
	m.inside--
	m.mu.Unlock()
	return nil
}

func (*blockingMover) Stop(context.Context) error { return nil }

// TestClosureControlCommandsRunOneAtATime: a MoveTo that arrives while
// another holds the mover waits for it; the mover is never driven by
// two commands at once, and the target recorded last is the command
// that ran last.
func TestClosureControlCommandsRunOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := &blockingMover{entered: make(chan struct{}), release: make(chan struct{})}
		srv, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closuredef.FeaturePositioning, Mover: m})
		if err != nil {
			t.Fatal(err)
		}
		srv.SetMainState(context.Background(), closuredef.MainStateStopped)
		open, closed := closuredef.TargetPositionMoveToFullyOpen, closuredef.TargetPositionMoveToFullyClosed
		first := make(chan error, 1)
		go func() {
			_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &open})
			first <- err
		}()
		<-m.entered
		second := make(chan error, 1)
		go func() {
			_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &closed})
			second <- err
		}()
		synctest.Wait()
		m.mu.Lock()
		calls := m.calls
		m.mu.Unlock()
		if calls != 1 {
			t.Errorf("the second MoveTo reached the mover while the first held it (%d calls)", calls)
		}
		close(m.release)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if m.most != 1 {
			t.Errorf("%d MoveTo calls inside the mover at once, want 1", m.most)
		}
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallTargetState)
		if got := v.(*closuredef.OverallTargetStateStruct).Position; got == nil || got.Null || got.Value != closuredef.TargetPositionMoveToFullyClosed {
			t.Errorf("OverallTargetState.Position %v, want the second MoveTo's FullyClosed", got)
		}
	})
}

// TestAWaitingClosureCommandEndsWithItsRequest: a command that waits behind
// one the mover holds answers when its request ends, and never reaches the
// mover.
func TestAWaitingClosureCommandEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := &blockingMover{entered: make(chan struct{}), release: make(chan struct{})}
		srv, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closuredef.FeaturePositioning, Mover: m})
		if err != nil {
			t.Fatal(err)
		}
		srv.SetMainState(context.Background(), closuredef.MainStateStopped)
		subject := contract.WithSubject(context.Background(), contract.InternalSubject())
		open, closed := closuredef.TargetPositionMoveToFullyOpen, closuredef.TargetPositionMoveToFullyClosed
		first := make(chan error, 1)
		go func() {
			_, err := srv.MatterInvoke(subject, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &open})
			first <- err
		}()
		<-m.entered
		ctx, cancel := context.WithTimeout(subject, time.Second)
		defer cancel()
		if _, err := srv.MatterInvoke(ctx, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &closed}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the waiting MoveTo = %v, want the request's end", err)
		}
		close(m.release)
		if err := <-first; err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if len(m.targets) != 1 || m.targets[0] != open {
			t.Errorf("the mover got %v, want the first command alone", m.targets)
		}
	})
}
