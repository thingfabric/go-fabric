// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/store"
)

// The device side's startup report (diagreport_startup.go): one per start,
// carried by a failed New's or Start's error and kept by a node that has
// its keeper; the sites are the ones of
// notes/reads/2026-12-14-fact-startup-report.md §3.

// startupTestConfig is a node configuration with its own database file and
// no advertiser on the network.
func startupTestConfig(t *testing.T) Config {
	t.Helper()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	return cfg
}

// startupReportOf is the report a failed New or Start carries.
func startupReportOf(t *testing.T, err error, want diagreport.Code) *diagreport.Report {
	t.Helper()
	if err == nil {
		t.Fatalf("want a failure classified %s", want)
	}
	r, ok := diagreport.ReportOf(err)
	if !ok {
		t.Fatalf("error %v carries no report", err)
	}
	if r.Kind != diagreport.KindStartup || r.Outcome != diagreport.OutcomeFailed || r.Diagnosis.Code != want {
		t.Fatalf("report %s/%s classified %q (%q), want %q", r.Kind, r.Outcome, r.Diagnosis.Code, r.Diagnosis.Evidence, want)
	}
	return r
}

// startAndAwaitReport starts n and waits for the kept startup report of
// the start (its probes run after Start returns); want is the error Start
// may return.
func startAndAwaitReport(t *testing.T, n *Node, want error) *diagreport.Report {
	t.Helper()
	kept := make(chan string, 1)
	unsub := n.OnDiagnosticReport(func(s DiagnosticReportSummary) {
		if s.Kind == diagreport.KindStartup {
			select {
			case kept <- s.ID:
			default:
			}
		}
	})
	defer unsub()
	if err := n.Start(t.Context()); err != nil && (want == nil || !errors.Is(err, want)) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case id := <-kept:
		r, ok := n.DiagnosticReport(id)
		if !ok {
			t.Fatal("listed, not kept")
		}
		return r
	case <-ctx.Done():
		t.Fatal("no startup report kept")
	}
	return nil
}

