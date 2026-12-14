// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The bounds of the device-side composition recorder.
const (
	// compChanges is how many composition changes the record keeps.
	compChanges = 10
	// compEvents is how many Reachable transitions, label writes and
	// host names it keeps.
	compEvents = 200
	// compUses is how many (endpoint, fabric, removed) uses it keeps.
	compUses = 256
	// compHolders is how many endpoint numbers' last holders it keeps, and
	// how many host keys' UniqueIDs.
	compHolders = 1024
)

// compRecorder is the node's composition recorder (concept v14 §H row
// `composition`, device side): the composition after every assembly,
// each change against the one before — endpoints added, removed and
// changed, their identity, the root's ConfigurationVersion — per fabric
// whether a subscription acknowledged a report that carried the new
// PartsList, which fabric named a new or a removed endpoint, and the
// bridged devices' Reachable transitions and names. Every signal only
// records under mu; a report is cut on demand ([Node.DiagnoseComposition]).
// notes/reads/2026-12-14-fact-composition-command-report.md §A and §E are
// the source of every signal it keeps.
type compRecorder struct {
	n    *Node
	clk  Clock
	keep *diagrecord.Keeper
	log  *slog.Logger

	mu      sync.Mutex
	stopped bool
	// observed reports that current holds an assembly.
	observed bool
	current  []diagreport.CompEndpoint
	cv       uint32
	changes  []*compChange
	dropped  int
	events   []diagreport.CompEvent
	evDrop   int
	uses     map[compUseKey]*diagreport.EndpointUse
	// holders is each endpoint number's last holder (host key), uids each
	// host key's last UniqueID; both bounded, oldest out first.
	holders  map[uint16]string
	holderAt []uint16
	uids     map[string]string
	uidAt    []string
	// subs are the live subscriptions: fabric and whether a path has no
	// endpoint.
	subs map[uint32]compSub
}

// compSub is one live subscription as the composition record needs it.
type compSub struct {
	fabric   uint8
	wildcard bool
}

// compChange is one change with the subscriptions each fabric held at it.
type compChange struct {
	c diagreport.CompChange
	// pending are, per fabric, the subscriptions that lived at the change
	// and have not acknowledged a report with the new PartsList.
	pending map[uint8]map[uint32]bool
}

// compUseKey keys a use.
type compUseKey struct {
	endpoint uint16
	fabric   uint8
	removed  bool
}

// newCompRecorder is the node's composition recorder over its keeper.
func newCompRecorder(n *Node, keep *diagrecord.Keeper) *compRecorder {
	return &compRecorder{
		n: n, clk: n.Clock(), keep: keep, log: n.logger,
		uses: map[compUseKey]*diagreport.EndpointUse{}, holders: map[uint16]string{}, uids: map[string]string{},
		subs: map[uint32]compSub{},
	}
}

// compositionOf is topo's composition as a report keeps it, and the
// root's ConfigurationVersion.
func compositionOf(topo *endpoint.Topology) (out []diagreport.CompEndpoint, cv uint32) {
	out = make([]diagreport.CompEndpoint, 0, len(topo.Endpoints))
	infos := endpointInfos(topo)
	for i := range infos {
		info := &infos[i]
		e := diagreport.CompEndpoint{Endpoint: uint16(info.Endpoint), NodeLabel: info.Name}
		if info.Key != nil {
			e.Key = info.Key.String()
		}
		for _, dt := range info.DeviceTypes {
			e.DeviceTypes = append(e.DeviceTypes, uint32(dt.ID))
		}
		for _, p := range info.Parts {
			e.Parts = append(e.Parts, uint16(p))
		}
		if ep := topo.FindByID(info.Endpoint); ep != nil {
			if info.Endpoint == 0 {
				if v, ok := servedValue(ep, bidef.ClusterID, bidef.AttrConfigurationVersion).(uint32); ok {
					cv = v
				}
			}
			if v, ok := servedValue(ep, bdbidef.ClusterID, bdbidef.AttrUniqueId).(string); ok {
				e.UniqueID = v
			}
			if v, ok := servedValue(ep, bdbidef.ClusterID, bdbidef.AttrReachable).(bool); ok {
				e.Reachable = &v
			}
		}
		out = append(out, e)
	}
	return out, cv
}

