// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/node"
)

// TestPairTracing: with [controller.Config].Tracer a Pair is the span
// matter.controller.pair — the transport the device was found on, the
// paired node's id — over matter.commissioning, whose children are the
// commissioning's steps in the order Progress reports them, each with the
// name Progress gives it and its result; the client stack's spans
// (the PASE handshake, the Interaction Model requests) lie under the
// step that ran them. Every span ends. The reconnect's CASE is not
// asserted: the peer set's connection process runs it on a context of
// its own (client/peer), not under step 18.1.
func TestPairTracing(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	// Registered before the site's own cleanups, so it runs after the
	// controller closed.
	t.Cleanup(func() { rec.RequireEnded(t) })
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.Tracer = rec })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := &progressLog{}
	var n *client.Node
	if err := site.Run(ctx, func(ctx context.Context) error {
		var err error
		n, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: l.add})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}

	pairs := rec.Named(contract.SpanControllerPair)
	if len(pairs) != 1 {
		t.Fatalf("%d pair spans, want 1", len(pairs))
	}
	pair := pairs[0]
	a, _ := n.PeerAddress()
	if pair.Parent != 0 || !pair.Ended || pair.Err != nil || pair.Kind != contract.SpanInternal ||
		pair.Attrs[contract.TraceDiscovery].String() != string(discovery.TransportIP) ||
		pair.Attrs[contract.TraceNodeID].Uint64() != uint64(a.NodeID) {
		t.Fatalf("pair span %+v, want an ended root over ip with node id %v", pair, a.NodeID)
	}
	coms := rec.Named(contract.SpanCommissioning)
	if len(coms) != 1 {
		t.Fatalf("%d commissioning spans, want 1", len(coms))
	}
	com := coms[0]
	if !com.Ended || com.Err != nil || !under(rec, com.ID, pair.ID) ||
		com.Attrs[contract.TraceNodeID].Uint64() != uint64(a.NodeID) || com.Attrs[contract.TraceFabricIndex].Int64() != 1 {
		t.Fatalf("commissioning span %+v, want an ended span under the pair's with the node id and fabric 1", com)
	}

	// The steps: the reports from PASE up to the commissioning's end
	// (2.1 and 21.1 run outside Commission), each ended with its result.
	var want []string
	for _, s := range l.steps {
		if s.Phase == controller.PairingStarted || s.Phase == controller.PairingUncancelable || s.Name == "Discovery" || s.Name == "Subscribe" {
			continue
		}
		want = append(want, s.Name+" "+s.Phase.String())
	}
	byName := map[string]int{}
	steps := rec.Named(contract.SpanCommissioningStep)
	got := make([]string, 0, len(steps))
	for _, s := range steps {
		got = append(got, s.Attrs[contract.TraceName].String()+" "+s.Attrs[contract.TraceResult].String())
		if s.Parent != com.ID || !s.Ended || s.Err != nil {
			t.Errorf("step span %+v: want an ended child of the commissioning's span %d", s, com.ID)
		}
		byName[s.Attrs[contract.TraceName].String()] = s.ID
	}
	if !slices.Equal(got, want) {
		t.Fatalf("step spans %q,\nwant %q", got, want)
	}
	if !slices.Contains(got, "GeneralCommissioning.ConfigureRegulatoryInformation skipped") {
		t.Errorf("no skipped step among %q", got)
	}

	// The client stack's spans lie under the step that ran them.
	for _, c := range []struct{ span, step string }{
		{contract.SpanPASE, "PASE"},
		{contract.SpanIMInvoke, "GeneralCommissioning.ArmFailsafe"},
	} {
		var found bool
		for _, s := range rec.Named(c.span) {
			if under(rec, s.ID, byName[c.step]) {
				found = true
			}
		}
		if !found {
			t.Errorf("no %s span under step %s", c.span, c.step)
		}
	}
}

