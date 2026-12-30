// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff

import (
	"context"
	"sync"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// racingSink closes the server from another goroutine under the call's context
// while the call returns.
type racingSink struct {
	s    *Server
	done sync.WaitGroup
}

func (r *racingSink) SetOnOff(ctx context.Context, _ bool) error {
	r.done.Go(func() { _ = r.s.MatterClose(ctx) })
	return nil
}

// TestCloseBesideTheReturningCall: a MatterClose under the call's context from
// another goroutine is never lost, also when the call returns meanwhile: once
// both are through, no countdown runs.
func TestCloseBesideTheReturningCall(t *testing.T) {
	t.Parallel()
	for i := range 2000 {
		sink := &racingSink{}
		s, err := New(Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink})
		if err != nil {
			t.Fatal(err)
		}
		sink.s = s
		if _, err := s.MatterInvoke(t.Context(), onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 50}); err != nil {
			t.Fatal(err)
		}
		sink.done.Wait()
		s.op.Lock()
		running := s.timedOn.running
		s.op.Unlock()
		_ = s.MatterClose(t.Context())
		if running {
			t.Fatalf("round %d: the countdown runs after the close", i)
		}
	}
}

// TestCloseAfterTheCallEnded: a close that finds the call running, and marks it
// when it has ended, is not left to it.
func TestCloseAfterTheCallEnded(t *testing.T) {
	t.Parallel()
	running, ended := &inCommand{}, &inCommand{}
	ended.over.Store(true)
	if !running.close() || ended.close() {
		t.Error("a close is left to a running call, and to no other")
	}
}
