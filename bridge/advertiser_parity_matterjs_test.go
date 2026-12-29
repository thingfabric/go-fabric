// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// A port of cases of matter.js
// packages/protocol/test/protocol/DeviceAdvertiserTest.ts at 862ad75f: the
// three of the TCP T key, and of the ICD provider the one without a
// provider and the refresh in operational mode.
//
// The Go surface differs: DeviceAdvertiser's operational advertisement
// is Bridge.AnnounceFabric, supportedTransports is Config.TCP
// ({tcpClient: Outgoing, tcpServer: Incoming}), a refresh is a repeated
// AnnounceFabric, and the MockAdvertiser is a recording mdns.Advertiser.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// deviceAdvertiserRecorder records every Publish, as MockAdvertiser
// records advertise() calls.
type deviceAdvertiserRecorder struct {
	*fakeAdvertiser
	mu     sync.Mutex
	calls  []mdns.Service
	events []mdns.BroadcastEvent // of calls, by index
}

func (r *deviceAdvertiserRecorder) Publish(ctx context.Context, svc mdns.Service, event mdns.BroadcastEvent) error {
	r.mu.Lock()
	r.calls = append(r.calls, svc)
	r.events = append(r.events, event)
	r.mu.Unlock()
	return r.fakeAdvertiser.Publish(ctx, svc, event)
}

// operational is the recorded operational advertisements.
func (r *deviceAdvertiserRecorder) operational() []mdns.Service {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []mdns.Service
	for i := range r.calls {
		if r.calls[i].ServiceType == mdns.ServiceTypeOperational {
			out = append(out, r.calls[i])
		}
	}
	return out
}