// servedValue is the value ep's server of cluster serves for attr, nil
// for none: a local read, as a controller would see it.
//
//nolint:contextcheck // a local read with no request behind it, as descriptorLists
func servedValue(ep *endpoint.Endpoint, cluster datatype.ClusterID, attr datatype.AttributeID) any {
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv == nil || srv.MatterDescribe().ID != cluster {
			continue
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		if !ok {
			return nil
		}
		return v
	}
	return nil
}

// assembled records the served composition after an assembly: the first
// is the baseline, every later one that differs is a change. It runs
// after [Node.announceSurface], so the root's ConfigurationVersion is the
// raised one.
func (rec *compRecorder) assembled(ctx context.Context) {
	if rec == nil {
		return
	}
	topo := rec.n.br.Topology()
	if topo == nil {
		return
	}
	now, cv := compositionOf(topo)
	at := rec.clk.Now()
	held := rec.n.heldFabrics(ctx)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	before, cvBefore, first := rec.current, rec.cv, !rec.observed
	rec.current, rec.cv, rec.observed = now, cv, true
	identity := rec.identityLocked(now)
	if first {
		return
	}
	c := diffComposition(before, now)
	c.At, c.ConfigurationVersionBefore, c.ConfigurationVersionAfter, c.Identity = at, cvBefore, cv, identity
	if len(c.Added)+len(c.Removed)+len(c.Changed)+len(c.Identity) == 0 {
		return
	}
	ch := &compChange{c: c, pending: map[uint8]map[uint32]bool{}}
	for _, fab := range held {
		d := diagreport.FabricDelivery{FabricIndex: fab, State: diagreport.DeliveryNoSubscription}
		for id, s := range rec.subs {
			if s.fabric != fab {
				continue
			}
			if ch.pending[fab] == nil {
				ch.pending[fab] = map[uint32]bool{}
			}
			ch.pending[fab][id] = true
			d.Subscriptions++
			d.Wildcard = d.Wildcard || s.wildcard
			d.State = diagreport.DeliveryPending
		}
		ch.c.Delivery = append(ch.c.Delivery, d)
	}
	rec.changes = append(rec.changes, ch)
	if len(rec.changes) > compChanges {
		rec.changes = slices.Delete(rec.changes, 0, len(rec.changes)-compChanges)
		rec.dropped++
	}
}

// identityLocked records the holders of now and returns the identity
// changes against the last holders: an endpoint number another host key
// held, a host key with another UniqueID.
func (rec *compRecorder) identityLocked(now []diagreport.CompEndpoint) []diagreport.IdentityChange {
	var out []diagreport.IdentityChange
	for _, e := range now {
		if e.Key == "" {
			continue
		}
		if was, ok := rec.holders[e.Endpoint]; ok && was != e.Key {
			out = append(out, diagreport.IdentityChange{Endpoint: e.Endpoint, Kind: diagreport.IdentityReused, Before: was, After: e.Key})
		}
		if !slices.Contains(rec.holderAt, e.Endpoint) {
			rec.holderAt = append(rec.holderAt, e.Endpoint)
		}
		rec.holders[e.Endpoint] = e.Key
		if e.UniqueID == "" {
			continue
		}
		if was, ok := rec.uids[e.Key]; ok && was != e.UniqueID {
			out = append(out, diagreport.IdentityChange{Endpoint: e.Endpoint, Kind: diagreport.IdentityUniqueID, Before: was, After: e.UniqueID})
		}
		if _, ok := rec.uids[e.Key]; !ok {
			rec.uidAt = append(rec.uidAt, e.Key)
		}
		rec.uids[e.Key] = e.UniqueID
	}
	for len(rec.holderAt) > compHolders {
		delete(rec.holders, rec.holderAt[0])
		rec.holderAt = rec.holderAt[1:]
	}
	for len(rec.uidAt) > compHolders {
		delete(rec.uids, rec.uidAt[0])
		rec.uidAt = rec.uidAt[1:]
	}
	return out
}

