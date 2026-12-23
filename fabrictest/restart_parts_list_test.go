// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fabrictest_test

import (
	"context"
	"slices"
	"testing"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

// keyedPlug is a plug under a key of its own, so one aggregator serves
// several.
type keyedPlug struct {
	*plug
	key string
}

func (k keyedPlug) Spec() endpoint.Spec {
	s := k.plug.Spec()
	s.StableKey = endpoint.StringKey(k.key)
	return s
}

// TestRestartPrimesPartsListFromTheTreeBuiltBeforeStart covers issue 754:
// a node restarts, re-establishes a former subscription to the
// Aggregator's PartsList, and that subscription's priming report carries
// the PartsList of the tree present when Start re-establishes it
// (node.go Start → reestablishFormerSubscriptions). matter.js has the same
// order: the former subscriptions are re-established at `online`
// (CommissioningServer.ts:258-262, ServerNetworkRuntime.ts:372, :424 at
// effbe2151) over the endpoints the application added before start()
// (examples/device-bridge-onoff/src/BridgedDevicesNode.ts:78, :102, :129).
func TestRestartPrimesPartsListFromTheTreeBuiltBeforeStart(t *testing.T) {
	t.Parallel()
	// The endpoints are added before every Start (Topology.Bridged): the
	// priming report names every endpoint present before the restart.
	t.Run("endpoints added before Start", func(t *testing.T) {
		t.Parallel()
		plugs := []node.Endpoint{keyedPlug{newPlug(t), "plug:a"}, keyedPlug{newPlug(t), "plug:b"}}
		site := fabrictest.NewSite(t, fabrictest.Options{})
		p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: plugs}})
		ctx := testContext(t)
		agg, reports := subscribePartsList(ctx, t, p)
		before := bridgedEndpoints(t, p, "plug:a", "plug:b")
		waitPersistedSubscription(ctx, t, site, p)
		drain(reports)
		restartSilently(ctx, t, site, p)
		priming := nextPartsList(ctx, t, site, reports, agg)
		assertResumedByDevice(ctx, t, site, p)
		for _, ep := range before {
			if !slices.Contains(priming, ep) {
				t.Fatalf("the re-established priming PartsList %v misses endpoint %d, present before the restart (%v)", priming, ep, before)
			}
		}
	})
	// The documented hazard, kept as a characterisation: a host that adds
	// its endpoints only after Start (an asynchronous device source applying
	// its first Batch late) gets a re-established priming report whose
	// PartsList misses them; they reach the controller afterwards as a
	// PartsList change. The cookbook therefore has such a host apply its
	// first Batch before node.Start (docs/guides/embed-in-a-daemon.md §4).
	t.Run("endpoints added after Start miss the priming", func(t *testing.T) {
		t.Parallel()
		plugs := []node.Endpoint{keyedPlug{newPlug(t), "plug:a"}, keyedPlug{newPlug(t), "plug:b"}}
		site := fabrictest.NewSite(t, fabrictest.Options{})
		p := site.CommissionedPair(fabrictest.PairOptions{})
		ctx := testContext(t)
		addLate := func() {
			t.Helper()
			if err := p.Device.Act(func(n *node.Node) error {
				for _, ep := range plugs {
					if err := n.Aggregator().Add(ctx, ep); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		addLate()
		agg, reports := subscribePartsList(ctx, t, p)
		before := bridgedEndpoints(t, p, "plug:a", "plug:b")
		waitPersistedSubscription(ctx, t, site, p)
		drain(reports)
		restartSilently(ctx, t, site, p)
		priming := nextPartsList(ctx, t, site, reports, agg)
		assertResumedByDevice(ctx, t, site, p)
		for _, ep := range before {
			if slices.Contains(priming, ep) {
				t.Fatalf("the re-established priming PartsList %v names endpoint %d, which the host adds only after Start", priming, ep)
			}
		}
		addLate()
		if err := site.Eventually(ctx, "the late endpoints reported as a PartsList change", func() bool {
			for {
				select {
				case r := <-reports:
					if parts, ok := partsListOf(t, r, agg); ok && containsAll(parts, before) {
						return true
					}
				default:
					return false
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// subscribePartsList subscribes the pair's controller, sustained, to the
// Aggregator's Descriptor PartsList and returns the Aggregator's endpoint
// and the channel its reports arrive on.
func subscribePartsList(ctx context.Context, t *testing.T, p *fabrictest.Pair) (agg datatype.EndpointNumber, reports chan *interaction.Report) {
	t.Helper()
	topo := p.Device.Node().Bridge().Topology()
	if topo == nil || topo.Aggregator() == nil {
		t.Fatal("the device serves no Aggregator")
	}
	agg = topo.Aggregator().ID
	reports = make(chan *interaction.Report, 64)
	sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
		Attributes: []im.ConcreteAttributePath{{
			Endpoint: agg, Cluster: descdef.ClusterID, Attribute: descdef.AttrPartsList,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		}},
		MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Minute),
		Updated: func(ctx context.Context, r *interaction.Report) error { reports <- r; return nil },
		Sustain: &interaction.SustainOptions{},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(sub.Close)
	return agg, reports
}

// bridgedEndpoints are the endpoint numbers the device serves the keys at.
func bridgedEndpoints(t *testing.T, p *fabrictest.Pair, keys ...string) []datatype.EndpointNumber {
	t.Helper()
	eps := make([]datatype.EndpointNumber, 0, len(keys))
	for _, k := range keys {
		ep, ok := p.Device.EndpointOf(k)
		if !ok {
			t.Fatalf("%s has no endpoint", k)
		}
		eps = append(eps, ep)
	}
	return eps
}

func drain(reports chan *interaction.Report) {
	for {
		select {
		case <-reports:
		default:
			return
		}
	}
}

// nextPartsList waits for the next report that carries the Aggregator's
// PartsList and returns it: after a restart, the re-established
// subscription's priming report.
func nextPartsList(ctx context.Context, t *testing.T, site *fabrictest.Site, reports chan *interaction.Report, agg datatype.EndpointNumber) []datatype.EndpointNumber {
	t.Helper()
	var parts []datatype.EndpointNumber
	if err := site.Eventually(ctx, "the re-established subscription's priming report", func() bool {
		for {
			select {
			case r := <-reports:
				if got, ok := partsListOf(t, r, agg); ok {
					parts = got
					return true
				}
			default:
				return false
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	return parts
}

func partsListOf(t *testing.T, r *interaction.Report, agg datatype.EndpointNumber) ([]datatype.EndpointNumber, bool) {
	t.Helper()
	v, ok := r.Value(agg, descdef.ClusterID, descdef.AttrPartsList)
	if !ok {
		return nil, false
	}
	parts := make([]datatype.EndpointNumber, 0, len(v.Children))
	for _, c := range v.Children {
		parts = append(parts, datatype.EndpointNumber(c.El.Uint))
	}
	return parts, true
}

func containsAll(have, want []datatype.EndpointNumber) bool {
	for _, ep := range want {
		if !slices.Contains(have, ep) {
			return false
		}
	}
	return true
}

// assertResumedByDevice: the restarted device re-established the
// subscription on a session of its own — the controller did not subscribe
// again on one it opened (the "device resumes" case of
// TestControllerRecoversFromASilentRestart).
func assertResumedByDevice(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair) {
	t.Helper()
	pr := fabrictestseam.PairOf(p).Peer()
	peers := fabrictestseam.ControllerOf(p.Controller).Peers()
	if err := site.Eventually(ctx, "the session the restarted device opened", func() bool {
		s := pr.NewestSession()
		return s != nil && !peers.Initiated(s)
	}); err != nil {
		t.Fatal(err)
	}
}
