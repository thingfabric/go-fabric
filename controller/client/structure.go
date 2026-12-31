// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/node/client/ClientStructure.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/schema"
)

// errCorruptCache: loading the cache scheduled something other than an
// installation (ClientStructure.ts:260-272 at 2fc8945be).
var errCorruptCache = errors.New("client: corrupt cache")

// emissionKind is what a structure emission announces.
type emissionKind uint8

const (
	emitEndpointInstalled emissionKind = iota
	emitClusterInstalled
	emitClusterReplaced
	emitClusterDeleted
	emitChanged
	emitEvent
)

// emission is one callback the structure produced, delivered by the node
// after its lock is released.
type emission struct {
	kind  emissionKind
	ep    *Endpoint
	c     *Cluster
	event EventData
}

// pendingChange is a structural change queued until a report is applied
// (ClientStructure.ts:1930-1945 at 2fc8945be).
type pendingChange struct{ erase, install, rebuild bool }

// partsList is one endpoint's PartsList as #synchronizeDescriptor reads it
// (ClientStructure.ts:1099-1119 at 2fc8945be): the endpoint numbers it
// names, in order and each once.
type partsList struct {
	order []datatype.EndpointNumber
	has   map[datatype.EndpointNumber]bool
}

// structure is matter.js ClientStructure (node/client/ClientStructure.ts:123-1850
// at 2fc8945be): the endpoints and clusters the peer's reports describe. Its
// state is guarded by the node's lock; every method expects it held.
type structure struct {
	// mu is the owning Node's lock (Node.mu); it guards every field of the
	// structure, and every method expects it held.
	mu  *sync.RWMutex
	log *slog.Logger
	p   *persister

	// version is the Matter version the endpoints and clusters are described
	// in, the peer's ([peerStatement.version]) as of the last
	// [structure.describe].
	version *schema.VersionProfile
	stated  *peerStatement

	endpoints map[datatype.EndpointNumber]*Endpoint
	root      *Endpoint
	// bytes is the image's charge ([structure.imageBytes]) kept as a
	// running total: each endpoint of endpoints, each of their clusters and
	// each attached cache's values (cache.total points here). admit reads
	// it on every report, which summed every cluster before.
	bytes int

	// pending is #pendingChanges, in the order the changes were scheduled.
	pending ordered.Map[*Endpoint, *pendingChange]

	// partsLists are the endpoints' PartsLists as they stand, in the order
	// the first list of each came. No claim to a part is kept beside them:
	// [structure.placeParts] works out the owners from the lists on every
	// apply. #partsListOf, ClientStructure.ts:136-144 at 2fc8945be.
	partsLists ordered.Map[*Endpoint, *partsList]
	// composition is read with [structure.compositionOf]; #composition,
	// ClientStructure.ts:157-165 at 2fc8945be.
	composition map[*Endpoint]schema.Composition
	// reportedLists are the lists of its Descriptor (DeviceTypeList,
	// PartsList) an endpoint has had from the peer or from the store —
	// EndpointStructure.reportedLists, ClientStructure.ts:1897-1907 at
	// 2fc8945be.
	reportedLists map[*Endpoint]map[uint32]bool
	// onTheNode is the result of [structure.findEndpointsOnTheNode] at the
	// last structural apply. keptOffTheNode are endpoints no list accounts
	// for any more that could not be erased yet: an endpoint below them is
	// still listed. #endpointsOnTheNode and #keptOffTheNode,
	// ClientStructure.ts:146-153 at 2fc8945be.
	onTheNode      map[datatype.EndpointNumber]bool
	keptOffTheNode map[uint16]bool
	// unsettled: a PartsList, a composition or the set of endpoints changed
	// since the last [structure.settle]. settleSteps is the work that one
	// did, in list entries, claimants and set words; the package's tests
	// bound it.
	unsettled   bool
	settleSteps int
	// warnedIncompleteRootPartsList and warnedRootWithoutDeviceType let each
	// of the two warnings out once per node and start.
	warnedIncompleteRootPartsList bool
	warnedRootWithoutDeviceType   bool

	// recordedFabricFiltered is the fabric filter the cache records, nil
	// before one is recorded — ClientNodeStore.cacheFabricFiltered
	// (packages/node/src/storage/client/ClientNodeStore.ts:80-97 at
	// 2fc8945be); [structure.cacheFabricFiltered] reads it.
	recordedFabricFiltered *bool
	// epoch is what [structure.mutate] compares an interaction's epoch with
	// (ClientStructure.ts:353-355 at 2fc8945be).
	epoch *epoch
	// stamps keep a read's answer behind the reports that overtook it.
	stamps reportStamps

	// shaped are the clusters the report being applied has shaped, nil
	// outside one; shapeLast the ones among them to shape again when it is in
	// ([structure.shapeAgain]).
	shaped    map[*Cluster]bool
	shapeLast map[*Cluster]*Endpoint

	events  []emission
	delayed []EventData
	// saves are the unbuffered writes of the reports applied, for the
	// caller of [structure.mutate] to add ([structure.takeSaves]).
	saves []saveJob

	// maxImageBytes is the node's image quota, zero or less the default
	// ([structure.quota]); droppedLogged and quotaLogged keep the image
	// bounds' warnings to one each per node ([structure.admit]).
	maxImageBytes int
	droppedLogged bool
	quotaLogged   bool
}

// newStructure is a structure with its root endpoint (ClientStructure.ts:178-188
// at 2fc8945be): the node itself, installed, of the RootNode device type with
// an unknown revision (ClientNode.ts:447-450).
func newStructure(mu *sync.RWMutex, log *slog.Logger, p *persister, stated *peerStatement) *structure {
	s := &structure{
		mu: mu, log: log, p: p,
		version:        stated.version(),
		stated:         stated,
		endpoints:      map[datatype.EndpointNumber]*Endpoint{},
		composition:    map[*Endpoint]schema.Composition{},
		reportedLists:  map[*Endpoint]map[uint32]bool{},
		keptOffTheNode: map[uint16]bool{},
		epoch:          &epoch{trusted: true},
	}
	s.root = newEndpoint(mu, s.version, 0)
	s.root.installed = true
	s.endpoints[0] = s.root
	s.bytes = imageEndpointBytes
	return s
}

// epoch marks a span in which the cache's fabric filter did not change. A
// report stores its data versions when the epoch its interaction began in is
// the structure's at the apply, and is trusted; the change of the filter runs
// under an epoch that is not, and ends with a new one. ClientStructure.Epoch,
// ClientStructure.ts:1857-1859, handled at ClientStructure.ts:375-404
// (2fc8945be). Not zero-sized, so two epochs never share an address.
type epoch struct{ trusted bool }

