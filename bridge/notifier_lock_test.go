// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// A host notifier is called — to register, to unregister — outside the
// bridge's mutex, and Stop unregisters what the last wiring registered.
// The callback the bridge registers re-enters the bridge: a BooleanState
// change emits StateChange through EmitEvent, which reads the
// subscription manager under b.mu. Were the registration and the stale
// unsubscribers run while b.mu is held for writing, a notifier within its
// contract — one whose unsubscribe waits for a callback in flight, or one
// that replays its value while registering — would stop the bridge for good.

// waitingContact is a contact source whose unsubscribe waits for the
// callback in flight, and which can replay its value while a callback
// registers.
type waitingContact struct {
	mu     sync.Mutex
	cb     func(context.Context)
	value  bool
	replay bool // fire the callback inside OnMatterValueChanged

	inflight     sync.WaitGroup
	unsubEntered chan struct{} // closed when the first unsubscribe runs
	unsubOnce    sync.Once
	unsubs       atomic.Int32
}

func newWaitingContact() *waitingContact {
	return &waitingContact{unsubEntered: make(chan struct{})}
}

func (*waitingContact) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementContact
}

func (s *waitingContact) MatterBoolValue(context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, true
}

func (s *waitingContact) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	s.cb = cb
	replay := s.replay
	if replay {
		s.value = !s.value // the replay carries a change, so the bridge emits
	}
	s.mu.Unlock()
	if replay {
		cb(context.Background())
	}
	return func() {
		s.unsubs.Add(1)
		s.unsubOnce.Do(func() { close(s.unsubEntered) })
		s.inflight.Wait()
	}
}

// fireOnceUnsubscribing runs one callback that reaches the bridge only
// after the unsubscribe has begun to wait for it.
func (s *waitingContact) fireOnceUnsubscribing() {
	s.mu.Lock()
	cb := s.cb
	s.mu.Unlock()
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		<-s.unsubEntered
		s.mu.Lock()
		s.value = !s.value
		s.mu.Unlock()
		cb(context.Background())
	}()
}

func contactBridge(t *testing.T, src *waitingContact) *Bridge {
	t.Helper()
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return newStartedBridgeWithSnapshotter(t, func(ctx context.Context) (*endpoint.Topology, error) {
		return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
			StableKey: endpoint.StringKey("contact"), DeviceType: 0x0015,
			FriendlyName: "Contact", Measurement: src,
		}}}})
	})
}

// returnsWithin fails the test when f has not returned after five
// seconds: the bridge is then stuck on its mutex.
func returnsWithin(t *testing.T, what string, f func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("%s did not return within 5 s: a host notifier was called under the bridge's mutex", what)
	}
}

func TestReassembleUnsubscribesOutsideTheBridgeMutex(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := newWaitingContact()
		b := contactBridge(t, src)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))

		src.fireOnceUnsubscribing()
		returnsWithin(t, "Reassemble with a callback in flight", func() {
			if err := b.Reassemble(context.Background()); err != nil {
				t.Errorf("Reassemble: %v", err)
			}
		})
		if n := src.unsubs.Load(); n != 1 {
			t.Errorf("unsubscribe calls after the reassemble = %d, want 1 (the superseded listener)", n)
		}
	})
}

func TestNotifierMayCallBackWhileItRegisters(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := newWaitingContact()
		b := contactBridge(t, src)
		src.mu.Lock()
		src.replay = true
		src.mu.Unlock()
		returnsWithin(t, "AttachSubscriptionManager with a notifier that replays on registration", func() {
			b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		})
	})
}

func TestStopUnsubscribesTheHostNotifiers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := newWaitingContact()
		b := contactBridge(t, src)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		if n := src.unsubs.Load(); n != 0 {
			t.Fatalf("unsubscribe calls before Stop = %d, want 0", n)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := b.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		// Two listeners: the bridge's and the one the materialised
		// BooleanState server registers to store the readings, which its
		// MatterClose ends.
		if n := src.unsubs.Load(); n != 2 {
			t.Errorf("unsubscribe calls after Stop = %d, want 2 — the host's notifier still calls into a stopped bridge", n)
		}
	})
}
