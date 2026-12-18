// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package endpoint

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// clusterDataVersion returns the current DataVersion for srv by
// type-asserting to [contract.ClusterDataVersion]. Falls back
// to 0 when the cluster does not implement the capability.
func clusterDataVersion(srv contract.ClusterServer) datatype.DataVersion {
	if dv, ok := srv.(contract.ClusterDataVersion); ok {
		return dv.MatterDataVersion()
	}
	return 0
}

// ownDataVersion returns srv's own version tracker when it is the one the
// dispatcher reports for srv on ep: a root or Aggregator server is a
// persistent instance, so a tracker it keeps itself
// ([contract.ClusterDataVersion]) is authoritative. Bridged endpoints
// materialise their cluster servers fresh on every dispatch
// ([ClusterServers]) — an instance-embedded tracker would report a new
// random initial version on every read — so their servers' own trackers
// are never consulted.
func ownDataVersion(ep *Endpoint, srv contract.ClusterServer) (contract.ClusterDataVersion, bool) {
	if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
		return nil, false
	}
	dv, ok := srv.(contract.ClusterDataVersion)
	return dv, ok
}

// clusterDataVersionFor resolves the DataVersion for srv on ep: the
// server's own tracker where [ownDataVersion] names one, the tracker the
// persistent [Endpoint] keeps for the cluster otherwise — every cluster
// instance has a version, the root's and the Aggregator's included
// (review II, decision 46). Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:597 (every
// Datasource samples a version once per lifetime). ok is false only
// without an endpoint to keep one.
func clusterDataVersionFor(ep *Endpoint, srv contract.ClusterServer) (version datatype.DataVersion, ok bool) {
	if own, has := ownDataVersion(ep, srv); has {
		return own.MatterDataVersion(), true
	}
	if ep == nil {
		return 0, false
	}
	return ep.ClusterDataVersion(srv.MatterDescribe().ID), true
}

// TopologyDispatcher bridges the assembled [Topology] to the
// Interaction-Model [im.Dispatcher] surface. Each Read / Write /
// Invoke call resolves the addressed endpoint via the topology, then
// the cluster server via [ClusterServers], then the attribute /
// command on the server.
//
// Concurrency: TopologyDispatcher is safe for concurrent calls from
// multiple IM workers. The underlying Topology is treated as
// immutable for the dispatcher's lifetime — when the model changes,
// the bridge constructs a fresh Topology via [Assembler.Assemble]
// and swaps the dispatcher's reference.
type TopologyDispatcher struct {
	topology *Topology
	// acl and aux are the access-control sources [TopologyDispatcher.CheckACL]
	// reads, nil for none. A running bridge replaces them on the live
	// dispatcher (Bridge.AttachACLLister, Bridge.AttachAuxiliaryACL) while
	// requests are checked, hence the atomics; the boxes keep an
	// interface value behind one pointer.
	acl atomic.Pointer[ACLLister]
	aux atomic.Pointer[AuxiliaryACLLister]
	// respWriter puts a response on the wire as the bridge does
	// ([TopologyDispatcher.SetResponseWriter]); nil for none.
	respWriter atomic.Pointer[im.CommandFieldsWriter]
	// tracer is the tracing port of the cluster spans
	// ([TopologyDispatcher.SetTracer]); nil for none.
	tracer atomic.Pointer[tracing.Port]
	// timedWrite reports an attribute with the timed access quality; nil
	// is [schema.IsTimedWrite]. A test sets it: no attribute of the
	// snapshot at the pin carries the quality. A pointer keeps the
	// dispatcher comparable.
	timedWrite *timedWriteTable
	// base is the dispatcher a request view was made from
	// ([TopologyDispatcher.ForRequest]): its access-control sources and
	// response writer are the ones the view reads and sets. nil on a
	// dispatcher that is no view.
	base *TopologyDispatcher
	// surfaces holds the request's materialisations, one per endpoint;
	// nil on a dispatcher that is no view, which materialises per call.
	surfaces *surfaceCache
}

// surfaceCache is one request's cluster-server sets, by endpoint.
type surfaceCache struct {
	mu   sync.Mutex
	byEp map[*Endpoint][]contract.ClusterServer
}

// ForRequest returns a view of d for one request: it dispatches as d
// does — the same topology, the same access-control sources and response
// writer, read live — and materialises each endpoint's cluster servers
// once ([ClusterServers]), so the access-control verdict, the privilege
// checks and the answer of the request come from the same instances, and
// no materialisation outlives the request (review E17, finding 138). The
// view is dropped with the request; it holds the surfaces it served until
// then. A view of a view is a fresh view of the same dispatcher.
func (d *TopologyDispatcher) ForRequest() *TopologyDispatcher {
	if d == nil {
		return nil
	}
	base := d
	if d.base != nil {
		base = d.base
	}
	return &TopologyDispatcher{topology: d.topology, timedWrite: d.timedWrite, base: base, surfaces: &surfaceCache{}}
}

// servers returns ep's cluster servers: on a request view the request's
// one materialisation of them, otherwise a fresh [ClusterServers].
func (d *TopologyDispatcher) servers(ep *Endpoint) []contract.ClusterServer {
	if d == nil || d.surfaces == nil || ep == nil {
		return ClusterServers(ep)
	}
	c := d.surfaces
	c.mu.Lock()
	defer c.mu.Unlock()
	if srv, ok := c.byEp[ep]; ok {
		return srv
	}
	if c.byEp == nil {
		c.byEp = map[*Endpoint][]contract.ClusterServer{}
	}
	srv := slices.Clip(ClusterServers(ep))
	c.byEp[ep] = srv
	return srv
}

// timedWriteTable is a stand-in for the schema's timed-write table.
type timedWriteTable struct {
	isTimed func(clusterID datatype.ClusterID, attributeID datatype.AttributeID) bool
}

// isTimedWrite is [TopologyDispatcher.timedWrite] or the schema's table.
func (d *TopologyDispatcher) isTimedWrite(clusterID datatype.ClusterID, attributeID datatype.AttributeID) bool {
	if d.timedWrite != nil {
		return d.timedWrite.isTimed(clusterID, attributeID)
	}
	return schema.IsTimedWrite(clusterID, attributeID)
}

// AuxiliaryACLLister supplies the auxiliary access control entries of the
// AccessControl cluster's Auxiliary (AUX) feature: entries a cluster
// synthesises rather than a controller writes — today the Groupcast
// cluster's Operate grants for the listener endpoints of a group with
// HasAuxiliaryAcl. *groups.Manager satisfies it.
type AuxiliaryACLLister interface {
	AuxiliaryACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error)
}

// ACLLister is the subset of the Matter ACL store [TopologyDispatcher.CheckACL]
// consults. The node facade wires the stored ACL through core.StoredACL.
// Leaving it nil does NOT disable enforcement — [TopologyDispatcher.CheckACL]
// then denies every operational request; a setup that deliberately runs
// without stored entries wires [UnenforcedACL] instead.
type ACLLister interface {
	ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error)
}

// UnenforcedACL is an [ACLLister] that grants every operational request on
// every fabric.
//
// It exists so that running without stored AccessControl entries is a
// decision written down in one greppable place. The alternative — treating a
// missing lister as "enforcement off" — made the whole gate depend on a
// single wiring line whose removal no test could observe: the capability kept
// passing its own tests, the pin that watched the wiring only looked for the
// method name in the source, and every ACL entry a controller had written was
// silently unenforced on operational reads, writes and invokes.
//
// Production never wires this. Tests and local development do, where the
// alternative is that no request at all is answered.
type UnenforcedACL struct{}