// cacheFabricFiltered tells which view of fabric-scoped data the cache holds:
// true for that of our own fabric, also as long as none was recorded. An
// interaction with the other setting neither stores what it reports nor is
// sent the cache's data versions. ClientStructure.cacheFabricFiltered,
// ClientStructure.ts:345-347 at 2fc8945be.
func (s *structure) cacheFabricFiltered() bool {
	return s.recordedFabricFiltered == nil || *s.recordedFabricFiltered
}

// takeEmissions returns what the structure emitted and forgets it.
func (s *structure) takeEmissions() []emission {
	out := s.events
	s.events = nil
	return out
}

// takeSaves returns the unbuffered writes of what was applied and forgets
// them.
func (s *structure) takeSaves() []saveJob {
	out := s.saves
	s.saves = nil
	return out
}

// loadCache builds the structure from the store. Mirrors matter.js
// ClientStructure.ts:223-276 at 2fc8945be (loadCache): per endpoint the
// Descriptor first (:239-245), each cluster's seed checked (:250) and
// synchronized (:252); only installations may be pending (:260-272); the
// structure events emitted (:274). The stored Descriptor lists count as
// reported (:251), and before the installations the endpoints on the node
// are found, the root's list checked and the parts placed (:256-258).
func (s *structure) loadCache(stored []StoredEndpoint) error {
	stored = s.cutBackStored(stored)
	for _, se := range stored {
		for _, sc := range se.Clusters {
			if se.Number != 0 || sc.ID != basicinformation.ClusterID {
				continue
			}
			if n, err := decodeReported(sc.Values[basicinformation.AttrSpecificationVersion]); err == nil && isUint(n) && n.El.Uint <= math.MaxUint32 {
				s.stated.basic.Store(uint32(n.El.Uint))
				s.describe()
			}
		}
	}
	q := newMutateContext(false, origin{})
	for _, se := range stored {
		ep := s.endpointFor(se.Number)
		clusters := slices.Clone(se.Clusters)
		if i := slices.IndexFunc(clusters, func(c StoredCluster) bool { return c.ID == descriptor.ClusterID }); i > 0 {
			d := clusters[i]
			clusters = append([]StoredCluster{d}, slices.Delete(clusters, i, i+1)...)
		}
		for _, sc := range clusters {
			values := make(map[datatype.AttributeID]spec.Node, len(sc.Values))
			for id, b := range sc.Values {
				n, err := decodeReported(b)
				if err != nil {
					s.log.Warn("matter.controller.client.cache_value_unreadable", slog.Int("endpoint", int(se.Number)),
						slog.Uint64("cluster", uint64(sc.ID)), slog.Uint64("attribute", uint64(id)), slog.Any("err", err))
					continue
				}
				values[id] = n
			}
			c := s.clusterFor(ep, sc.ID)
			s.detachCache(c)
			c.cache = newCache(s.p, se.Number, sc.ID, values, sc.Version)
			s.attachCache(ep, c)
			s.checkUnlistedSeedValues(c)
			s.noteReportedLists(ep, c, func(id datatype.AttributeID) bool { _, ok := c.cache.values[id]; return ok })
			s.synchronizeCluster(ep, c, func(datatype.AttributeID) bool { return true }, q)
		}
	}
	s.settle()
	changes := s.pending.Clone()
	s.pending.Clear()
	for ep, ch := range changes.All() {
		if !ch.install || ch.erase || ch.rebuild {
			return fmt.Errorf("%w: unexpected erase or rebuild of endpoint %d during initialization", errCorruptCache, ep.number)
		}
		s.install(ep)
	}
	s.emitPendingStructureEvents()
	return nil
}

// describePeer takes the SpecificationVersion the peer's root states: from
// here on its data is described in the peer's version with it
// ([structure.describe]). It runs ahead of the values of the same report, so a
// peer's first report is read whole in its own version. It reports false for a
// value that states no version.
func (s *structure) describePeer(specificationVersion spec.Node) (stated bool) {
	if !isUint(specificationVersion) || specificationVersion.El.Uint > math.MaxUint32 {
		return false
	}
	s.stated.take(uint32(specificationVersion.El.Uint))
	s.describe()
	return true
}

// describe describes the image in the version of the peer
// ([peerStatement.version]), and reports whether that is another one than
// before: then every cluster is described and shaped anew, and every endpoint
// has its device type, name, classification and composition from the
// DeviceTypeList on record as if it had just been reported.
func (s *structure) describe() (changed bool) {
	version := s.stated.version()
	if s.version.Holds(version) == nil {
		return false
	}
	s.version = version
	for _, ep := range s.endpoints {
		ep.version = version
		for _, c := range ep.clusters {
			c.desc.Store(describe(version, c.id))
			c.current = nil
			s.shapeCluster(ep, c)
		}
		s.describeDeviceTypes(ep)
	}
	return true
}

// describeDeviceTypes derives what the endpoint takes from its device types
// anew, in the structure's version. An endpoint without a DeviceTypeList on
// record has nothing to derive it from and stays as it is.
func (s *structure) describeDeviceTypes(ep *Endpoint) {
	c := ep.clusters[descriptor.ClusterID]
	if c == nil {
		return
	}
	v, ok := c.cache.values[descriptor.AttrDeviceTypeList]
	if !ok || !isList(v) {
		return
	}
	entries := deviceTypeEntries(v)
	if len(entries) > 0 {
		// The type found before does not count: which entry gives an endpoint
		// its type depends on what the version knows of each.
		fresh := newEndpoint(s.mu, s.version, ep.number)
		ep.deviceType, ep.name, ep.classification = fresh.deviceType, fresh.name, fresh.classification
		ep.deviceRevision, ep.hasRevision = fresh.deviceRevision, fresh.hasRevision
	}
	s.synchronizeDeviceTypes(ep, entries)
}

// injectVersionFilters are the DataVersionFilters for the clusters req reads
// in full whose version the cache knows. refreshChangesOmitted leaves out
// those with a changes-omitted attribute
// ([hasChangesOmittedAttribute]). ClientStructure.ts:300-338 at
// 2fc8945be.
func (s *structure) injectVersionFilters(sc scope, refreshChangesOmitted bool) []DataVersionFilter {
	var out []DataVersionFilter
	for _, epNo := range slices.Sorted(maps.Keys(s.endpoints)) {
		ep := s.endpoints[epNo]
		for _, id := range slices.Sorted(maps.Keys(ep.clusters)) {
			c := ep.clusters[id]
			if !sc.isRelevant(epNo, id) {
				continue
			}
			if refreshChangesOmitted && hasChangesOmittedAttribute(c) {
				continue
			}
			if !c.cache.hasVersion {
				continue
			}
			out = append(out, DataVersionFilter{Endpoint: epNo, Cluster: id, DataVersion: c.cache.version})
		}
	}
	return out
}

