// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/store"
)

// The controller's startup report: one per New — its store, its socket and
// the rest of its wiring — and one per self-test
// ([Controller.DiagnoseStartup]). The database file is the host's
// ([OpenDB]): a second process on it is refused there, before New, with
// a [store.LockError].

// settingLastKnownGood is the persisted last-known-good time the clock
// check's floor rests on (diagrecord.LastKnownGood).
const settingLastKnownGood = store.Setting(diagReportKeys + "last_known_good")

// startEnv is the host as the controller's start report records it; a
// test replaces it (envHook).
func (c *Controller) startEnv() diagreport.Environment {
	if c.envHook != nil {
		return c.envHook()
	}
	return diagrecord.Environment("", false, c.injectedClock)
}

// listenStep records the operational socket's bind.
func (c *Controller) listenStep(rec *diagrecord.StartRecorder, begun time.Time, listen string, err error) {
	rec.Step(diagreport.StepNetwork, begun, err)
	l := &diagreport.StartListen{Configured: listen, Network: "udp"}
	if c.udp != nil {
		l.Bound = c.udp.LocalAddr().String()
	}
	l.V6Only = diagrecord.V6OnlyDefault()
	rec.Body(func(b *diagreport.Startup) { b.Listen = l })
}

// startFindings are the controller's start probes: the host's IPv6
// addresses, the clock against its floor, the publication of the DNS-SD
// records, the unfinished commissionings, the renewal of the controller's
// certificate and the end of the fabric's.
func (c *Controller) startFindings(ctx context.Context, rec *diagrecord.StartRecorder, env diagreport.Environment) []diagreport.Finding {
	build, source := diagrecord.BuildFloor()
	var lkg time.Time
	if c.st != nil {
		lkg, _ = diagrecord.LastKnownGood(ctx, c.st, settingLastKnownGood, build)
	}
	clk, finding := diagrecord.ClockCheck(c.clock.Now(), build, source, lkg)
	rec.Body(func(b *diagreport.Startup) { b.Clock = clk })
	out := []diagreport.Finding{diagrecord.IPv6Finding(env), finding}
	c.closeMu.RLock()
	var a *announced
	if !c.closed { // Close clears the field
		a = c.announced
	}
	c.closeMu.RUnlock()
	if a != nil && a.adv.Enabled() {
		var err error
		if refused := a.refused(); len(refused) > 0 {
			err = refused[0].err
		}
		out = append(out, diagrecord.PublicationFinding(rec, err))
	}
	if st, _ := c.open(); st.reg != nil { // a start that failed before has no nodes to ask
		out = append(out, commissioningsFinding(st.reg.UnfinishedCommissionings()))
	}
	if c.fabric != nil {
		out = append(out, renewalFinding(c.notRenewed))
	}
	if c.authority != nil && finding.OK { // an implausible clock says nothing of a date
		out = append(out, certificatesFinding(c.clock.Now(), c.authority))
	}
	return out
}

// renewalFinding states whether this start renewed the controller's operational
// key and certificate, err being why it did not.
func renewalFinding(err error) diagreport.Finding {
	f := diagreport.Finding{Probe: diagreport.ProbeCertificateRenewal, OK: err == nil}
	if err != nil {
		f.Diagnosis = diagreport.Describe(diagreport.CodeCertificateNotRenewed)
		f.Diagnosis.Evidence = append(f.Diagnosis.Evidence, "This start goes on with the stored key and certificate: "+err.Error()+".")
	}
	return f
}

// certificateNotice is how long before its end a certificate is reported.
const certificateNotice = 365 * 24 * time.Hour

// certificatesFinding names the certificates of a whose validity ends within
// certificateNotice of now or has ended. The controller's own certificate is
// not among them, as every start renews it.
func certificatesFinding(now time.Time, a *ca.CA) diagreport.Finding {
	f := diagreport.Finding{Probe: diagreport.ProbeCertificates, OK: true}
	for _, c := range []struct {
		name string
		raw  []byte
	}{{"root", a.RootCert()}, {"intermediate", a.ICACCert()}} {
		end, limited := validityEnd(c.raw)
		if !limited || end.Sub(now) > certificateNotice {
			continue
		}
		if f.OK {
			f.OK, f.Diagnosis = false, diagreport.Describe(diagreport.CodeCertificateExpiring)
		}
		f.Diagnosis.Evidence = append(f.Diagnosis.Evidence, "The fabric's "+c.name+" certificate is valid until "+end.Format(time.RFC3339)+".")
	}
	return f
}