// ListACL returns one wildcard CASE entry at Administer privilege: no
// subject restriction, no target restriction, every fabric.
func (UnenforcedACL) ListACL(context.Context, datatype.FabricIndex) ([]contract.ACLEntry, error) {
	return []contract.ACLEntry{{Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}, nil
}

// NewTopologyDispatcher wraps t. Returns nil when t is nil so the
// caller can short-circuit before dispatching.
func NewTopologyDispatcher(t *Topology) *TopologyDispatcher {
	if t == nil {
		return nil
	}
	return &TopologyDispatcher{topology: t}
}

// SetACLLister wires the ACL source that [TopologyDispatcher.CheckACL]
// enforces against (see Bridge.AttachACLLister).
//
// Passing nil leaves the gate closed rather than open: every operational
// (CASE) request is denied until a source is wired. Pass [UnenforcedACL] to
// run without stored entries on purpose. Safe while requests are being
// checked: the next CheckACL reads l.
func (d *TopologyDispatcher) SetACLLister(l ACLLister) {
	if d == nil {
		return
	}
	if d.base != nil {
		d.base.SetACLLister(l)
		return
	}
	if l == nil {
		d.acl.Store(nil)
		return
	}
	d.acl.Store(&l)
}

// aclLister is the ACL source, nil when none is wired.
func (d *TopologyDispatcher) aclLister() ACLLister {
	if d == nil {
		return nil
	}
	if d.base != nil {
		return d.base.aclLister()
	}
	if p := d.acl.Load(); p != nil {
		return *p
	}
	return nil
}

// auxLister is the auxiliary ACL source, nil when none is wired.
func (d *TopologyDispatcher) auxLister() AuxiliaryACLLister {
	if d == nil {
		return nil
	}
	if d.base != nil {
		return d.base.auxLister()
	}
	if p := d.aux.Load(); p != nil {
		return *p
	}
	return nil
}

// SetAuxiliaryACL wires the auxiliary access control entries
// [TopologyDispatcher.CheckACL] evaluates next to the stored ones (see
// Bridge.AttachAuxiliaryACL), and with them the Auxiliary feature's rule
// that a Group entry without targets no longer reaches endpoint 0. nil
// turns the feature off. Mirrors matter.js AccessControlServer
// #applyFabricAcl, which installs `[...realAcl, ...#auxiliaryAclFor(fabric)]`
// and sets FabricAccessControl.auxiliaryFeatureEnabled. Safe while
// requests are being checked, as [TopologyDispatcher.SetACLLister].
func (d *TopologyDispatcher) SetAuxiliaryACL(l AuxiliaryACLLister) {
	if d == nil {
		return
	}
	if d.base != nil {
		d.base.SetAuxiliaryACL(l)
		return
	}
	if l == nil {
		d.aux.Store(nil)
		return
	}
	d.aux.Store(&l)
}

// SetResponseWriter wires the encoder that puts a command's response on
// the wire (the bridge's: Bridge sets its response writer on every
// dispatcher it assembles). With it, the response check after the server
// ([specserver.CheckResponseAsWritten]) judges a response in a hand-written form
// — a cluster/core server's own response type — as write writes it: a
// field the definition makes mandatory that the written response lacks
// is FAILURE. Without one (nil, or a host that runs its own dispatcher
// without setting it) such a response is not judged; the definition's own
// generated responses and an absent response are judged either way. Safe
// while requests are being dispatched.
func (d *TopologyDispatcher) SetResponseWriter(write im.CommandFieldsWriter) {
	if d == nil {
		return
	}
	if d.base != nil {
		d.base.SetResponseWriter(write)
		return
	}
	if write == nil {
		d.respWriter.Store(nil)
		return
	}
	d.respWriter.Store(&write)
}

// responseWriter is the wired response writer, nil when none is.
func (d *TopologyDispatcher) responseWriter() im.CommandFieldsWriter {
	if d == nil {
		return nil
	}
	if d.base != nil {
		return d.base.responseWriter()
	}
	if p := d.respWriter.Load(); p != nil {
		return *p
	}
	return nil
}

// Compile-time assertion: TopologyDispatcher is an im.GroupDispatcher —
// an im.Dispatcher with every check it carries, and the group write and
// invoke — and implements each capability im leaves optional.
var (
	_ im.GroupDispatcher  = (*TopologyDispatcher)(nil)
	_ im.EndpointExpander = (*TopologyDispatcher)(nil)
	_ im.CommandTargeter  = (*TopologyDispatcher)(nil)
	_ im.EventPathChecker = (*TopologyDispatcher)(nil)
)

// Read implements [im.Dispatcher]. Wildcards expand as follows:
//
//   - HasEndpoint=false  → iterate every endpoint in the topology.
//   - HasCluster=false   → iterate every cluster server on the endpoint.
//   - HasAttribute=false → the global attributes GeneratedCommandList,
//     AcceptedCommandList, AttributeList, FeatureMap and
//     ClusterRevision (EventList left out, see attributesFor) PLUS
//     every attribute the cluster server advertises via the
//     [contract.ClusterDescription] optional interface. A cluster
//     server that does not implement that interface contributes its
//     reportable attributes ([contract.ClusterServer.the description's Reportable])
//     instead.
//
// Concrete (non-wildcard) reads return exactly one ReadResult.
//
// A status answers a fully concrete request path only (review II,
// R2-P4-imread-02, -03): a path naming no endpoint returns what exists
// and nothing else — an endpoint lacking the cluster or the attribute is
// skipped, an empty node answers nothing. A path naming an endpoint keeps
// its statuses here (UnsupportedEndpoint, UnsupportedCluster, an
// attribute whose read fails): node.Node.ReadCluster reports
// them to the host. On the wire [im.AttributeExpansion] hands out a
// status for a fully concrete path alone, as matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts at
// db91886c does (a wildcard path goes to addWildcard, :88-94, which
// adds no status, :149-197).
//
// subject is stamped into the context every server's MatterRead receives
// ([contract.WithSubject]) — its FabricFiltered flag and Fabric with it —
// so a server can project fabric-sensitive list attributes
// (OperationalCredentials.Fabrics, AccessControl.ACL) down to the
// requesting fabric. Mirrors matter.js InteractionServer.ts
// #executeReadInteraction → #prepareOnlineContext(…, isFabricFiltered)
// (:306-326 at db91886c). The zero subject reads nothing: a concrete path
// answers UnsupportedAccess, a wildcard path selects nothing
// ([refusesSubject]).
func (d *TopologyDispatcher) Read(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath) []im.ReadResult {
	if refusesSubject(subject) {
		if path.HasEndpoint && path.HasCluster && path.HasAttribute {
			return []im.ReadResult{{Path: path, Status: contract.StatusUnsupportedAccess}}
		}
		return nil
	}
	ctx = contract.WithSubject(ctx, subject)
	endpoints := d.resolveEndpoints(path)
	wildcardEndpoint := !path.HasEndpoint
	if len(endpoints) == 0 {
		if wildcardEndpoint {
			return nil
		}
		return []im.ReadResult{{Path: path, Status: contract.StatusUnsupportedEndpoint}}
	}
	var results []im.ReadResult
	for _, ep := range endpoints {
		results = d.readAt(ctx, ep, path, wildcardEndpoint, results)
	}
	return results
}

// refusesSubject reports whether the dispatcher serves nothing to subject:
// the zero value, a subject nobody stated, and a subject whose AuthMode is
// none the contract names fail closed at every entry of the dispatcher
// ([im.Dispatcher]). A peer and the node itself are served.
func refusesSubject(subject contract.Subject) bool {
	return !subject.IsPeer() && !subject.IsInternal()
}

// AttributePathStatus implements [im.AttributePathChecker]: the status
// [TopologyDispatcher.Read] answers path, a fully concrete attribute path,
// with, decided from the topology and the server's attribute set — an
// endpoint the topology lacks is UnsupportedEndpoint, a cluster the
// endpoint does not serve UnsupportedCluster — and Success for an
// attribute the server lists ([contract.ClusterDescription]) or a
// global list the dispatcher synthesises, whose value is read at its
// place. Any other attribute is read here, and its status is the read's:
// the server's attribute set does not decide it.
func (d *TopologyDispatcher) AttributePathStatus(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath) contract.Status {
	if !path.HasEndpoint || !path.HasCluster || !path.HasAttribute {
		return contract.StatusSuccess
	}
	if refusesSubject(subject) {
		return contract.StatusUnsupportedAccess
	}
	ctx = contract.WithSubject(ctx, subject)
	ep := d.topology.FindByID(path.Endpoint)
	if ep == nil {
		return contract.StatusUnsupportedEndpoint
	}
	servers := d.serversFor(ep, path)
	if len(servers) == 0 {
		return contract.StatusUnsupportedCluster
	}
	srv := servers[0]
	switch path.Attribute {
	case spec.AttrAttributeList, spec.AttrAcceptedCommandList, spec.AttrGeneratedCommandList:
		return contract.StatusSuccess
	}
	// matter.js answers the existence statuses before the attribute's
	// read-level check (AttributeReadResponse.ts:255-270 before :272).
	// The server's description is the attribute set
	// ([contract.ClusterDescription.Attributes]): an attribute it leaves
	// out does not exist, and readOne answers it UNSUPPORTED_ATTRIBUTE
	// without reading the server. A refused requester is answered
	// UNSUPPORTED_ACCESS before that (fable-read-6a-gate §1).
	if !d.readAuthorized(ctx, path) || !readAllowed(ctx, srv, path.Attribute) {
		return contract.StatusUnsupportedAccess
	}
	if slices.Contains(srv.MatterDescribe().Attributes, path.Attribute) {
		return contract.StatusSuccess
	}
	return readOne(ctx, ep, srv, path).Status
}

// readAuthorized asks the subject's access check the request carries
// ([im.LookupAuthority]) at path's resolved location with the attribute's
// read privilege, before the server is read there: a subject without the
// grant drives no read of the server (R2-P6-bound-0405). matter.js
// authorises a location before it reads the value
// (packages/protocol/src/action/server/AttributeReadResponse.ts:250, :272
// at db91886c). A request without a stamped check — PASE, a local caller,
// an im without an ACL checker — is not asked here; im's per-result check
// stays the gate of what is reported.
func (d *TopologyDispatcher) readAuthorized(ctx context.Context, path im.ConcreteAttributePath) bool {
	authority, ok := im.LookupAuthority(ctx)
	if !ok {
		return true
	}
	return authority(path.Endpoint, path.Cluster, d.MinReadPrivilege(path.Endpoint, path.Cluster, path.Attribute)).IsSuccess()
}

// readAllowed asks the server's [contract.ClusterDescription.ReadAccess]
// whether the request behind ctx may read attrID, before the server's read
// runs (decision 152, R2-P6-sec-1103's read half). The node's own read —
// a local caller ([datatype.AuthModeInternal]) — and a server whose
// description sets none are allowed. The refusal is answered as the access
// check's: UNSUPPORTED_ACCESS on a fully concrete path, the attribute
// skipped under a wildcard — matter.js AttributeReadResponse.ts:272 with
// :474-476 (concrete path: UNSUPPORTED_ACCESS) and :408-415 (wildcard:
// the attribute is skipped) at db91886c, and chip
// src/app/reporting/Engine.cpp:81-88.
func readAllowed(ctx context.Context, srv contract.ClusterServer, attrID datatype.AttributeID) bool {
	allowed := srv.MatterDescribe().ReadAccess
	if allowed == nil {
		return true
	}
	if contract.SubjectOf(ctx).IsInternal() {
		return true
	}
	return allowed(ctx, attrID)
}

// ExpansionEndpoints implements [im.EndpointExpander]: the ids of the
// endpoints [TopologyDispatcher.Read] visits for path, in its order.
func (d *TopologyDispatcher) ExpansionEndpoints(path im.ConcreteAttributePath) []datatype.EndpointNumber {
	endpoints := d.resolveEndpoints(path)
	ids := make([]datatype.EndpointNumber, len(endpoints))
	for i, ep := range endpoints {
		ids[i] = ep.ID
	}
	return ids
}

// ReadAtEndpoint implements [im.EndpointExpander]: what
// [TopologyDispatcher.Read] returns for path, a path naming no endpoint,
// at endpointID alone — nothing when that endpoint is not in the
// topology.
func (d *TopologyDispatcher) ReadAtEndpoint(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath, endpointID datatype.EndpointNumber) []im.ReadResult {
	ep := d.topology.FindByID(endpointID)
	if ep == nil || refusesSubject(subject) {
		return nil
	}
	return d.readAt(contract.WithSubject(ctx, subject), ep, path, true, nil)
}

// readAt appends to results what path reads at ep: one result per
// attribute of each matching cluster server. A concrete endpoint lacking
// the cluster answers UnsupportedCluster; under a wildcard endpoint it is
// skipped, and so is an attribute whose read does not succeed
// (AttributeReadResponse.ts:259-261, :342-345, :387-388, :408-415 and
// :420-425 at db91886c).
func (d *TopologyDispatcher) readAt(ctx context.Context, ep *Endpoint, path im.ConcreteAttributePath, wildcardEndpoint bool, results []im.ReadResult) []im.ReadResult {
	ePath := path
	ePath.Endpoint = ep.ID
	ePath.HasEndpoint = true

	servers := d.serversFor(ep, path)
	if len(servers) == 0 {
		// Wildcard endpoint expansion (Matter §4.5.4 "Path
		// Generation"): paths that match no concrete cluster on
		// this endpoint are SILENTLY SKIPPED, not surfaced as
		// UnsupportedCluster — the spec says the generator only
		// emits paths where the cluster/attribute actually
		// exists. Concrete endpoints (operator named the EP
		// explicitly) keep the error surface so callers see why
		// their read returned nothing.
		if wildcardEndpoint {
			return results
		}
		return append(results, im.ReadResult{Path: ePath, Status: contract.StatusUnsupportedCluster})
	}
	concrete := path.HasEndpoint && path.HasCluster && path.HasAttribute
	for _, srv := range servers {
		cPath := ePath
		cPath.Cluster = srv.MatterDescribe().ID
		cPath.HasCluster = true

		attrs := d.attributesFor(srv, path)
		for _, attrID := range attrs {
			aPath := cPath
			aPath.Attribute = attrID
			aPath.HasAttribute = true
			if !d.readAuthorized(ctx, aPath) || !readAllowed(ctx, srv, attrID) {
				if concrete {
					results = append(results, im.ReadResult{Path: aPath, Status: contract.StatusUnsupportedAccess})
				}
				continue
			}
			res := readOne(ctx, ep, srv, aPath)
			if wildcardEndpoint && res.Status != contract.StatusSuccess {
				continue
			}
			results = append(results, res)
		}
	}
	return results
}

// Write implements [im.Dispatcher]. Wildcards expand the same way as
// Read, but every match is dispatched separately and one
// [im.WriteResult] is returned per match. Unauthorized callers must go
// through [TopologyDispatcher.WriteAuthorized] — Write itself applies no
// access control.
func (d *TopologyDispatcher) Write(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath, value im.AttributeValue) []im.WriteResult {
	return d.WriteAuthorized(ctx, subject, path, value, nil)
}

// WritePersister stores a controller's write of an attribute whose value
// outlives a restart — a nonvolatile attribute the module holds — before
// the cluster server takes it, so a store that refuses the value refuses
// the write: the value is never in effect without being stored, the rule
// BasicInformation's NodeLabel follows (mattercore.BasicInformation
// SetOnPersistentWrite).
type WritePersister interface {
	// PersistWrite runs for a write every gate of the dispatcher passed,
	// before srv sees it. A nil done means the write is not stored — an
	// attribute it does not keep, or a server no longer in its key's
	// place — and the dispatcher applies the write without settlement.
	// Otherwise it has stored value and returns done, which the
	// dispatcher calls with whether srv applied the write: false puts the
	// stored value back as it stood. An error refuses the write with
	// FAILURE; srv never sees it. Between PersistWrite and done no other
	// write of the same attribute is stored.
	PersistWrite(ctx context.Context, ep *Endpoint, srv contract.ClusterServer, attrID datatype.AttributeID, value im.AttributeValue) (done func(applied bool), err error)
}

// WriteAuthorized implements [im.AuthorizingWriter]. It is
// [TopologyDispatcher.Write] with an access-control gate evaluated at
// every RESOLVED (endpoint, cluster, attribute) — the only place a
// wildcard-endpoint write can be authorized, since the requested path
// names no endpoint. authorize may be nil, which dispatches without a
// gate.
func (d *TopologyDispatcher) WriteAuthorized(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath, value im.AttributeValue, authorize im.WriteAuthorizer) []im.WriteResult {
	if refusesSubject(subject) {
		return []im.WriteResult{refusedWrite(ctx, path, contract.StatusUnsupportedAccess, pairsignal.OriginACL)}
	}
	ctx = contract.WithSubject(ctx, subject)
	endpoints := d.resolveEndpoints(path)
	if len(endpoints) == 0 {
		return []im.WriteResult{refusedWrite(ctx, path, contract.StatusUnsupportedEndpoint, pairsignal.OriginPath)}
	}
	w := &attributeWrite{d: d, path: path, value: value, authorize: authorize, wildcardEndpoint: !path.HasEndpoint}
	// Whether the write runs inside a valid timed interaction. A peer's
	// subject states it ([contract.Subject.Timed]); the node itself is not
	// asked for one.
	w.timed, w.timedKnown = subject.Timed, subject.IsPeer()
	var results []im.WriteResult
	for _, ep := range endpoints {
		results = w.writeEndpoint(ctx, results, ep)
	}
	return results
}

// attributeWrite is one write request on its way through
// [TopologyDispatcher.WriteAuthorized]: the requested path and value and
// what every resolved location is judged against. Each location passes
// the named gates in order — [attributeWrite.attributeGate] (the attribute
// exists and is writable), [attributeWrite.accessGate] (timed, accessing
// fabric, access control) — before [attributeWrite.apply] writes it.
type attributeWrite struct {
	d         *TopologyDispatcher
	path      im.ConcreteAttributePath
	value     im.AttributeValue
	authorize im.WriteAuthorizer
	// wildcardEndpoint is a request path without an endpoint.
	wildcardEndpoint bool
	// timed and timedKnown: whether the write runs inside a valid timed
	// interaction, and whether that is asked at all.
	timed, timedKnown bool
}

// writeGate is a gate's verdict on one resolved attribute: stop ends the
// attribute's write, and report says whether status is answered for it (a
// wildcard path skips the attribute without a status).
type writeGate struct {
	stop   bool
	report bool
	status contract.Status
	// origin is the layer that refused (pairsignal.MarkOrigin).
	origin pairsignal.Origin
}

// refuseWrite is the verdict that ends an attribute's write with status,
// answered when report.
func refuseWrite(status contract.Status, report bool, origin pairsignal.Origin) writeGate {
	return writeGate{stop: true, report: report, status: status, origin: origin}
}

// concrete is a request path naming its endpoint and its attribute, the
// paths a refusal is answered for.
func (w *attributeWrite) concrete() bool {
	return !w.wildcardEndpoint && w.path.HasAttribute
}

// writeEndpoint writes the request at every matching server and attribute
// of ep and appends the answered results.
func (w *attributeWrite) writeEndpoint(ctx context.Context, results []im.WriteResult, ep *Endpoint) []im.WriteResult {
	ePath := w.path
	ePath.Endpoint = ep.ID
	ePath.HasEndpoint = true

	servers := w.d.serversFor(ep, w.path)
	if len(servers) == 0 {
		// Wildcard endpoint expansion: skip endpoints that don't
		// host the requested cluster (Matter §4.5.4). Concrete
		// endpoint addressing keeps the explicit error surface.
		if w.wildcardEndpoint {
			return results
		}
		return append(results, refusedWrite(ctx, ePath, contract.StatusUnsupportedCluster, pairsignal.OriginPath))
	}
	for _, srv := range servers {
		cPath := ePath
		cPath.Cluster = srv.MatterDescribe().ID
		cPath.HasCluster = true

		attrs := w.d.attributesFor(srv, w.path)
		for _, attrID := range attrs {
			if res, report := w.writeAttribute(ctx, ep, srv, cPath, attrID); report {
				results = append(results, res)
			}
		}
	}
	return results
}

// writeAttribute runs one resolved attribute through the gates and, past
// them, writes it; report says whether the result is answered.
func (w *attributeWrite) writeAttribute(ctx context.Context, ep *Endpoint, srv contract.ClusterServer, cPath im.ConcreteAttributePath, attrID datatype.AttributeID) (res im.WriteResult, report bool) {
	aPath := cPath
	aPath.Attribute = attrID
	aPath.HasAttribute = true
	if g := w.attributeGate(srv, cPath.Cluster, attrID); g.stop {
		return refusedWrite(ctx, aPath, g.status, g.origin), g.report
	}
	g, scope := w.accessGate(ctx, srv, aPath)
	if g.stop {
		return refusedWrite(ctx, aPath, g.status, g.origin), g.report
	}
	return w.apply(ctx, ep, srv, aPath, scope), true
}

// attributeGate is the existence and writability gate of one resolved
// attribute.
func (w *attributeWrite) attributeGate(srv contract.ClusterServer, clusterID datatype.ClusterID, attrID datatype.AttributeID) writeGate {
	// Read-only-attribute write gate (Matter §8.6). matter.js
	// rejects a WriteRequest to a non-writable attribute BEFORE
	// any behavior runs, so the write never reaches the cluster
	// server (and, downstream, the host). The writability verdict
	// is schema.AttributeWritable's, generated from the effective
	// access of every attribute of every snapshot cluster. A
	// concrete path is answered with UNSUPPORTED_WRITE (mirrors
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:238-241
	// at db91886c, `if (!limits.writable) … return
	// this.#asStatus(path, Status.UnsupportedWrite)`; chip
	// src/app/WriteHandler.cpp:790-791 at 6170af84); a wildcard
	// path silently skips the attribute (mirrors
	// AttributeWriteResponse.ts:338-340 at db91886c,
	// `if (!attribute.limits.writable) return;`). An attribute
	// without a read-only record — a writable one, one of a
	// cluster the snapshot does not have (known == false) — falls
	// through unchanged.
	// An attribute the cluster does not implement answers
	// UNSUPPORTED_ATTRIBUTE before its writability is
	// considered — matter.js AttributeWriteResponse.ts:234-236
	// (`if (!attribute) … Status.UnsupportedAttribute`), ahead of
	// the UnsupportedWrite check at :238-241. Found by the CHIP
	// Python harness (TC-IDM-3.2 step 3 writes a spec attribute
	// the DUT does not list).
	// The global attributes (GeneratedCommandList … ClusterRevision)
	// exist on every cluster and are never writable: UNSUPPORTED_WRITE
	// on a concrete path, skipped on a wildcard one — matter.js
	// models them read-only like any other attribute
	// (AttributeWriteResponse.ts:238-241). They used to reach the
	// cluster server, which answered Failure or
	// UNSUPPORTED_ATTRIBUTE (TC-ACE-2.2).
	if isGlobalAttribute(attrID) {
		return refuseWrite(contract.StatusUnsupportedWrite, w.concrete(), pairsignal.OriginPath)
	}
	if w.path.HasAttribute && !attributeListed(srv, attrID) {
		return refuseWrite(contract.StatusUnsupportedAttribute, !w.wildcardEndpoint, pairsignal.OriginPath)
	}
	if writable, known := schema.AttributeWritable(clusterID, attrID); known && !writable {
		// "Concrete" means endpoint AND cluster AND attribute are
		// all named — the split matter.js makes before it picks a
		// write path (AttributeWriteResponse.ts:68). A wildcard
		// endpoint is a wildcard path even with a concrete
		// attribute, and reporting a status per resolved endpoint
		// would both diverge from the spec and enumerate which
		// endpoints host the cluster to a peer whose authorization
		// the gate below has not evaluated yet.
		return refuseWrite(contract.StatusUnsupportedWrite, w.concrete(), pairsignal.OriginPath)
	}
	return writeGate{}
}

// accessGate is the timed, accessing-fabric and access-control gate of
// one resolved attribute, in matter.js's order; it returns the attribute's
// fabric scope for [attributeWrite.apply].
func (w *attributeWrite) accessGate(ctx context.Context, srv contract.ClusterServer, aPath im.ConcreteAttributePath) (writeGate, *im.FabricScope) {
	// An attribute with the timed access quality outside a
	// timed interaction (the check below the access gate).
	timedRefused := w.timedKnown && !w.timed && w.d.isTimedWrite(aPath.Cluster, aPath.Attribute)
	// The accessing-fabric gate of a fabric-scoped attribute
	// (RW-i3): a request without an accessing fabric does not
	// write it, for every server, a declarer's attribute
	// included — im's gate knows only the snapshot's.
	// matter.js answers it after the timed check
	// (AttributeWriteResponse.ts:255-258 at db91886c).
	scope := fabricScopeFor(ctx, srv, aPath.Attribute)
	noFabric := scope != nil && !im.HasAccessingFabric(scope.Fabric)
	// A path whose value im's authorizer ends the interaction
	// at — a numeric ListIndex, a value its type cannot decode
	// (im.UndecodableValue) — meets the timed and fabric checks
	// before authorize, so the gate fires where the value would
	// be written, which matter.js does in writeValue
	// (packages/protocol/src/action/server/AttributeWriteResponse.ts:250-258,
	// :350-352 before :426-436 at db91886c). The order against
	// the access check is kept: on a concrete path im decided
	// access before dispatch and the authorizer is the gate
	// alone, on a wildcard path every refusal skips the
	// attribute without a status.
	gated := (w.path.HasListIndex && !w.path.ListAppend) || im.IsUndecodable(w.value)
	if gated && (timedRefused || noFabric) {
		status, origin := contract.StatusNeedsTimedInteraction, pairsignal.OriginTimed
		if !timedRefused {
			status, origin = contract.StatusUnsupportedAccess, pairsignal.OriginMessage
		}
		return refuseWrite(status, w.concrete(), origin), scope
	}

	// Access-control gate at the RESOLVED location, evaluated
	// after the writability verdict and before the value is
	// applied — the order matter.js uses in
	// ../matter.js/packages/protocol/src/action/server/AttributeWriteResponse.ts:324-343
	// (`if (!attribute.limits.writable) return;` then
	// `session.authorityAt(attribute.limits.writeLevel, location)`).
	// A denied wildcard-endpoint location is skipped silently so
	// the response discloses only authorized endpoints; a denied
	// concrete path keeps the explicit status.
	if w.authorize != nil {
		if status := w.authorize(aPath.Endpoint, aPath.Cluster, aPath.Attribute); !status.IsSuccess() {
			return refuseWrite(status, w.path.HasEndpoint, pairsignal.OriginACL), scope
		}
	}

	// An attribute with the timed access quality outside a
	// timed interaction, after the access gate: a concrete path
	// answers NEEDS_TIMED_INTERACTION, a wildcard one skips the
	// attribute. Mirrors matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:243-247
	// (`if (limits.timed && !this.session.timed) … Status.NeedsTimedInteraction`)
	// and :343-345 for the wildcard path; chip
	// src/app/WriteHandler.cpp:798-802.
	if timedRefused {
		return refuseWrite(contract.StatusNeedsTimedInteraction, w.concrete(), pairsignal.OriginTimed), scope
	}
	if noFabric {
		return refuseWrite(contract.StatusUnsupportedAccess, w.concrete(), pairsignal.OriginMessage), scope
	}
	return writeGate{}, scope
}

// apply writes the value at one resolved attribute every gate passed: it
// stages the value written there (an ADD's merged list, the accessing
// fabric stamped), holds it against the cluster's definition, commits it
// through the server and advances the endpoint's DataVersion on a change.
func (w *attributeWrite) apply(ctx context.Context, ep *Endpoint, srv contract.ClusterServer, aPath im.ConcreteAttributePath, scope *im.FabricScope) im.WriteResult {
	attrID := aPath.Attribute
	// A value its attribute's type cannot decode reaches no
	// server (owner decision 161). Behind im's gate this place
	// is not reached; a caller without one gets FAILURE for
	// the path.
	if im.IsUndecodable(w.value) {
		return refusedWrite(ctx, aPath, contract.StatusFailure, pairsignal.OriginValidation)
	}

	writeCtx := ctx
	// The value written at this location: the request's own
	// value, or for an ADD this location's list with the
	// request's element appended. Every resolved location
	// starts from the request's value — a group ADD appends
	// the same element on every member endpoint, as
	// connectedhomeip gives every mapped endpoint a fresh
	// reader over the request's data
	// (src/app/WriteHandler.cpp:555-559 at 6170af84).
	v := w.value
	if w.path.ListAppend {
		merged, status := appendListValue(ctx, srv, attrID, w.value)
		if status != contract.StatusSuccess {
			return refusedWrite(ctx, aPath, status, pairsignal.OriginValidation)
		}
		v = merged
		// The server sees the whole list; the mark tells it
		// only the last element is new (AccessControl reports
		// just that one as Added).
		writeCtx = im.WithListAppendWrite(ctx)
	}
	// Every entry of a written fabric-scoped value carries the
	// accessing fabric, whatever the request wrote
	// (R2-P6-acl-0402). matter.js injects
	// the accessing fabric into every decoded write value
	// ("We always inject the current fabricIndex for writes",
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484
	// at db91886c) before the behaviour sees it.
	if scope != nil {
		v.Value = stampAccessingFabric(v.Value, scope.Fabric)
	}
	// The written value against the cluster's definition,
	// before any server runs (owner decision 64): what
	// matter.js validates as the value enters the behavior's
	// state (packages/node/src/behavior/state/managed/Datasource.ts:833-842
	// at db91886c), for every server with a generated
	// definition, the hand-written ones included.
	if status := writtenHeld(srv, attrID, v); !status.IsSuccess() {
		return refusedWrite(ctx, aPath, status, pairsignal.OriginValidation)
	}
	res := w.d.writeStored(writeCtx, ep, srv, aPath, v)
	// A successful write that changed the cluster advances the
	// endpoint-hosted DataVersion once, so DataVersionFilters
	// miss and subscribers see the change; one that changed
	// nothing leaves it, as matter.js advances a datasource's
	// version once per commit, only when a value changed
	// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673
	// at db91886c, an equal value no change at :1692-1697). The
	// verdict is the server's ([writeOne], res.Commit); a server
	// without one changed the written attribute. A root or
	// Aggregator server with a tracker of its own advances it
	// inside the same write, on the same verdict. A write of
	// key-held state through an instance the key no longer
	// serves advances the served instance's version as well
	// ([endpointState.bumpWritten], R5-conc-5107).
	if res.Status == contract.StatusSuccess {
		changed := res.Commit == nil || len(res.Commit.Changed) > 0
		if _, own := ownDataVersion(ep, srv); changed && !own {
			ep.endpointState().bumpWritten(aPath.Cluster)
		}
	}
	return res
}

// Invoke implements [im.Dispatcher]. It dispatches a concrete command
// path and returns exactly one [im.InvokeResult]. A wildcard-endpoint
// command — a group command's only shape, an [im.WildcardCommandPath] —
// goes through [TopologyDispatcher.InvokeAuthorized] instead, which
// dispatches it to every endpoint that hosts the cluster (R2-P6-doc-0407).
func (d *TopologyDispatcher) Invoke(ctx context.Context, subject contract.Subject, path im.ConcreteCommandPath, fields any) im.InvokeResult {
	if refusesSubject(subject) {
		return refusedInvoke(ctx, path, contract.StatusUnsupportedAccess, pairsignal.OriginACL)
	}
	ctx = contract.WithSubject(ctx, subject)
	ep := d.topology.FindByID(path.Endpoint)
	if ep == nil {
		return refusedInvoke(ctx, path, contract.StatusUnsupportedEndpoint, pairsignal.OriginPath)
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != path.Cluster {
			continue
		}
		if !slices.Contains(srv.MatterDescribe().AcceptedCommands, path.Command) {
			return refusedInvoke(ctx, path, contract.StatusUnsupportedCommand, pairsignal.OriginPath)
		}
		invokeCtx := contract.WithOrigin(im.WithCommandPath(ctx, path), contract.OriginCommand)
		resp, err := invokeHeld(invokeCtx, d.trace(), srv, path, fields, d.responseWriter())
		if err != nil {
			status, cs, hasCS := classifyError(err)
			return im.InvokeResult{Path: path, Response: resp, Status: status, ClusterStatus: cs, HasClusterStatus: hasCS}
		}
		ep.invalidateSceneOnCommand(srv, path.Cluster)
		return im.InvokeResult{Path: path, Response: resp, Status: contract.StatusSuccess}
	}
	return refusedInvoke(ctx, path, contract.StatusUnsupportedCluster, pairsignal.OriginPath)
}

// refusedInvoke is the result refusing the command at path with status,
// its origin marked for the device side's command report
// ([pairsignal.MarkOrigin]).
func refusedInvoke(ctx context.Context, path im.ConcreteCommandPath, status contract.Status, origin pairsignal.Origin) im.InvokeResult {
	pairsignal.MarkOrigin(ctx, uint16(path.Endpoint), uint32(path.Cluster), uint32(path.Command), origin)
	return im.InvokeResult{Path: path, Status: status}
}

// refusedWrite is the result refusing the write at path with status, its
// origin marked for the device side's command report
// ([pairsignal.MarkOrigin]).
func refusedWrite(ctx context.Context, path im.ConcreteAttributePath, status contract.Status, origin pairsignal.Origin) im.WriteResult {
	pairsignal.MarkOrigin(ctx, uint16(path.Endpoint), uint32(path.Cluster), uint32(path.Attribute), origin)
	return im.WriteResult{Path: path, Status: status}
}

// markHandlerError marks the origin of a handler's error for the device
// side's command report: a host's [contract.StatusError], or an error of
// no status type (answered FAILURE, as matter.js answers an unhandled
// error, packages/protocol/src/action/server/CommandInvokeResponse.ts:512,
// :519-520 at db91886c), is the host's; a
// typed Interaction Model status of a cluster server is the server's —
// unless it wraps an error of no status type, the host port's failure a
// server answered FAILURE for (cluster/onoff's sink, say).
func markHandlerError(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, element uint32, err error) {
	if _, ok := hostStatusError(err); ok {
		pairsignal.MarkHandlerError(ctx, uint16(endpoint), uint32(cluster), element, pairsignal.OriginHost, false, err.Error())
		return
	}
	if carriesStatus(err) && !untypedCause(err) {
		pairsignal.MarkHandlerError(ctx, uint16(endpoint), uint32(cluster), element, pairsignal.OriginServer, false, err.Error())
		return
	}
	pairsignal.MarkHandlerError(ctx, uint16(endpoint), uint32(cluster), element, pairsignal.OriginHost, true, err.Error())
}

// carriesStatus reports an error that is, or wraps, a typed Interaction
// Model status.
func carriesStatus(err error) bool {
	_, typedCluster := errors.AsType[im.MatterClusterStatusError](err)
	_, typedStatus := errors.AsType[im.StatusCodeError](err)
	return typedCluster || typedStatus
}

// untypedCause reports an error whose wrap tree ends in an error of no
// status type: the cause a server wrapped into its FAILURE.
func untypedCause(err error) bool {
	switch u := err.(type) { //nolint:errorlint // walking the tree by hand
	case interface{ Unwrap() error }:
		if next := u.Unwrap(); next != nil {
			return untypedCause(next)
		}
	case interface{ Unwrap() []error }:
		for _, next := range u.Unwrap() {
			if next != nil && untypedCause(next) {
				return true
			}
		}
		return false
	}
	return !carriesStatus(err)
}

// CommandPathStatus implements [im.CommandPathChecker]: UNSUPPORTED_ENDPOINT
// for an endpoint the topology lacks, UNSUPPORTED_CLUSTER for a cluster the
// endpoint does not serve, UNSUPPORTED_COMMAND for a command its server's
// description does not accept ([contract.ClusterDescription.AcceptedCommands]),
// Success otherwise — the existence checks of matter.js
// CommandInvokeResponse.ts #processConcrete, in their order.
func (d *TopologyDispatcher) CommandPathStatus(path im.ConcreteCommandPath) contract.Status {
	ep := d.topology.FindByID(path.Endpoint)
	if ep == nil {
		return contract.StatusUnsupportedEndpoint
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != path.Cluster {
			continue
		}
		if !slices.Contains(srv.MatterDescribe().AcceptedCommands, path.Command) {
			return contract.StatusUnsupportedCommand
		}
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedCluster
}

// EventPathStatus implements [im.EventPathChecker]: UNSUPPORTED_ENDPOINT for
// an endpoint the topology lacks, UNSUPPORTED_CLUSTER for a cluster the
// endpoint does not serve, UNSUPPORTED_EVENT for an event its server does
// not list, Success otherwise — the existence checks of matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:158-221 at
// db91886c (#addConcrete), in their order. A path that names no event is
// UNSUPPORTED_EVENT when the server lists none: matter.js registers a
// wildcard event path per event of the cluster (EventReadResponse.ts:277-284
// at db91886c), so such a cluster selects nothing (review II,
// R2-P4-imread-08). A server whose description lists no event
// ([contract.ClusterDescription.Events]), so neither shape of path exists on it
// (EventReadResponse.ts:216-218 for a named one; review II, R2-P4-nw-05).
func (d *TopologyDispatcher) EventPathStatus(path im.ConcreteEventPath) contract.Status {
	ep := d.topology.FindByID(path.Endpoint)
	if ep == nil {
		return contract.StatusUnsupportedEndpoint
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != path.Cluster {
			continue
		}
		events := srv.MatterDescribe().Events
		switch {
		case !path.HasEvent && len(events) == 0:
			return contract.StatusUnsupportedEvent
		case path.HasEvent && !slices.Contains(events, path.Event):
			return contract.StatusUnsupportedEvent
		}
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedCluster
}

// InvokeAuthorized implements [im.AuthorizingInvoker]: a command whose
// endpoint is a wildcard runs on every endpoint that hosts the cluster and
// accepts the command, in ascending endpoint order, each location gated by
// authorize. A server that lists no accepted commands is taken to accept
// the command and answers for itself. Mirrors matter.js
// CommandInvokeResponse #processWildcard / #wildcardTargetOf, which skip an
// endpoint lacking the cluster or command and one the session may not
// invoke there.
func (d *TopologyDispatcher) InvokeAuthorized(ctx context.Context, subject contract.Subject, path im.WildcardCommandPath, fields any, authorize im.CommandAuthorizer) []im.InvokeResult {
	if refusesSubject(subject) {
		return []im.InvokeResult{d.Invoke(ctx, subject, path.At(0), fields)}
	}
	ctx = contract.WithSubject(ctx, subject)
	var results []im.InvokeResult
	for _, t := range d.commandTargets(path, authorize) {
		ePath := path.At(t.ep.ID)
		invokeCtx := contract.WithOrigin(im.WithCommandPath(ctx, ePath), contract.OriginCommand)
		resp, err := invokeHeld(invokeCtx, d.trace(), t.srv, ePath, fields, d.responseWriter())
		res := im.InvokeResult{Path: ePath, Response: resp, Status: contract.StatusSuccess}
		if err != nil {
			res.Status, res.ClusterStatus, res.HasClusterStatus = classifyError(err)
		} else {
			// As the concrete path does ([TopologyDispatcher.Invoke]):
			// matter.js runs a wildcard-endpoint or group invoke per
			// endpoint exactly as a concrete one
			// (CommandInvokeResponse.ts:330-358), and the scene
			// invalidation is the command's (R2-P6-par-0404).
			t.ep.invalidateSceneOnCommand(t.srv, path.Cluster)
		}
		results = append(results, res)
	}
	return results
}

// CommandTargets implements [im.CommandTargeter]: the endpoints
// [TopologyDispatcher.InvokeAuthorized] would run the wildcard-endpoint
// command path on, in ascending order, without running it.
func (d *TopologyDispatcher) CommandTargets(path im.WildcardCommandPath, authorize im.CommandAuthorizer) []datatype.EndpointNumber {
	targets := d.commandTargets(path, authorize)
	out := make([]datatype.EndpointNumber, 0, len(targets))
	for _, t := range targets {
		out = append(out, t.ep.ID)
	}
	return out
}

// commandTarget is an endpoint a wildcard command runs on and its server.
type commandTarget struct {
	ep  *Endpoint
	srv contract.ClusterServer
}

// commandTargets selects the endpoints of a wildcard-endpoint command:
// every endpoint hosting the cluster whose server accepts the command (a
// server that lists no accepted commands answers for itself) and that
// authorize admits — matter.js CommandInvokeResponse #wildcardTargetOf.
func (d *TopologyDispatcher) commandTargets(path im.WildcardCommandPath, authorize im.CommandAuthorizer) []commandTarget {
	var out []commandTarget
	for _, ep := range d.resolveEndpoints(im.ConcreteAttributePath{}) {
		for _, srv := range d.servers(ep) {
			if srv.MatterDescribe().ID != path.Cluster {
				continue
			}
			if !slices.Contains(srv.MatterDescribe().AcceptedCommands, path.Command) {
				break
			}
			if authorize != nil && !authorize(ep.ID, path.Cluster, path.Command).IsSuccess() {
				break
			}
			out = append(out, commandTarget{ep: ep, srv: srv})
			break
		}
	}
	return out
}

// resolveEndpoints expands the wildcard-aware endpoint selector. A
// concrete endpoint that does not exist returns an empty slice so
// the caller can synthesise an UnsupportedEndpoint status. Wildcard
// endpoint includes the root (endpoint 0) — Apple Home's
// post-CommissioningComplete wildcard subscribe needs Endpoint 0
// reports (BasicInformation.VendorID/ProductID/NodeLabel, …) to
// build its HAP service map. Without them Apple shows
// `<MTRDevice ... VID: Unknown, PID: Unknown>` and aborts pairing
// at HMMTRAccessoryPairingStep_BuildingHAPServicesAndCharacteristicsFromCHIP
// with HAPErrorDomain Code 24.
func (d *TopologyDispatcher) resolveEndpoints(path im.ConcreteAttributePath) []*Endpoint {
	if path.HasEndpoint {
		ep := d.topology.FindByID(path.Endpoint)
		if ep == nil {
			return nil
		}
		return []*Endpoint{ep}
	}
	// All endpoints, root first so wildcard reports surface
	// device-identity attributes (VendorID/ProductID/UniqueID on the
	// root) before the bridged endpoints. The aggregator endpoint
	// (EP 1) MUST be included between root and the bridged endpoints:
	// Apple Home reads Aggregator.Descriptor.{DeviceTypeList, PartsList,
	// ServerList} from the Subscribe-Initial cache during HAP service
	// rebuild — a missing aggregator report makes
	// `_attributeValueDictionaryForAttributePath` log "PartsList absent
	// from cache" and Apple aborts the pair with HAPErrorDomain Code 14
	// ("Could not construct any of the services of node ...").
	// Every other endpoint follows in topology order — the parts of a
	// bridged endpoint ([Spec.Parts]) included, which `Topology.Bridged()`
	// leaves out.
	// Each endpoint appears once: endpoint 1 is taken out of the loop by
	// its id, not by its Aggregator flag, so an endpoint 1 that is not an
	// aggregator is not served twice and an aggregator elsewhere is not
	// left out.
	out := make([]*Endpoint, 0, len(d.topology.Endpoints))
	root := d.topology.FindByID(0)
	if root != nil {
		out = append(out, root)
	}
	agg := d.topology.FindByID(1)
	if agg != nil {
		out = append(out, agg)
	}
	for _, ep := range d.topology.Endpoints {
		if ep != nil && ep != root && ep != agg && !ep.IsRoot() {
			out = append(out, ep)
		}
	}
	return out
}

// serversFor narrows the cluster-server set for ep based on the
// path's cluster selector. Returns a slice (possibly empty) of cluster
// servers; an empty slice on a concrete cluster means the endpoint
// exists but the cluster is absent.
func (d *TopologyDispatcher) serversFor(ep *Endpoint, path im.ConcreteAttributePath) []contract.ClusterServer {
	all := d.servers(ep)
	if !path.HasCluster {
		return all
	}
	for _, srv := range all {
		if srv.MatterDescribe().ID == path.Cluster {
			return []contract.ClusterServer{srv}
		}
	}
	return nil
}

// attributesFor selects the attribute IDs for a Read / Write across
// the cluster server. Concrete attribute → single-element slice.
// Wildcard attribute → the universal globals merged with the
// cluster's full attribute surface.
//
// Cluster servers state their attribute set in their description
// ([contract.ClusterDescription.Attributes]); the list is the whole set.
func (d *TopologyDispatcher) attributesFor(srv contract.ClusterServer, path im.ConcreteAttributePath) []datatype.AttributeID {
	if path.HasAttribute {
		return []datatype.AttributeID{path.Attribute}
	}
	// All six global attributes per Matter Core Spec §7.13.2 are
	// mandatory on every cluster server. matter.js's behaviour layer
	// auto-generates them at the cluster level; we synthesize them in
	// the dispatcher (see [synthesizeGlobalRead]) when the cluster
	// itself does not return a value. Apple Home's HAP service rebuild
	// reads `AttributeList` (0xFFFB) on every cluster — without it the
	// build fails with HAPErrorDomain Code=24 even when every other
	// cluster surface is correct.
	// EventList (0xFFFA) is a Matter 1.4 global attribute. Apple Home's
	// iOS Matter SDK (still on Matter 1.3 baseline as of iOS 26.4)
	// rejects it with `MTRErrorDomain Code=12 "No known schema for
	// decoding attribute value."` on every cluster that exposes it,
	// then drops the entire ReportData stream — the post-Subscribe-
	// Initial Descriptor.PartsList read returns empty, HAP-Service-
	// Build aborts with HAPErrorDomain Code=14 "No Endpoints In Use",
	// and the controller fires RemoveFabric ~5 s later. Spec §7.13.2
	// allows omitting unsupported global attributes; we drop EventList
	// from wildcard expansion (chip-tool / matter.js controllers do
	// not require it). Re-enable when Apple advances to Matter 1.4.
	out := []datatype.AttributeID{
		spec.AttrGeneratedCommandList,
		spec.AttrAcceptedCommandList,
		spec.AttrAttributeList,
		spec.AttrFeatureMap,
		spec.AttrClusterRevision,
	}
	extra := srv.MatterDescribe().Attributes
	seen := make(map[datatype.AttributeID]struct{}, len(out)+len(extra))
	for _, id := range out {
		seen[id] = struct{}{}
	}
	for _, id := range extra {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	// The cluster's attribute order is the one every report uses
	// (im.CompareAttributeIDs) — a cluster without attributes of its own
	// included, whose globals matter.js lists in its model's order too
	// (packages/node/src/node/integration/ProtocolService.ts:457-531 at
	// db91886c).
	clusterID := srv.MatterDescribe().ID
	slices.SortFunc(out, func(a, b datatype.AttributeID) int { return im.CompareAttributeIDs(clusterID, a, b) })
	return out
}

// readOne dispatches a single Read against srv and packages the
// outcome. An attribute that is neither global nor in the server's
// description ([contract.ClusterDescription.Attributes]) is answered
// UNSUPPORTED_ATTRIBUTE without reading the server: the description is the
// attribute set, as a behavior's schema is matter.js's. Global attributes (Matter §7.13.2) that the cluster server
// does not implement directly fall through to [synthesizeGlobalRead],
// so every cluster surfaces a consistent global-attribute set without
// each cluster server having to repeat the boilerplate.
//
// ctx carries the FabricFiltered flag + FabricIndex, and MatterRead takes
// it, so the server can project fabric-sensitive lists (e.g.
// OperationalCredentials.Fabrics) to the requesting fabric. Mirrors
// matter.js InteractionServer.ts #executeReadInteraction →
// #prepareOnlineContext(…, isFabricFiltered) (:306-326 at db91886c). The
// server's (nil, false) on a request for a fabric-scoped attribute is a
// failed scoped read ([fabricScopedReadFailed]); on any other listed
// attribute that is not a global it is a failed read too, answered
// FAILURE.
//
// On a request, the value of a fabric-scoped attribute carries its scope
// ([fabricScopeFor]): the dispatcher scopes every fabric-scoped attribute
// of the model, whatever the server returns, and the scope is applied
// where the value is encoded ([im.MaskFabricScoped]). A read with no
// request behind it carries none.
//
// DataVersion: the cluster's current DataVersion ([clusterDataVersionFor])
// is stamped on the ReadResult with HasDataVersion. The IM layer uses
// this in HandleReadRequest for DataVersionFilter evaluation.
// Mirrors matter.js InteractionServer.ts attributeReportPayload building.
func readOne(ctx context.Context, ep *Endpoint, srv contract.ClusterServer, path im.ConcreteAttributePath) im.ReadResult {
	if !isGlobalAttribute(path.Attribute) && !slices.Contains(srv.MatterDescribe().Attributes, path.Attribute) {
		return im.ReadResult{Path: path, Status: contract.StatusUnsupportedAttribute}
	}
	dv, hasDV := clusterDataVersionFor(ep, srv)
	scope := fabricScopeFor(ctx, srv, path.Attribute)
	v, ok := srv.MatterRead(ctx, path.Attribute)
	if !ok {
		if status, failed := fabricScopedReadFailed(ctx, srv, path.Attribute); failed {
			return im.ReadResult{Path: path, Status: status}
		}
	}
	if ok {
		if v == nil {
			return im.ReadResult{Path: path, Value: im.AttributeValue{IsNull: true}, Status: contract.StatusSuccess, DataVersion: dv, HasDataVersion: hasDV, FabricScope: scope}
		}
		return im.ReadResult{Path: path, Value: im.AttributeValue{Value: v}, Status: contract.StatusSuccess, DataVersion: dv, HasDataVersion: hasDV, FabricScope: scope}
	}
	// Cluster did not handle the read. Try synthesising the value if
	// it is a global-attribute ID — this lets every cluster expose
	// AttributeList / AcceptedCommandList / GeneratedCommandList
	// automatically (EventList is not synthesised, see
	// [synthesizeGlobalRead]). The cluster-internal MatterRead still
	// wins when it returns a value (so clusters that want a richer
	// AcceptedCommandList can override).
	if synth, synthOK := synthesizeGlobalRead(srv, path.Attribute); synthOK {
		return im.ReadResult{Path: path, Value: im.AttributeValue{Value: synth}, Status: contract.StatusSuccess, DataVersion: dv, HasDataVersion: hasDV}
	}
	if !isGlobalAttribute(path.Attribute) {
		// The description lists the attribute and the server has no value
		// for it: the read failed, the attribute exists (decision A34).
		// chip encodes a failed ReadAttribute of an attribute its metadata
		// holds as that path's status (src/app/reporting/Engine.cpp:184,
		// :498 at 6170af84), a non-IM error as Status::Failure
		// (src/protocols/interaction_model/StatusCode.cpp:62); matter.js
		// answers a read that throws with Status.Failure
		// (packages/protocol/src/interaction/InteractionMessenger.ts:426-459
		// at db91886c). Neither answers UNSUPPORTED_ATTRIBUTE for an
		// attribute that exists.
		return im.ReadResult{Path: path, Status: contract.StatusFailure}
	}
	return im.ReadResult{Path: path, Status: contract.StatusUnsupportedAttribute}
}

// fabricScopeFor is the scope a request's read of srv's attrID carries,
// nil for the node's own read ([datatype.AuthModeInternal]) and for an
// attribute that is not fabric-scoped. For a cluster of the schema
// snapshot the generated table is the whole answer
// ([schema.AttributeFabricScope]) — whatever the server is, a host's own
// or the module's, and whatever its read returns. A cluster outside the snapshot, and a
// manufacturer-specific attribute ([spec.VendorPrefix]) the table does not
// hold on a cluster of the snapshot, is scoped as its server's description
// states ([contract.ClusterDescription.FabricScopes]; specserver.Elements
// states its definition's), and not at all without an entry.
func fabricScopeFor(ctx context.Context, srv contract.ClusterServer, attrID datatype.AttributeID) *im.FabricScope {
	subject := contract.SubjectOf(ctx)
	if subject.IsInternal() {
		return nil
	}
	clusterID := srv.MatterDescribe().ID
	var sensitive bool
	var fields []uint32
	_, standard := schema.ClusterRevision(clusterID)
	s, tabled := schema.AttributeFabricScope(clusterID, attrID)
	switch {
	case standard && tabled:
		sensitive, fields = s.Sensitive, s.Fields
	case standard && spec.VendorPrefix(uint32(attrID)) == 0:
		// A standard attribute of a standard cluster: the table's alone.
		return nil
	default:
		// A vendor cluster, or a manufacturer-specific attribute a server
		// adds to a standard cluster: scoped as its own declaration states,
		// as matter.js takes an element's scope from that element's own
		// schema (packages/protocol/src/action/server/AccessControl.ts:508-525
		// at db91886c; review II, F-db021da0-55).
		ds, ok := srv.MatterDescribe().FabricScopes[attrID]
		if !ok {
			return nil
		}
		sensitive, fields = ds.Sensitive, slices.Clone(ds.Fields)
	}
	return &im.FabricScope{Fabric: subject.Fabric, Filtered: subject.FabricFiltered, Sensitive: sensitive, Fields: fields}
}

// fabricScopedReadFailed decides a server's (nil, false) on a request — any
// subject but the node itself ([datatype.AuthModeInternal]) — for an attribute
// whose access is fabric-scoped ([schema.IsFabricScopedRead]): the
// server's read of the request is the only read such a request may get —
// a read without the request answers what a local actor sees, every
// fabric's entries whole. So the request answers FAILURE when the server
// lists the attribute — its scoped read failed — and
// UNSUPPORTED_ATTRIBUTE when the server's description leaves it out
// ([contract.ClusterDescription.Attributes]). Every other (nil, false) —
// an attribute that is not fabric-scoped, or the node's own read —
// reports failed=false.
//
// Mirrors matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:426-460 at
// db91886c (InteractionServerMessenger.handleRequest: a read that throws
// is answered with Status.Failure, no other read stands in for it). There
// the whole interaction answers it; here the attribute's path does.
func fabricScopedReadFailed(ctx context.Context, srv contract.ClusterServer, attrID datatype.AttributeID) (contract.Status, bool) {
	if contract.SubjectOf(ctx).IsInternal() || !schema.IsFabricScopedRead(srv.MatterDescribe().ID, attrID) {
		return contract.StatusSuccess, false
	}
	if !slices.Contains(srv.MatterDescribe().Attributes, attrID) {
		return contract.StatusUnsupportedAttribute, true
	}
	return contract.StatusFailure, true
}

// synthesizeGlobalRead returns the default value for a Matter global
// attribute (Spec §7.13.2) when the cluster server does not handle it
// itself. Returns (value, true) for handled IDs; (nil, false) for any
// non-global attribute. The synthesized values are computed from the
// server's description ([contract.ClusterDescription]) — an empty list
// is the spec-compliant minimum (a cluster with no commands legitimately
// reports `AcceptedCommandList = []`).
//
// AttributeList includes both the cluster's own attributes (via
// The description's Attributes / the description's Reportable) and the six global IDs, per
// Matter §7.13.2.4 ("AttributeList SHALL include the IDs of every
// attribute the cluster server implements, including the global
// attributes").
func synthesizeGlobalRead(srv contract.ClusterServer, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrAttributeList:
		// EventList (0xFFFA) intentionally omitted — see the EventList
		// arm below and [TopologyDispatcher.attributesFor], which leaves
		// it out of a wildcard read's expansion. Apple's iOS Matter SDK rejects the
		// whole ReportData stream when AttributeList advertises
		// EventList but the SDK lacks the Matter 1.4 schema for it.
		seen := map[datatype.AttributeID]struct{}{
			spec.AttrGeneratedCommandList: {},
			spec.AttrAcceptedCommandList:  {},
			spec.AttrAttributeList:        {},
			spec.AttrFeatureMap:           {},
			spec.AttrClusterRevision:      {},
		}
		out := []datatype.AttributeID{
			spec.AttrGeneratedCommandList,
			spec.AttrAcceptedCommandList,
			spec.AttrAttributeList,
			spec.AttrFeatureMap,
			spec.AttrClusterRevision,
		}
		for _, id := range srv.MatterDescribe().Attributes {
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		slices.Sort(out)
		return out, true
	// The two command lists read in ascending id order, whatever order the
	// server lists them in; the server's own slice stays as it is. Mirrors
	// matter.js packages/node/src/behavior/internal/ServerBehaviorBacking.ts:140-141
	// at db91886c (acceptedIds.sort, [...generatedIds].sort, ascending).
	case spec.AttrAcceptedCommandList:
		return ascending(srv.MatterDescribe().AcceptedCommands), true
	case spec.AttrGeneratedCommandList:
		return ascending(srv.MatterDescribe().GeneratedCommands), true
	case spec.AttrEventList:
		// Apple's iOS 26 Matter SDK does not yet ship a schema for
		// the Matter 1.4 EventList attribute. Returning [] (or any
		// other value) makes Apple drop the whole ReportData stream
		// with `MTRErrorDomain Code=12 "No known schema for decoding
		// attribute value."` and abort the pair via HAPErrorDomain
		// Code=14. Treat the attribute as unsupported (return false):
		// a concrete read of it is answered StatusUnsupportedAttribute,
		// which Apple's IM-Decoder handles cleanly; a wildcard read never
		// names it (attributesFor leaves it out), and an attribute a
		// wildcard endpoint cannot serve is skipped, not reported
		// (N4-read-1). matter.js / chip-tool
		// tolerate the absence; re-enable once Apple advances to
		// Matter 1.4 SDK schema.
		return nil, false
	}
	return nil, false
}

// ascending returns a copy of ids in ascending order — an empty list stays
// an empty list, not nil.
func ascending[T ~uint32](ids []T) []T {
	out := append(make([]T, 0, len(ids)), ids...)
	slices.Sort(out)
	return out
}

// attributeListed reports whether attrID is one of the attributes srv
// serves: a global attribute, or one its description lists
// ([contract.ClusterDescription.Attributes]). It reads nothing of the
// server, so the privilege checks that ask it drive no read of a server
// the requester may not read (R2-P6-bound-0405).
func attributeListed(srv contract.ClusterServer, attrID datatype.AttributeID) bool {
	return isGlobalAttribute(attrID) || slices.Contains(srv.MatterDescribe().Attributes, attrID)
}

// writeStored is [writeOne] behind the topology's [WritePersister]: a
// nonvolatile attribute the module holds is stored before the server
// takes it; a refused store write answers FAILURE and the server never
// sees the value, a write the server refuses puts the store back. The
// result is [writeOne]'s.
func (d *TopologyDispatcher) writeStored(ctx context.Context, ep *Endpoint, srv contract.ClusterServer, path im.ConcreteAttributePath, value im.AttributeValue) im.WriteResult {
	tr := d.trace()
	p := d.topology.Persister
	if p == nil {
		return writeOne(ctx, tr, srv, path, value)
	}
	done, err := p.PersistWrite(ctx, ep, srv, path.Attribute, value)
	if err != nil {
		return refusedWrite(ctx, path, contract.StatusFailure, pairsignal.OriginServer)
	}
	return persistedWrite(ctx, tr, srv, path, value, done)
}

// persistedWrite is [writeOne] followed by done, the [WritePersister]'s
// settlement, with whether srv applied the write — also when srv panics,
// so the persister is never left waiting. A nil done is writeOne alone.
func persistedWrite(ctx context.Context, tr tracing.Port, srv contract.ClusterServer, path im.ConcreteAttributePath, value im.AttributeValue, done func(applied bool)) im.WriteResult {
	if done == nil {
		return writeOne(ctx, tr, srv, path, value)
	}
	applied := false
	defer func() { done(applied) }()
	res := writeOne(ctx, tr, srv, path, value)
	applied = res.Status == contract.StatusSuccess
	return res
}

// invokeHeld runs the wire command cmdID on srv between the definition's
// two checks, as matter.js's invokeCommand runs a command between its
// request and its response validation: the request held first
// ([requestHeld]), then the server, then its response ([responseHeld]).
// Mirrors matter.js packages/node/src/node/integration/ProtocolService.ts:641-797
// at db91886c (invokeCommand: the request gate :671-705, the behavior's
// method, completeResponse :717-733).
//
// Each stage marks the origin of the status it fails with for the device
// side's command report ([pairsignal.MarkOrigin]): the request check is
// the validation, the server's error its own or the host's
// ([markHandlerError]), the response check the server's; the server's
// run is timed ([pairsignal.BeginHandler]) and, with a tracer on tr, a
// span of its own ([matterInvokeTraced]).
func invokeHeld(ctx context.Context, tr tracing.Port, srv contract.ClusterServer, at im.ConcreteCommandPath, fields any, write im.CommandFieldsWriter) (any, error) {
	cmdID := at.Command
	if err := requestHeld(ctx, srv, cmdID, fields); err != nil {
		pairsignal.MarkOrigin(ctx, uint16(at.Endpoint), uint32(at.Cluster), uint32(cmdID), pairsignal.OriginValidation)
		return nil, err
	}
	done := pairsignal.BeginHandler(ctx, uint16(at.Endpoint), uint32(at.Cluster), uint32(cmdID))
	resp, err := matterInvokeTraced(ctx, tr, srv, at.Endpoint, at.Cluster, cmdID, fields)
	done()
	if err != nil {
		markHandlerError(ctx, at.Endpoint, at.Cluster, uint32(cmdID), err)
		return resp, err
	}
	if err := responseHeld(ctx, srv, cmdID, fields, resp, write); err != nil {
		pairsignal.MarkOrigin(ctx, uint16(at.Endpoint), uint32(at.Cluster), uint32(cmdID), pairsignal.OriginServer)
		return nil, err
	}
	return resp, nil
}

// responseHeld holds the response srv answered the request of cmdID with
// to the definition of srv's cluster ([specserver.CheckResponseAsWritten]): the
// presence of its fields against their conformance — an absent response
// of a command whose response has a mandatory field is FAILURE — with the
// server's FeatureMap and attributes, request (the form the definition
// judged) resolving a conformance that names a request field. A response
// in a hand-written form is judged as write puts it on the wire
// ([TopologyDispatcher.SetResponseWriter]); without write it is not. A
// handler that answers nothing on purpose ([im.NoResponse]), a command the server
// does not accept, and a cluster without a registered definition are not
// judged.
//
// Mirrors matter.js packages/node/src/node/integration/ProtocolService.ts:717-733
// at db91886c (completeResponse; the response validated as `data ?? {}`,
// :624-625).
func responseHeld(ctx context.Context, srv contract.ClusterServer, cmdID datatype.CommandID, request, response any, write im.CommandFieldsWriter) error {
	switch response.(type) {
	case im.NoResponse, *im.NoResponse:
		return nil
	}
	def := spec.Lookup(srv.MatterDescribe().ID)
	if def == nil {
		return nil
	}
	if !slices.Contains(srv.MatterDescribe().AcceptedCommands, cmdID) {
		return nil
	}
	return specserver.CheckResponseAsWritten(ctx, def, featureMapOf(srv), cmdID, request, response, specserver.LocalRead(srv), write)
}

// requestHeld holds the request fields of cmdID to the definition of srv's
// cluster before srv runs ([specserver.CheckRequest]) — the module's one request
// gate, on every command that reaches a server over the wire (a concrete,
// wildcard-endpoint or group invoke): the server's FeatureMap selects the
// conformance and the enum members, its attributes resolve the ones a
// constraint names, as [writtenHeld] holds a written value. A command the
// server does not accept is left to the server, which answers it; a
// cluster without a registered definition is not judged.
//
// Mirrors matter.js packages/node/src/node/integration/ProtocolService.ts:347-350
// at db91886c (each command of the per-endpoint cluster state bound to
// invokeCommand, whose gate is :671-705), reached only from the wire path
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:316, :358)
// after the accepted-command check (:269-271) and the access check.
func requestHeld(ctx context.Context, srv contract.ClusterServer, cmdID datatype.CommandID, fields any) error {
	def := spec.Lookup(srv.MatterDescribe().ID)
	if def == nil {
		return nil
	}
	if !slices.Contains(srv.MatterDescribe().AcceptedCommands, cmdID) {
		return nil
	}
	return specserver.CheckRequest(ctx, def, featureMapOf(srv), cmdID, fields, specserver.LocalRead(srv))
}

// writtenHeld is the status the definition of srv's cluster answers a
// controller's written value of attrID with ([specserver.CheckWrite]): the
// server's FeatureMap selects the enum values and conformance, its
// attributes resolve the ones a constraint names. Success for a cluster
// without a registered definition.
func writtenHeld(srv contract.ClusterServer, attrID datatype.AttributeID, value im.AttributeValue) contract.Status {
	def := spec.Lookup(srv.MatterDescribe().ID)
	if def == nil {
		return contract.StatusSuccess
	}
	features := featureMapOf(srv)
	v := value.Value
	if value.IsNull {
		v = nil
	}
	if err := specserver.CheckWrite(def, features, attrID, v, specserver.LocalRead(srv)); err != nil {
		return specserver.StatusOf(err)
	}
	return contract.StatusSuccess
}

// writeOne dispatches a single Write against srv. Errors are mapped
// to spec-coded status values where the cluster surfaces them
// distinctly; the catch-all is StatusFailure. A successful write carries
// its verdict in Commit, the server's own — decided inside the write, so a
// change another writer makes around it never stands in for it: the
// attributes [contract.ClusterServer.MatterWrite] names, sorted, each
// once. A refused write carries none, whatever the server named. With a
// tracer on tr the server's write is a span of its own
// ([matterWriteTraced]).
func writeOne(ctx context.Context, tr tracing.Port, srv contract.ClusterServer, path im.ConcreteAttributePath, value im.AttributeValue) im.WriteResult {
	v := value.Value
	if value.IsNull {
		v = nil
	}
	ctx = contract.WithOrigin(ctx, contract.OriginControllerWrite)
	done := pairsignal.BeginHandler(ctx, uint16(path.Endpoint), uint32(path.Cluster), uint32(path.Attribute))
	changed, err := matterWriteTraced(ctx, tr, srv, path.Endpoint, path.Cluster, path.Attribute, v)
	done()
	if err != nil {
		markHandlerError(ctx, path.Endpoint, path.Cluster, uint32(path.Attribute), err)
		status, cs, hasCS := classifyError(err)
		return im.WriteResult{Path: path, Status: status, ClusterStatus: cs, HasClusterStatus: hasCS}
	}
	changed = slices.Compact(slices.Sorted(slices.Values(changed)))
	if changed == nil {
		changed = []datatype.AttributeID{}
	}
	return im.WriteResult{Path: path, Status: contract.StatusSuccess, Commit: &im.WriteCommit{Changed: changed}}
}

// classifyError maps a cluster server's write or invoke error to the
// status it answers: a host's [contract.StatusError] its Status (and
// ClusterStatus), an [im.MatterClusterStatusError] that reports a
// cluster-specific code carries it into StatusIB.ClusterStatus as well
// (Matter §10.6.2.2), an [im.StatusCodeError] its IM status, and any other error
// is FAILURE — a server names its status by type, never by the wording of
// its message (ADR 0026 principle 8). A [spec.StatusError] is an
// [im.MatterClusterStatusError] and is found at that step, so the
// outermost one of the chain decides, with or without a cluster status.
// A status error naming Success
// answers FAILURE. Mirrors matter.js's answer to a StatusResponseError a
// behaviour throws, its code and clusterCode
// (packages/types/src/common/StatusResponseError.ts:18-25 at db91886c).
// Returns (status, clusterStatus, hasClusterStatus).
func classifyError(err error) (contract.Status, uint8, bool) {
	if err == nil {
		return contract.StatusSuccess, 0, false
	}
	if se, ok := hostStatusError(err); ok {
		if se.Status == contract.StatusSuccess {
			return contract.StatusFailure, 0, false
		}
		if se.ClusterStatus != nil {
			return se.Status, *se.ClusterStatus, true
		}
		return se.Status, 0, false
	}
	if cse, ok := errors.AsType[im.MatterClusterStatusError](err); ok {
		cs, has := cse.MatterClusterStatus()
		return cse.MatterStatusCode(), cs, has
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode(), 0, false
	}
	return contract.StatusFailure, 0, false
}

// hostStatusError is the [contract.StatusError] in err's chain, by value or
// by pointer.
func hostStatusError(err error) (contract.StatusError, bool) {
	if se, ok := errors.AsType[contract.StatusError](err); ok {
		return se, true
	}
	if se, ok := errors.AsType[*contract.StatusError](err); ok && se != nil {
		return *se, true
	}
	return contract.StatusError{}, false
}

// MinReadPrivilege implements [im.AttributeReadPrivilegeProvider]: the
// read privilege of the data model ([schema.AttributeReadPrivilege],
// generated from the effective access strings of parity/schema.json, as
// the write and invoke privileges are), raised further when the cluster
// server's description asks for more
// ([contract.ClusterDescription.ReadPrivilege]). A description cannot
// lower it: a hand-written server that did not forward the former optional
// interface (ICDManagement, GeneralCommissioning) used to fall back to
// View, so a View subject read their Administer attributes (review II,
// R2-P3-admin-02). matter.js authorizes every read
// against the attribute's limits.readLevel
// (packages/protocol/src/action/server/AttributeReadResponse.ts:272, and
// :409-412 on the wildcard path, at db91886c).
//
// A path that does not resolve — no such endpoint, no such cluster on it,
// an attribute the cluster does not list — takes no floor from the data
// model: matter.js authorizes a concrete read at View first, answers the
// existence statuses next and checks limits.readLevel only for an
// attribute that exists (AttributeReadResponse.ts:250-274 at db91886c), as
// [MinWritePrivilege] does for a write. The attribute list is asked only
// for an attribute the data model reads above View.
func (d *TopologyDispatcher) MinReadPrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) datatype.Privilege {
	ep := d.topology.FindByID(endpoint)
	if ep == nil {
		return datatype.PrivilegeView
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != clusterID {
			continue
		}
		want := schema.AttributeReadPrivilege(clusterID, attrID)
		if want > datatype.PrivilegeView && !isGlobalAttribute(attrID) && !attributeListed(srv, attrID) {
			want = datatype.PrivilegeView
		}
		want = max(want, srv.MatterDescribe().ReadPrivilege[attrID])
		return want
	}
	return datatype.PrivilegeView
}

// MinWritePrivilege implements [im.AttributeWritePrivilegeProvider]: the
// write privilege matter.js gives the attribute ([schema.AttributeWritePrivilege],
// generated from the access strings of parity/schema.json), raised further
// when the cluster server's description asks for more
// ([contract.ClusterDescription.WritePrivilege]). Servers without the optional interface used to fall back to Operate,
// so an Operate subject could write BridgedDeviceBasicInformation.NodeLabel,
// OnOff.StartUpOnOff or the Thermostat setpoint limits ("RW VM") —
// TC-ACE-2.2.
//
// A path that does not resolve — no such endpoint, no such cluster on it,
// an attribute the cluster does not list — needs View only: matter.js
// authorizes a concrete write at View first, answers the existence
// statuses next, and checks the write privilege only for an attribute that
// exists (packages/protocol/src/action/server/AttributeWriteResponse.ts:207-248
// at db91886c, core spec §8.7.3.2), so a View subject learns that an
// attribute is absent, as it does on a read. The dispatcher's Write then
// answers UNSUPPORTED_ENDPOINT, _CLUSTER or _ATTRIBUTE.
//
// An attribute that is not writable needs View only as well: both
// references answer UNSUPPORTED_WRITE between the View pass and the
// write-privilege pass (AttributeWriteResponse.ts:222, :238-241, :243-248 at
// db91886c; chip src/app/WriteHandler.cpp:777, :790-791, :794-795 at
// 6170af84 — a read-only attribute has no write privilege there at all), so
// a subject that may view the cluster learns that the attribute is
// read-only whatever else it may do. Before, such a subject was answered
// UNSUPPORTED_ACCESS, at the Operate default (review II, W3-clugen-05).
func (d *TopologyDispatcher) MinWritePrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) datatype.Privilege {
	if writable, known := schema.AttributeWritable(clusterID, attrID); known && !writable {
		return datatype.PrivilegeView
	}
	want := schema.AttributeWritePrivilege(clusterID, attrID)
	ep := d.topology.FindByID(endpoint)
	if ep == nil {
		return datatype.PrivilegeView
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != clusterID {
			continue
		}
		if !isGlobalAttribute(attrID) && !attributeListed(srv, attrID) {
			return datatype.PrivilegeView
		}
		want = max(want, srv.MatterDescribe().WritePrivilege[attrID])
		return want
	}
	return datatype.PrivilegeView
}

// MinInvokePrivilege implements [im.CommandInvokePrivilegeProvider]: the
// privilege matter.js gives the command ([schema.InvokePrivilege], Operate
// unless the element file says Manage or Administer), raised further when the
// cluster server's description asks for more
// ([contract.ClusterDescription.InvokePrivilege]).
// Mirrors the command access bits in matter.js
// packages/model/src/standard/elements/*.element.ts; a server without the
// optional interface (Identify) used to fall back to Operate and let an
// Operate subject identify a device (TC-ACE-2.3).
//
// A path that does not resolve — no such endpoint, no such cluster on it,
// a command its server does not accept — needs Operate only: matter.js
// authorizes a concrete invoke at Operate first, answers the existence
// statuses next, and checks the command's privilege only for a command
// that exists (packages/protocol/src/action/server/CommandInvokeResponse.ts:241-278
// at db91886c, core spec §8.8.3.2), so an Operate subject learns that a
// Manage command's cluster is absent. The existence check then answers
// UNSUPPORTED_ENDPOINT, _CLUSTER or _COMMAND.
func (d *TopologyDispatcher) MinInvokePrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) datatype.Privilege {
	want := schema.InvokePrivilege(clusterID, cmdID)
	ep := d.topology.FindByID(endpoint)
	if ep == nil {
		return min(want, datatype.PrivilegeOperate)
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != clusterID {
			continue
		}
		if !slices.Contains(srv.MatterDescribe().AcceptedCommands, cmdID) {
			return min(want, datatype.PrivilegeOperate)
		}
		want = max(want, srv.MatterDescribe().InvokePrivilege[cmdID])
		return want
	}
	return min(want, datatype.PrivilegeOperate)
}

