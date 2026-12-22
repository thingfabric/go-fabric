// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/updates"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/tlv"
)

// observeOTAProvider is the provider's recorder hook (internal/coreseam).
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var observeOTAProvider = coreseam.ObserveOTAProvider.(func(*mattercore.OTAProvider, pairsignal.Sink))

// otaBDXScope is the storage scope the OTA provider serves its images
// from (cluster/core otaScope, matter.js ScopedStorage.ts:14).
const otaBDXScope = "ota"

// otaCutLimit bounds the cut of a report when an update ended: the host's
// sections take at most diagrecord's own bound within it.
const otaCutLimit = 10 * time.Second

// otaRecorder is the controller's ota recorder (concept v14 §H row
// `ota`, controller side): per requestor the provider's answers with the
// reason it decided each — its own and the update manager's (no
// candidate, no consent, peer details that do not match) — the ledger's
// lookups of the requestor's product, the BDX transfers the provider
// served, the applies, the announcements and the manager's events. An
// attempt's status Done or Cancelled cuts its report off the producer's
// goroutine.
type otaRecorder struct {
	c    *Controller
	clk  Clock // the controller's clock, which bounds a cut; nil is the system clock
	book *diagrecord.OTABook
	// report cuts and keeps k's report ([Controller.updateReport]).
	report func(ctx context.Context, k diagrecord.OTAKey) error

	mu sync.Mutex
	// pending holds a key whose cut runs; true when another end of it
	// arrived meanwhile, which cuts once more after it.
	pending map[diagrecord.OTAKey]bool
	stopped bool
	wg      sync.WaitGroup
	stops   []func()
}

func newOTARecorder(c *Controller) *otaRecorder {
	rec := &otaRecorder{c: c, clk: c.clock, pending: map[diagrecord.OTAKey]bool{}}
	rec.report = func(ctx context.Context, k diagrecord.OTAKey) error {
		_, err := c.updateReport(ctx, k, nil, diagreport.TriggerUpdateEnded)
		if err != nil && !errors.Is(err, diagreport.ErrNoRecord) {
			c.log.DebugContext(ctx, diagReportLogs+".ota", slog.String("node_id", nodeHex(datatype.NodeID(k.Node))), slog.Any("err", err))
		}
		return err
	}
	rec.book = diagrecord.NewOTABook(diagreport.OTASideProvider, c.clock.Now, rec.cut)
	return rec
}

// wire hands the book's sink to the provider and the manager, observes
// the manager's events and the responder's "ota" transfers.
func (rec *otaRecorder) wire(mgr *updates.Manager, p *otaProvider) {
	observeOTAProvider(p.server, rec.book.Sink)
	mgr.SetSignals(rec.book.Sink)
	stopEvents := mgr.Observe(rec.event)
	stopBDX := p.bdx.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, scope string) {
		if scope == otaBDXScope {
			rec.book.Transfer(s)
		}
	})
	rec.mu.Lock()
	rec.stops = append(rec.stops, stopEvents, stopBDX, func() {
		observeOTAProvider(p.server, nil)
		mgr.SetSignals(nil)
	})
	rec.mu.Unlock()
}

// event records the manager's events of an update; the status of the
// provider's attempt ends it.
func (rec *otaRecorder) event(_ context.Context, ev softwareupdate.UpdateEvent) {
	k := diagrecord.OTAKey{Fabric: uint8(ev.Peer.FabricIndex), Node: uint64(ev.Peer.NodeID)}
	e := diagreport.OTAEvent{Version: ev.Target.TargetSoftwareVersion}
	switch ev.Kind {
	case softwareupdate.UpdateStatus:
		rec.book.Status(k, ev.Status.String(), ev.Version)
		return
	case softwareupdate.UpdateQueued:
		e.Kind = diagreport.OTAEventQueued
	case softwareupdate.UpdateTransferStarted:
		e.Kind = diagreport.OTAEventTransferStarted
	case softwareupdate.UpdateApplying:
		e.Kind = diagreport.OTAEventApplying
	case softwareupdate.UpdateDone, softwareupdate.UpdateFailed:
		// After the attempt's status ended the record, the event belongs
		// to the report already cut.
		if !rec.book.Has(k) {
			return
		}
		e.Kind = diagreport.OTAEventDone
		if ev.Kind == softwareupdate.UpdateFailed {
			e.Kind = diagreport.OTAEventFailed
			if ev.Err != nil {
				e.Text = ev.Err.Error()
			}
		}
	case softwareupdate.UpdateConsentChanged:
		e.Kind = diagreport.OTAEventConsentChanged
		e.Text = "withdrawn"
		if ev.Consented {
			e.Text = "given"
		}
	default:
		return
	}
	rec.book.Event(k, e)
}

// cut cuts k's report once its update ended, on a goroutine of its own
// that stop waits for. One cut of k runs at a time: an end of k that
// arrives while it runs cuts once more after it, so neither two reports
// of one record nor a later attempt's end is lost.
func (rec *otaRecorder) cut(k diagrecord.OTAKey) {
	rec.mu.Lock()
	if rec.stopped {
		rec.mu.Unlock()
		return
	}
	if _, running := rec.pending[k]; running {
		rec.pending[k] = true
		rec.mu.Unlock()
		return
	}
	rec.pending[k] = false
	rec.wg.Add(1)
	rec.mu.Unlock()
	go func() {
		defer rec.wg.Done()
		for {
			ctx, cancel := clock.WithTimeout(rec.c.lifeValues(), rec.clk, otaCutLimit)
			_ = rec.report(ctx, k)
			cancel()
			rec.mu.Lock()
			again := rec.pending[k] && !rec.stopped
			if !again {
				delete(rec.pending, k)
			} else {
				rec.pending[k] = false
			}
			rec.mu.Unlock()
			if !again {
				return
			}
		}
	}()
}

