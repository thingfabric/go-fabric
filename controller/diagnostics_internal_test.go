// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/diag"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/metriclabel"
)

// fakeMetrics records the counters and gauges it is given, summed over
// their attribute sets, and every call off the key table
// (contract.MetricAttributeKeys).
type fakeMetrics struct {
	mu       sync.Mutex
	counters map[string]int64
	gauges   map[string]int64
	bad      []error
}

func (m *fakeMetrics) violations() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]error(nil), m.bad...)
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{counters: map[string]int64{}, gauges: map[string]int64{}}
}

func (m *fakeMetrics) Counter(_ context.Context, name string, delta int64, attrs ...slog.Attr) {
	m.mu.Lock()
	if err := metriclabel.Check(name, attrs); err != nil {
		m.bad = append(m.bad, err)
	}
	m.counters[name] += delta
	m.mu.Unlock()
}

func (m *fakeMetrics) Gauge(_ context.Context, name string, value int64, attrs ...slog.Attr) {
	m.mu.Lock()
	if err := metriclabel.Check(name, attrs); err != nil {
		m.bad = append(m.bad, err)
	}
	m.gauges[name] = value
	m.mu.Unlock()
}

func (m *fakeMetrics) counter(name string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counters[name]
}

// traced is a controller with only its trace and metrics, for the record
// sites a unit reaches.
func traced() (*Controller, *fakeMetrics) {
	m := newFakeMetrics()
	return &Controller{diagRing: diagevent.NewRing(diag.DefaultDiagnosticsCapacity), metrics: m}, m
}

// only returns the one event of the trace, failing on another count.
func only(t *testing.T, c *Controller) diagevent.Event {
	t.Helper()
	events := c.DiagnosticEvents()
	if len(events) != 1 {
		t.Fatalf("events %+v, want one", events)
	}
	return events[0]
}

// TestTracePairing: the first started step records the start once, a
// failed step a warning naming it and its error without a count; the
// host's hook runs after each report, with the trace already holding it.
// The failed Pair records the error and one pair.failures.
func TestTracePairing(t *testing.T) {
	t.Parallel()
	c, m := traced()
	tr := c.newPairRecorder("pair")
	var host []PairingStep
	progress := c.tracePairing(PairingCode{Manual: true, Discriminator: 15}, tr, func(_ context.Context, st PairingStep) {
		if st.Phase == PairingFailed && c.DiagnosticEvents()[0].Severity != diagevent.SeverityWarning {
			t.Error("the host ran before the failed step was recorded")
		}
		host = append(host, st)
	})
	progress(context.Background(), PairingStep{Name: "Discovery", Phase: PairingStarted})
	progress(context.Background(), PairingStep{Name: "Discovery", Phase: PairingSucceeded})
	progress(context.Background(), PairingStep{Name: "PASE", Phase: PairingStarted})
	progress(context.Background(), PairingStep{Name: "PASE", Phase: PairingFailed, Err: fmt.Errorf("boom%s", ".")})
	events := c.DiagnosticEvents()
	if len(events) != 2 || len(host) != 4 {
		t.Fatalf("events %+v, host %d reports", events, len(host))
	}
	if e := events[1]; e.Kind != diagevent.KindPairing || e.Message != "Pairing started." || e.Detail["code_kind"] != "manual" || e.Detail["discriminator"] != "15" {
		t.Fatalf("start %+v", e)
	}
	if e := events[0]; e.Severity != diagevent.SeverityWarning || e.Message != "Pairing step PASE failed: boom." || e.Detail["step"] != "PASE" || e.Detail["err"] != "boom." {
		t.Fatalf("failed step %+v", e)
	}
	if got := m.counter(MetricPairFailures); got != 0 {
		t.Fatalf("pair.failures %d after a failed step", got)
	}
	c.recordPairFailed(context.Background(), tr, errors.New("boom"), "")
	if e := c.DiagnosticEvents()[0]; e.Severity != diagevent.SeverityError || e.Message != "Pairing failed at step PASE: boom." || e.Detail["step"] != "PASE" {
		t.Fatalf("failed pairing %+v", e)
	}
	if got := m.counter(MetricPairFailures); got != 1 {
		t.Fatalf("pair.failures %d", got)
	}
	c.recordPairFailed(context.Background(), c.newPairRecorder("pair"), nil, "")
	if e := c.DiagnosticEvents()[0]; e.Message != "Pairing failed." || e.Detail["step"] != "" {
		t.Fatalf("a failure without a step %+v", e)
	}
	qr := c.tracePairing(PairingCode{}, c.newPairRecorder("pair"), nil)
	qr(context.Background(), PairingStep{Name: "PASE", Phase: PairingStarted})
	qr(context.Background(), PairingStep{Name: "PASE", Phase: PairingFailed})
	if e := c.DiagnosticEvents()[0]; e.Message != "Pairing step PASE failed." {
		t.Fatalf("a failed step without an error %+v", e)
	}
	if e := c.DiagnosticEvents()[1]; e.Detail["code_kind"] != "qr" {
		t.Fatalf("a QR code's start %+v", e)
	}
}

