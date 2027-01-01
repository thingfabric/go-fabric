// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
)

// TestAListenerThatBlocksHoldsUpItselfAlone: behind a listener that does not return,
// the others, the wire's among them, are told every change, a warning names it, and
// what waits for it has a bound. Once it returns it hears what it missed, each value
// the one the next change replaces.
func TestAListenerThatBlocksHoldsUpItselfAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const changes = 10000
		var (
			server cluster.AttributeChanges
			lock   sync.Mutex
			value  int
			log    bytes.Buffer
			heard  []contract.Change
		)
		release := make(chan struct{})
		server.OnAttributeChange(func(_ context.Context, c contract.Change) {
			<-release
			heard = append(heard, c)
		})
		wire := 0
		server.OnAttributeReport(func(ctx context.Context, _ contract.Change) {
			observe.LogTo(ctx, slog.New(slog.NewTextHandler(&log, nil)))
			lock.Lock()
			wire = value
			lock.Unlock()
		})
		go func() {
			for range changes {
				st := server.Lock(&lock)
				value++
				st.NotifyValues(t.Context(), contract.OriginHostSet, []contract.AttributeValue{{ID: 1, New: value, Old: value - 1, HasOld: true}})
				st.Unlock()
			}
		}()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if wire != changes {
			t.Errorf("the wire heard of value %d, want %d", wire, changes)
		}
		if n := bytes.Count(log.Bytes(), []byte("matter.callbacks.late")); n != 1 {
			t.Errorf("%d warnings, want 1: %.200s", n, log.Bytes())
		}
		close(release)
		synctest.Wait()
		if len(heard) < 2 || len(heard) > 1100 {
			t.Fatalf("the late listener was told %d changes, want a bounded number", len(heard))
		}
		last := 0
		for _, c := range heard {
			if c.Values[0].Old != last {
				t.Fatalf("a change from %v behind one to %d", c.Values[0].Old, last)
			}
			last = c.Values[0].New.(int)
		}
		if last != changes {
			t.Errorf("the last change the late listener heard ends at %d, want %d", last, changes)
		}
	})
}
