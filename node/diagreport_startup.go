// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// The startup report of the device side: one per start — from New to
// the end of Start — and one per self-test the host asks for
// ([Node.DiagnoseStartup]).

// settingLastKnownGood is the persisted last-known-good time the clock
// check's floor rests on (diagrecord.LastKnownGood).
const settingLastKnownGood = store.Setting(nodeReportKeys + "last_known_good")

// productMismatch is the product check's refusal of a configured
// attestation chain, so the startup report tells it from a file that did
// not load; its text is the cause's.
type productMismatch struct{ error }

func (e productMismatch) Unwrap() error { return e.error }

// attestationKinds are the classes of an attestation step's error.
func attestationKinds(err error) []diagreport.ErrorKind {
	var pm productMismatch
	switch {
	case err == nil:
		return nil
	case errors.As(err, &pm):
		return []diagreport.ErrorKind{diagreport.KindAttestationProduct}
	default:
		return []diagreport.ErrorKind{diagreport.KindAttestationFiles}
	}
}

// attestationMaterial is the startup body's statement of the material a
// config attests with, after resolveAttestation: what
// attestationMaterialOf serves of it.
func attestationMaterial(cfg *Config, blocked error) string {
	if blocked != nil {
		return diagreport.AttestationInvalid
	}
	if _, ok := cfg.Attestation.(AttestationProvider); ok {
		return diagreport.AttestationFromProvider
	}
	if m, _ := cfg.Attestation.(AttestationMaterial); len(testMaterialFor(m.Chain, m.CertificationDeclaration)) > 0 {
		return diagreport.AttestationTestChain
	}
	return diagreport.AttestationConfigured
}

// newStartRecorder starts the record of a start on the node's clock.
func newStartRecorder(c clock.Clock, hub *diagrecord.Hub, trigger string) *diagrecord.StartRecorder {
	return diagrecord.NewStartRecorder(diagreport.RoleDevice, trigger, clock.Or(c).Now, hub)
}

// newFailed ends the record of a New that failed: a failure no step
// recorded is the wiring's; the report travels on the error
// ([diagreport.ReportOf]), since no keeper may exist.
func newFailed(rec *diagrecord.StartRecorder, cfg *Config, err error) error {
	if !rec.Failed() {
		var extra []diagreport.ErrorKind
		if errors.Is(err, bridge.ErrPortMissing) {
			extra = append(extra, diagreport.KindPortMissing)
		}
		rec.Step(diagreport.StepWiring, rec.Started(), err, extra...)
	}
	r := rec.Finish(diagreport.OutcomeFailed, err.Error(), startEnvironment(cfg), nil)
	return &diagreport.Error{ReportID: r.ID, Err: err, Report: r}
}

// startEnvironment is the host as a start report records it.
func startEnvironment(cfg *Config) diagreport.Environment {
	name := "host advertiser"
	if _, ok := responderOf(cfg.Network.MDNS); ok {
		name = "go-fabric mdns"
	}
	return diagrecord.Environment(name, cfg.Network.hasBLE(), cfg.Clock != nil)
}

// storeStep records the store's open: its step, and the body's store
// part, with the lock's holder when another process has the file.
func (n *Node) storeStep(rec *diagrecord.StartRecorder, begun time.Time, err error) {
	rec.Step(diagreport.StepStore, begun, err)
	rec.Body(func(b *diagreport.Startup) {
		b.Store = &diagreport.StartStore{Path: n.store.Path, SchemaVersion: store.SchemaVersion, New: n.storeNew && err == nil}
		var le *store.LockError
		if errors.As(err, &le) {
			b.Store.LockedBy = le.PID
		}
	})
}

// networkStep records the bridge's start: the socket it bound.
func (n *Node) networkStep(rec *diagrecord.StartRecorder, begun time.Time, err error) {
	var extra []diagreport.ErrorKind
	if errors.Is(err, bridge.ErrPortMissing) {
		// A port the host did not attach: the bridge refuses before it binds.
		extra = append(extra, diagreport.KindPortMissing)
	}
	rec.Step(diagreport.StepNetwork, begun, err, extra...)
	network := "udp"
	if n.cfg.Network.PreferIPv4 {
		network = "udp4"
	}
	l := &diagreport.StartListen{Configured: n.cfg.Network.Listen, Network: network}
	if err == nil {
		l.Bound = n.br.LocalAddr()
	}
	if network == "udp" {
		l.V6Only = diagrecord.V6OnlyDefault()
	}
	rec.Body(func(b *diagreport.Startup) { b.Listen = l })
}

