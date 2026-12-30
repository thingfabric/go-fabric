// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// White-box tests for two dormant-capability wirings:
//
//   - endpoint.Endpoint.SetReachable: a device-availability flip fires the
//     §9.13.7.2 BridgedDeviceBasicInformation ReachableChanged event from the
//     endpoint's long-lived server and marks the Reachable attribute.
//   - Bridge.ForgetSigma1Replied wired through PerExchangeCaseProvider's
//     evict hook: the TTL reaper cleans up aborted CASE handshakes so the
//     sigma1Replied dedupe map cannot leak.
//
// Lives in package bridge so it can reach the unexported sigma1Replied map
// and the in-package test helper wbEmptySnapshotter.
package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// newReachabilityBridge builds a started bridge whose topology carries one
// hand-built bridged endpoint.
func newReachabilityBridge(t *testing.T, ep *endpointpkg.Endpoint) *Bridge {
	t.Helper()
	b := startOn(t, newTestNet(), wbEmptySnapshotter, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	b.mu.Lock()
	b.topology = &endpointpkg.Topology{
		Version: versiontest.Profile(),
		Endpoints: []*endpointpkg.Endpoint{
			{Version: versiontest.Profile(), ID: 0, DeviceType: 0x0016},                   // root
			{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, // aggregator
			ep,
		},
	}
	b.mu.Unlock()
	return b
}

// newAssembledDeviceBridge starts a bridge over an assembled topology of one
// bridged temperature sensor of device "00021BE9957782" and returns it with
// the sensor's endpoint, so the BridgedDeviceBasicInformation server is the
// one the assembly wired (event emitter, endpoint, change notifier).
func newAssembledDeviceBridge(t *testing.T) (*Bridge, *endpointpkg.Endpoint) {
	t.Helper()
	snap := func(ctx context.Context) (*endpointpkg.Topology, error) {
		asm, err := endpointpkg.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			return nil, err
		}
		return asm.Assemble(ctx, []endpointpkg.Snapshot{{Scope: "ccu-1", Endpoints: []endpointpkg.Spec{{
			StableKey:    endpointpkg.StringKey("ccu-1|00021BE9957782|1|measurement|ACTUAL_TEMPERATURE"),
			DeviceType:   contract.MeasurementClassDeviceType(contract.MeasurementTemperature),
			DeviceKey:    endpointpkg.DeviceKeyOf("00021BE9957782"),
			FriendlyName: "Sensor",
			Measurement:  &fakeTempSource{value: 20},
		}}}})
	}
	b := newStartedBridgeWithSnapshotter(t, snap)
	eps := b.Topology().Device(endpointpkg.DeviceKeyOf("00021BE9957782"))
	if len(eps) != 1 {
		t.Fatalf("device endpoints = %d, want 1", len(eps))
	}
	return b, eps[0]
}

// TestSetReachable_FiresReachableChanged verifies that a device going
// unreachable fires the §9.13.7.2 ReachableChanged event from the bridged
// endpoint's BridgedDeviceBasicInformation server with
// ReachableNewValue=false at priority info, and that setting the value it
// already holds fires nothing. Mirrors matter.js
// BridgedDeviceBasicInformationServer.ts:37 and
// BridgedDeviceBasicInformationServer.ts:100-102 at 2fc8945be (the
// event from the change of the server's own reachable state, payload
// { reachableNewValue }) and bridged-device-basic-information.element.ts:55
// (priority info); reachable defaults to true (BridgedDeviceBasicInformationServer.ts:130-131).
func TestSetReachable_FiresReachableChanged(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, ep := newAssembledDeviceBridge(t)

		if ep.SetReachable(context.Background(), true) {
			t.Error("SetReachable(true) on a default-reachable device reported a change")
		}
		if !ep.SetReachable(context.Background(), false) {
			t.Fatal("SetReachable(false) reported no change")
		}
		if ep.SetReachable(context.Background(), false) {
			t.Error("a second SetReachable(false) reported a change")
		}

		records := b.EventLog().Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0)
		var reach []im.EventRecord
		for _, r := range records {
			if r.Cluster == 0x0039 && r.EventID == 0x0003 {
				reach = append(reach, r)
			}
		}
		if len(reach) != 1 {
			t.Fatalf("ReachableChanged records = %d, want 1", len(reach))
		}
		r := reach[0]
		if r.Endpoint != ep.ID {
			t.Errorf("Endpoint=%d, want %d", r.Endpoint, ep.ID)
		}
		if r.Priority != im.EventPriorityInfo {
			t.Errorf("Priority=%v, want info", r.Priority)
		}
		evt, ok := r.Payload.(bdbidef.ReachableChangedEvent)
		if !ok {
			t.Fatalf("Payload=%T, want bdbidef.ReachableChangedEvent", r.Payload)
		}
		if evt.ReachableNewValue {
			t.Error("ReachableNewValue=true, want false")
		}
	})
}