// withKnownVersions completes the caller's DataVersionFilters with the
// injected ones, behind them and in a new slice. A cluster the caller has a
// filter for gets none beside it. Nothing is injected when the request reads
// the other view of fabric-scoped data or the epoch is not trusted. Mirrors
// matter.js ClientStructure.injectVersionFilters
// (packages/node/src/node/client/ClientStructure.ts:300-338 at 2fc8945be).
func (s *structure) withKnownVersions(sc scope, caller []DataVersionFilter, refreshChangesOmitted bool) []DataVersionFilter {
	out := slices.Clone(caller)
	if !s.epoch.trusted || sc.fabricFiltered != s.cacheFabricFiltered() {
		return out
	}
	type key struct {
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
	}
	filtered := make(map[key]bool, len(caller))
	for _, f := range caller {
		filtered[key{f.Endpoint, f.Cluster}] = true
	}
	for _, f := range s.injectVersionFilters(sc, refreshChangesOmitted) {
		if !filtered[key{f.Endpoint, f.Cluster}] {
			out = append(out, f)
		}
	}
	return out
}

// hasChangesOmittedAttribute: a report can leave out a change of one of the
// cluster's attributes (quality C), so a version filter could hide it. With
// an AttributeList the peer's own attributes are asked, without one every
// attribute of the definition; a cluster that has no shape yet answers no.
// hasChangesOmittedAttribute, ClientStructure.ts:1970-1988 at 2fc8945be. The
// schema's tables stand for the ClusterModel: they know every snapshot
// cluster, so a named cluster (no generated definition) is judged exactly, as
// matter.js judges it.
func hasChangesOmittedAttribute(c *Cluster) bool {
	if c.current == nil {
		return false
	}
	if !c.in.attributeListReported {
		return c.version().ClusterHasChangesOmittedAttribute(c.id)
	}
	return slices.ContainsFunc(c.in.attributes, func(id datatype.AttributeID) bool { return c.version().AttributeChangesOmitted(c.id, id) })
}

// batch is an AttributeUpdates (ClientStructure.ts:1891-1895 at 2fc8945be): the values
// of one consecutive endpoint and cluster.
type batch struct {
	ep      datatype.EndpointNumber
	cluster datatype.ClusterID
	values  map[datatype.AttributeID]*spec.Node
	version *datatype.DataVersion
	// unversioned marks a read of the whole cluster whose report stated no
	// version.
	unversioned bool
}

// mutateContext is the per-interaction state of mutate (MutateContext,
// ClientStructure.ts:59-75 at 2fc8945be).
type mutateContext struct {
	endpointsWithData map[datatype.EndpointNumber]bool
	clustersWithData  map[*Cluster]bool
	// exposed are, per endpoint whose Descriptor the interaction brought,
	// the clusters a ServerList may still mark for deletion
	// ([structure.synchronizeServerList]).
	exposed map[*Endpoint][]*Cluster
	// emitsEvents: the interaction's events reach the node's observers and
	// its cursor.
	emitsEvents bool
	// in is the interaction, its epoch set.
	in origin
}

// newMutateContext is the state of an interaction with nothing applied yet.
func newMutateContext(emitsEvents bool, in origin) *mutateContext {
	return &mutateContext{
		endpointsWithData: map[datatype.EndpointNumber]bool{},
		clustersWithData:  map[*Cluster]bool{},
		exposed:           map[*Endpoint][]*Cluster{},
		emitsEvents:       emitsEvents,
		in:                in,
	}
}

// mutate applies a merged report: the attribute values in order, one batch
// for each run of values of one endpoint and cluster; the events, delivered
// or delayed; the statuses, logged; then the structural changes with their
// events, and last the delayed events. ClientStructure.mutate,
// ClientStructure.ts:417-513 at 2fc8945be.
//
// emitEvents is set by the default subscription while it is current, by its
// bootstrap read and by the read of a newly commissioned node: their events
// reach the Event hook and raise the event cursor. Every other interaction
// returns its events in the Report only.
//
// in is the interaction the report belongs to, nil for a read that starts and
// ends here.
func (s *structure) mutate(sc scope, r *Report, emitEvents bool, in *origin) {
	from := origin{reports: s.stamps.applied}
	if in != nil {
		from = *in
	}
	if from.epoch == nil {
		from.epoch = s.epoch
	}
	if from.subscription {
		s.stamps.applied++
		s.stamps.current = s.stamps.applied
		defer func() { s.stamps.current = 0 }()
	}
	q := newMutateContext(emitEvents, from)
	s.shaped, s.shapeLast = map[*Cluster]bool{}, map[*Cluster]*Endpoint{}
	var cur *batch
	attrs := s.admit(sc, r)
	for i := len(attrs) - 1; i >= 0; i-- {
		// The last one stated is the peer's: one description a report,
		// however often it states a version.
		if p := attrs[i].Path; p.Endpoint == 0 && p.Cluster == basicinformation.ClusterID && p.Attribute == basicinformation.AttrSpecificationVersion &&
			s.describePeer(attrs[i].Value) {
			break
		}
	}
	for i := range attrs {
		cur = s.mutateAttribute(&attrs[i], sc, cur, q)
	}
	for i := range r.Events {
		s.emitEvent(&r.Events[i], q)
	}
	for _, st := range r.Statuses {
		s.log.Debug("matter.controller.client.attribute_status", slog.Int("endpoint", int(st.Path.Endpoint)),
			slog.Uint64("cluster", uint64(st.Path.Cluster)), slog.Uint64("attribute", uint64(st.Path.Attribute)), slog.String("status", st.Status.String()))
	}
	for _, st := range r.EventStatuses {
		s.log.Debug("matter.controller.client.event_status", slog.Int("endpoint", int(st.Path.Endpoint)),
			slog.Uint64("cluster", uint64(st.Path.Cluster)), slog.Uint64("event", uint64(st.Path.Event)), slog.String("status", st.Status.String()))
	}
	if cur != nil {
		s.updateCluster(cur, q)
	}
	s.applyPendingChanges()
	s.emitPendingStructureEvents()
	s.emitPendingEvents()
}

// mutateAttribute adds one value to the batch of its endpoint and cluster,
// after it applied the batch of another one. A value read with the other
// fabric filter than the cache's is dropped. The report's version counts for
// a batch only when the read asked for the whole cluster; one that states none
// for it leaves the cluster's version unknown, where matter.js caches 0.
// #mutateAttribute, ClientStructure.ts:582-624 at 2fc8945be.
func (s *structure) mutateAttribute(a *AttributeData, sc scope, cur *batch, q *mutateContext) *batch {
	if s.cacheFabricFiltered() != sc.fabricFiltered {
		return cur
	}
	ep, cl := a.Path.Endpoint, a.Path.Cluster
	q.endpointsWithData[ep] = true
	if cur != nil && (cur.ep != ep || cur.cluster != cl) {
		s.updateCluster(cur, q)
		cur = nil
	}
	v := a.Value
	if cur == nil {
		cur = &batch{ep: ep, cluster: cl, values: map[datatype.AttributeID]*spec.Node{a.Path.Attribute: &v}}
		if sc.isWildcard(ep, cl) {
			cur.version, cur.unversioned = a.DataVersion, a.DataVersion == nil
		}
		return cur
	}
	cur.values[a.Path.Attribute] = &v
	return cur
}

