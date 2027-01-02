// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// hostValueKey is a host's own context key: it is no module request key,
// so the hooks see its value.
type hostValueKey struct{}

// cancelledChangeContext is a controller request's context as a change
// carries it, cancelled already: a host value and the request's subject.
func cancelledChangeContext() context.Context {
	ctx := context.WithValue(context.Background(), hostValueKey{}, "host")
	ctx = contract.WithSubject(ctx, contract.Subject{Fabric: 1, AuthMode: datatype.AuthModeCASE})
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

// TestChangeContextReachesTheHooksAndAbortsNothing, at the bridge (issue
// #811): a change's context reaches the host's attribute-change hook
// without its cancellation and with its values, and a cancelled one
// aborts none of the module's work — the DataVersion advance and the
// dirty mark happen as for any change.
func TestChangeContextReachesTheHooksAndAbortsNothing(t *testing.T) {
	t.Parallel()
	const cluster = datatype.ClusterID(0xFFF1)
	src := notifierSourceW2B2b{registrationsW2B2b: &registrationsW2B2b{}, servers: []contract.ClusterServer{plainServerW2B2b{id: uint32(cluster), reportable: []datatype.AttributeID{0}}}}
	ep := assembleW2B2b(t, src).Bridged()[0]
	b := unstartedBridgeW2B2b(t)
	var seen []context.Context
	b.SetOnAttributeChange(func(ctx context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ contract.Change) {
		seen = append(seen, ctx)
	})
	spy := &reachAttrReporterSpy{}
	mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
	if _, err := mgr.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0x10, SessionID: 1, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, Endpoint: ep.ID, HasCluster: true, Cluster: cluster}},
	}); err != nil {
		t.Fatal(err)
	}

	v0 := ep.ClusterDataVersion(cluster)
	b.reportServerChange(cancelledChangeContext(), mgr, ep, cluster, contract.Change{Attributes: []datatype.AttributeID{0}, Origin: contract.OriginCommand}, true)
	if v := ep.ClusterDataVersion(cluster); v == v0 {
		t.Errorf("a change under a cancelled context left the version at %d", v)
	}
	subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
	if got := spy.reported(cluster); !slices.Equal(got, []uint32{0}) {
		t.Errorf("a change under a cancelled context reported %v, want [0]", got)
	}
	if len(seen) != 1 {
		t.Fatalf("the hook heard %d changes, want 1", len(seen))
	}
	if err := seen[0].Err(); err != nil {
		t.Errorf("the hook's context is cancelled: %v", err)
	}
	if seen[0].Value(hostValueKey{}) != "host" {
		t.Error("the hook's context lost the change's values")
	}

	// A nil context, as a host notifier may hand one, reaches the hook
	// as the run's values.
	b.reportServerChange(nil, mgr, ep, cluster, contract.Change{Attributes: []datatype.AttributeID{0}, Origin: contract.OriginHostSet}, true) //nolint:staticcheck // SA1012: a host notifier's nil context is the case under test
	if len(seen) != 2 || seen[1] == nil {
		t.Fatalf("a nil change context reached the hook as %v", seen)
	}
}

// TestTheHookHearsNoValues: the attribute-change hook gets the ids and the
// origin of a change from every server alike, whether the server is wired by
// its report view or by its change view, whose changes state their values.
func TestTheHookHearsNoValues(t *testing.T) {
	t.Parallel()
	const cluster = datatype.ClusterID(0xFFF1)
	src := notifierSourceW2B2b{registrationsW2B2b: &registrationsW2B2b{}, servers: []contract.ClusterServer{plainServerW2B2b{id: uint32(cluster), reportable: []datatype.AttributeID{0}}}}
	ep := assembleW2B2b(t, src).Bridged()[0]
	b := unstartedBridgeW2B2b(t)
	var heard []contract.Change
	b.SetOnAttributeChange(func(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, c contract.Change) {
		heard = append(heard, c)
	})
	mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, (&reachAttrReporterSpy{}).report, nil)
	told := contract.Change{Attributes: []datatype.AttributeID{0}, Origin: contract.OriginCommand, Values: []contract.AttributeValue{{ID: 0, New: "secret"}}}
	b.reportServerChange(t.Context(), mgr, ep, cluster, told, true)
	if want := []contract.Change{{Attributes: []datatype.AttributeID{0}, Origin: contract.OriginCommand}}; !reflect.DeepEqual(heard, want) {
		t.Errorf("the hook heard %s, want %s", paritytest.Show(heard...), paritytest.Show(want...))
	}
}

// TestEmitEventUnderACancelledContextRecordsIt: an event emitted under a
// cancelled context is appended to the log all the same, and the event
// hook gets the emitter's values without the cancellation.
func TestEmitEventUnderACancelledContextRecordsIt(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var hooked context.Context
	b.SetOnEvent(func(ctx context.Context, _ im.EventRecord) { hooked = ctx })
	b.EmitEvent(cancelledChangeContext(), 0, 0x0028, 0x00, nil, contract.EventPriorityCritical)
	if n := len(b.EventLog().Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0)); n != 1 {
		t.Fatalf("the log holds %d events, want 1", n)
	}
	if hooked == nil || hooked.Err() != nil || hooked.Value(hostValueKey{}) != "host" {
		t.Errorf("the event hook's context = %v, want the emitter's values without its cancellation", hooked)
	}
}

// TestHealthProbeRecordsUnderTheProbeValues: the recorder gets the
// context the probe was started with, without its cancellation.
func TestHealthProbeRecordsUnderTheProbeValues(t *testing.T) {
	t.Parallel()
	tracker := &ctxTracker{got: make(chan context.Context, 4)}
	ctx := context.WithValue(context.Background(), hostValueKey{}, "host")
	stop := StartHealthProbe(ctx, stubStatus(""), tracker, time.Hour)
	got := <-tracker.got
	stop()
	if got.Value(hostValueKey{}) != "host" {
		t.Error("the recorder's context lost the probe's values")
	}
	if got.Done() != nil {
		t.Error("the recorder's context can be cancelled; want it without the probe's cancellation")
	}
}

type ctxTracker struct{ got chan context.Context }

func (c *ctxTracker) Record(ctx context.Context, _ string, _ HealthSample) { c.got <- ctx }

func (c *ctxTracker) RecordUnhealthy(ctx context.Context, _ string, _ HealthSample) { c.got <- ctx }

type stubStatus string

func (s stubStatus) LocalAddr() string { return string(s) }
func (stubStatus) NetworkErr() error   { return nil }