func deviceAdvertiserBridge(t *testing.T, tcp TCPConfig) (*Bridge, *deviceAdvertiserRecorder) {
	t.Helper()
	rec := &deviceAdvertiserRecorder{fakeAdvertiser: newFakeAdvertiser()}
	b, err := New(wbEmptySnapshotter, rec, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", TCP: tcp}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b, rec
}

// deviceAdvertiserFabric announces fabric index 1's node 1, as the
// tests' fabrics.events.added emit does.
func deviceAdvertiserFabric(t *testing.T, b *Bridge, rec *deviceAdvertiserRecorder) mdns.Service {
	t.Helper()
	b.AnnounceFabric(context.Background(), 1, [8]byte{0, 0, 0, 0, 0, 0, 0, 1}, 1)
	ops := rec.operational()
	if len(ops) == 0 {
		t.Fatal("no operational advertisement")
	}
	return ops[0]
}

func deviceAdvertiserTXT(svc mdns.Service, key string) (string, bool) {
	for _, r := range svc.TXT {
		if r.Key == key {
			return r.Value, true
		}
	}
	return "", false
}

func TestDeviceAdvertiserTcpTKey(t *testing.T) {
	t.Run("includes tcp bitmap in operational advertisement when tcp is set", func(t *testing.T) {
		b, rec := deviceAdvertiserBridge(t, TCPConfig{Incoming: true, Outgoing: true})
		// {tcpClient: true, tcpServer: true}: bits 1 and 2.
		if v, ok := deviceAdvertiserTXT(deviceAdvertiserFabric(t, b, rec), "T"); !ok || v != "6" {
			t.Fatalf("T = %q (present %v), want 6", v, ok)
		}
	})
	t.Run("does not include tcp in operational advertisement when tcp is not set", func(t *testing.T) {
		b, rec := deviceAdvertiserBridge(t, TCPConfig{})
		if v, ok := deviceAdvertiserTXT(deviceAdvertiserFabric(t, b, rec), "T"); ok {
			t.Fatalf("T = %q present, want absent", v)
		}
	})
	t.Run("supportedTransports setter updates context for subsequent advertisements", func(t *testing.T) {
		// Go fixes the transports at New; the advertisement built later
		// carries them, here {tcpClient: false, tcpServer: true}.
		b, rec := deviceAdvertiserBridge(t, TCPConfig{Incoming: true})
		if v, ok := deviceAdvertiserTXT(deviceAdvertiserFabric(t, b, rec), "T"); !ok || v != "4" {
			t.Fatalf("T = %q (present %v), want 4", v, ok)
		}
	})
}

func TestDeviceAdvertiserIcdAdvertisementProvider(t *testing.T) {
	t.Run("does not include ICD fields when no provider is registered", func(t *testing.T) {
		b, rec := deviceAdvertiserBridge(t, TCPConfig{})
		if v, ok := deviceAdvertiserTXT(deviceAdvertiserFabric(t, b, rec), "ICD"); ok {
			t.Fatalf("ICD = %q present, want absent", v)
		}
	})
	t.Run("refreshOperationalAdvertisement re-advertises the fabric when in operational mode", func(t *testing.T) {
		b, rec := deviceAdvertiserBridge(t, TCPConfig{})
		first := deviceAdvertiserFabric(t, b, rec)
		before := len(rec.operational())
		b.AnnounceFabric(context.Background(), 1, [8]byte{0, 0, 0, 0, 0, 0, 0, 1}, 1)
		ops := rec.operational()
		if len(ops) <= before || ops[len(ops)-1].InstanceName != first.InstanceName {
			t.Fatalf("operational advertisements %d after the refresh, want more than %d for %s", len(ops), before, first.InstanceName)
		}
	})
}

// TestDeviceAdvertiserStartupWithASubscription: an announcement of a fabric
// whose client holds a subscription goes out once instead of over the full
// schedule, and none goes out once the stop takes the bridge down. A
// subscription counts from its activation (activate adds it to the session's
// unless session.isClosing,
// packages/node/src/node/server/ServerSubscription.ts:415-425 at 2fc8945be). Mirrors matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:363-391 at 2fc8945be
// (#advertiseFabric), which matter.js has no test for.
func TestDeviceAdvertiserStartupWithASubscription(t *testing.T) {
	t.Parallel()
	b, rec := deviceAdvertiserBridge(t, TCPConfig{})
	m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	b.AttachSubscriptionManager(m)
	announce := func(what string, want ...mdns.BroadcastEvent) {
		t.Helper()
		rec.mu.Lock()
		rec.events = nil
		rec.mu.Unlock()
		if err := b.AnnounceFabric(t.Context(), 1, [8]byte{7: 1}, 1); err != nil {
			t.Fatal(err)
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if !slices.Equal(rec.events, want) {
			t.Errorf("%s: broadcast events %v, want %v", what, rec.events, want)
		}
	}
	announce("no subscription", mdns.EventStartup)
	subscribeOn(t, m, 2, 0xC2, 0x20)
	announce("another fabric's subscription", mdns.EventStartup)
	priming, err := m.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: 0xC1, SessionID: 0x11, MaxIntervalCeiling: 60, KeepSubscriptions: true, Priming: true, AttributePaths: []im.ConcreteAttributePath{{}}})
	if err != nil {
		t.Fatal(err)
	}
	announce("a subscription still priming", mdns.EventStartup)
	if err := m.Release(priming.ID); err != nil {
		t.Fatal(err)
	}
	sub := subscribeOn(t, m, 1, 0xC1, 0x10)
	announce("the fabric's subscription", mdns.EventRetransmit)
	if err := m.Close(sub.ID); err != nil {
		t.Fatal(err)
	}
	announce("the subscription ended", mdns.EventStartup)
	// A Stop that waits for a Start in vain has torn nothing down: the bridge
	// serves on, and so do its announcements.
	release, err := b.enterLifecycle(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := b.Stop(gone); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop beside a start: %v, want its context's error", err)
	}
	announce("a stop that tore nothing down", mdns.EventStartup)
	release()
	if err := b.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	announce("after the stop")
}

// TestAnnounceFabricBesideAWriter: announcements go on beside whoever takes the
// bridge's lock to write. A goroutine that reads under the lock and asks for it
// again waits for the writer that came between, which waits for it, and the test
// ends at go test's timeout with both stacks.
func TestAnnounceFabricBesideAWriter(t *testing.T) {
	t.Parallel()
	b, _ := deviceAdvertiserBridge(t, TCPConfig{})
	stop, writer := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(writer)
		for {
			select {
			case <-stop:
				return
			default:
				b.mu.Lock()
				b.mu.Unlock() //nolint:gocritic,staticcheck // badLock, SA2001: a writer that only waits for the lock is the case
			}
		}
	}()
	for range 200_000 {
		b.operationalEvent(1)
	}
	close(stop)
	<-writer
}
