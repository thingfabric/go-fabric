// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/mdns"
)

// heldUp are the places of a run where the host's code may not return, each with what
// holds it there until release closes.
var heldUp = map[string]func(t *testing.T, n *Node, release <-chan struct{}){
	"a queued callback": func(_ *testing.T, n *Node, release <-chan struct{}) {
		entered := make(chan struct{})
		n.queued(context.Background(), "test", func(context.Context) {
			close(entered)
			<-release
		})
		<-entered
	},
	"a keeper": func(_ *testing.T, n *Node, release <-chan struct{}) {
		n.goKeeper(func() { <-release })
	},
	"the rollback of an armed fail-safe": func(t *testing.T, n *Node, release <-chan struct{}) {
		t.Helper()
		n.failSafe.mu.Lock()
		n.failSafe.participants = append(n.failSafe.participants, &blockingParticipant{expired: func() { <-release }})
		n.failSafe.mu.Unlock()
		if err := n.root.failSafe.ArmFailSafeFor(t.Context(), 60, 0); err != nil {
			t.Fatal(err)
		}
	},
}

// TestStopEndsBesideTheHostsCode: a Stop ends with its context whatever the host's
// code does. The node is down and says what it did not wait out; the next Stop waits
// for it again and finds the node stopped once it returned.
func TestStopEndsBesideTheHostsCode(t *testing.T) {
	t.Parallel()
	for name, hold := range heldUp {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
			release := make(chan struct{})
			hold(t, n, release)
			for range 2 {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				limit, done := context.WithTimeout(t.Context(), 10*time.Second)
				ended := make(chan error, 1)
				go func() { ended <- n.Stop(ctx) }()
				select {
				case err := <-ended:
					if !errors.Is(err, ErrStopIncomplete) || !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("Stop = %v, want ErrStopIncomplete and the end of its context", err)
					}
				case <-limit.Done():
					close(release)
					t.Fatal("Stop waits past its context")
				}
				done()
				cancel()
				if n.LocalAddr() != "" {
					t.Error("the node still listens")
				}
			}
			close(release)
			if err := n.Stop(t.Context()); err != nil {
				t.Errorf("Stop once the host's code returned = %v, want nil", err)
			}
		})
	}
}

// TestStopWithAnEndedContextStopsAnIdleNode: nothing of a node that only the stop
// ends is reported as left behind.
func TestStopWithAnEndedContextStopsAnIdleNode(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := n.Stop(ctx); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
}
