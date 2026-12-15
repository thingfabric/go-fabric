// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package diagrecord

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/udp"
)

var startT0 = time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)

func TestStartErrorKinds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		step string
		err  error
		want diagreport.ErrorKind
	}{
		{diagreport.StepStore, &store.LockError{Path: "x", PID: 7}, diagreport.KindStoreLocked},
		{diagreport.StepStore, fmt.Errorf("node: %w", store.ErrSchemaNewer), diagreport.KindStoreSchemaNewer},
		{diagreport.StepStore, store.ErrForeignKeysOff, diagreport.KindStoreForeignKeysOff},
		{diagreport.StepStore, store.ErrNoSealer, diagreport.KindStoreNoSealer},
		{diagreport.StepStore, store.ErrUnseal, diagreport.KindStoreUnseal},
		{diagreport.StepStore, &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}, diagreport.KindStoreOpen},
		{diagreport.StepStore, errors.New("store: upgrade: step 3"), diagreport.KindStoreMigration},
		{diagreport.StepNetwork, &syscallErr{syscall.EADDRINUSE}, diagreport.KindAddressInUse},
		{diagreport.StepNetwork, &syscallErr{syscall.EADDRNOTAVAIL}, diagreport.KindAddressUnavailable},
		{diagreport.StepNetwork, &syscallErr{syscall.EACCES}, diagreport.KindPermissionDenied},
		{diagreport.StepServices, fmt.Errorf("node: %w", udp.ErrNoMulticastInterface), diagreport.KindNoMulticastInterface},
	}
	for _, c := range cases {
		if got := StartErrorKinds(c.step, c.err); len(got) == 0 || got[0] != c.want {
			t.Errorf("%s %v: kinds %v, want %s", c.step, c.err, got, c.want)
		}
	}
	// A start the host's context ended is not classified.
	if got := StartErrorKinds(diagreport.StepStore, fmt.Errorf("store: apply schema: %w", context.Canceled)); len(got) != 0 {
		t.Errorf("cancelled: %v", got)
	}
}

type syscallErr struct{ errno syscall.Errno }

func (e *syscallErr) Error() string { return "listen udp: " + e.errno.Error() }
func (e *syscallErr) Unwrap() error { return e.errno }

func TestStartRecorderCapturesTheResponder(t *testing.T) {
	t.Parallel()
	now := startT0
	hub := &Hub{}
	r := NewStartRecorder(diagreport.RoleDevice, diagreport.TriggerStart, func() time.Time { return now }, hub)
	log := slog.New(NewHandler(slog.DiscardHandler, hub))
	log.Info("mdns.responder.joined", slog.String("iface", "eth0"), slog.Bool("ipv4", true), slog.Bool("ipv6", true))
	log.Debug("mdns.responder.join_failed", slog.String("iface", "wlan0"), slog.Bool("ipv6", true), slog.String("err", "no such device"))
	log.Info("mdns.responder.started", slog.Bool("ipv4", true), slog.Bool("ipv6", true))
	log.Warn("matter.mdns.publish", slog.String("err", "bind udp4 and udp6 port 5353: in use"))
	r.Step(diagreport.StepStore, now, nil)
	if r.Failed() || !r.Started().Equal(startT0) {
		t.Fatal("a clean step failed")
	}
	rep := r.Finish(diagreport.OutcomeSucceeded, "", diagreport.Environment{IPv6: true, Multicast: true}, nil)
	m := rep.Startup.MDNS
	if m == nil || len(m.Joins) != 3 || m.BindError == "" {
		t.Fatalf("mdns %+v", m)
	}
	if rep.Diagnosis.Code != diagreport.CodeMDNSPortUnavailable || rep.Compact {
		t.Fatalf("diagnosis %q compact %v", rep.Diagnosis.Code, rep.Compact)
	}
	// Finished, the recorder hears nothing more.
	log.Info("mdns.responder.no_interface")
	if hub.Running() != 0 {
		t.Fatal("a finished recorder is still on the hub")
	}
}