func TestStartupReportClean(t *testing.T) {
	cfg := startupTestConfig(t)
	cfg.Clock = clocktest.New(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	n := newMDNSTestNode(t, cfg)
	n.envHook = func() diagreport.Environment { return diagreport.Environment{IPv6: true, Multicast: true} }
	r := startAndAwaitReport(t, n, nil)
	if r.Outcome != diagreport.OutcomeSucceeded || r.Diagnosis.Code != "" {
		t.Fatalf("clean start: %s %q", r.Outcome, r.Diagnosis.Code)
	}
	// The attestation material is the test chain: a finding, so the
	// report keeps its body.
	if r.Startup == nil || r.Startup.Attestation != diagreport.AttestationTestChain || r.Startup.Listen == nil || r.Startup.Listen.Bound == "" {
		t.Fatalf("body %+v", r.Startup)
	}
	names := map[string]bool{}
	for _, s := range r.Steps {
		names[s.Name] = true
	}
	for _, want := range []string{diagreport.StepAttestation, diagreport.StepStore, diagreport.StepNetwork, diagreport.StepFabrics} {
		if !names[want] {
			t.Errorf("no %s step in %+v", want, r.Steps)
		}
	}
	// The self-test keeps one more.
	self, err := n.DiagnoseStartup(t.Context())
	if err != nil || self.Startup.Trigger != diagreport.TriggerSelfTest {
		t.Fatalf("DiagnoseStartup: %v %+v", err, self)
	}
	if got := len(n.DiagnosticReports(diagreport.KindStartup)); got != 2 {
		t.Fatalf("kept %d startup reports, want 2", got)
	}
}

func TestStartupReportPortInUse(t *testing.T) {
	taken, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	cfg := startupTestConfig(t)
	cfg.Network.Listen = taken.LocalAddr().String()
	n := newMDNSTestNode(t, cfg)
	err = n.Start(t.Context())
	r := startupReportOf(t, err, diagreport.CodePortInUse)
	if r.Startup.Listen == nil || r.Startup.Listen.Configured != cfg.Network.Listen {
		t.Fatalf("listen %+v", r.Startup.Listen)
	}
	if kept := n.DiagnosticReports(diagreport.KindStartup); len(kept) != 1 || kept[0].Code != diagreport.CodePortInUse {
		t.Fatalf("kept %+v", kept)
	}
}

func TestStartupReportSecondInstance(t *testing.T) {
	cfg := startupTestConfig(t)
	path := cfg.Store.(StorePath).Path
	// Another live process — this test's parent — holds the lock.
	pid := os.Getppid()
	if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pid", []byte(strconv.Itoa(pid)+" other"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(t.Context(), cfg)
	if !errors.Is(err, store.ErrLocked) {
		t.Fatalf("New: %v, want ErrLocked", err)
	}
	r := startupReportOf(t, err, diagreport.CodeStoreLocked)
	if r.Startup.Store == nil || r.Startup.Store.LockedBy != pid || r.Startup.Store.Path != path {
		t.Fatalf("store %+v", r.Startup.Store)
	}
	if pub := r.Public(); pub.Startup.Store.LockedBy != 0 || pub.Startup.Store.Path == path {
		t.Fatalf("public store %+v", pub.Startup.Store)
	}
}

func TestStartupReportSchemaNewer(t *testing.T) {
	cfg := startupTestConfig(t)
	path := cfg.Store.(StorePath).Path
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE matter_metadata SET value = ? WHERE key = 'store.schema_version'`, strconv.Itoa(store.SchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = New(t.Context(), cfg)
	if !errors.Is(err, store.ErrSchemaNewer) {
		t.Fatalf("New: %v, want ErrSchemaNewer", err)
	}
	startupReportOf(t, err, diagreport.CodeStoreSchemaNewer)
}

func TestStartupReportWiring(t *testing.T) {
	cfg := startupTestConfig(t)
	cfg.Store = nil
	_, err := New(t.Context(), cfg)
	r := startupReportOf(t, err, diagreport.CodeStartFailed)
	if st := r.FailedStep(); st == nil || st.Name != diagreport.StepWiring {
		t.Fatalf("failed step %+v", st)
	}
}

func TestStartupReportClockBeforeBuild(t *testing.T) {
	cfg := startupTestConfig(t)
	cfg.Clock = clocktest.New(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	n := newMDNSTestNode(t, cfg)
	n.envHook = func() diagreport.Environment { return diagreport.Environment{IPv6: true, Multicast: true} }
	r := startAndAwaitReport(t, n, nil)
	if r.Startup.Clock == nil || !r.Startup.Clock.Now.Before(r.Startup.Clock.Floor) {
		t.Fatalf("clock %+v", r.Startup.Clock)
	}
	if !hasFinding(r, diagreport.CodeClockImplausible) {
		t.Fatalf("findings %+v", r.Findings)
	}
	// The floor is persisted: a later start reads it back.
	got, ok, err := n.st.GetSetting(t.Context(), settingLastKnownGood)
	if err != nil || !ok || got == "" {
		t.Fatalf("last known good: %q %v %v", got, ok, err)
	}
}

func TestStartupReportHostSignals(t *testing.T) {
	cfg := startupTestConfig(t)
	n := newMDNSTestNode(t, cfg)
	// No IPv6 on the host, and the responder's join on one interface
	// refused while another joined (the records the responder logs).
	n.envHook = func() diagreport.Environment {
		return diagreport.Environment{Multicast: true, Interfaces: []diagreport.Interface{{Name: "eth0", Up: true, Multicast: true}}}
	}
	n.logger.Debug("mdns.responder.join_failed", slog.String("iface", "wlan0"), slog.Bool("ipv6", true), slog.String("err", "setsockopt: no such device"))
	n.logger.Info("mdns.responder.joined", slog.String("iface", "eth0"), slog.Bool("ipv4", true), slog.Bool("ipv6", false))
	r := startAndAwaitReport(t, n, nil)
	if r.Diagnosis.Code != diagreport.CodeHostNoIPv6 {
		t.Fatalf("diagnosis %q", r.Diagnosis.Code)
	}
	if r.Startup.MDNS == nil || len(r.Startup.MDNS.Joins) != 2 || !hasFinding(r, diagreport.CodeMulticastJoinPartial) {
		t.Fatalf("mdns %+v findings %+v", r.Startup.MDNS, r.Findings)
	}
}

func TestStartupReportFabricLoadFailed(t *testing.T) {
	cfg := startupTestConfig(t)
	db, err := store.OpenSQLite(cfg.Store.(StorePath).Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	// A fabric without its CASE identity does not load.
	idx, err := store.New(db).AddFabric(t.Context(), store.FabricRecord{FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	n := newMDNSTestNode(t, cfg)
	r := startAndAwaitReport(t, n, ErrStartIncomplete)
	if r.Diagnosis.Code != diagreport.CodeFabricLoadFailedAll {
		t.Fatalf("diagnosis %q (%q)", r.Diagnosis.Code, r.Diagnosis.Evidence)
	}
	f := r.Startup.Fabrics
	if f == nil || f.Stored != 1 || f.Loaded != 0 || len(f.Failed) != 1 || f.Failed[0].Index != uint8(idx) {
		t.Fatalf("fabrics %+v", f)
	}
}

// TestStartupReportStoppedBeforeStart: a node stopped before it started
// keeps no start report.
func TestStartupReportStoppedBeforeStart(t *testing.T) {
	n, err := New(context.Background(), startupTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n.startRec != nil {
		t.Fatal("the start recorder outlived Stop")
	}
}

func hasFinding(r *diagreport.Report, code diagreport.Code) bool {
	for i := range r.Findings {
		if r.Findings[i].Diagnosis.Code == code {
			return true
		}
	}
	return false
}