// emitEvent delivers an event at once, or behind the report's changes when an
// observer could not make sense of it yet: the endpoint is not installed, its
// cluster has no shape, or this report touches the endpoint's data or
// structure. Once one event waits the later ones wait too, so none overtakes
// another. #emitEvent, ClientStructure.ts:626-651 at 2fc8945be. ep.clusters
// is read directly: the check has no side effect.
func (s *structure) emitEvent(e *EventData, q *mutateContext) {
	// Mirrors matter.js ClientStructure.ts:1834 at 2fc8945be: no emit unless
	// q.emitsEvents().
	if !q.emitsEvents {
		return
	}
	ep := s.endpoints[e.Path.Endpoint]
	var c *Cluster
	if ep != nil {
		c = ep.clusters[e.Path.Cluster]
	}
	if len(s.delayed) > 0 || ep == nil || !ep.installed || c == nil || c.current == nil ||
		q.endpointsWithData[e.Path.Endpoint] || s.pending.Has(ep) {
		s.delayed = append(s.delayed, *e)
		return
	}
	s.events = append(s.events, emission{kind: emitEvent, event: *e})
}

// preserveAbsentCluster calls off the deletion of a cluster the ServerList
// omits when the peer reports its attributes (#preserveAbsentCluster,
// ClientStructure.ts:678-688 at 2fc8945be).
func (s *structure) preserveAbsentCluster(ep *Endpoint, c *Cluster) {
	if !c.pendingDelete {
		return
	}
	s.log.Info("matter.controller.client.cluster_kept", slog.Int("endpoint", int(ep.number)), slog.Uint64("cluster", uint64(c.id)),
		slog.String("reason", "the ServerList omits the cluster, but its attributes are reported"))
	c.pendingDelete = false
}

// updateCluster applies one batch. The cluster's version is unknown after it
// when the interaction does not belong to the current, trusted epoch, or read
// the whole cluster and was told none; the values count all the same.
// #applyUpdates and #updateCluster, ClientStructure.ts:690-723 at 2fc8945be.
//
// The values of a read that a subscription report has overtaken are left out
// first, so that a stale AttributeList prunes nothing and rebuilds nothing;
// the batch's version would then stand for values the image does not hold,
// and the cluster keeps its own ([reportStamps]).
func (s *structure) updateCluster(b *batch, q *mutateContext) {
	if s.stamps.removedSince(&q.in, b.ep, b.cluster) {
		return
	}
	overtaken := s.stamps.leaveOutOvertaken(&q.in, b.ep, b.cluster, b.values)
	if len(b.values) == 0 && !s.holds(b.ep, b.cluster) {
		return // another read removed the cluster since: nothing to make it from
	}
	ep := s.endpointFor(b.ep)
	c := s.clusterFor(ep, b.cluster)
	q.clustersWithData[c] = true
	s.preserveAbsentCluster(ep, c)
	if s.pruneUnlistedAttributes(c, b.values, func(id datatype.AttributeID) bool {
		return s.stamps.overtook(&q.in, place{ep: b.ep, cluster: b.cluster, attribute: id})
	}) {
		overtaken = true
	}
	for id := range b.values {
		s.stamps.stamp(place{ep: b.ep, cluster: b.cluster, attribute: id})
	}
	s.invalidateOnDefinitionChange(c, b.values)
	switch {
	case q.in.epoch != s.epoch || !q.in.epoch.trusted || b.unversioned && !overtaken:
		s.saves = append(s.saves, c.cache.externalSetUnversioned(b.values)...)
	case overtaken:
		s.saves = append(s.saves, c.cache.externalSet(b.values, nil)...)
	default:
		s.saves = append(s.saves, c.cache.externalSet(b.values, b.version)...)
	}
	// Mirrors matter.js ClientStructure.ts:717-719 at 2fc8945be
	// (#updateCluster): the Descriptor lists the batch carries count as
	// reported before the cluster is synchronized.
	s.noteReportedLists(ep, c, func(id datatype.AttributeID) bool { v, ok := b.values[id]; return ok && v != nil })
	s.synchronizeCluster(ep, c, func(id datatype.AttributeID) bool { _, ok := b.values[id]; return ok }, q)
}

// authoritativeAttributeList is the AttributeList a value states, sorted, nil for an
// empty list or another value (ClientStructure.ts:109-116 at 2fc8945be).
func authoritativeAttributeList(v *spec.Node) []datatype.AttributeID {
	if v == nil {
		return nil
	}
	ids := idList[datatype.AttributeID](*v)
	if len(ids) == 0 {
		return nil
	}
	return ids
}

// invalidateOnDefinitionChange drops the cluster's shape when the batch
// brings another AttributeList, ClusterRevision, FeatureMap or
// AcceptedCommandList (ClientStructure.ts:768-795 at 2fc8945be).
func (s *structure) invalidateOnDefinitionChange(c *Cluster, values map[datatype.AttributeID]*spec.Node) {
	if c.current == nil {
		return
	}
	changed := false
	if attrs := authoritativeAttributeList(values[spec.AttrAttributeList]); attrs != nil && !slices.Equal(c.in.attributes, attrs) {
		changed = true
	}
	if v, ok := values[spec.AttrClusterRevision]; ok {
		same := v != nil && isUint(*v) && c.in.hasRevision && c.in.revision == v.El.Uint
		if v == nil && !c.in.hasRevision {
			same = true
		}
		changed = changed || !same
	}
	if v, ok := values[spec.AttrFeatureMap]; ok {
		same := v != nil && isUint(*v) && c.in.hasFeatures && uint64(c.in.featureMap) == v.El.Uint
		if v == nil && !c.in.hasFeatures {
			same = true
		}
		changed = changed || !same
	}
	if v := values[spec.AttrAcceptedCommandList]; v != nil && isList(*v) && !slices.Equal(c.in.commands, idList[datatype.CommandID](*v)) {
		changed = true
	}
	if changed {
		c.current = nil
	}
}