// TestPairTracingFailure: a pairing that fails — the default policy
// rejects the site's test attestation — fails the pair span, the
// commissioning's and the step's with the errors they return, and ends
// them all.
func TestPairTracingFailure(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	t.Cleanup(func() { rec.RequireEnded(t) })
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.Tracer = rec })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var pairErr error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, pairErr = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{})
		return nil
	})
	if pairErr == nil {
		t.Fatal("Pair accepted a test attestation under the default policy")
	}
	for _, name := range []string{contract.SpanControllerPair, contract.SpanCommissioning} {
		s := rec.Named(name)
		if len(s) != 1 || !s[0].Ended || s[0].Err == nil {
			t.Errorf("%s spans %+v, want one ended and failed", name, s)
		}
	}
	steps := rec.Named(contract.SpanCommissioningStep)
	last := steps[len(steps)-1]
	if last.Attrs[contract.TraceName].String() != "OperationalCredentials.DeviceAttestation" || last.Attrs[contract.TraceResult].String() != "failed" || last.Err == nil {
		t.Fatalf("last step span %+v, want DeviceAttestation failed", last)
	}
}

// TestPairTracingHostileTracer: a tracer that hands back
// context.Background or nil in place of the module's context changes
// nothing — the pairing reports the same steps and succeeds; without
// recording, the spans carry no attribute.
func TestPairTracingHostileTracer(t *testing.T) {
	t.Parallel()
	for name, ret := range map[string]func(context.Context, context.Context) context.Context{
		"background": func(context.Context, context.Context) context.Context { return context.Background() },
		"nil":        func(context.Context, context.Context) context.Context { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := tracetest.New(t)
			rec.Return = ret
			rec.NotRecording = true
			t.Cleanup(func() { rec.RequireEnded(t) })
			site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.Tracer = rec })
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			l := &progressLog{}
			if err := site.Run(ctx, func(ctx context.Context) error {
				_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: l.add})
				return err
			}); err != nil {
				t.Fatalf("Pair: %v", err)
			}
			if got := l.lines(); !slices.Equal(got, pairProgressWant) {
				t.Fatalf("progress %q,\nwant %q", got, pairProgressWant)
			}
			for _, s := range rec.Spans() {
				if len(s.Attrs) != 0 {
					t.Errorf("span %s carries attributes %v while not recording", s.Name, s.Attrs)
				}
			}
			if len(rec.Named(contract.SpanCommissioningStep)) == 0 {
				t.Error("no step span")
			}
		})
	}
}

// under reports whether span id lies under ancestor in rec's tree.
func under(rec *tracetest.Recorder, id, ancestor int) bool {
	for id != 0 {
		s, ok := rec.Span(id)
		if !ok {
			return false
		}
		if s.Parent == ancestor {
			return true
		}
		id = s.Parent
	}
	return false
}

// TestPairTracingOverBLE: over BLE the pair span names the ble
// transport, and the PASE handshake on the BLE channel's own exchange
// manager is traced under step 2.2 — the tracer reaches that manager
// through ble.DialOptions.
func TestPairTracingOverBLE(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	t.Cleanup(func() { rec.RequireEnded(t) })
	site, dev, c := siteController(t, fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: &wifiDriver{}}
	}}, func(cfg *controller.Config) { cfg.Tracer = rec })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := site.Run(ctx, func(ctx context.Context) error {
		// Without the IP search, as TestPairingReportOverBLE: the device
		// also advertises on IP, and a race would let either transport win.
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.WithoutIPSearch(controller.PairOptions{
			BLE: bletest.NewCentral(dev.BLE()), WiFi: &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
		}))
		return err
	}); err != nil {
		t.Fatalf("Pair over BLE: %v", err)
	}
	pair := rec.Named(contract.SpanControllerPair)
	if len(pair) != 1 || pair[0].Attrs[contract.TraceDiscovery].String() != string(discovery.TransportBLE) {
		t.Fatalf("pair spans %+v, want one over ble", pair)
	}
	var paseStep int
	for _, s := range rec.Named(contract.SpanCommissioningStep) {
		if s.Attrs[contract.TraceName].String() == commissioner.StepPASE {
			paseStep = s.ID
		}
	}
	var found bool
	for _, s := range rec.Named(contract.SpanPASE) {
		found = found || (s.Parent == paseStep && s.Err == nil)
	}
	if paseStep == 0 || !found {
		t.Fatalf("no established matter.pase under the PASE step %d: %+v", paseStep, rec.Named(contract.SpanPASE))
	}
}