// diffComposition is the change from before to after: the endpoints
// added and removed, those whose device types changed or whose PartsList
// changed beyond the added and removed ones, and the before and after
// entries of those and of the root.
func diffComposition(before, after []diagreport.CompEndpoint) diagreport.CompChange {
	var c diagreport.CompChange
	old := map[uint16]*diagreport.CompEndpoint{}
	for i := range before {
		old[before[i].Endpoint] = &before[i]
	}
	cur := map[uint16]*diagreport.CompEndpoint{}
	for i := range after {
		cur[after[i].Endpoint] = &after[i]
	}
	for i := range after {
		if old[after[i].Endpoint] == nil {
			c.Added = append(c.Added, after[i].Endpoint)
		}
	}
	for i := range before {
		if cur[before[i].Endpoint] == nil {
			c.Removed = append(c.Removed, before[i].Endpoint)
		}
	}
	moved := func(ep uint16) bool { return slices.Contains(c.Added, ep) || slices.Contains(c.Removed, ep) }
	for i := range after {
		a := &after[i]
		b := old[a.Endpoint]
		if b == nil {
			continue
		}
		pa := slices.DeleteFunc(slices.Clone(a.Parts), moved)
		pb := slices.DeleteFunc(slices.Clone(b.Parts), moved)
		if !slices.Equal(a.DeviceTypes, b.DeviceTypes) || !slices.Equal(pa, pb) {
			c.Changed = append(c.Changed, a.Endpoint)
		}
	}
	keep := func(ep uint16) bool { return ep == 0 || moved(ep) || slices.Contains(c.Changed, ep) }
	for i := range before {
		if keep(before[i].Endpoint) {
			c.Before = append(c.Before, before[i])
		}
	}
	for i := range after {
		if keep(after[i].Endpoint) {
			c.After = append(c.After, after[i])
		}
	}
	return c
}

// heldFabrics are the fabric indexes of the store's fabric table.
func (n *Node) heldFabrics(ctx context.Context) []uint8 {
	if n.st == nil {
		return nil
	}
	recs, err := n.st.ListFabrics(ctx)
	if err != nil {
		return nil
	}
	out := make([]uint8, 0, len(recs))
	for i := range recs {
		out = append(out, uint8(recs[i].FabricIndex))
	}
	slices.Sort(out)
	return out
}

// reachableChanged records a bridged endpoint's Reachable transition.
func (rec *compRecorder) reachableChanged(ep datatype.EndpointNumber, reachable bool) {
	rec.event(diagreport.CompEvent{Kind: diagreport.CompReachable, Endpoint: uint16(ep), OK: reachable})
}

// hostNamed records the host's name of an endpoint and whether it is
// the served NodeLabel.
func (rec *compRecorder) hostNamed(ep datatype.EndpointNumber, name string, served bool) {
	rec.event(diagreport.CompEvent{Kind: diagreport.CompHostName, Endpoint: uint16(ep), Text: name, OK: served})
}

func (rec *compRecorder) event(e diagreport.CompEvent) {
	if rec == nil {
		return
	}
	e.At = rec.clk.Now()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.eventLocked(e)
}

func (rec *compRecorder) eventLocked(e diagreport.CompEvent) {
	if rec.stopped {
		return
	}
	rec.events = append(rec.events, e)
	if len(rec.events) > compEvents {
		rec.events = slices.Delete(rec.events, 0, len(rec.events)-compEvents)
		rec.evDrop++
	}
}

// signal records the subscriptions, their PartsList deliveries and the
// endpoints the fabrics' requests named.
func (rec *compRecorder) signal(e pairsignal.Event) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	if e.At.IsZero() {
		e.At = rec.clk.Now()
	}
	switch e.Kind {
	case pairsignal.SubscriptionEstablished:
		rec.subs[e.SubscriptionID] = compSub{fabric: e.FabricIndex, wildcard: e.Wildcard}
		if e.Wildcard {
			rec.deliveredLocked(e.FabricIndex, 0, "priming", e.At)
		}
	case pairsignal.ReportDelivered:
		if s, ok := rec.subs[e.SubscriptionID]; ok && e.Parts {
			rec.deliveredLocked(s.fabric, e.SubscriptionID, "report", e.At)
		}
	case pairsignal.SubscriptionClosed:
		s, ok := rec.subs[e.SubscriptionID]
		if !ok {
			return
		}
		delete(rec.subs, e.SubscriptionID)
		rec.subEndedLocked(s.fabric, e.SubscriptionID)
	case pairsignal.Interaction:
		rec.useLocked(e.FabricIndex, []uint16{e.Endpoint}, e.Op, e.At)
		if e.Op == pairsignal.OpWrite && e.Cluster == uint32(bdbidef.ClusterID) && e.Element == uint32(bdbidef.AttrNodeLabel) && e.Status == 0 {
			label := ""
			if e.Payload != nil {
				label = strings.Trim(e.Payload.Value, `"`)
			}
			rec.eventLocked(diagreport.CompEvent{At: e.At, Kind: diagreport.CompLabelWritten, Endpoint: e.Endpoint, FabricIndex: e.FabricIndex, Text: label})
		}
	case pairsignal.InteractionRefused, pairsignal.EndpointsNamed:
		rec.useLocked(e.FabricIndex, e.Endpoints, e.Op, e.At)
	default:
	}
}