// validityEnd is the end of a certificate's validity; limited is false for none
// and for one without an end (NotAfter 0).
func validityEnd(raw []byte) (end time.Time, limited bool) {
	cert, err := mattercert.Decode(raw)
	if err != nil || cert.NotAfter == 0 {
		return time.Time{}, false
	}
	epoch := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC) // Matter §7.19.2.4
	return epoch.Add(time.Duration(min(cert.NotAfter, math.MaxUint32)) * time.Second), true
}

// commissioningsFinding names the nodes whose commissioning is unfinished
// ([client.Node.CommissioningUnfinished]).
func commissioningsFinding(nodes []*client.Node) diagreport.Finding {
	f := diagreport.Finding{Probe: diagreport.ProbeCommissionings, OK: len(nodes) == 0}
	if f.OK {
		return f
	}
	f.Diagnosis = diagreport.Describe(diagreport.CodeCommissioningUnfinished)
	for _, n := range nodes {
		a, _ := n.PeerAddress()
		id := nodeHex(a.NodeID)
		f.Identifiers = append(f.Identifiers, diagreport.Identifier{Kind: diagreport.IdentifierNode, Value: id})
		f.Diagnosis.Evidence = append(f.Diagnosis.Evidence, "The commissioning of node "+id+" did not come to its end.")
	}
	return f
}

// finishStart ends New's record: kept when the keeper exists, and on a
// failed New carried by its error ([diagreport.ReportOf]).
func (c *Controller) finishStart(ctx context.Context, rec *diagrecord.StartRecorder, err error) error {
	env := c.startEnv()
	if err == nil {
		r := rec.Finish(diagreport.OutcomeSucceeded, "", env, c.startFindings(ctx, rec, env))
		c.keepStartReport(ctx, r)
		return nil
	}
	if !rec.Failed() {
		rec.Step(diagreport.StepWiring, rec.Started(), err)
	}
	r := rec.Finish(diagreport.OutcomeFailed, err.Error(), env, c.startFindings(ctx, rec, env))
	c.keepStartReport(ctx, r)
	return &diagreport.Error{ReportID: r.ID, Err: err, Report: r}
}

// keepStartReport adds the host's sections and keeps r.
func (c *Controller) keepStartReport(ctx context.Context, r *diagreport.Report) {
	if c.reports == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	r.Sections = c.reports.Sections(ctx, r)
	c.reports.Add(ctx, r)
}

// DiagnoseStartup runs the startup self-test now and keeps its
// [diagreport.KindStartup] report: the schema version, the socket the
// controller listens on, the clock against its floor, the host's IPv6
// addresses, the unfinished commissionings and the end of the fabric's
// certificates. A closed controller is [ErrClosed].
func (c *Controller) DiagnoseStartup(ctx context.Context) (*DiagnosticReport, error) {
	if _, ok := c.open(); !ok {
		return nil, ErrClosed
	}
	if c.reports == nil {
		return nil, diagreport.ErrNoRecorder
	}
	rec := diagrecord.NewStartRecorder(diagreport.RoleController, diagreport.TriggerSelfTest, c.clock.Now, nil)
	rec.Body(func(b *diagreport.Startup) { b.Store = &diagreport.StartStore{SchemaVersion: store.SchemaVersion} })
	c.listenStep(rec, rec.Now(), "", nil)
	env := c.startEnv()
	r := rec.Finish(diagreport.OutcomeSucceeded, "", env, c.startFindings(ctx, rec, env))
	c.keepStartReport(ctx, r)
	return r.Clone(), nil
}

// storeStep records the database's migration and the controller's stores.
func storeStep(rec *diagrecord.StartRecorder, begun time.Time, err error) {
	rec.Step(diagreport.StepStore, begun, err)
	rec.Body(func(b *diagreport.Startup) {
		b.Store = &diagreport.StartStore{SchemaVersion: store.SchemaVersion}
		var le *store.LockError
		if errors.As(err, &le) {
			b.Store.LockedBy = le.PID
		}
	})
}

// openStateRecorded is openState recorded as the start's store step.
func (c *Controller) openStateRecorded(ctx context.Context, cfg Config, log *slog.Logger, rec *diagrecord.StartRecorder) error {
	begun := rec.Now()
	err := c.openState(ctx, cfg, log)
	storeStep(rec, begun, err)
	return err
}

// openTransportsRecorded is openTransports recorded as the start's
// network step.
func (c *Controller) openTransportsRecorded(ctx context.Context, cfg Config, listen string, openNames func(*slog.Logger) (*DiscoveryNames, error), clk Clock, log *slog.Logger, rec *diagrecord.StartRecorder) (*peer.NetworkProfiles, error) {
	begun := rec.Now()
	networks, err := c.openTransports(ctx, cfg, listen, openNames, clk, log)
	c.listenStep(rec, begun, listen, err)
	return networks, err
}