func TestStartRecorderCompactsAHealthyStart(t *testing.T) {
	t.Parallel()
	r := NewStartRecorder(diagreport.RoleController, diagreport.TriggerStart, func() time.Time { return startT0 }, nil)
	r.Step(diagreport.StepStore, startT0, nil)
	rep := r.Finish(diagreport.OutcomeSucceeded, "", diagreport.Environment{IPv6: true, Multicast: true}, []diagreport.Finding{{Probe: diagreport.ProbeClock, OK: true}})
	if !rep.Compact || rep.Diagnosis.Code != "" {
		t.Fatalf("healthy start: compact %v, %q", rep.Compact, rep.Diagnosis.Code)
	}
	a := NewStartRecorder(diagreport.RoleController, diagreport.TriggerStart, func() time.Time { return startT0 }, nil)
	a.Abandon()
	a.Step(diagreport.StepStore, startT0, errors.New("x"))
	if !a.Failed() {
		t.Fatal("Step after Abandon is still recorded for Failed")
	}
}

// TestStartRecorderRace runs captures, steps and the finish at once.
func TestStartRecorderRace(t *testing.T) {
	t.Parallel()
	hub := &Hub{}
	r := NewStartRecorder(diagreport.RoleDevice, diagreport.TriggerStart, time.Now, hub)
	log := slog.New(NewHandler(slog.DiscardHandler, hub))
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for range 50 {
				log.Info("mdns.responder.joined", slog.String("iface", fmt.Sprint("eth", i)), slog.Bool("ipv6", true))
				r.Step(diagreport.StepServices, r.Now(), nil)
				r.Body(func(b *diagreport.Startup) { b.Attestation = diagreport.AttestationConfigured })
			}
		})
	}
	var rep *diagreport.Report
	wg.Go(func() {
		rep = r.Finish(diagreport.OutcomeSucceeded, "", diagreport.Environment{IPv6: true, Multicast: true}, nil)
	})
	wg.Wait()
	if rep == nil || rep.Kind != diagreport.KindStartup || rep.Startup == nil {
		t.Fatalf("report %+v", rep)
	}
}