// deliveredLocked marks every pending change of fabric delivered: by a
// report on subscription id, or (id 0) by a new wildcard subscription's
// priming report, which carries the whole composition.
func (rec *compRecorder) deliveredLocked(fabric uint8, id uint32, via string, at time.Time) {
	for _, ch := range rec.changes {
		d := ch.deliveryOf(fabric)
		if d == nil || d.State == diagreport.DeliveryDelivered || at.Before(ch.c.At) {
			continue
		}
		if id != 0 && !ch.pending[fabric][id] {
			continue
		}
		d.State, d.Via, d.At = diagreport.DeliveryDelivered, via, at
		delete(ch.pending, fabric)
	}
}

// subEndedLocked drops an ended subscription from the pending changes: a
// fabric whose last pending subscription ended was not delivered.
func (rec *compRecorder) subEndedLocked(fabric uint8, id uint32) {
	for _, ch := range rec.changes {
		set := ch.pending[fabric]
		if !set[id] {
			continue
		}
		delete(set, id)
		if len(set) == 0 {
			delete(ch.pending, fabric)
			if d := ch.deliveryOf(fabric); d != nil && d.State == diagreport.DeliveryPending {
				d.State = diagreport.DeliveryNotDelivered
			}
		}
	}
}

func (ch *compChange) deliveryOf(fabric uint8) *diagreport.FabricDelivery {
	for i := range ch.c.Delivery {
		if ch.c.Delivery[i].FabricIndex == fabric {
			return &ch.c.Delivery[i]
		}
	}
	return nil
}

// useLocked records a request of fabric that named an endpoint a change
// added (and the node still serves) or removed (once the removal reached
// the fabric).
func (rec *compRecorder) useLocked(fabric uint8, endpoints []uint16, op string, at time.Time) {
	if fabric == 0 {
		return
	}
	for _, ep := range endpoints {
		removed, track := rec.classifyUseLocked(ep, fabric)
		if !track {
			continue
		}
		k := compUseKey{endpoint: ep, fabric: fabric, removed: removed}
		u := rec.uses[k]
		if u == nil {
			if len(rec.uses) >= compUses {
				continue
			}
			u = &diagreport.EndpointUse{Endpoint: ep, FabricIndex: fabric, Removed: removed, First: at}
			rec.uses[k] = u
		}
		u.Last, u.Op = at, op
		u.Count++
	}
}

// classifyUseLocked is whether a request for ep is the use of an added
// or of a removed endpoint, and whether the record keeps it at all.
func (rec *compRecorder) classifyUseLocked(ep uint16, fabric uint8) (removed, track bool) {
	served := slices.ContainsFunc(rec.current, func(e diagreport.CompEndpoint) bool { return e.Endpoint == ep })
	for i := len(rec.changes) - 1; i >= 0; i-- {
		c := &rec.changes[i].c
		switch {
		case served && slices.Contains(c.Added, ep):
			return false, true
		case !served && slices.Contains(c.Removed, ep):
			d := rec.changes[i].deliveryOf(fabric)
			return true, d != nil && d.State == diagreport.DeliveryDelivered
		}
	}
	return false, false
}