// IsTimedCommand implements [im.TimedCommandProvider]: a command the
// module's generated table marks timed ([schema.IsTimedInvoke]), or one the
// description of the cluster server the path resolves to lists
// ([contract.ClusterDescription.TimedCommands]) — a description adds a
// command, never drops one the model marks.
// Mirrors matter.js packages/protocol/src/action/server/CommandInvokeResponse.ts:292-295
// (`limits.timed` read from the command's model).
func (d *TopologyDispatcher) IsTimedCommand(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) bool {
	if schema.IsTimedInvoke(clusterID, cmdID) {
		return true
	}
	if ep := d.topology.FindByID(endpoint); ep != nil {
		for _, srv := range d.servers(ep) {
			if srv.MatterDescribe().ID == clusterID {
				return slices.Contains(srv.MatterDescribe().TimedCommands, cmdID)
			}
		}
	}
	return false
}

// FabricIndexUnresolvable marks a session whose fabric the bridge could not
// determine. Matter constrains a fabric index to "1 to 254" (matter.js
// packages/model/src/standard/elements/operational-credentials.element.ts:129,
// and three further declarations), so 255 can never collide with a real one,
// and 0 is already spoken for as "no fabric" — a session before AddNOC.
//
// Neither is a grant. 0 means the session has no fabric, 255 that the
// bridge does not know which fabric asked; [TopologyDispatcher.CheckACL]
// denies both. What it grants without a fabric it grants to the PASE auth
// mode ([datatype.AuthModePASE]), never to the index: a request with
// fabric 0 that is not PASE is refused (review 2026-11 W2-sec-03).
const FabricIndexUnresolvable datatype.FabricIndex = 255

