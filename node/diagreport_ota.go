// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
)

// otaBDXScope is the storage scope the OTA provider serves its images
// from (cluster/core otaScope, matter.js ScopedStorage.ts:14).
const otaBDXScope = "ota"

// otaRecorder is the node's ota recorder (concept v14 §H row `ota`,
// brief diagreport E): one book for the node as a requestor — its
// queries with the provider's answers, its download attempts with their
// BDX status and bytes, its UpdateState transitions and events — and one
// for the node's own provider — per requestor the answers with the
// reason the provider decided them, the BDX transfers it served and the
// applies. A book cuts a report when an update attempt ends; the cut
// runs on the recorder's queue, never on the protocol's goroutine.
type otaRecorder struct {
	n     *Node
	keep  *diagrecord.Keeper
	queue *recorderQueue
	req   *diagrecord.OTABook
	prov  *diagrecord.OTABook
	unbdx func()
}

func newOTARecorder(n *Node, keep *diagrecord.Keeper) *otaRecorder {
	rec := &otaRecorder{n: n, keep: keep, queue: newRecorderQueue()}
	now := n.Clock().Now
	// The reports run under the node's lifetime, as the pair, reachability
	// and startup reports do: a host's section source sees node.New's
	// values on every trigger (issue 810).
	rec.req = diagrecord.NewOTABook(diagreport.OTASideRequestor, now, func(k diagrecord.OTAKey) {
		rec.queue.run(func() { _, _ = rec.report(context.WithoutCancel(n.life), rec.req, k, diagreport.TriggerUpdateEnded) })
	})
	rec.prov = diagrecord.NewOTABook(diagreport.OTASideProvider, now, func(k diagrecord.OTAKey) {
		rec.queue.run(func() { _, _ = rec.report(context.WithoutCancel(n.life), rec.prov, k, diagreport.TriggerUpdateEnded) })
	})
	return rec
}

// wireOTARecorder hands the books' sinks to the requestor and the
// provider, and the provider's BDX transfers of the "ota" scope to its
// book.
func (n *Node) wireOTARecorder() {
	rec := n.otaRec
	if rec == nil {
		return
	}
	if r := n.root.OTARequestor; r != nil {
		observeOTARequestor(r, rec.req.Sink)
	}
	if p := n.otaProvider; p != nil {
		observeOTAProvider(p, rec.prov.Sink)
	}
	if n.bdx != nil {
		rec.unbdx = n.bdx.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, scope string) {
			if scope == otaBDXScope {
				rec.prov.Transfer(s)
			}
		})
	}
}

// fabricGone drops both books' records of a removed fabric: the
// provider's of its requestors, the requestor's of a provider on it.
func (rec *otaRecorder) fabricGone(fabric datatype.FabricIndex) {
	if rec == nil {
		return
	}
	rec.prov.Forget(uint8(fabric))
	rec.req.Forget(uint8(fabric))
}

// stop unhooks the recorder and waits for a cut that runs.
func (rec *otaRecorder) stop() {
	if rec == nil {
		return
	}
	if r := rec.n.root.OTARequestor; r != nil {
		observeOTARequestor(r, nil)
	}
	if p := rec.n.otaProvider; p != nil {
		observeOTAProvider(p, nil)
	}
	if rec.unbdx != nil {
		rec.unbdx()
	}
	rec.queue.stop()
}

// report cuts k's report of book and keeps it.
func (rec *otaRecorder) report(ctx context.Context, book *diagrecord.OTABook, k diagrecord.OTAKey, trigger string) (*diagreport.Report, error) {
	var vid, pid *uint16
	extra := func(*diagreport.OTARecord) {}
	if book == rec.req {
		if bi := rec.n.root.BasicInformation; bi != nil {
			info := bi.OTANodeInformation()
			v, p := uint16(info.VendorID), info.ProductID
			vid, pid = &v, &p
			extra = func(o *diagreport.OTARecord) {
				running := info.SoftwareVersion
				o.RunningVersion = &running
			}
		}
	}
	r := book.Report(k, diagreport.RoleDevice, trigger, vid, pid, extra)
	if r == nil {
		return nil, diagreport.ErrNoRecord
	}
	// The fabric the peer is on: the requestor's key names none, its
	// record names its provider's.
	if f := r.OTA.FabricIndex; f != 0 {
		info, present := rec.n.fabricInfo(ctx, datatype.FabricIndex(f))
		r.Fabrics = append(r.Fabrics, reachFabric(f, uint16(info.VendorID), present, info))
	}
	r.Environment = diagrecord.Environment(rec.n.advertiserName(), rec.n.cfg.Network.hasBLE(), rec.n.cfg.Clock != nil)
	r.Fit(diagreport.MaxBytes)
	r.Sections = rec.keep.Sections(ctx, r)
	rec.keep.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// DiagnoseUpdate cuts a [diagreport.KindOTA] report of peer's update
// from the node's own OTA provider now and keeps it: per requestor the
// answers with the reason the provider decided each (no image, consent,
// a transfer running, …), the BDX transfers it served — blocks, bytes,
// the idle time, the StatusReport either side sent — and the applies,
// classified into a diagnosis of where the update stopped. It is the
// shape of [controller.Controller.DiagnoseUpdate]; [Node.DiagnoseOwnUpdate]
// is the node's own update as a requestor. The node also cuts one on its
// own when an update attempt ends; a query answered with no image is no
// attempt. A node [New] did not build answers [diagreport.ErrNoRecorder];
// a peer the provider holds no record of [diagreport.ErrNoRecord]. The
// report is the full variant; [diagreport.Report.Public] is the one fit
// for a public issue.
func (n *Node) DiagnoseUpdate(ctx context.Context, peer OTAPeer) (*DiagnosticReport, error) {
	rec := n.otaRec
	if rec == nil {
		return nil, diagreport.ErrNoRecorder
	}
	rec.queue.settle(ctx)
	return rec.report(ctx, rec.prov, diagrecord.OTAKey{Fabric: uint8(peer.FabricIndex), Node: uint64(peer.NodeID)}, diagreport.TriggerOnDemand)
}

// DiagnoseOwnUpdate cuts a [diagreport.KindOTA] report of the node's own
// update as an OTA requestor now and keeps it: its queries with the
// provider's answers, its download attempts with the BDX status and the
// bytes each received, its UpdateState transitions and its events,
// classified into a diagnosis of where the update stopped. The node also
// cuts one on its own when an update attempt ends. A node [New] did not
// build answers [diagreport.ErrNoRecorder]; one without an OTA requestor,
// or without a record since its start or the last report,
// [diagreport.ErrNoRecord]. The report is the full variant;
// [diagreport.Report.Public] is the one fit for a public issue.
func (n *Node) DiagnoseOwnUpdate(ctx context.Context) (*DiagnosticReport, error) {
	rec := n.otaRec
	if rec == nil {
		return nil, diagreport.ErrNoRecorder
	}
	rec.queue.settle(ctx)
	if n.root.OTARequestor == nil {
		return nil, diagreport.ErrNoRecord
	}
	return rec.report(ctx, rec.req, diagrecord.OTAKey{}, diagreport.TriggerOnDemand)
}