// fabricsStep records the load of the stored fabrics.
// failed holds one error per stored fabric that did not load, in the
// order of fabrics (loadStoredFabrics).
func (n *Node) fabricsStep(rec *diagrecord.StartRecorder, begun time.Time, fabrics, loaded []store.FabricRecord, failed []error, listErr error) {
	f := &diagreport.StartFabrics{Stored: len(fabrics), Loaded: len(loaded)}
	if listErr != nil {
		f.ListError = listErr.Error()
	}
	next := 0
	for i := range fabrics {
		if slices.ContainsFunc(loaded, func(l store.FabricRecord) bool { return l.FabricIndex == fabrics[i].FabricIndex }) || next >= len(failed) {
			continue
		}
		f.Failed = append(f.Failed, diagreport.StartFabricFailure{Index: uint8(fabrics[i].FabricIndex), Error: failed[next].Error()})
		next++
	}
	var err error
	switch {
	case listErr != nil:
		err = listErr
	case len(failed) > 0:
		err = errors.Join(failed...)
	}
	rec.Step(diagreport.StepFabrics, begun, err)
	rec.Body(func(b *diagreport.Startup) { b.Fabrics = f })
}

// finishStart ends the start's record: a failed Start's report is kept
// and travels on the error; a start that ran is kept once its probes —
// the multicast name check among them, which waits for answers — have
// run, on a goroutine Stop waits for, so Start does not wait for them.
func (n *Node) finishStart(ctx context.Context, rec *diagrecord.StartRecorder, err error) error {
	n.startRec = nil
	if rec == nil {
		return err
	}
	stopObserving := n.startObsStop
	n.startObsStop = nil
	if stopObserving == nil {
		stopObserving = func() {}
	}
	if err != nil {
		stopObserving()
		r := rec.Finish(diagreport.OutcomeFailed, err.Error(), n.startEnv(), n.startFindings(ctx, rec, false, n.joinsUnobserved()))
		n.keepStartReport(ctx, r)
		return &diagreport.Error{ReportID: r.ID, Err: err, Report: r}
	}
	// The announcements of the probes' wait are the start's too.
	if !n.goKeeper(func() {
		findings := n.startFindings(n.life, rec, true, n.joinsUnobserved())
		stopObserving()
		r := rec.Finish(diagreport.OutcomeSucceeded, "", n.startEnv(), findings)
		n.keepStartReport(n.life, r)
	}) {
		// Stop has begun: no report for a start it ends at once.
		stopObserving()
		rec.Abandon()
	}
	return nil
}

// observeStart records the announcements of the node's mDNS responder
// into rec while the start is recorded (diagreport.StartMDNS.Sends); the
// start's end stops it (stopObserving).
func (n *Node) observeStart(rec *diagrecord.StartRecorder) {
	if r, ok := n.advertiser.(*mdns.Responder); ok && rec != nil {
		n.startObsStop = r.OnObserve(rec.Observe)
	}
}

// stopObserving ends observeStart's subscription.
func (n *Node) stopObserving() {
	if stop := n.startObsStop; stop != nil {
		n.startObsStop = nil
		stop()
	}
}

// keepStartReport adds the host's sections and keeps r, also when ctx
// has ended.
func (n *Node) keepStartReport(ctx context.Context, r *diagreport.Report) {
	if n.reports == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	r.Sections = n.reports.Sections(ctx, r)
	n.reports.Add(ctx, r)
}

// startEnv is the host as the node's start report records it; a test
// replaces it (envHook).
func (n *Node) startEnv() diagreport.Environment {
	if n.envHook != nil {
		return n.envHook()
	}
	return startEnvironment(&n.cfg)
}

// startFindings are a start's probes: the IPv6 addresses, the clock
// against its floor, the multicast joins, the attestation material, the
// advertiser's interfaces and addresses, and — with network, on a node
// whose own responder advertises — the name check by query.
func (n *Node) startFindings(ctx context.Context, rec *diagrecord.StartRecorder, network bool, unobservedJoins string) []diagreport.Finding {
	env := n.startEnv()
	out := []diagreport.Finding{diagrecord.IPv6Finding(env)}
	build, source := diagrecord.BuildFloor()
	var lkg time.Time
	if n.st != nil {
		lkg, _ = diagrecord.LastKnownGood(ctx, n.st, settingLastKnownGood, build)
	}
	c, clk := diagrecord.ClockCheck(n.cfg.Clock.Now(), build, source, lkg)
	out = append(out, clk)
	var body diagreport.Startup
	rec.Body(func(b *diagreport.Startup) {
		b.Clock = c
		body = *b
		// The responder keeps appending joins under the recorder's lock
		// (Capture); the probe reads its own copy after the lock.
		body.MDNS = diagrecord.CloneMDNS(b.MDNS)
	})
	out = append(out, diagrecord.JoinsFinding(body.MDNS, unobservedJoins), diagrecord.AttestationFinding(body.Attestation),
		diagrecord.InterfacesFinding(n.advertisedInterfaces()))
	if n.store.Path != "" {
		out = append(out, diagrecord.StoreLockFinding(store.LocksInstances))
	}
	if r, ok := n.advertiser.(*mdns.Responder); ok {
		svcs := r.Active()
		out = append(out, diagrecord.ContainerFinding(svcs))
		if network {
			out = append(out, n.nameConflict(ctx, svcs))
		}
	}
	return out
}