// TestTraceConnectionStates: the trace records a node's connection-state
// transition — a lost or waiting connection as a warning. The controller
// registers the trace's observers before any host's (openRegistry), so a
// host's observer finds the transition traced.
func TestTraceConnectionStates(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	for _, tc := range []struct {
		state    client.ConnectionState
		severity diagevent.Severity
		message  string
	}{
		{client.Reconnecting, diagevent.SeverityWarning, `Node "peer1" lost its connection; the controller reconnects.`},
		{client.Connected, diagevent.SeverityInfo, `Node "peer1" is connected.`},
		{client.WaitingForDeviceDiscovery, diagevent.SeverityWarning, `Node "peer1" looks offline; the controller waits for its operational record in DNS-SD.`},
		{client.Disconnected, diagevent.SeverityInfo, `Node "peer1" is disconnected.`},
		{client.ConnectionState(9), diagevent.SeverityInfo, `Node "peer1" is ConnectionState(9).`},
	} {
		c.connectionStateChanged(context.Background(), "peer1", tc.state)
		e := c.DiagnosticEvents()[0]
		if e.Kind != diagevent.KindSession || e.Severity != tc.severity || e.Message != tc.message || e.Detail["node"] != "peer1" {
			t.Fatalf("%v: event %+v", tc.state, e)
		}
	}
}

// TestTraceOTAStatus: a status enters the trace — Cancelled as a warning
// — and the manager's other events do not.
func TestTraceOTAStatus(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	p := exchange.PeerAddress{FabricIndex: 1, NodeID: 0x55}
	on := func(p exchange.PeerAddress, s mattercore.OTAUpdateStatus, v uint32) {
		c.traceOTAStatus(context.Background(), softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateStatus, Peer: p, Status: s, Version: v})
	}
	on(p, mattercore.OTAUpdateDownloading, 2)
	if e := only(t, c); e.Kind != diagevent.KindOTA || e.Severity != diagevent.SeverityInfo ||
		e.Message != "Node 0000000000000055's software update is Downloading (version 2)." || e.Detail["status"] != "Downloading" || e.Detail["version"] != "2" {
		t.Fatalf("event %+v", e)
	}
	on(p, mattercore.OTAUpdateCancelled, 2)
	if e := c.DiagnosticEvents()[0]; e.Severity != diagevent.SeverityWarning {
		t.Fatalf("a cancelled update %+v", e)
	}
	c.traceOTAStatus(context.Background(), softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateDone, Peer: p})
	on(p, mattercore.OTAUpdateDone, 3)
	if len(c.DiagnosticEvents()) != 3 {
		t.Fatalf("events %d, want the three statuses", len(c.DiagnosticEvents()))
	}
}

// TestCameraPortRefusalTrace: a refused Offer or Answer enters the trace
// as a warning, a refused ICECandidates or End as info — the log levels.
func TestCameraPortRefusalTrace(t *testing.T) {
	t.Parallel()
	ring := diagevent.NewRing(8)
	p := cameraPort{s: &served{listeners: map[uint64]func(context.Context, CameraSignal){}}, ring: ring}
	p.Refused(context.Background(), wrdef.SignalOffer, 7, 1, 0x55)
	p.Refused(context.Background(), wrdef.Signal("end"), 8, 1, 0x55)
	events := ring.Snapshot()
	if len(events) != 2 {
		t.Fatalf("events %+v", events)
	}
	if e := events[1]; e.Kind != diagevent.KindCamera || e.Severity != diagevent.SeverityWarning ||
		e.Message != "The controller refused node 0000000000000055's WebRTC offer for session 7: no such session." || e.Detail["webrtc_session_id"] != "7" || e.Detail["kind"] != "offer" {
		t.Fatalf("offer %+v", e)
	}
	if e := events[0]; e.Severity != diagevent.SeverityInfo {
		t.Fatalf("end %+v", e)
	}
}

// TestControllerMetricsHooks: a retransmission counts mrp.retransmits; a
// controller without a port or a peer set records nothing.
func TestControllerMetricsHooks(t *testing.T) {
	t.Parallel()
	c, m := traced()
	c.retransmitted(nil)
	c.gaugeSessions()
	if m.counter(MetricMRPRetransmits) != 1 {
		t.Fatalf("mrp.retransmits %d", m.counter(MetricMRPRetransmits))
	}
	if bad := m.violations(); len(bad) != 0 {
		t.Fatalf("calls off the key table: %v", bad)
	}
	none := &Controller{clock: clock.Or(nil)}
	none.retransmitted(nil)
	none.gaugeSessions()
	if got := none.OnDiagnosticEvent(nil); got == nil {
		t.Fatal("OnDiagnosticEvent(nil) returned no unsubscribe")
	}
	if d := none.SessionDiagnostics(); d.Peers != nil || d.Sessions != nil {
		t.Fatalf("a controller without peers: %+v", d)
	}
}
