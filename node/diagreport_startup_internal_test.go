// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/store"
)

// The device side's startup report (diagreport_startup.go): one per start,
// carried by a failed New's or Start's error and kept by a node that has
// its keeper.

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
	unsub := n.OnDiagnosticReport(func(_ context.Context, s DiagnosticReportSummary) {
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
	// Another process — this test binary, run again — holds the lock.
	pid := startStoreHolder(t, path)
	n, err := New(t.Context(), cfg)
	if !store.LocksInstances {
		// No instance lock on this operating system: the open succeeds.
		if err != nil {
			t.Fatalf("New without a lock: %v", err)
		}
		_ = n.Stop(t.Context())
		return
	}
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

// startStoreHolder runs this test binary again to hold path's instance
// lock (holdStoreLock in lockholder_test.go) and returns its pid once it
// holds it; the test's cleanup ends it.
func startStoreHolder(t *testing.T, path string) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), "GOFABRIC_NODE_STORE_LOCK_HOLDER="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("holder: %q %v", line, err)
	}
	return cmd.Process.Pid
}

func TestStartupReportSchemaNewer(t *testing.T) {
	cfg := startupTestConfig(t)
	path := cfg.Store.(StorePath).Path
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(t.Context(), db, nil); err != nil {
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
	if err := store.Apply(t.Context(), db, nil); err != nil {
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
	// The self-test checks each stored fabric too, rather than counting
	// it loaded.
	self, err := n.DiagnoseStartup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if f := self.Startup.Fabrics; f == nil || f.Stored != 1 || f.Loaded != 0 || len(f.Failed) != 1 {
		t.Fatalf("self-test fabrics %+v", f)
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
	// After Stop the self-test answers, with the closed store's failure
	// in its body, as the other Diagnose methods answer after Stop.
	r, err := n.DiagnoseStartup(context.Background())
	if err != nil || r.Startup.Fabrics == nil || r.Startup.Fabrics.ListError == "" {
		t.Fatalf("DiagnoseStartup after Stop: %v %+v", err, r)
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

// startupQueryConn is the name check's socket in a test: it answers the
// query with answers and closes, or stays quiet when open is set.
type startupQueryConn struct {
	answers []mdns.DNSRecord
	out     chan mdns.QueryResponse
	open    bool
}

func (c *startupQueryConn) Send([]byte) error {
	if len(c.answers) > 0 {
		msg, err := mdns.PackDNSQuery(nil, c.answers)
		if err != nil {
			return err
		}
		msg[2] |= 0x80 // a response
		c.out <- mdns.QueryResponse{Msg: msg}
	}
	if !c.open {
		close(c.out)
	}
	return nil
}
func (c *startupQueryConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (c *startupQueryConn) Close() error                         { return nil }

// startupServices is an operational advertisement of the node at fd00::1.
func startupServices() []mdns.Service {
	return []mdns.Service{{InstanceName: "ABCD-0001", ServiceType: "_matter._tcp", Port: 5540, HostName: "B827EB000001", Addresses: []net.IP{net.ParseIP("fd00::1")}}}
}

// TestStartupNameCheck: the node's name check against a responder that
// answers for the node's host name with another address is a conflict; a
// socket that does not open is a check not run, never a pass.
func TestStartupNameCheck(t *testing.T) {
	n := newMDNSTestNode(t, startupTestConfig(t))
	n.queryConn = func() (mdns.QueryConn, error) {
		return &startupQueryConn{
			answers: []mdns.DNSRecord{{Name: "B827EB000001.local", Type: mdns.DNSTypeAAAA, TTL: 120, IP: netip.MustParseAddr("fd00::99")}},
			out:     make(chan mdns.QueryResponse, 1),
		}, nil
	}
	if f := n.nameConflict(t.Context(), startupServices()); f.Diagnosis.Code != diagreport.CodeMDNSNameConflict {
		t.Fatalf("foreign answer: %+v", f)
	}
	n.queryConn = func() (mdns.QueryConn, error) { return nil, errors.New("no multicast route") }
	if f := n.nameConflict(t.Context(), startupServices()); f.OK || f.Diagnosis.Code != diagreport.CodeProbeNotRun {
		t.Fatalf("socket not opened: %+v", f)
	}
	n.queryConn = nil
	if f := n.nameConflict(t.Context(), startupServices()); f.OK || f.Diagnosis.Code != diagreport.CodeProbeNotRun {
		t.Fatalf("no socket: %+v", f)
	}
}

// TestStartupNameCheckStoppedDuringTheWait: Stop during the name check's
// 1.5 s wait cancels it at once, and the check reads as not run.
func TestStartupNameCheckStoppedDuringTheWait(t *testing.T) {
	n := newMDNSTestNode(t, startupTestConfig(t))
	sent := make(chan struct{})
	n.queryConn = func() (mdns.QueryConn, error) {
		close(sent)
		return &startupQueryConn{out: make(chan mdns.QueryResponse), open: true}, nil
	}
	done := make(chan diagreport.Finding, 1)
	if !n.goKeeper(func() { done <- n.nameConflict(n.life, startupServices()) }) {
		t.Fatal("keeper refused")
	}
	<-sent
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-done:
		if f.OK || f.Diagnosis.Code != diagreport.CodeProbeNotRun {
			t.Fatalf("stopped check: %+v", f)
		}
	default:
		t.Fatal("Stop returned before the check ended")
	}
}

// TestStartupObservesTheOwnResponder: the start subscribes to the node's
// own responder for its announcements (StartMDNS.Sends) and the start's
// end unsubscribes; a node without one subscribes to nothing.
func TestStartupObservesTheOwnResponder(t *testing.T) {
	cfg := startupTestConfig(t)
	cfg.Network.MDNS = MDNSResponder{}
	n := newMDNSTestNode(t, cfg)
	rec := newStartRecorder(n.cfg.Clock, nil, diagreport.TriggerStart)
	n.observeStart(rec)
	if n.startObsStop == nil {
		t.Fatal("no subscription to the node's responder")
	}
	n.stopObserving()
	if n.startObsStop != nil {
		t.Fatal("subscription kept")
	}
	off := newMDNSTestNode(t, startupTestConfig(t))
	off.observeStart(rec)
	if off.startObsStop != nil || off.joinsUnobserved() != "" {
		t.Fatal("mDNS off: subscribed, or joins read as unobserved")
	}
	host := startupTestConfig(t)
	host.Network.MDNS = MDNSAdvertiser{Advertiser: mdns.NewNoop()}
	if newMDNSTestNode(t, host).joinsUnobserved() == "" {
		t.Fatal("a host's advertiser's joins read as observed")
	}
}

// TestStartupReportStatesTheMaterialServed: the report says test-chain when
// the chain or the Certification Declaration is the CSA test material,
// however the host passed it, and provider while the host's provider was not
// asked. What the host gave and left incomplete is logged once.
func TestStartupReportStatesTheMaterialServed(t *testing.T) {
	t.Parallel()
	chain, err := attestation.BuildTestChain(0xFFF1, 0x8001)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		attestation Attestation
		want        string
		finding     diagreport.Code
		logged      int
	}{
		{"none", nil, diagreport.AttestationTestChain, diagreport.CodeAttestationTestChain, 0},
		{"empty material", AttestationMaterial{}, diagreport.AttestationTestChain, diagreport.CodeAttestationTestChain, 1},
		{"no declaration", AttestationMaterial{Chain: chain}, diagreport.AttestationTestChain, diagreport.CodeAttestationTestChain, 1},
		{"no chain", AttestationMaterial{CertificationDeclaration: []byte{1}}, diagreport.AttestationTestChain, diagreport.CodeAttestationTestChain, 1},
		{"complete", AttestationMaterial{Chain: chain, CertificationDeclaration: []byte{1}}, diagreport.AttestationConfigured, "", 0},
		{
			"provider", AttestationProvider(func(context.Context) (*attestation.Chain, []byte, error) { return nil, nil, nil }),
			diagreport.AttestationFromProvider, diagreport.CodeProbeNotRun, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			cfg := startupTestConfig(t)
			cfg.ProductDescription.VendorID, cfg.ProductDescription.ProductID = 0xFFF1, 0x8001
			cfg.Attestation = tc.attestation
			cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			n := newMDNSTestNode(t, cfg)
			if got := strings.Count(logs.String(), "matter.attestation.test_material"); got != tc.logged {
				t.Errorf("%d log lines about test material, want %d", got, tc.logged)
			}
			r, err := n.DiagnoseStartup(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if r.Startup.Attestation != tc.want {
				t.Errorf("attestation %q, want %q", r.Startup.Attestation, tc.want)
			}
			var got diagreport.Code
			for _, f := range r.Findings {
				if f.Probe == diagreport.ProbeAttestation && !f.OK {
					got = f.Diagnosis.Code
				}
			}
			if got != tc.finding {
				t.Errorf("finding %q, want %q", got, tc.finding)
			}
		})
	}
}

// TestProviderTestMaterialIsLogged: a provider that leaves a part to the CSA
// test material is logged when it was asked.
func TestProviderTestMaterialIsLogged(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	cfg := mdnsTestConfig(t)
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	cfg.Attestation = AttestationProvider(func(context.Context) (*attestation.Chain, []byte, error) { return nil, []byte{1}, nil })
	var opcreds mattercore.OpcredsConfig
	if err := withAttestation(t.Context(), &cfg, &opcreds); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Errorf("logged before the provider was asked: %s", logs.String())
	}
	if _, err := opcreds.AttestationProvider(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); !strings.Contains(got, "matter.attestation.test_material") || !strings.Contains(got, "chain") {
		t.Errorf("log %q, want the missing chain", got)
	}
}