// nameConflict runs the name check over a query socket of its own.
func (n *Node) nameConflict(ctx context.Context, svcs []mdns.Service) diagreport.Finding {
	if n.queryConn == nil {
		return diagrecord.NotRun(diagreport.ProbeNameConflict, "No query socket is configured.")
	}
	conn, err := n.queryConn()
	if err != nil {
		return diagrecord.NotRun(diagreport.ProbeNameConflict, "The query socket did not open: "+err.Error()+".")
	}
	defer func() { _ = conn.Close() }()
	var own []netip.Addr
	for i := range svcs {
		for _, ip := range svcs[i].Addresses {
			if a, ok := netip.AddrFromSlice(ip); ok {
				own = append(own, a.Unmap())
			}
		}
	}
	return diagrecord.NameConflictFinding(ctx, conn, svcs, own, diagrecord.NameConflictWait)
}

// DiagnoseStartup runs the startup self-test now and keeps its
// [diagreport.KindStartup] report: the store and its schema version, the
// socket the node serves on, the stored fabrics, the attestation
// material, the clock against its floor, the host's IPv6 addresses, the
// advertiser's interfaces and addresses, and a query for the node's own
// DNS-SD names that another device must not answer (it waits up to
// 1.5 s for answers). The report is the full variant; Public is the one
// fit for a public issue. A node New did not finish has no recorder
// ([diagreport.ErrNoRecorder]). After Stop, as the other Diagnose
// methods, it reads a store that is closed and reports the failure in the
// report's Fabrics step rather than refusing.
func (n *Node) DiagnoseStartup(ctx context.Context) (*DiagnosticReport, error) {
	if n.reports == nil || n.st == nil {
		return nil, diagreport.ErrNoRecorder
	}
	rec := newStartRecorder(n.cfg.Clock, nil, diagreport.TriggerSelfTest)
	rec.Body(func(b *diagreport.Startup) {
		b.Store = &diagreport.StartStore{Path: n.store.Path, SchemaVersion: store.SchemaVersion}
		b.Attestation = attestationMaterial(&n.cfg, n.attestationErr)
	})
	if n.started.Load() {
		n.networkStep(rec, rec.Now(), nil)
	}
	t := rec.Now()
	infos, err := n.st.ListFabrics(ctx)
	f := &diagreport.StartFabrics{Stored: len(infos)}
	if err != nil {
		f.ListError = err.Error()
	}
	// Loaded: the fabrics whose CASE identity the node holds now.
	for i := range infos {
		if _, _, _, ok := n.caseIDs.resolveFabricIndex(infos[i].FabricIndex); ok {
			f.Loaded++
			continue
		}
		f.Failed = append(f.Failed, diagreport.StartFabricFailure{Index: uint8(infos[i].FabricIndex), Error: "no CASE identity is loaded for this fabric"})
	}
	rec.Step(diagreport.StepFabrics, t, err)
	rec.Body(func(b *diagreport.Startup) { b.Fabrics = f })
	findings := n.startFindings(ctx, rec, n.started.Load(), "A self-test does not see the joins: they are recorded at the start.")
	if n.started.Load() && len(infos) > 0 {
		if names := n.reachResolver(); names != nil {
			rctx, cancel := clock.WithTimeout(ctx, n.cfg.Clock, selfResolveTimeout)
			_, rerr := names.ResolveOperational(rctx, infos[0].CompressedID, infos[0].NodeID)
			cancel()
			instance, _, _ := strings.Cut(mdns.OperationalInstanceQName(infos[0].CompressedID, infos[0].NodeID), ".")
			findings = append(findings, diagrecord.OwnRecordFinding(instance, rerr))
		}
	}
	r := rec.Finish(diagreport.OutcomeSucceeded, "", n.startEnv(), findings)
	n.keepStartReport(ctx, r)
	return r.Clone(), nil
}

// joinsUnobserved is why a start's joins are not recorded, "" when they
// are.
func (n *Node) joinsUnobserved() string {
	if n.ownsAdvertiser {
		return ""
	}
	return "The advertiser is the host's, not the node's own mDNS responder: its multicast joins are not in the node's log."
}

// openQueryConn is the production query socket of the name check.
func openQueryConn() (mdns.QueryConn, error) { return mdns.OpenQueryConn() }