func TestLastKnownGoodAndClockCheck(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := keeperStore(t)
	const key = store.Setting("role.diagreport.last_known_good")
	build := startT0
	got, err := LastKnownGood(ctx, st, key, build)
	if err != nil || !got.Equal(build) {
		t.Fatalf("first: %v %v", got, err)
	}
	// A later stored time is the floor; an older one is raised to build.
	later := build.Add(48 * time.Hour)
	if err := st.SetSetting(ctx, key, later.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if got, _ := LastKnownGood(ctx, st, key, build); !got.Equal(later) {
		t.Fatalf("later: %v", got)
	}
	if got, _ := LastKnownGood(ctx, st, key, later.Add(time.Hour)); !got.Equal(later.Add(time.Hour)) {
		t.Fatalf("raised: %v", got)
	}
	if got, err := LastKnownGood(ctx, nil, key, build); err != nil || !got.Equal(build) {
		t.Fatalf("no store: %v %v", got, err)
	}
	c, f := ClockCheck(build.Add(time.Hour), build, diagreport.FloorBuild, later)
	if f.OK || f.Diagnosis.Code != diagreport.CodeClockImplausible || c.Source != diagreport.FloorLastKnownGood {
		t.Fatalf("behind the last known good: %+v %+v", c, f)
	}
	if _, f := ClockCheck(later.Add(time.Hour), build, diagreport.FloorBuild, later); !f.OK {
		t.Fatalf("ahead: %+v", f)
	}
	if b, src := BuildFloor(); b.Before(clockFloor) || src == "" {
		t.Fatalf("build floor %v %q", b, src)
	}
	_ = V6OnlyDefault()
}

func TestStartProbes(t *testing.T) {
	t.Parallel()
	joins := &diagreport.StartMDNS{Joins: []diagreport.StartJoin{{Interface: "eth0", Family: "ipv6", OK: true}, {Interface: "wlan0", Family: "ipv6", Error: "x"}}}
	if f := JoinsFinding(joins); f.Diagnosis.Code != diagreport.CodeMulticastJoinPartial {
		t.Errorf("partial: %+v", f)
	}
	if f := JoinsFinding(nil); !f.OK {
		t.Errorf("none: %+v", f)
	}
	if f := AttestationFinding(diagreport.AttestationTestChain); f.Diagnosis.Code != diagreport.CodeAttestationTestChain {
		t.Errorf("test chain: %+v", f)
	}
	if f := AttestationFinding(diagreport.AttestationConfigured); !f.OK {
		t.Errorf("configured: %+v", f)
	}
	if f := InterfacesFinding([]string{"no-such-interface-0"}); f.Diagnosis.Code != diagreport.CodeInterfaceNotFound {
		t.Errorf("interfaces: %+v", f)
	}
	if f := InterfacesFinding(nil); !f.OK {
		t.Errorf("no allow-list: %+v", f)
	}
	docker := []mdns.Service{{InstanceName: "a", ServiceType: "_matter._tcp", Port: 5540, HostName: "h", Addresses: []net.IP{net.ParseIP("172.17.0.2")}}}
	if f := ContainerFinding(docker); f.Diagnosis.Code != diagreport.CodeContainerNetwork {
		t.Errorf("container: %+v", f)
	}
	if f := ContainerFinding(nil); !f.OK {
		t.Errorf("no services: %+v", f)
	}
}

// fakeQueryConn answers every Send with its answers.
type fakeQueryConn struct {
	answers [][]mdns.DNSRecord
	out     chan mdns.QueryResponse
}

func (c *fakeQueryConn) Send([]byte) error {
	for _, a := range c.answers {
		msg, err := mdns.PackDNSQuery(nil, a)
		if err != nil {
			return err
		}
		msg[2] |= 0x80 // a response
		c.out <- mdns.QueryResponse{Msg: msg}
	}
	return nil
}
func (c *fakeQueryConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (c *fakeQueryConn) Close() error                         { return nil }

func TestNameConflictFinding(t *testing.T) {
	t.Parallel()
	own := netip.MustParseAddr("fd00::1")
	svc := mdns.Service{InstanceName: "ABCD-0001", ServiceType: "_matter._tcp", Port: 5540, HostName: "B827EB000001", Addresses: []net.IP{net.IP(own.AsSlice())}}
	host := "B827EB000001.local"
	inst := "ABCD-0001._matter._tcp.local"
	run := func(answers ...[]mdns.DNSRecord) diagreport.Finding {
		conn := &fakeQueryConn{answers: answers, out: make(chan mdns.QueryResponse, len(answers))}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		return NameConflictFinding(ctx, conn, []mdns.Service{svc}, []netip.Addr{own}, 50*time.Millisecond)
	}
	// The node's own records, repeated by anyone, are no conflict.
	if f := run([]mdns.DNSRecord{
		{Name: host, Type: mdns.DNSTypeAAAA, TTL: 120, IP: own},
		{Name: inst, Type: mdns.DNSTypeSRV, TTL: 120, SRV: mdns.DNSSRV{Target: host, Port: 5540}},
	}); !f.OK {
		t.Fatalf("own records: %+v", f)
	}
	if f := run([]mdns.DNSRecord{{Name: host, Type: mdns.DNSTypeAAAA, TTL: 120, IP: netip.MustParseAddr("fd00::99")}}); f.Diagnosis.Code != diagreport.CodeMDNSNameConflict {
		t.Fatalf("foreign address: %+v", f)
	}
	if f := run([]mdns.DNSRecord{{Name: inst, Type: mdns.DNSTypeSRV, TTL: 120, SRV: mdns.DNSSRV{Target: "other.local", Port: 5540}}}); f.Diagnosis.Code != diagreport.CodeMDNSNameConflict {
		t.Fatalf("foreign SRV: %+v", f)
	}
	if f := NameConflictFinding(t.Context(), nil, []mdns.Service{svc}, nil, time.Millisecond); !f.OK {
		t.Fatalf("no conn: %+v", f)
	}
}
