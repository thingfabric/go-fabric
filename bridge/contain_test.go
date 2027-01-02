// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/mdns"
)

// panickingAdvertiser is a host's advertiser that panics once the node has
// announced itself.
type panickingAdvertiser struct{ mdns.Advertiser }

func (panickingAdvertiser) ServiceDisconnected(string, string) { panic("advertiser") }

func (panickingAdvertiser) Publish(context.Context, mdns.Service, mdns.BroadcastEvent) error {
	panic("advertiser")
}

// panickingHealth is a host's health tracker whose first sample panics.
type panickingHealth struct{ samples int }

func (h *panickingHealth) Record(context.Context, string, HealthSample) { h.sample() }

func (h *panickingHealth) RecordUnhealthy(context.Context, string, HealthSample) { h.sample() }

func (h *panickingHealth) sample() {
	h.samples++
	if h.samples == 1 {
		panic("tracker")
	}
}

type noAddr struct{}

func (noAddr) LocalAddr() string { return "" }
func (noAddr) NetworkErr() error { return nil }

// panickingResolver panics when it is asked for a peer's address.
type panickingResolver struct{}

func (panickingResolver) ResolveOperational(context.Context, [8]byte, datatype.NodeID) (OperationalInstance, error) {
	panic("resolver")
}

// TestAPanicOnAGoroutineOfTheBridgeIsContained: host code and a peer's
// exchange that panic on a goroutine of the bridge's own cost that step,
// counted, not the process.
func TestAPanicOnAGoroutineOfTheBridgeIsContained(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		m := &recordingMetrics{}
		b := newStartedBridge(t)
		b.AttachMetrics(m)
		want := int64(0)
		contained := func(what string, run func()) {
			t.Helper()
			run()
			synctest.Wait()
			want++
			if got := m.counter(contract.MetricPanicsRecovered); got != want {
				t.Fatalf("%s: %v panics counted, want %d", what, got, want)
			}
		}
		contained("a BDX responder", func() { b.goResponder(func() { panic("responder") }) })
		if !b.waitBDXResponders(t.Context()) {
			t.Error("the responder that panicked still counts as running")
		}
		b.mu.Lock()
		b.advertiser = panickingAdvertiser{b.advertiser}
		b.commissioningInstanceName = "instance"
		b.mu.Unlock()
		contained("the commissionable record's announcement", func() { b.triggerCommissioningReannounce(1) })
		b.mu.Lock()
		b.commissioningInstanceName = ""
		b.mu.Unlock()
		b.AttachCaseInitiatorProvider(func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
			panic("provider")
		})
		b.AttachOperationalResolver(panickingResolver{})
		contained("the re-establishment of a peer's subscriptions", func() {
			b.resumption.former.load([]subscription.PeerSubscription{{SubscriptionID: 1, FabricIndex: 1, PeerNodeID: 0x10, MaxIntervalCeiling: 60}})
			if res := b.ReestablishFormerSubscriptions(t.Context()); len(res.Reestablished) != 0 {
				t.Errorf("re-established %v", res.Reestablished)
			}
		})
	})
}

// TestHealthProbeGoesOnAfterAPanic: a sample the host's tracker panics at is
// lost, the next tick records again.
func TestHealthProbeGoesOnAfterAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &panickingHealth{}
		stop := StartHealthProbeWithClock(t.Context(), clock.System{}, noAddr{}, h, time.Second)
		time.Sleep(1500 * time.Millisecond)
		stop()
		if h.samples != 2 {
			t.Errorf("%d samples, want 2", h.samples)
		}
	})
}