// pruneUnlistedAttributes deletes the stored values a reported AttributeList
// has no place for; global attributes and what the batch itself brings stay
// (ClientStructure.ts:804-843 at 2fc8945be). A value newer says is newer than
// the list stays too; kept tells that there was one.
func (s *structure) pruneUnlistedAttributes(c *Cluster, values map[datatype.AttributeID]*spec.Node, newer func(datatype.AttributeID) bool) (kept bool) {
	list := authoritativeAttributeList(values[spec.AttrAttributeList])
	if list == nil {
		return false
	}
	for id := range c.cache.values {
		if _, ok := values[id]; ok {
			continue
		}
		if _, listed := slices.BinarySearch(list, id); listed || isGlobal(id) {
			continue
		}
		if newer(id) {
			kept = true
			continue
		}
		values[id] = nil
	}
	return kept
}

// checkUnlistedSeedValues forgets the version of a cached cluster with values
// outside its cached AttributeList, so the next wildcard read brings the
// cluster whole and pruneUnlistedAttributes clears them.
// ClientStructure.ts:857-880 at 2fc8945be; its case for values stored under a
// name does not arise, since our store has ids alone.
func (s *structure) checkUnlistedSeedValues(c *Cluster) {
	v, ok := c.cache.values[spec.AttrAttributeList]
	if !ok {
		return
	}
	list := authoritativeAttributeList(&v)
	if list == nil {
		return
	}
	for id := range c.cache.values {
		if _, listed := slices.BinarySearch(list, id); !listed && !isGlobal(id) {
			c.cache.invalidateVersion()
			return
		}
	}
}

// synchronizeCluster gives the cluster its shape ([structure.shapeCluster]); a
// Descriptor's lists are read next (synchronizeDescriptor). brings tells which
// attributes the batch at hand has.
// #synchronizeCluster, ClientStructure.ts:890-985 at 2fc8945be.
func (s *structure) synchronizeCluster(ep *Endpoint, c *Cluster, brings func(datatype.AttributeID) bool, q *mutateContext) {
	s.shapeCluster(ep, c)
	if c.id == descriptor.ClusterID {
		s.synchronizeDescriptor(ep, c.cache.values, brings, q)
	}
}

// shapeCluster gives the cluster a shape once it lists an attribute or a
// command. On an installed endpoint the shape waits for the structural apply,
// as a rebuild where the endpoint exposes the cluster already and as an
// install where it does not; on any other it takes effect here. A cluster a
// report comes back to after its first shape is shaped once more, when the
// report is in ([structure.shapeAgain]), not with every batch of it.
func (s *structure) shapeCluster(ep *Endpoint, c *Cluster) {
	if c.current == nil {
		if s.shaped[c] {
			s.shapeLast[c] = ep
			return
		}
		c.readInput()
		if c.buildable() {
			if s.shaped != nil {
				s.shaped[c] = true
			}
			sh := c.analyse()
			if ep.installed {
				c.pending = sh
				s.preserveAbsentCluster(ep, c)
				if c.injected != nil {
					s.schedule(ep, "rebuild")
				} else {
					s.schedule(ep, "install")
				}
			} else {
				c.current, c.injected = sh, sh
			}
		}
	}
}

// shapeAgain shapes the clusters whose definition changed after the report
// applied last had shaped them, and ends that report.
func (s *structure) shapeAgain() {
	last := s.shapeLast
	s.shaped, s.shapeLast = nil, nil
	for c, ep := range last {
		s.shapeCluster(ep, c)
	}
}

// noteReportedLists marks the DeviceTypeList and the PartsList reported
// for ep when carries says a Descriptor value holds them. Mirrors
// matter.js packages/node/src/node/client/ClientStructure.ts:987-1003 at
// 2fc8945be (#noteReportedLists): the Descriptor behavior's state reads an
// unreported mandatory list as empty, so whether the peer reported one is
// kept apart.
func (s *structure) noteReportedLists(ep *Endpoint, c *Cluster, carries func(id datatype.AttributeID) bool) {
	if c.id != descriptor.ClusterID {
		return
	}
	for _, id := range []datatype.AttributeID{descriptor.AttrDeviceTypeList, descriptor.AttrPartsList} {
		if !carries(id) {
			continue
		}
		if s.reportedLists[ep] == nil {
			s.reportedLists[ep] = map[uint32]bool{}
		}
		if !s.reportedLists[ep][uint32(id)] {
			s.reportedLists[ep][uint32(id)] = true
			s.unsettled = true
		}
	}
}

// synchronizeDescriptor reads the Descriptor's lists, all of them with the
// first batch an interaction has for it and then the ones a batch brings: to
// read an unchanged list a second time in one interaction changes nothing.
// ClientStructure.ts:1005-1120, #synchronizeDescriptor at 2fc8945be.
func (s *structure) synchronizeDescriptor(ep *Endpoint, values map[datatype.AttributeID]spec.Node, brings func(datatype.AttributeID) bool, q *mutateContext) {
	exposed, again := q.exposed[ep]
	if !again {
		for _, c := range ep.clusters {
			if c.injected != nil {
				exposed = append(exposed, c)
			}
		}
		q.exposed[ep] = exposed
	}
	list := func(id datatype.AttributeID) (spec.Node, bool) {
		v, ok := values[id]
		return v, ok && isList(v) && (!again || brings(id))
	}
	if v, ok := list(descriptor.AttrDeviceTypeList); ok {
		s.synchronizeDeviceTypes(ep, deviceTypeEntries(v))
	}
	if v, ok := list(descriptor.AttrServerList); ok {
		s.synchronizeServerList(ep, v, q)
	}
	if v, ok := list(descriptor.AttrPartsList); ok {
		s.synchronizePartsList(ep, v)
	}
}

// deviceTypeEntries are a DeviceTypeList's entries with a numeric device
// type.
func deviceTypeEntries(v spec.Node) []descriptor.DeviceTypeStruct {
	var out []descriptor.DeviceTypeStruct
	for _, e := range v.Children {
		dt, err := spec.DecodeStruct[descriptor.DeviceTypeStruct](e)
		if err != nil {
			continue
		}
		out = append(out, dt)
	}
	return out
}

// isApplication is DeviceClassification.isApplication: not a utility —
// "utility" or "node" (model/src/common/DeviceClassification.ts:52-65).
func isApplication(classification schema.DeviceClass) bool {
	return classification != schema.DeviceClassUtility && classification != schema.DeviceClassNode
}