// forget drops a removed node's record.
func (rec *otaRecorder) forget(n *client.Node) {
	if rec == nil {
		return
	}
	if a, ok := n.PeerAddress(); ok {
		rec.book.Reset(diagrecord.OTAKey{Fabric: uint8(a.FabricIndex), Node: uint64(a.NodeID)})
	}
}

// stop unhooks the recorder and waits for the reports being cut.
func (rec *otaRecorder) stop() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.stopped = true
	stops := rec.stops
	rec.stops = nil
	rec.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	rec.wg.Wait()
}

// DiagnoseUpdate cuts a [diagreport.KindOTA] report of node n's update now
// and keeps it: the answers of the controller's OTA provider to the
// node's queries, each with the reason it was decided (no image, no
// consent, the node's details not matching, a transfer running, …), the
// ledger's lookups of the node's product — the outcome, the duration
// against the 5 s bound, the HTTP status —, the BDX transfers the
// provider served (blocks, bytes, the idle time against the 5 min bound,
// a StatusReport either side sent), the applies, the announcements, the
// update manager's events, and the node's UpdateState as its
// subscription last reported it — classified into a diagnosis of where
// the update stopped. The controller also cuts one on its own when an
// update attempt ends (Done or Cancelled). A controller without an OTA
// provider answers [diagreport.ErrNoRecorder]; a node the provider holds
// no record of [diagreport.ErrNoRecord]; a node not commissioned
// [client.ErrNotCommissioned]; after Close, [ErrClosed]. The report is the
// full variant; [diagreport.Report.Public] is the one fit for a public
// issue.
func (c *Controller) DiagnoseUpdate(ctx context.Context, n *client.Node) (*DiagnosticReport, error) {
	if _, ok := c.open(); !ok {
		return nil, ErrClosed
	}
	if c.ota.Load() == nil {
		return nil, diagreport.ErrNoRecorder
	}
	if n == nil {
		return nil, fmt.Errorf("controller: diagnose update: %w", client.ErrNotCommissioned)
	}
	a, ok := n.PeerAddress()
	if !ok {
		return nil, fmt.Errorf("controller: node %s: %w", n.ID(), client.ErrNotCommissioned)
	}
	return c.updateReport(ctx, diagrecord.OTAKey{Fabric: uint8(a.FabricIndex), Node: uint64(a.NodeID)}, n, diagreport.TriggerOnDemand)
}

// updateReport cuts k's report with trigger; n is the registry's node, nil
// to find it.
func (c *Controller) updateReport(ctx context.Context, k diagrecord.OTAKey, n *client.Node, trigger string) (*diagreport.Report, error) {
	rec := c.otaRec
	if _, open := c.open(); rec == nil || c.reports == nil || !open {
		return nil, ErrClosed
	}
	if n == nil {
		n = c.reachNode("", nodeHex(datatype.NodeID(k.Node)))
	}
	var vid, pid *uint16
	var subscribed *bool
	if n != nil {
		r := n.Record()
		if r.VendorID != nil && r.ProductID != nil {
			v, p := uint16(*r.VendorID), *r.ProductID
			vid, pid = &v, &p
		}
		s := n.SubscriptionActive()
		subscribed = &s
		rec.book.SetPeerState(k, peerUpdateState(n))
	}
	r := rec.book.Report(k, diagreport.RoleController, trigger, vid, pid, func(o *diagreport.OTARecord) { o.Subscribed = subscribed })
	if r == nil {
		return nil, diagreport.ErrNoRecord
	}
	r.Fabrics = []diagreport.Fabric{{Index: k.Fabric, Own: true}}
	r.Environment = diagrecord.Environment("", false, c.injectedClock)
	r.Fit(diagreport.MaxBytes)
	r.Sections = c.reports.Sections(ctx, r)
	c.reports.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// peerUpdateState is the OTA Requestor UpdateState of n's root endpoint
// as n's subscription last reported it, "" when it holds none — no read
// goes out.
func peerUpdateState(n *client.Node) string {
	ep := n.Endpoint(0)
	if ep == nil {
		return ""
	}
	v, ok := ep.Cluster(otadef.ClusterID).Value(otadef.AttrUpdateState)
	if !ok || v.El.Type < tlv.TypeUnsignedInt1 || v.El.Type > tlv.TypeUnsignedInt8 {
		return ""
	}
	return diagrecord.UpdateStateName(uint8(v.El.Uint)) //nolint:gosec // an enum8
}

// keepForeignReport completes and keeps a report a package beside the
// controller recorded (internal/controllerseam KeepReport): the own
// fabric, the environment, the host's sections, the classification over
// them.
func (c *Controller) keepForeignReport(ctx context.Context, r *diagreport.Report) {
	if _, open := c.open(); !open || c.reports == nil || r == nil {
		return
	}
	r.Fabrics = []diagreport.Fabric{{Index: uint8(c.fabricIndex()), Own: true}}
	r.Environment = diagrecord.Environment("", false, c.injectedClock)
	r.Sections = c.reports.Sections(ctx, r)
	r.Diagnosis = diagreport.Classify(r)
	if r.Diagnosis.Code != "" && r.Diagnosis.Responsibility != diagreport.ResponsibilityNone && r.Outcome == diagreport.OutcomeSucceeded {
		r.Outcome = diagreport.OutcomeFailed
	}
	if r.Outcome != diagreport.OutcomeSucceeded {
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	c.reports.Add(context.WithoutCancel(ctx), r)
}
