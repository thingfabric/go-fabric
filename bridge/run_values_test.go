// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store/memstore"
)

// The lifecycle ports a run calls without a request (issue 814): the
// subscription store at Start and on a terminated subscription, the group
// messaging port on a reconcile. Each call carries the host's
// [Config].HandlerContext values, and a call Stop's cancellation would
// cut short — a store write after Stop — runs under a live context.

// hostKey is the value the test's hook stamps.
type hostKey struct{}

// seenCtx is one port call: the stamped value and the context's error.
type seenCtx struct {
	value string
	err   error
}

func seen(ctx context.Context) seenCtx {
	v, _ := ctx.Value(hostKey{}).(string)
	return seenCtx{value: v, err: ctx.Err()}
}

// ctxRecordingStore records the context of every load and delete.
type ctxRecordingStore struct {
	*memstore.Store
	mu      sync.Mutex
	loads   []seenCtx
	deletes []seenCtx
}

func (s *ctxRecordingStore) LoadServerSubscriptions(ctx context.Context) ([][]byte, error) {
	s.mu.Lock()
	s.loads = append(s.loads, seen(ctx))
	s.mu.Unlock()
	return s.Store.LoadServerSubscriptions(ctx)
}

func (s *ctxRecordingStore) DeleteServerSubscription(ctx context.Context, id uint32) error {
	s.mu.Lock()
	s.deletes = append(s.deletes, seen(ctx))
	s.mu.Unlock()
	return s.Store.DeleteServerSubscription(ctx, id)
}

// ctxRecordingGroupPort records the context of every Memberships call.
type ctxRecordingGroupPort struct {
	noopGroupMessaging
	mu    sync.Mutex
	calls []seenCtx
}

func (p *ctxRecordingGroupPort) Memberships(ctx context.Context) ([]groups.Membership, error) {
	p.mu.Lock()
	p.calls = append(p.calls, seen(ctx))
	p.mu.Unlock()
	return nil, nil
}

func stampHost(ctx context.Context) context.Context {
	return context.WithValue(ctx, hostKey{}, "daemon")
}

// TestLifecyclePortsCarryTheHostValues: the subscription store's load at
// Start, the group port's read on a reconcile, and the store's delete of a
// subscription terminated after Stop all see the hook's value; the delete
// after Stop runs under a context Stop did not cancel.
func TestLifecyclePortsCarryTheHostValues(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		st := &ctxRecordingStore{Store: memstore.New()}
		port := &ctxRecordingGroupPort{}
		b := startOn(t, newTestNet(), wbEmptySnapshotter, mdns.NewNoop(),
			Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", HandlerContext: stampHost},
			func(b *Bridge) {
				b.AttachSubscriptionStore(st)
				b.AttachGroupMessaging(port)
			})
		b.reconcileGroupMemberships()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := b.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		b.forgetPersistedSubscription(7)

		st.mu.Lock()
		loads, deletes := st.loads, st.deletes
		st.mu.Unlock()
		port.mu.Lock()
		reads := port.calls
		port.mu.Unlock()
		want := seenCtx{value: "daemon"}
		for _, c := range []struct {
			what  string
			calls []seenCtx
		}{
			{"the store's load at Start", loads},
			{"the group port's read", reads},
			{"the store's delete after Stop", deletes},
		} {
			if len(c.calls) == 0 {
				t.Fatalf("%s: never called", c.what)
			}
			for _, got := range c.calls {
				if got != want {
					t.Errorf("%s: value %q, err %v; want %q under a live context", c.what, got.value, got.err, want.value)
				}
			}
		}
	})
}