// synchronizeDeviceTypes gives the endpoint its type and revision from the
// entries of its DeviceTypeList (#synchronizeDescriptor,
// ClientStructure.ts:1012-1061 at 2fc8945be).
func (s *structure) synchronizeDeviceTypes(ep *Endpoint, entries []descriptor.DeviceTypeStruct) {
	s.noteComposition(ep, entries)
	// Mirrors matter.js ClientStructure.ts:1017-1020 at 2fc8945be
	// (#synchronizeDescriptor): the root's list is checked only once the
	// peer has reported it.
	if ep.number == 0 && s.reportedLists[ep][uint32(descriptor.AttrDeviceTypeList)] {
		s.checkRootDeviceTypes(entries)
	}
	for _, dt := range entries {
		def, known := s.version.DeviceTypeDefinitionOf(dt.DeviceType)
		isApp := known && isApplication(def.Classification)
		// The root keeps its type and takes the revision of the first entry.
		if ep.number == 0 && ep.deviceType != rootNodeDeviceType {
			ep.deviceRevision, ep.hasRevision = dt.Revision, true
			break
		}
		// Only an application device type replaces one found before.
		if ep.deviceType != UnknownDeviceType && !isApp {
			continue
		}
		ep.deviceType, ep.deviceRevision, ep.hasRevision = dt.DeviceType, dt.Revision, true
		ep.classification, ep.name = schema.DeviceClassSimple, fmt.Sprintf("Unknown#%04x", dt.DeviceType)
		if known {
			ep.classification, ep.name = def.Classification, def.Name
		}
		if isApp {
			break
		}
	}
}

// noteComposition records how the endpoint composes its PartsList: known
// once any entry names a device type, full-family when any of them is; a
// device type the schema does not know counts as a tree. Mirrors matter.js
// ClientStructure.ts:1690-1711 at 2fc8945be (#noteComposition); it is read
// through [structure.compositionOf].
func (s *structure) noteComposition(ep *Endpoint, entries []descriptor.DeviceTypeStruct) {
	if len(entries) == 0 {
		return
	}
	comp := schema.CompositionTree
	for _, dt := range entries {
		if def, ok := s.version.DeviceTypeDefinitionOf(dt.DeviceType); ok && def.Composition == schema.CompositionFullFamily {
			comp = schema.CompositionFullFamily
		}
	}
	if before, ok := s.composition[ep]; !ok || before != comp {
		s.composition[ep] = comp
		s.unsettled = true
	}
}

// synchronizeServerList adds the clusters the ServerList names and marks for
// deletion the exposed ones it omits — not one with a shape waiting or with
// data in this interaction. ClientStructure.ts:1065-1097, anyPendingDelete at 2fc8945be. Within
// one interaction a cluster it omits is judged for good: it is marked, or has
// a shape or data already. So only the ones it names are left to a later
// ServerList of the same interaction.
func (s *structure) synchronizeServerList(ep *Endpoint, v spec.Node, q *mutateContext) {
	listed := make(map[*Cluster]bool, len(v.Children))
	for _, e := range v.Children {
		if !isUint(e) || e.El.Uint > 0xFFFF_FFFF {
			continue
		}
		listed[s.clusterFor(ep, datatype.ClusterID(e.El.Uint))] = true
	}
	anyDelete := false
	var left []*Cluster
	for _, c := range q.exposed[ep] {
		switch {
		case listed[c]:
			left = append(left, c)
		case c.pending == nil && !q.clustersWithData[c]:
			c.pendingDelete = true
			anyDelete = true
		}
	}
	q.exposed[ep] = left
	if anyDelete {
		s.schedule(ep, "rebuild")
	}
}

// synchronizePartsList notes the parts the list names, each with an endpoint
// of its own to fill, and leaves the question whose they are to
// [structure.placeParts]. Numbers that name no endpoint (above 0xFFFE) and
// the root are left out. ClientStructure.ts:1099-1119 at 2fc8945be.
func (s *structure) synchronizePartsList(ep *Endpoint, v spec.Node) {
	named := &partsList{has: map[datatype.EndpointNumber]bool{}}
	for _, e := range v.Children {
		if !isUint(e) || e.El.Uint == 0 || e.El.Uint > 0xFFFE {
			continue
		}
		partNo := datatype.EndpointNumber(e.El.Uint)
		if named.has[partNo] {
			continue
		}
		named.has[partNo] = true
		named.order = append(named.order, partNo)
		s.endpointFor(partNo)
	}
	if before := s.partsListOf(ep); before != nil && slices.Equal(before.order, named.order) {
		return
	}
	s.partsLists.Set(ep, named)
	s.unsettled = true
}

// partsListOf is ep's current PartsList, nil while it has reported none.
func (s *structure) partsListOf(ep *Endpoint) *partsList {
	named, _ := s.partsLists.Get(ep)
	return named
}

// heldEndpoints are the endpoints on the node below another one: how many, and
// the first of them for a log line.
type heldEndpoints struct {
	count int
	first []datatype.EndpointNumber
}

// maxHeldLogged is how many endpoints below one that is kept its log line
// names. The module's own.
const maxHeldLogged = 16

func (h *heldEndpoints) add(count int, numbers ...datatype.EndpointNumber) {
	h.count += count
	h.first = append(h.first, numbers[:min(len(numbers), maxHeldLogged-len(h.first))]...)
}

// heldBelow is what of current is installed below ep. known keeps the answers
// of one walk, so each endpoint is visited once however many are asked for,
// and the walk does not rely on the tree being acyclic.
func (s *structure) heldBelow(ep *Endpoint, current map[datatype.EndpointNumber]bool, known map[*Endpoint]*heldEndpoints) *heldEndpoints {
	if h := known[ep]; h != nil {
		return h
	}
	known[ep] = &heldEndpoints{} // while the walk is below it
	h := &heldEndpoints{}
	for _, part := range ep.partsLocked() {
		s.settleSteps++
		if current[part.number] {
			h.add(1, part.number)
		}
		below := s.heldBelow(part, current, known)
		h.add(below.count, below.first...)
	}
	known[ep] = h
	return h
}

// endpointFor is the endpoint of that number, made when there is none.
// #endpointFor, ClientStructure.ts:1122-1148 at 2fc8945be.
func (s *structure) endpointFor(number datatype.EndpointNumber) *Endpoint {
	if ep := s.endpoints[number]; ep != nil {
		return ep
	}
	ep := newEndpoint(s.mu, s.version, number)
	s.endpoints[number] = ep
	s.bytes += imageEndpointBytes
	s.unsettled = true
	return ep
}

// clusterFor is the endpoint's cluster, made when there is none. #clusterFor,
// ClientStructure.ts:1150-1168 at 2fc8945be.
func (s *structure) clusterFor(ep *Endpoint, id datatype.ClusterID) *Cluster {
	if c := ep.clusters[id]; c != nil {
		return c
	}
	c := newCluster(s.mu, s.version, id, newCache(s.p, ep.number, id, nil, nil))
	ep.clusters[id] = c
	if s.endpoints[ep.number] == ep {
		s.bytes += imageClusterBytes
		s.attachCache(ep, c)
	}
	return c
}

// holds: the image has the cluster.
func (s *structure) holds(ep datatype.EndpointNumber, id datatype.ClusterID) bool {
	e := s.endpoints[ep]
	return e != nil && e.clusters[id] != nil
}

