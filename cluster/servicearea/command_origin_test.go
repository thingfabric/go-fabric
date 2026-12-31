// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/servicearea"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/contract"
)

// changeLog keeps "<attribute>:<origin>" of every change it hears.
type changeLog struct {
	mu  sync.Mutex
	got []string
}

func (l *changeLog) hear(_ context.Context, c contract.Change) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range c.Attributes {
		l.got = append(l.got, fmt.Sprintf("%X:%s", uint32(id), c.Origin))
	}
}

func (l *changeLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.got
	l.got = nil
	return out
}

// selectorFunc is a Selector made of a function.
type selectorFunc func(ctx context.Context) error

func (f selectorFunc) SelectAreas(ctx context.Context, _ []uint32) (status sa.SelectAreasStatus, text string, err error) {
	return sa.SelectAreasStatusSuccess, "", f(ctx)
}

// TestOriginOfEachChangeWhileACommandRuns: while SelectAreas is with the
// device, a change is the command's when the device makes it with the
// context the command handed it, and the host's when anybody else makes it;
// a context kept beyond the command is the host's again, and so is a set an
// observer makes in answer to the command's change.
func TestOriginOfEachChangeWhileACommandRuns(t *testing.T) {
	t.Parallel()
	const command, host = "command", "host set"
	var (
		srv  *servicearea.Server
		kept context.Context
		log  changeLog
	)
	at := func(ctx context.Context, area uint32) error { return srv.SetCurrentArea(ctx, &area) }
	cfg := vacuum(&device{})
	cfg.CurrentArea = true
	cfg.Selector = selectorFunc(func(ctx context.Context) error {
		kept = ctx
		if err := at(ctx, 7); err != nil { // the command's own work
			return err
		}
		done := make(chan error, 1)
		go func() { done <- at(context.Background(), 9) }() // the device moved meanwhile
		return <-done
	})
	srv = newServer(t, cfg)
	if err := at(t.Context(), 9); err != nil {
		t.Fatal(err)
	}
	srv.OnAttributeChange(log.hear)
	invoke := func() {
		t.Helper()
		if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7}}); err != nil {
			t.Fatal(err)
		}
		srv.SettleChanges(t.Context()) // the device's own report has them told on a goroutine of its own
	}
	current, selected := fmt.Sprintf("%X:", uint32(sa.AttrCurrentArea)), fmt.Sprintf("%X:", uint32(sa.AttrSelectedAreas))
	invoke()
	got := log.take()
	if want := []string{current + command, current + host}; len(got) < 3 || !slices.Equal(got[:2], want) || !slices.Contains(got[2:], selected+command) {
		t.Errorf("during the command %q, want %q and then the selection of the command", got, want)
	}
	if err := at(kept, 7); err != nil {
		t.Fatal(err)
	}
	if got := log.take(); !slices.Equal(got, []string{current + host}) {
		t.Errorf("with the context of a command that ended: %q, want the host's", got)
	}

	// An observer that answers the command's selection with a set of its own.
	cfg = vacuum(&device{})
	cfg.CurrentArea = true
	srv = newServer(t, cfg)
	srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, sa.AttrSelectedAreas) {
			if err := at(ctx, 7); err != nil {
				t.Error(err)
			}
		}
	})
	srv.OnAttributeChange(log.hear)
	invoke()
	if got := log.take(); !slices.Contains(got, current+host) || slices.Contains(got, current+command) {
		t.Errorf("an observer's set during the command: %q, want the host's", got)
	}
}

// TestAHostHandlersSetIsTheCommands: a host that handles SelectAreas in
// place of the server sets the state with the command's context.
func TestAHostHandlersSetIsTheCommands(t *testing.T) {
	t.Parallel()
	srv := newServer(t, vacuum(&device{}))
	var log changeLog
	srv.OnAttributeChange(log.hear)
	if err := srv.Handle(sa.CmdSelectAreas, func(ctx context.Context, _ any) (any, error) {
		return sa.SelectAreasResponse{}, srv.SetSelectedAreas(ctx, []uint32{7})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7}}); err != nil {
		t.Fatal(err)
	}
	if got, want := log.take(), []string{fmt.Sprintf("%X:command", uint32(sa.AttrSelectedAreas))}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