// fabricGone drops a removed fabric's uses, deliveries and subscriptions.
func (rec *compRecorder) fabricGone(fabric datatype.FabricIndex) {
	if rec == nil {
		return
	}
	f := uint8(fabric)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for k := range rec.uses {
		if k.fabric == f {
			delete(rec.uses, k)
		}
	}
	for id, s := range rec.subs {
		if s.fabric == f {
			delete(rec.subs, id)
		}
	}
	for _, ch := range rec.changes {
		delete(ch.pending, f)
		ch.c.Delivery = slices.DeleteFunc(ch.c.Delivery, func(d diagreport.FabricDelivery) bool { return d.FabricIndex == f })
	}
	for i := range rec.events {
		if rec.events[i].FabricIndex == f {
			rec.events[i].FabricIndex = 0
		}
	}
}

// stop ends the recording.
func (rec *compRecorder) stop() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.stopped = true
	rec.mu.Unlock()
}

// body is a copy of the record as a report's body.
func (rec *compRecorder) body() (b diagreport.Composition, dropped, evDrop int) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	b = diagreport.Composition{Trigger: diagreport.TriggerOnDemand, Endpoints: slices.Clone(rec.current), Events: slices.Clone(rec.events)}
	for _, ch := range rec.changes {
		c := ch.c
		c.Delivery = slices.Clone(c.Delivery)
		b.Changes = append(b.Changes, c)
	}
	for _, u := range rec.uses {
		b.Uses = append(b.Uses, *u)
	}
	slices.SortFunc(b.Uses, func(x, y diagreport.EndpointUse) int {
		if x.Endpoint != y.Endpoint {
			return int(x.Endpoint) - int(y.Endpoint)
		}
		return int(x.FabricIndex) - int(y.FabricIndex)
	})
	return b, rec.dropped, rec.evDrop
}

// report cuts the composition report and keeps it.
func (rec *compRecorder) report(ctx context.Context) (*diagreport.Report, error) {
	b, dropped, evDrop := rec.body()
	now := rec.clk.Now()
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindComposition, Variant: diagreport.Full, ID: diagrecord.NewReportID(),
		Role: diagreport.RoleDevice, Start: now, End: now, Outcome: diagreport.OutcomeSucceeded,
		Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(), Steps: []diagreport.Step{}, Composition: &b,
	}
	if len(b.Changes) > 0 {
		r.Start = b.Changes[0].At
	}
	if len(b.Events) > 0 && b.Events[0].At.Before(r.Start) {
		r.Start = b.Events[0].At
	}
	for _, fab := range rec.n.heldFabrics(ctx) {
		info, present := rec.n.fabricInfo(ctx, datatype.FabricIndex(fab))
		r.Fabrics = append(r.Fabrics, reachFabric(fab, uint16(info.VendorID), present, info))
	}
	r.NoteTruncated("composition.changes", dropped)
	r.NoteTruncated("composition.events", evDrop)
	r.Environment = diagrecord.Environment(rec.n.advertiserName(), rec.n.cfg.Network.hasBLE(), rec.n.cfg.Clock != nil)
	r.Diagnosis = diagreport.Classify(r)
	if c := r.Diagnosis.Code; c != "" && c != diagreport.CodeCompositionInUse {
		r.Outcome = diagreport.OutcomeFailed
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	r.Sections = rec.keep.Sections(ctx, r)
	rec.keep.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// advertiserName names the DNS-SD advertiser in a report's environment,
// as the reachability report does.
func (n *Node) advertiserName() string {
	if rr := n.reachRec; rr != nil {
		return rr.mdnsName()
	}
	return "host advertiser"
}

// errNoCompRecorder is a node without its composition recorder.
var errNoCompRecorder = errors.New("node: no composition recorder")

// DiagnoseComposition cuts a [diagreport.KindComposition] report now and
// keeps it: the node's composition, each recorded composition change —
// the endpoints a reassembly added, removed and changed, the identity
// changes (an endpoint number another device now holds, a UniqueID that
// changed under the same host key), the root's ConfigurationVersion —
// per fabric whether a subscription acknowledged a report that carried
// the new PartsList, which fabric's requests named a new or a removed
// endpoint since, the bridged devices' Reachable transitions and their
// names — classified into a diagnosis of why a controller may not show a
// device the host added, or still shows one it removed. What an
// ecosystem's app shows is its own: the node sees delivery and use. The
// report is the full variant; [diagreport.Report.Public] is the one fit
// for a public issue.
func (n *Node) DiagnoseComposition(ctx context.Context) (*DiagnosticReport, error) {
	if n.compRec == nil {
		return nil, errNoCompRecorder
	}
	return n.compRec.report(ctx)
}