// attachCache counts c's cache in the image's running total while ep is
// the structure's endpoint of its number; its values' changes follow.
func (s *structure) attachCache(ep *Endpoint, c *Cluster) {
	if s.endpoints[ep.number] != ep || c.cache.total != nil {
		return
	}
	c.cache.total = &s.bytes
	s.bytes += c.cache.bytes
}

// detachCache takes c's cache out of the image's running total.
func (s *structure) detachCache(c *Cluster) {
	if c.cache.total != &s.bytes {
		return
	}
	s.bytes -= c.cache.bytes
	c.cache.total = nil
}

// ownerOf is the endpoint ep hangs from or is about to; nil for the root
// (ClientStructure.ts:1222-1236 at 2fc8945be).
func (s *structure) ownerOf(ep *Endpoint) *Endpoint {
	if ep.pendingOwner != nil {
		return ep.pendingOwner
	}
	if ep.number == 0 {
		return nil
	}
	return ep.owner
}

// eraseBelow removes an endpoint that left the peer, and what it holds
// (ClientStructure.ts:1241-1266 at 2fc8945be, Endpoint.delete closing its
// parts): its PartsList, composition, reported lists and kept mark go with
// it (:1250-1253, #erase). Each endpoint is erased once: the walk does not rely on the
// tree being acyclic. ep's owner still names it until
// [Endpoint.dropErasedParts].
func (s *structure) eraseBelow(ep *Endpoint) {
	if ep.destroyed {
		return
	}
	ep.destroyed = true
	for _, part := range ep.partsLocked() {
		s.eraseBelow(part)
	}
	ep.children = nil
	s.unsettled = true
	if s.endpoints[ep.number] == ep {
		delete(s.endpoints, ep.number)
		s.bytes -= imageEndpointBytes + len(ep.clusters)*imageClusterBytes
		s.stamps.stamp(place{ep: ep.number, extent: extentEndpoint})
		for _, c := range ep.clusters {
			s.detachCache(c)
		}
	}
	s.partsLists.Delete(ep)
	delete(s.composition, ep)
	delete(s.reportedLists, ep)
	delete(s.keptOffTheNode, uint16(ep.number))
	s.log.Debug("matter.controller.client.endpoint_removed", slog.Int("endpoint", int(ep.number)))
	ep.installed = false
	for _, c := range ep.clusters {
		c.cache.discard()
	}
	s.p.eraseEndpoint(ep.number)
}

// rebuild applies what waits on the clusters of an installed endpoint: a
// deletion takes the cluster out of the image and the store, a new shape
// takes its place. ClientStructure.ts:1276-1327 at 2fc8945be.
func (s *structure) rebuild(ep *Endpoint) {
	for _, id := range slices.Sorted(maps.Keys(ep.clusters)) {
		c := ep.clusters[id]
		if c.pendingDelete {
			delete(ep.clusters, id)
			if s.endpoints[ep.number] == ep {
				s.stamps.stamp(place{ep: ep.number, cluster: id, extent: extentCluster})
				s.bytes -= imageClusterBytes
				s.detachCache(c)
			}
			if c.current == nil {
				continue
			}
			c.cache.erase()
			s.events = append(s.events, emission{kind: emitClusterDeleted, ep: ep, c: c})
			continue
		}
		if c.pending == nil {
			continue
		}
		kind := emitClusterInstalled
		if c.injected != nil {
			kind = emitClusterReplaced
		}
		c.injected, c.current, c.pending = c.pending, c.pending, nil
		s.events = append(s.events, emission{kind: kind, ep: ep, c: c})
	}
}

// install hangs the endpoint below the owner it was given and exposes its
// waiting clusters. A new endpoint's clusters are told with it, a later one
// by itself. ClientStructure.ts:1332-1368 at 2fc8945be.
func (s *structure) install(ep *Endpoint) {
	owner := ep.pendingOwner
	if owner != nil {
		ep.owner, ep.pendingOwner, ep.installed = owner, nil, true
		owner.children = append(owner.children, ep)
		s.events = append(s.events, emission{kind: emitEndpointInstalled, ep: ep})
	}
	for _, id := range slices.Sorted(maps.Keys(ep.clusters)) {
		c := ep.clusters[id]
		if c.pending == nil || c.injected != nil {
			continue
		}
		c.injected, c.current, c.pending = c.pending, c.pending, nil
		if owner == nil {
			s.events = append(s.events, emission{kind: emitClusterInstalled, ep: ep, c: c})
		}
	}
}

// applyPendingChanges settles the tree and then carries out the queued
// changes, one endpoint after the other: erased, or rebuilt and installed.
// #applyPendingChanges, ClientStructure.ts:1374-1400 at 2fc8945be.
func (s *structure) applyPendingChanges() {
	s.shapeAgain()
	s.settle()
	// The owners an erase took a part from, their children to be told anew.
	bereft := map[*Endpoint]bool{}
	for {
		ep, ch, ok := s.pending.First()
		if !ok {
			break
		}
		s.pending.Delete(ep)
		if ch.erase {
			s.eraseBelow(ep)
			if ep.owner != nil {
				bereft[ep.owner] = true
			}
			continue
		}
		if ch.rebuild {
			s.rebuild(ep)
		}
		if ch.install {
			s.install(ep)
		}
	}
	for owner := range bereft {
		owner.dropErasedParts()
	}
}

// settle looks up the endpoints on the node, queues the erase of the ones that
// are gone and places the parts last (ClientStructure.ts:1375-1383, #applyPendingChanges at
// 2fc8945be). All of it follows from the PartsLists, the compositions and the
// endpoints there are: when none of them changed since the last time there is
// nothing to do.
func (s *structure) settle() {
	s.settleSteps = 0
	if !s.unsettled {
		return
	}
	s.unsettled = false
	previous := s.onTheNode
	current := s.findEndpointsOnTheNode()
	s.onTheNode = current
	s.checkRootPartsList()
	if previous != nil && current != nil {
		s.eraseEndpointsOffTheNode(previous, current)
	}
	s.placeParts()
}

// placeParts queues the install of every part whose owner can be told
// ([partPlacement]). It works on the lists alone, so what stays open is asked anew
// when they change. An owner has to be placed itself, and a part that has a
// place never moves. A second claimant is logged. #placeParts,
// ClientStructure.ts:1412-1460 at 2fc8945be.
func (s *structure) placeParts() {
	p := newPartPlacement(s)
	p.place()
	s.settleSteps += p.steps
}

// isPlaced: ep has its place in the tree, or one waiting for it; the root
// always has (ClientStructure.ts:1466-1468 at 2fc8945be).
func (s *structure) isPlaced(ep *Endpoint) bool { return ep.number == 0 || s.ownerOf(ep) != nil }

// isOnTheNode is #isOnTheNode (ClientStructure.ts:1474-1477 at 2fc8945be).
func (s *structure) isOnTheNode(ep *Endpoint) bool { return s.isNumberOnTheNode(ep.number) }