// CheckACL implements [im.ACLChecker] (Matter §9.10). It grants the request
// when the requesting fabric holds a CASE ACL entry whose subject covers
// (subjectNodeID, subjectCATs), whose target covers (endpoint, clusterID),
// and whose privilege is at least requiredPrivilege; otherwise it returns
// UnsupportedAccess (0x7e). PASE sessions are already bypassed by the IM
// gate before this is called; the same grant is repeated here so a direct
// caller cannot lose it. It is keyed on the session's AUTH MODE alone —
// fabricIndex 0 without PASE is no grant and is denied, like an index the
// bridge could not resolve — because AddNOC adopts the commissioner's PASE
// session onto the new fabric (matter.js OperationalCredentialsServer.ts:279-283
// `session.fabric = fabric`) while the implicit Administer grant stays
// (FabricAccessControl.ts:190 at db91886c, `authMode === Pase &&
// isCommissioning`; isCommissioning is set only in the PASE branch of
// #getIsdFromMessage, :320-323, so the auth mode is the whole condition).
// Without the auth-mode term every post-AddNOC ACL write, GroupKeySetWrite
// or other Administer command over that channel is evaluated as fabric N
// with subject node-id 0, which the default `[CaseAdminSubject]` ACE never
// matches — UnsupportedAccess.
//
// Every path that is not an explicit grant denies, including the one where
// no ACL source is wired at all — see [TopologyDispatcher.SetACLLister].
//
// Mirrors connectedhomeip/src/access/AccessControl.cpp:441-559 — the
// chip iterator walks every ACE on the fabric and applies the AuthMode →
// Privilege → Subjects → Targets filter chain in that order. Subjects with
// an empty list match any subject on the fabric (wildcard); otherwise each
// entry-subject is interpreted per chip src/lib/core/NodeId.h:
// operational node IDs match equality, CAT subjects (range
// 0xFFFF'FFFD'0000'0000..0xFFFF'FFFD'FFFF'FFFF) match via
// [matchesCATSubject] against the requester's CAT set.
func (d *TopologyDispatcher) CheckACL(ctx context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, requiredPrivilege datatype.Privilege) contract.Status {
	switch subject.AuthMode {
	case datatype.AuthModePASE:
		return contract.StatusSuccess // PASE — commissioning channel, implicit Administer
	case datatype.AuthModeCASE, datatype.AuthModeGroup:
	default:
		// No subject, or the node itself, which no access-control entry
		// names: fail closed.
		return contract.StatusUnsupportedAccess
	}
	fabricIndex := subject.Fabric
	if fabricIndex == 0 || fabricIndex == FabricIndexUnresolvable {
		// No accessing fabric, or one the bridge could not name, and not
		// PASE: fail closed — also before an all-granting [UnenforcedACL],
		// which grants on a fabric, never on a missing one. The implicit
		// Administer is keyed on the PASE auth mode alone — matter.js
		// packages/protocol/src/interaction/FabricAccessControl.ts:190 at
		// db91886c (`authMode === Pase && isCommissioning`;
		// isCommissioning is set only in the PASE branch of
		// #getIsdFromMessage, :320-323, so the auth mode is the whole
		// condition); review 2026-11 W2-sec-03.
		return contract.StatusUnsupportedAccess
	}
	acl := d.aclLister()
	if acl == nil {
		// Fail closed. A dispatcher without an ACL source cannot tell an
		// authorised controller from any other node that completed CASE, so
		// answering the request would serve exactly what the AccessControl
		// entries exist to gate. The commissioning path is unaffected: it
		// runs over PASE and returned above. A deployment that means to run
		// without stored entries wires [UnenforcedACL].
		return contract.StatusUnsupportedAccess
	}
	entries, err := acl.ListACL(ctx, fabricIndex)
	if err != nil {
		// Fail closed: an ACL that cannot be evaluated must not grant access.
		return contract.StatusUnsupportedAccess
	}
	// Resolve the endpoint once for device-type-restricted targets;
	// nil (no topology / unknown endpoint) conservatively fails those.
	var ep *Endpoint
	if d.topology != nil {
		ep = d.topology.FindByID(endpoint)
	}
	if subject.IsGroup() {
		// The Auxiliary feature is on when the root's AccessControl
		// advertises it, whether or not a lister is attached: matter.js
		// AccessControlServer.#applyFabricAcl derives
		// auxiliaryFeatureEnabled from the cluster's own feature, so the
		// advertised feature and the endpoint 0 rule cannot disagree. A
		// host that mounts Groupcast (which turns AUX on) without
		// AttachAuxiliaryACL now gets the endpoint 0 restriction and no
		// auxiliary grants — closed, not open.
		auxSource := d.auxLister()
		auxEnabled := auxSource != nil || d.auxiliaryAdvertised()
		if auxSource != nil {
			// Auxiliary entries are all Group entries, so only a group
			// subject can match one. An auxiliary source that cannot be
			// read fails closed like the stored ACL.
			aux, err := auxSource.AuxiliaryACL(ctx, fabricIndex)
			if err != nil {
				return contract.StatusUnsupportedAccess
			}
			entries = append(slices.Clone(entries), aux...)
		}
		return checkGroupACL(entries, subject.Group, ep, endpoint, clusterID, requiredPrivilege, auxEnabled)
	}
	var granted privilegeSet
	for _, e := range entries {
		// Operational unicast sessions are CASE-authenticated; only CASE
		// entries apply (Group = multicast, PASE = commissioning).
		if e.AuthMode != datatype.AuthModeCASE {
			continue
		}
		if !aclSubjectMatches(e.Subjects, subject.NodeID, subject.CATs) {
			continue
		}
		if !aclTargetMatches(e.Targets, ep, endpoint, clusterID) {
			continue
		}
		granted |= grantedBy(e.Privilege)
	}
	if granted.grants(requiredPrivilege) {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

// accessControlFeatureAuxiliary is AccessControl's AUX feature bit
// (access-control.element.ts: Auxiliary, constraint 2).
const accessControlFeatureAuxiliary = 1 << 2

// auxiliaryAdvertised reports whether the root endpoint's AccessControl
// server advertises the Auxiliary feature.
//
//nolint:contextcheck // the node's own read: no accessing fabric may filter what it sees
func (d *TopologyDispatcher) auxiliaryAdvertised() bool {
	if d.topology == nil {
		return false
	}
	root := d.topology.FindByID(0)
	if root == nil {
		return false
	}
	for _, srv := range d.servers(root) {
		if srv.MatterDescribe().ID != 0x001F {
			continue
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC)
		if !ok {
			return false
		}
		fm, ok := v.(uint32)
		return ok && fm&accessControlFeatureAuxiliary != 0
	}
	return false
}

// checkGroupACL is the access check for a group message (Matter §9.10.5.6
// with the Group auth mode). Mirrors matter.js FabricAccessControl:
// #getIsdFromMessage gives a group message the Group auth mode and the
// group id as its only subject — but only while the authenticating key is
// the one GroupKeyMap maps the group to (hasValidMapping); otherwise the
// subject descriptor keeps no auth mode and no entry can match. Only Group
// entries apply; an empty Subjects list matches any group, otherwise the
// group id must be listed. A Group entry may never grant Administer:
// matter.js throws on that grant, which denies the request.
//
// With the Auxiliary feature (auxEnabled) entries holds the auxiliary
// entries too, and a Group entry without targets does not reach endpoint 0
// (FabricAccessControl #getGrantedPrivileges: "Group subjects cannot grant
// access to Endpoint 0 when Auxiliary feature is enabled").
func checkGroupACL(entries []contract.ACLEntry, group contract.GroupSubject, ep *Endpoint, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, requiredPrivilege datatype.Privilege, auxEnabled bool) contract.Status {
	// The module's one producer of a GroupSubject always sets the mapping
	// (bridge/group_messaging.go from groups.Message), so this branch has
	// no case in its own wiring; it is the fail-closed default of a
	// public type whose zero value must deny (N4-w3gc-1).
	if !group.HasValidMapping {
		return contract.StatusUnsupportedAccess
	}
	var granted privilegeSet
	sawAdminister := false
	for _, e := range entries {
		if e.AuthMode != datatype.AuthModeGroup {
			continue
		}
		if len(e.Subjects) > 0 && !slices.Contains(e.Subjects, uint64(group.GroupID)) {
			continue
		}
		if auxEnabled && len(e.Targets) == 0 && endpoint == 0 {
			continue
		}
		if !aclTargetMatches(e.Targets, ep, endpoint, clusterID) {
			continue
		}
		if e.Privilege == datatype.PrivilegeAdminister {
			sawAdminister = true
		}
		granted |= grantedBy(e.Privilege)
	}
	if sawAdminister {
		return contract.StatusUnsupportedAccess
	}
	if granted.grants(requiredPrivilege) {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

// aclSubjectMatches reports whether an ACL entry's Subjects list covers
// the requesting (subjectNodeID, subjectCATs). An empty list means
// "any subject on this fabric" (Matter §9.10.5.6).
//
// Mirrors connectedhomeip/src/access/AccessControl.cpp:463-509 — for each
// listed subject:
//   - operational node id (0x0000'0000'0000'0001..0xFFFF'FFEF'FFFF'FFFF):
//     match when the requester's node id equals it exactly.
//   - CAT (0xFFFF'FFFD'0000'0000..0xFFFF'FFFD'FFFF'FFFF): unpack to
//     identifier+version per CASEAuthTag.h:46-49 and match via
//     [matchesCATSubject] against the requester's CATs.
//
// A non-empty Subjects list that contains no covering entry denies the
// request even when the target+privilege would otherwise grant.
func aclSubjectMatches(subjects []uint64, subjectNodeID datatype.NodeID, subjectCATs []uint32) bool {
	if len(subjects) == 0 {
		return true
	}
	for _, s := range subjects {
		if isCASEAuthTagSubject(s) {
			if matchesCATSubject(uint32(s&kMaskCASEAuthTag), subjectCATs) {
				return true
			}
			continue
		}
		// Operational node id: exact match. A subject of another kind
		// under AuthMode=CASE (a group id, say) matches no one here and the
		// check goes on to the entry's other subjects and the other
		// entries. chip ends the whole check instead — its
		// VerifyOrReturnError(..., CHIP_ERROR_INCORRECT_STATE) at
		// src/access/AccessControl.cpp:475, :484, :493 (and :500-504 for
		// any other subject) at 6170af84 returns an error out of CheckACL,
		// so no later entry is consulted; the subject grants nothing in
		// either (R2-P6-doc-0445). The ACL write validation should never
		// store such an entry.
		if subjectNodeID != 0 && s == uint64(subjectNodeID) {
			return true
		}
	}
	return false
}

// Matter CASEAuthTag NodeID encoding (chip src/lib/core/NodeId.h:47-49):
// node IDs 0xFFFF'FFFD'0000'0000..0xFFFF'FFFD'FFFF'FFFF are reserved as
// CASE Authenticated Tag subjects; the low 32 bits split into a 16-bit
// identifier (upper) and a 16-bit version (lower) — see
// src/lib/core/CASEAuthTag.h:32-34.
const (
	kMinCASEAuthTag    uint64 = 0xFFFFFFFD00000000
	kMaxCASEAuthTag    uint64 = 0xFFFFFFFDFFFFFFFF
	kMaskCASEAuthTag   uint64 = 0x00000000FFFFFFFF
	kCATIdentifierMask uint32 = 0xFFFF0000
	kCATVersionMask    uint32 = 0x0000FFFF
)

func isCASEAuthTagSubject(s uint64) bool {
	return s >= kMinCASEAuthTag && s <= kMaxCASEAuthTag
}

// matchesCATSubject reports whether any CAT in subjectCATs is granted by
// the entry's CAT subject. Mirrors
// connectedhomeip/src/lib/core/CASEAuthTag.h:174-190
// (CATValues::CheckSubjectAgainstCATs): identifiers must match exactly,
// and the requester's CAT version must be present (>0) and at least the
// entry's version (so a v1 grant covers a v1-NOC holder but a v2 grant
// does not cover a v1-NOC holder).
func matchesCATSubject(entryCAT uint32, subjectCATs []uint32) bool {
	entryID := uint16(((entryCAT & kCATIdentifierMask) >> 16) & 0xFFFF)
	entryVer := uint16((entryCAT & kCATVersionMask) & 0xFFFF)
	for _, sub := range subjectCATs {
		if sub == 0 {
			continue
		}
		subID := uint16(((sub & kCATIdentifierMask) >> 16) & 0xFFFF)
		subVer := uint16((sub & kCATVersionMask) & 0xFFFF)
		if subID != entryID {
			continue
		}
		if subVer == 0 {
			continue // chip CASEAuthTag.h:184 — only present versions match
		}
		if subVer >= entryVer {
			return true
		}
	}
	return false
}

// endpointHasDeviceType reports whether ep advertises deviceType in
// its Descriptor DeviceTypeList — the resolver behind device-type ACL
// targets (chip AccessControl.h:53 DeviceTypeResolver /
// ProviderDeviceTypeResolver.h:34, backed by the data model's
// per-endpoint device-type list). It answers from the endpoint's whole
// list, not its primary device type alone (R2-P6-acl-0443): a bridged
// endpoint or a part from [listedDeviceTypes], the one function its
// Descriptor is built from, so the two cannot disagree; the root, the
// Aggregator and a bare endpoint from the DeviceTypeList of the
// Descriptor published on them, and — when none is published — RootNode,
// Aggregator or the endpoint's own device type.
func endpointHasDeviceType(ep *Endpoint, deviceType datatype.DeviceTypeID) bool {
	if ep == nil {
		return false
	}
	if ep.IsRoot() || ep.IsAggregator() || ep.IsBare() {
		if listed, ok := attachedDescriptorDeviceTypes(ep); ok {
			for _, dt := range listed {
				if dt.DeviceType == deviceType {
					return true
				}
			}
			return false
		}
		switch {
		case ep.IsRoot():
			return deviceType == deviceTypeRootNode
		case ep.IsAggregator():
			return deviceType == deviceTypeAggregator
		default:
			return deviceType == ep.DeviceType
		}
	}
	return slices.Contains(listedDeviceTypes(ep), deviceType)
}

// attachedDescriptorDeviceTypes returns the DeviceTypeList of the
// Descriptor published on ep, false when none is published.
//
//nolint:contextcheck // the node's own read: no accessing fabric may filter what it sees
func attachedDescriptorDeviceTypes(ep *Endpoint) ([]descdef.DeviceTypeStruct, bool) {
	for _, srv := range ep.AttachedClusterServers() {
		desc, ok := srv.(*mattercore.Descriptor)
		if !ok {
			continue
		}
		v, ok := desc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descdef.AttrDeviceTypeList)
		if !ok {
			return nil, false
		}
		list, ok := v.([]descdef.DeviceTypeStruct)
		return list, ok
	}
	return nil, false
}

// aclTargetMatches reports whether an ACL entry's target list covers
// (endpoint, cluster). An empty list means "all targets" (Matter §9.10.4.5).
// A DeviceType field restricts the target to endpoints hosting that
// device type — chip AccessControl.cpp:529-530
// `IsDeviceTypeOnEndpoint(target.deviceType, requestPath.endpoint)`;
// ep may be nil (unknown endpoint), which conservatively fails any
// device-type-restricted target.
func aclTargetMatches(targets []contract.ACLTarget, ep *Endpoint, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID) bool {
	if len(targets) == 0 {
		return true
	}
	for _, t := range targets {
		if t.Cluster != nil && *t.Cluster != clusterID {
			continue
		}
		if t.Endpoint != nil && *t.Endpoint != endpoint {
			continue
		}
		if t.DeviceType != nil && !endpointHasDeviceType(ep, *t.DeviceType) {
			continue
		}
		return true
	}
	return false
}

// privilegeSet is the set of privileges an access check granted, one bit
// per privilege value (datatype.PrivilegeView … datatype.PrivilegeAdminister).
type privilegeSet uint8

// grantedBy returns the privileges an entry of privilege p grants: each
// one the privileges it subsumes, as a set rather than a rank because
// ProxyView sits beside the hierarchy — it brings View, and Operate,
// Manage and Administer do not bring it (R2-P6-acl-0408; matter.js
// packages/protocol/src/interaction/FabricAccessControl.ts:148-173,
// #addGrantedPrivilege). An unknown value grants nothing.
func grantedBy(p datatype.Privilege) privilegeSet {
	bit := func(q datatype.Privilege) privilegeSet { return 1 << q }
	switch p {
	case datatype.PrivilegeView:
		return bit(datatype.PrivilegeView)
	case datatype.PrivilegeProxyView:
		return bit(datatype.PrivilegeProxyView) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeOperate:
		return bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeManage:
		return bit(datatype.PrivilegeManage) | bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeAdminister:
		return bit(datatype.PrivilegeAdminister) | bit(datatype.PrivilegeManage) | bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	default:
		return 0
	}
}

// grants reports whether the set holds the required privilege. A
// requirement outside the five privileges is satisfied by nothing.
func (s privilegeSet) grants(required datatype.Privilege) bool {
	return required.IsValid() && s&(1<<required) != 0
}

// CurrentDataVersion implements [im.DataVersionReader]. It looks up the
// cluster server for (endpoint, clusterID) and returns its current
// DataVersion ([clusterDataVersionFor]): every cluster that exists has
// one, and 0 is an ordinary version.
//
// Mirrors matter.js packages/node/src/node/server/InteractionServer.ts
// DataVersion check before write dispatch. Returns (0, false) only when
// the cluster is not found.
func (d *TopologyDispatcher) CurrentDataVersion(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID) (datatype.DataVersion, bool) {
	ep := d.topology.FindByID(endpoint)
	if ep == nil {
		return 0, false
	}
	for _, srv := range d.servers(ep) {
		if srv.MatterDescribe().ID != clusterID {
			continue
		}
		return clusterDataVersionFor(ep, srv)
	}
	return 0, false
}

// isGlobalAttribute reports whether id is one of the global attributes every
// cluster carries: GeneratedCommandList (0xFFF8), AcceptedCommandList
// (0xFFF9), EventList (0xFFFA), AttributeList (0xFFFB), FeatureMap (0xFFFC),
// ClusterRevision (0xFFFD).
func isGlobalAttribute(id datatype.AttributeID) bool { return id >= 0xFFF8 && id <= 0xFFFD }

// appendListValue turns a list-append write (null ListIndex) into the write
// of the whole list: the attribute's current value as the writer sees it —
// fabric-filtered for a fabric-scoped list — with the written element
// appended. matter.js AttributeWriteResponse applies a ListIndex-null write
// as an append to the current list the same way. A value that is not a
// one-element list of the attribute's element type is a CONSTRAINT_ERROR.
//
// A list-append write of a fabric-scoped list appends to the accessing
// fabric's entries: on a request the dispatcher hands the server that
// fabric's entries with the new element, whatever the server's read
// returns ([writersEntries]). Mirrors matter.js, whose write context is
// always fabric-filtered (InteractionServer.ts:489-494, ListManager.ts:608-622,
// AttributeWriteResponse.ts:447-460 at db91886c).
//
// The node itself ([contract.InternalSubject]) stays the node itself: its
// append reads every fabric's entries whole — a server reads them so for
// it ([contract.Subject.FabricView]), whatever the FabricFiltered set
// here — and writes the whole list back with the new element, so no other
// fabric's entry is lost.
//
// An attribute whose value is not a list — a slice other than an octet
// string — answers INVALID_ACTION. Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:446-453 at
// db91886c (`if (!(tlv instanceof ArraySchema)) throw … Status.InvalidAction`,
// inside the try of writeValue, so the path's status). The attribute's type
// is read from its current value: a nil one (a null list, or none) stays
// CONSTRAINT_ERROR.
func appendListValue(ctx context.Context, srv contract.ClusterServer, attrID datatype.AttributeID, value im.AttributeValue) (im.AttributeValue, contract.Status) {
	filtered := contract.SubjectOf(ctx)
	filtered.FabricFiltered = true
	current, ok := srv.MatterRead(contract.WithSubject(ctx, filtered), attrID)
	filteredRead := srv.MatterDescribe().FilteredRead
	if ok && current != nil {
		if _, octets := current.([]byte); octets || reflect.ValueOf(current).Kind() != reflect.Slice {
			return value, contract.StatusInvalidAction
		}
	}
	item := reflect.ValueOf(value.Value)
	if !ok || current == nil || item.Kind() != reflect.Slice || item.Len() != 1 {
		return value, contract.StatusConstraintError
	}
	list := reflect.ValueOf(current)
	if list.Kind() != reflect.Slice || list.Type() != item.Type() {
		return value, contract.StatusConstraintError
	}
	if scope := fabricScopeFor(ctx, srv, attrID); scope != nil {
		var status contract.Status
		if list, status = writersEntries(list, scope.Fabric, filteredRead); status != contract.StatusSuccess {
			return value, status
		}
	}
	merged := reflect.MakeSlice(list.Type(), 0, list.Len()+1)
	merged = reflect.AppendSlice(merged, list)
	merged = reflect.Append(merged, item.Index(0))
	return im.AttributeValue{Value: merged.Interface()}, contract.StatusSuccess
}

// writersEntries is the entries of list, the current value of a
// fabric-scoped list, that fabric owns: the list a list-append write of
// that fabric appends to. An entry's owner is the FabricIndex (field 254)
// of its own encoding — an entry that encodes itself ([spec.Encodable], as
// every generated struct and a [specserver.Elements]'s value do) — judged as a
// fabric-filtered read judges it ([im.MaskFabricScoped]): an entry another
// fabric owns is left out, and one without a valid owner answers FAILURE,
// as the read of the list does. A list whose entries do not encode
// themselves is the server's fabric-filtered read when its description
// says it honours the filter ([contract.ClusterDescription.FilteredRead]:
// the read returns the accessing fabric's entries alone), and answers
// FAILURE otherwise: the dispatcher
// cannot tell whose entry it is, and hands the server no entry it does not
// know to be the writer's. An empty list has no entry to judge.
func writersEntries(list reflect.Value, fabric datatype.FabricIndex, filteredRead bool) (reflect.Value, contract.Status) {
	if list.Len() == 0 {
		return list, contract.StatusSuccess
	}
	entries := make([]spec.Encodable, list.Len())
	for i := range list.Len() {
		el := list.Index(i)
		if (el.Kind() == reflect.Pointer || el.Kind() == reflect.Interface) && el.IsNil() {
			return list, contract.StatusFailure
		}
		e, ok := el.Interface().(spec.Encodable)
		if !ok {
			if filteredRead {
				return list, contract.StatusSuccess
			}
			return list, contract.StatusFailure
		}
		entries[i] = e
	}
	scope := im.FabricScope{Fabric: fabric, Filtered: true}
	out := reflect.MakeSlice(list.Type(), 0, list.Len())
	for i, e := range entries {
		enc := tlv.NewEncoder()
		enc.StartArray(tlv.AnonymousTag())
		e.EncodeTLV(enc, tlv.AnonymousTag())
		_ = enc.EndContainer()
		encoded, err := enc.Bytes()
		if err != nil {
			return list, contract.StatusFailure
		}
		masked, ok := im.MaskFabricScoped(encoded, scope)
		if !ok {
			return list, contract.StatusFailure
		}
		// The array's opener and end alone: the entry is another fabric's.
		if len(masked) > 2 {
			out = reflect.Append(out, list.Index(i))
		}
	}
	return out, contract.StatusSuccess
}

// stampAccessingFabric returns value with the FabricIndex of every entry
// set to fabric: a list (or a single struct) whose element is a struct, or
// a pointer to one, with a field FabricIndex of an 8-bit unsigned type
// or a pointer to one —
// the name every generated struct gives field 254 (cluster/spec/*/
// definition_gen.go), and the module's hand-decoded entry types. The
// result is a copy: the request's value, which a group write hands every
// resolved location, is not changed. A value of any other shape is
// returned as it is.
func stampAccessingFabric(value any, fabric datatype.FabricIndex) any {
	rv := reflect.ValueOf(value)
	if !rv.IsValid() {
		return value
	}
	switch rv.Kind() {
	case reflect.Slice:
		if _, octets := value.([]byte); octets || !stampable(rv.Type().Elem()) {
			return value
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := range rv.Len() {
			out.Index(i).Set(stampedCopy(rv.Index(i), fabric))
		}
		return out.Interface()
	case reflect.Struct, reflect.Pointer:
		if !stampable(rv.Type()) {
			return value
		}
		return stampedCopy(rv, fabric).Interface()
	default:
		return value
	}
}

// stampable reports whether t is a struct, or a pointer to one, with a
// settable FabricIndex field of an 8-bit unsigned type or a pointer to
// one: [datatype.FabricIndex], as the generated structs carry it, or a
// plain uint8 of a host's own struct. The kind decides, as
// im.eventPayloadFabricIndex reads the field.
func stampable(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	f, ok := t.FieldByName("FabricIndex")
	if !ok || !f.IsExported() || len(f.Index) != 1 {
		return false
	}
	ft := f.Type
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	return ft.Kind() == reflect.Uint8
}

// stampedCopy returns a copy of the struct (or of the struct behind the
// pointer) el with FabricIndex set to fabric; a nil pointer stays nil.
func stampedCopy(el reflect.Value, fabric datatype.FabricIndex) reflect.Value {
	if el.Kind() == reflect.Pointer {
		if el.IsNil() {
			return el
		}
		cp := reflect.New(el.Type().Elem())
		cp.Elem().Set(el.Elem())
		setFabricIndex(cp.Elem(), fabric)
		return cp
	}
	cp := reflect.New(el.Type()).Elem()
	cp.Set(el)
	setFabricIndex(cp, fabric)
	return cp
}

func setFabricIndex(st reflect.Value, fabric datatype.FabricIndex) {
	f := st.FieldByName("FabricIndex")
	if f.Kind() == reflect.Pointer {
		v := reflect.New(f.Type().Elem())
		v.Elem().SetUint(uint64(fabric))
		f.Set(v)
		return
	}
	f.SetUint(uint64(fabric))
}