// reachAttrReporterSpy records every dirty-path report the subscription
// engine hands to the [subscription.Reporter] hook, so a test can assert
// which [im.ConcreteAttributePath] values were marked dirty without
// depending on the wire encoding.
type reachAttrReporterSpy struct {
	mu    sync.Mutex
	calls [][]im.ConcreteAttributePath
}

func (s *reachAttrReporterSpy) report(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, paths)
}

// TestSetReachable_DirtiesReachableAttribute verifies that, in
// addition to firing the ReachableChanged event, a reachability flip
// marks the BridgedDeviceBasicInformation.Reachable ATTRIBUTE (cluster
// 0x0039, attribute 0x0011) dirty on every subscription covering it —
// so a subscriber to the attribute alone sees the new value on the next
// engine tick instead of only on re-subscribe. Mirrors matter.js's
// reactive `reachable` state, where a plain assignment on the
// BridgedDeviceBasicInformationServer dirties the attribute the same way
// an explicit write would.
func TestSetReachable_DirtiesReachableAttribute(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, ep := newAssembledDeviceBridge(t)

		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
		sub, err := mgr.Subscribe(subscription.SubscribeArgs{
			FabricIndex:        0,
			PeerNodeID:         1,
			SessionID:          1,
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{
				{
					HasEndpoint:  true,
					HasCluster:   true,
					HasAttribute: true,
					Endpoint:     ep.ID,
					Cluster:      core.BridgedDeviceBasicInformationClusterID,
					Attribute:    0x0011,
				},
			},
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		attachSpied(b, mgr)

		ep.SetReachable(context.Background(), false)

		// Drive the engine synchronously with a wall-clock offset rather than
		// waiting in real time: Manager.Subscribe stamps lastReport=now at
		// admission (so the very first tick after Subscribe never fires a
		// spurious keepalive — see manager.go); a tick well past admission
		// drains the dirty paths whatever floor a host configures.
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))

		spy.mu.Lock()
		defer spy.mu.Unlock()
		if len(spy.calls) != 1 {
			t.Fatalf("reporter invocations = %d, want 1 (dirty-path report for subscription %d)", len(spy.calls), sub.ID)
		}
		got := spy.calls[0]
		if len(got) != 1 {
			t.Fatalf("dirty paths = %d, want 1: %+v", len(got), got)
		}
		p := got[0]
		if p.Endpoint != ep.ID || p.Cluster != core.BridgedDeviceBasicInformationClusterID || p.Attribute != 0x0011 {
			t.Errorf("dirty path = %+v, want {Endpoint:%d Cluster:0x0039 Attribute:0x0011}", p, ep.ID)
		}
	})
}

// TestForgetSigma1Replied_ClearsEntry verifies the exported wrapper drops
// the dedupe entry so an aborted CASE handshake does not leak.
func TestForgetSigma1Replied_ClearsEntry(t *testing.T) {
	t.Parallel()
	b, err := New(
		wbEmptySnapshotter,
		nil,
		Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"},
		nil,
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Simulate a Sigma1-replied entry for an exchange whose Sigma3 never
	// arrived (aborted handshake).
	b.mu.Lock()
	b.sc.putRecord(onExchange(42), sigma1Record{mark: markOfHash([32]byte{0xAB})})
	b.mu.Unlock()

	b.ForgetSigma1Replied(onExchange(42))

	b.mu.Lock()
	_, present := b.sc.recordOf(onExchange(42))
	b.mu.Unlock()
	if present {
		t.Error("sigma1Replied[onExchange(42)] still present after ForgetSigma1Replied")
	}
}

// TestPerExchangeCaseProvider_EvictHookForgetsSigma1 verifies the reaper's
// eviction hook, when wired to Bridge.ForgetSigma1Replied, removes the
// dedupe entry for the evicted exchange id: an aborted handshake leaves
// none behind.
func TestPerExchangeCaseProvider_EvictHookForgetsSigma1(t *testing.T) {
	t.Parallel()
	b, err := New(
		wbEmptySnapshotter,
		nil,
		Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"},
		nil,
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b.mu.Lock()
	b.sc.putRecord(onExchange(99), sigma1Record{mark: markOfHash([32]byte{0xCD})})
	b.mu.Unlock()

	provider := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	provider.OnEvict(b.ForgetSigma1Replied)
	// Allocate an entry for exchange 99, then Reset evicts every entry and
	// fires the eviction observers for each — exercising the same path the TTL
	// reaper drives.
	_ = provider.Resolve(onExchange(99))
	provider.Reset()

	b.mu.Lock()
	_, present := b.sc.recordOf(onExchange(99))
	b.mu.Unlock()
	if present {
		t.Error("sigma1Replied[onExchange(99)] still present after evict hook fired")
	}
}