// isNumberOnTheNode asks onTheNode, and says yes for the root and for any
// number before the root listed its parts (ClientStructure.ts:1479-1485 at
// 2fc8945be).
func (s *structure) isNumberOnTheNode(number datatype.EndpointNumber) bool {
	return number == 0 || s.onTheNode == nil || s.onTheNode[number]
}

// findEndpointsOnTheNode follows the PartsLists from the root's down. A
// number counts when the root lists it, or when an endpoint that counts lists
// it and its Descriptor has been heard from. nil means that the root has said
// nothing yet. ClientStructure.ts:1495-1515 at 2fc8945be.
func (s *structure) findEndpointsOnTheNode() map[datatype.EndpointNumber]bool {
	rootParts := s.rootPartsList()
	if rootParts == nil {
		return nil
	}
	found := make(map[datatype.EndpointNumber]bool, len(rootParts.order))
	pending := slices.Clone(rootParts.order)
	for _, no := range pending {
		found[no] = true
	}
	for len(pending) > 0 {
		no := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		ep := s.endpoints[no]
		if ep == nil || !s.partsLists.Has(ep) {
			continue
		}
		s.settleSteps += len(s.partsListOf(ep).order)
		for _, part := range s.partsListOf(ep).order {
			if found[part] || !s.hasReportedDescriptorList(part) {
				continue
			}
			found[part] = true
			pending = append(pending, part)
		}
	}
	return found
}

// hasReportedDescriptorList: the peer reported the endpoint's
// DeviceTypeList or PartsList (#hasReportedDescriptorList,
// ClientStructure.ts:1517-1519 at 2fc8945be).
func (s *structure) hasReportedDescriptorList(number datatype.EndpointNumber) bool {
	ep := s.endpoints[number]
	return ep != nil && len(s.reportedLists[ep]) > 0
}

// rootPartsList is the root's PartsList, nil while it has not reported one
// (ClientStructure.ts:1521-1524 at 2fc8945be).
func (s *structure) rootPartsList() *partsList {
	root := s.endpoints[0]
	if root == nil {
		return nil
	}
	return s.partsListOf(root)
}

// eraseEndpointsOffTheNode queues the erase of the endpoints that were on the
// node at the last apply and are not now. One with a listed endpoint below it
// has to wait, since the erase would take that one along: it is logged, the
// first time as a warning, and asked again with each apply.
// ClientStructure.ts:1533-1566, #eraseEndpointsOffTheNode at 2fc8945be; what is below the endpoints is
// looked up in one walk for all of them.
func (s *structure) eraseEndpointsOffTheNode(previous, current map[datatype.EndpointNumber]bool) {
	candidates := maps.Clone(previous)
	for no := range s.keptOffTheNode {
		candidates[datatype.EndpointNumber(no)] = true
	}
	below := map[*Endpoint]*heldEndpoints{}
	for _, no := range slices.Sorted(maps.Keys(candidates)) {
		ep := s.endpoints[no]
		if current[no] || ep == nil || !s.isPlaced(ep) {
			delete(s.keptOffTheNode, uint16(no))
			continue
		}
		held := s.heldBelow(ep, current, below)
		if held.count == 0 {
			delete(s.keptOffTheNode, uint16(no))
			s.schedule(ep, "erase")
			continue
		}
		attrs := []any{
			slog.Int("endpoint", int(no)), slog.Any("holds", held.first), slog.Int("count", held.count),
			slog.String("reason", "no PartsList names it now, but endpoints below it are named"),
		}
		if s.keptOffTheNode[uint16(no)] {
			s.log.Debug("matter.controller.client.endpoint_kept", attrs...)
			continue
		}
		s.log.Warn("matter.controller.client.endpoint_kept", attrs...)
		s.keptOffTheNode[uint16(no)] = true
	}
}

// checkRootPartsList warns, once per node and start, of endpoints that count
// as the node's though the root leaves them out (ClientStructure.ts:1569-1585
// at 2fc8945be).
func (s *structure) checkRootPartsList() {
	rootParts := s.rootPartsList()
	if s.warnedIncompleteRootPartsList || rootParts == nil || s.onTheNode == nil {
		return
	}
	var unnamed []datatype.EndpointNumber
	for no := range s.onTheNode {
		if !rootParts.has[no] {
			unnamed = append(unnamed, no)
		}
	}
	if len(unnamed) == 0 {
		return
	}
	slices.Sort(unnamed)
	s.warnedIncompleteRootPartsList = true
	s.log.Warn("matter.controller.client.root_parts_list_incomplete", slog.Any("endpoints", unnamed),
		slog.String("reason", "the root's PartsList has to be complete; these are taken from the lists of other endpoints"))
}

// compositionOf tells whether ep lists its children or all its descendants;
// false until its device types say so. The root's list is always of the
// second kind. ClientStructure.ts:1719-1724 at 2fc8945be.
func (s *structure) compositionOf(ep *Endpoint) (schema.Composition, bool) {
	if ep.number == 0 {
		return schema.CompositionFullFamily, true
	}
	c, ok := s.composition[ep]
	return c, ok
}

// checkRootDeviceTypes warns, once per node and start, of a root with an
// empty DeviceTypeList. The tree is built all the same
// ([structure.compositionOf]). ClientStructure.ts:1735-1744 at 2fc8945be.
func (s *structure) checkRootDeviceTypes(entries []descriptor.DeviceTypeStruct) {
	if s.warnedRootWithoutDeviceType || len(entries) > 0 {
		return
	}
	s.warnedRootWithoutDeviceType = true
	s.log.Warn("matter.controller.client.root_without_device_type",
		slog.String("reason", "a root has at least one device type; its PartsList is taken as complete all the same"))
}

// schedule queues a structural change (ClientStructure.ts:1749-1756 at
// 2fc8945be).
func (s *structure) schedule(ep *Endpoint, kind string) {
	ch, ok := s.pending.Get(ep)
	if !ok {
		ch = &pendingChange{}
		s.pending.Set(ep, ch)
	}
	switch kind {
	case "erase":
		ch.erase = true
	case "install":
		ch.install = true
	case "rebuild":
		ch.rebuild = true
	}
}

// emitPendingStructureEvents ends the structure events with Changed; they
// were queued as the changes applied (ClientStructure.ts:1764-1831 at
// 2fc8945be).
func (s *structure) emitPendingStructureEvents() {
	s.events = append(s.events, emission{kind: emitChanged})
}

// emitPendingEvents delivers the events emitEvent held back
// (ClientStructure.ts:506-512 at 2fc8945be).
func (s *structure) emitPendingEvents() {
	for i := range s.delayed {
		s.events = append(s.events, emission{kind: emitEvent, event: s.delayed[i]})
	}
	s.delayed = nil
}
