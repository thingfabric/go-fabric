// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

// Black-box tests for Bridge hook setters / emitters and attachment methods:
// SetOnReassembled,
// SetOnFabricRemoved / EmitFabricRemoved, AttachCommissioningWindow /
// CommissioningWindow, AttachRootClusters, AttachAggregatorClusters and the
// live PartsList the bridge installs.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// ─── SetOnFabricRemoved / EmitFabricRemoved ──────────────────────────────────

func TestBridge_EmitFabricRemoved_CallsHook(t *testing.T) {
	t.Parallel()
	b := newTestBridge(t)
	var got atomic.Uint32
	b.SetOnFabricRemoved(func(idx datatype.FabricIndex) { got.Store(uint32(idx)) })
	b.EmitFabricRemoved(t.Context(), 5)
	if got.Load() != 5 {
		t.Errorf("EmitFabricRemoved(5): hook received %d", got.Load())
	}
}

func TestBridge_EmitFabricRemoved_NilHook_NoPanic(t *testing.T) {
	t.Parallel()
	b := newTestBridge(t)
	b.SetOnFabricRemoved(nil)
	b.EmitFabricRemoved(t.Context(), 2) // must not panic
}

// ─── SetOnReassembled ────────────────────────────────────────────────────────

func TestBridge_SetOnReassembled_CalledAfterReassemble(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, err := bridge.New(
			emptySnapshotter,
			mdns.NewNoop(),
			bridge.Config{
				Version: versiontest.Profile(),
				Listen:  "127.0.0.1:0",
			},
			nil,
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = b.Stop(stopCtx)
		})

		var called atomic.Bool
		b.SetOnReassembled(func(context.Context, int) { called.Store(true) })
		if err := b.Reassemble(ctx); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		if !called.Load() {
			t.Error("SetOnReassembled hook was not called after Reassemble")
		}
	})
}

func TestBridge_SetOnReassembled_NilClearsHook(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newTestBridge(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = b.Stop(stopCtx)
		})

		var called atomic.Bool
		b.SetOnReassembled(func(context.Context, int) { called.Store(true) })
		b.SetOnReassembled(nil) // clear
		if err := b.Reassemble(ctx); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		if called.Load() {
			t.Error("hook should not fire after SetOnReassembled(nil)")
		}
	})
}

// ─── AttachCommissioningWindow / CommissioningWindow ─────────────────────────

func TestBridge_CommissioningWindow_RoundTrip(t *testing.T) {
	t.Parallel()
	b := newTestBridge(t)
	if b.CommissioningWindow() != nil {
		t.Fatal("CommissioningWindow() should be nil before attach")
	}
	w := bridge.NewDisarmedWindowForTest()
	b.AttachCommissioningWindow(w)
	if got := b.CommissioningWindow(); got != w {
		t.Errorf("CommissioningWindow(): want %p, got %p", w, got)
	}
}

// TestBridge_AttachCommissioningWindow_IsOnce: the window is attached
// once — the same window again is a no-op, another window or nil is
// refused — and the first one stays.
func TestBridge_AttachCommissioningWindow_IsOnce(t *testing.T) {
	t.Parallel()
	b := newTestBridge(t)
	if err := b.AttachCommissioningWindow(nil); !errors.Is(err, bridge.ErrNilCommissioningWindow) {
		t.Fatalf("nil before any window: %v, want ErrNilCommissioningWindow", err)
	}
	w := bridge.NewDisarmedWindowForTest()
	if err := b.AttachCommissioningWindow(w); err != nil {
		t.Fatal(err)
	}
	if err := b.AttachCommissioningWindow(w); err != nil {
		t.Fatalf("the same window again: %v, want nil", err)
	}
	if err := b.AttachCommissioningWindow(bridge.NewDisarmedWindowForTest()); !errors.Is(err, bridge.ErrCommissioningWindowAttached) {
		t.Fatalf("another window: %v, want ErrCommissioningWindowAttached", err)
	}
	if err := b.AttachCommissioningWindow(nil); !errors.Is(err, bridge.ErrNilCommissioningWindow) {
		t.Fatalf("nil: %v, want ErrNilCommissioningWindow", err)
	}
	if got := b.CommissioningWindow(); got != w {
		t.Errorf("CommissioningWindow() = %p after the refused attaches, want the first %p", got, w)
	}
}

// ─── AttachRootClusters / the live PartsLists ────────────────────────────────

// fakeMatterClusterServer is a minimal implementation for Attach* tests.
type fakeMatterClusterServer struct {
	id datatype.ClusterID
}

func (f *fakeMatterClusterServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (f *fakeMatterClusterServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (f *fakeMatterClusterServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (f *fakeMatterClusterServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(f.id)
	return d
}

// TestBridge_StartInstallsTheLivePartsLists: a started bridge serves the
// live PartsList on both Descriptors — the root's lists every endpoint
// but itself, the Aggregator's every bridged one. A server set without a
// Descriptor of cluster/core gets no list and no error.
func TestBridge_StartInstallsTheLivePartsLists(t *testing.T) {
	t.Parallel()
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b := newTestBridge(t)
			root, agg := liveListDescriptor(t, 0x0016), liveListDescriptor(t, 0x000E)
			if err := b.AttachRootClusters([]contract.ClusterServer{root}); err != nil {
				t.Fatal(err)
			}
			if err := b.AttachAggregatorClusters([]contract.ClusterServer{agg}); err != nil {
				t.Fatal(err)
			}
			serveInMemory(t, b)
			bridge.SkipRequiredPortCheck(b)
			if err := b.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Stop(context.Background()) })
			var want []datatype.EndpointNumber
			for _, ep := range b.Topology().Endpoints {
				if ep != nil && ep.ID != 0 {
					want = append(want, ep.ID)
				}
			}
			if got := partsListOf(t, root); len(got) == 0 || len(got) != len(want) {
				t.Errorf("root PartsList %v, want the live non-root endpoints %v", got, want)
			}
			for _, id := range partsListOf(t, agg) {
				if id == 0 || id == 1 {
					t.Errorf("the Aggregator's PartsList names endpoint %d", id)
				}
			}
		})
	})
	t.Run("no Descriptor", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b := newTestBridge(t)
			if err := b.AttachRootClusters([]contract.ClusterServer{&fakeMatterClusterServer{id: 0x0006}}); err != nil {
				t.Fatal(err)
			}
			if err := b.AttachAggregatorClusters([]contract.ClusterServer{&fakeMatterClusterServer{id: 0x0003}}); err != nil {
				t.Fatal(err)
			}
			serveInMemory(t, b)
			bridge.SkipRequiredPortCheck(b)
			if err := b.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Stop(context.Background()) })
		})
	})
}

// liveListDescriptor is a cluster/core Descriptor of deviceType with an
// empty static PartsList.
func liveListDescriptor(t *testing.T, deviceType datatype.DeviceTypeID) *mattercore.Descriptor {
	t.Helper()
	d, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: deviceType, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	return d
}

// partsListOf reads d's PartsList.
func partsListOf(t *testing.T, d *mattercore.Descriptor) []datatype.EndpointNumber {
	t.Helper()
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	got, isList := v.([]datatype.EndpointNumber)
	if !ok || !isList {
		t.Fatalf("PartsList read: %v (ok %v)", v, ok)
	}
	return got
}
