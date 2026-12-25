// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"testing"
	"time"
)

// missedCheckInNode is a started node without a session, bound to the missed
// Check-In for the time run lasts.
func missedCheckInNode(t *testing.T) (n *Node, run context.Context, stop context.CancelFunc) {
	t.Helper()
	n, _, _ = testNode(t, &MemoryStore{})
	n.icd = newICDClient(n, icdEnv{})
	n.mu.Lock()
	n.started = true
	n.mu.Unlock()
	run, stop = context.WithCancel(t.Context())
	t.Cleanup(stop)
	t.Cleanup(n.observeCheckInMissed(run))
	return n, run, stop
}

func latched(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.likelyOffline
}

// TestMissedCheckInTakesNoLockOfTheNode: the ICD client signals a miss while
// it commits a registration, so the signal returns though the node's lock is
// held; the node waits for its peer once the lock is free.
func TestMissedCheckInTakesNoLockOfTheNode(t *testing.T) {
	t.Parallel()
	n, _, _ := missedCheckInNode(t)
	n.mu.Lock()
	signalled := make(chan struct{})
	go func() {
		n.icd.emitSignal(&n.icd.on.checkInMiss, "check_in_missed")
		close(signalled)
	}()
	select {
	case <-signalled:
	case <-time.After(10 * time.Second):
		t.Error("the signal waits for the node's lock")
	}
	n.mu.Unlock()
	for deadline := time.Now().Add(10 * time.Second); n.ConnectionState() != WaitingForDeviceDiscovery; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("state %v, want WaitingForDeviceDiscovery", n.ConnectionState())
		}
	}
}

// TestMissedCheckInOvertaken: what happened between the miss and the reaction
// to it counts more. A session added meanwhile leaves the state to the session,
// and a miss from before a Stop says nothing about the node started again. A
// session from before the miss changes nothing.
func TestMissedCheckInOvertaken(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, meanwhile func(n *Node, stop context.CancelFunc)
		want              bool
	}{
		"nothing": {want: true},
		"a session before the miss": {
			before: func(n *Node, _ context.CancelFunc) { n.sessionsAdded.Add(1) },
			want:   true,
		},
		"a session meanwhile": {meanwhile: func(n *Node, _ context.CancelFunc) { n.sessionsAdded.Add(1) }},
		"a Stop meanwhile": {meanwhile: func(n *Node, _ context.CancelFunc) {
			n.mu.Lock()
			n.started = false
			n.mu.Unlock()
		}},
		"a Stop and a Start meanwhile": {meanwhile: func(_ *Node, stop context.CancelFunc) { stop() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, run, stop := missedCheckInNode(t)
			if tc.before != nil {
				tc.before(n, stop)
			}
			added := n.sessionsAdded.Load()
			if tc.meanwhile != nil {
				tc.meanwhile(n, stop)
			}
			n.checkInMissed(run, added)
			if got := latched(n); got != tc.want {
				t.Errorf("likely offline %v, want %v", got, tc.want)
			}
		})
	}
}
