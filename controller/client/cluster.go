// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// Errors of [Cluster.Decoded].
var (
	// ErrUntyped: the value has no type to decode it by — an attribute of a
	// named or unknown cluster, or one the definition does not know. The
	// node comes with it.
	ErrUntyped = spec.ErrUntyped
	// ErrNoValue: the image holds no value of the attribute.
	ErrNoValue = errors.New("client: no value")
)

// Cluster is one cluster of an endpoint of the image: its values, its
// DataVersion and its shape — the analysis matter.js's PeerBehavior makes
// of a discovered cluster (node/client/PeerBehavior.ts:403-467 at 2fc8945be)
// from the cluster's global attributes (ClientStructure.ts:890-973). Its
// methods are safe for concurrent use.
type Cluster struct {
	// mu is the owning Node's lock (Node.mu), shared by the structure and
	// every Endpoint and Cluster of the image; it guards this cluster's
	// fields.
	mu    *sync.RWMutex
	id    datatype.ClusterID
	cache *cache
	// desc is what the cluster is in the Matter version the peer is
	// described in ([structure.describePeer] replaces it); read without mu.
	desc atomic.Pointer[description]

	// in are the shape's inputs as the structure last read them
	// (ClientStructure.ts:898-944).
	in shapeInput
	// current is the shape the structure built and keeps (the cluster's
	// behavior), nil until there is one or after a definition change reset
	// it; pending is one built for an installed endpoint, which the next
	// structural change applies (pendingBehavior); injected is the shape the
	// endpoint exposes (endpoint.behaviors.supported).
	current, pending, injected *shape
	// pendingDelete: the peer's ServerList dropped the cluster.
	pendingDelete bool
}

// shapeInput are a cluster's shape inputs: the fields matter.js keeps on a
// ClusterStructure (ClientStructure.ts:1909-1925).
type shapeInput struct {
	revision    uint64
	hasRevision bool
	featureMap  uint32
	hasFeatures bool
	// attributes is the sorted AttributeList, or the ids received; nil
	// while there is neither.
	attributes            []datatype.AttributeID
	attributeListReported bool
	commands, generated   []datatype.CommandID
}

// shape is a cluster's analysed shape — DiscoveredShapeAnalysis
// (PeerBehavior.ts:403-467).
type shape struct {
	revision              uint16
	featureMap            uint32
	features              []string
	attributes            []datatype.AttributeID
	attributeListReported bool
	accepted, generated   []datatype.CommandID
	extraAttrs            []datatype.AttributeID
	extraCmds             []datatype.CommandID
}

// description is what a cluster is in one Matter version: its definition,
// nil for a named or unknown cluster, and its name.
type description struct {
	version *schema.VersionProfile
	def     *spec.Cluster
	name    string
}

// describe is what the cluster id is in version, named: the definition's
// name, schema's, or "Cluster$<hex>" (PeerBehavior.ts:399-401, :426-427).
func describe(version *schema.VersionProfile, id datatype.ClusterID) *description {
	d := &description{version: version, def: spec.DefinitionsOf(version).Cluster(id)}
	switch name, ok := version.ClusterName(id); {
	case d.def != nil:
		d.name = d.def.Name
	case ok:
		d.name = name
	default:
		d.name = unknownName("Cluster", id)
	}
	return d
}

// newCluster is the structure of cluster id over its cache — #clusterFor
// (ClientStructure.ts:1150-1168) — described in version.
func newCluster(mu *sync.RWMutex, version *schema.VersionProfile, id datatype.ClusterID, c *cache) *Cluster {
	cl := &Cluster{mu: mu, id: id, cache: c}
	cl.desc.Store(describe(version, id))
	return cl
}

// unknownName is createUnknownName (PeerBehavior.ts:399-401).
func unknownName[T ~uint32](prefix string, id T) string {
	return prefix + "$" + strconv.FormatUint(uint64(id), 16)
}

// readInput updates the shape's inputs from the cache's global attributes —
// #synchronizeCluster's reading (ClientStructure.ts:898-944): the revision
// only when a number (:907-909), the FeatureMap when a number (:911-913;
// the TypeScript value is the decoded bitmap), a non-empty AttributeList
// authoritative and else the ids received (:915-931), the command lists
// when lists (:933-943). The caller holds the lock.
func (c *Cluster) readInput() {
	values := c.cache.values
	if v, ok := values[spec.AttrClusterRevision]; ok && isUint(v) {
		c.in.revision, c.in.hasRevision = v.El.Uint, true
	}
	if v, ok := values[spec.AttrFeatureMap]; ok && isUint(v) && v.El.Uint <= 0xFFFF_FFFF {
		c.in.featureMap, c.in.hasFeatures = uint32(v.El.Uint), true
	}
	reported := idList[datatype.AttributeID](values[spec.AttrAttributeList])
	c.in.attributeListReported = len(reported) > 0
	if c.in.attributeListReported {
		c.in.attributes = reported
	} else if len(values) > 0 {
		received := make([]datatype.AttributeID, 0, len(values))
		for id := range values {
			received = append(received, id)
		}
		slices.Sort(received)
		c.in.attributes = received
	}
	if v, ok := values[spec.AttrAcceptedCommandList]; ok && isList(v) {
		c.in.commands = idList[datatype.CommandID](v)
	}
	if v, ok := values[spec.AttrGeneratedCommandList]; ok && isList(v) {
		c.in.generated = idList[datatype.CommandID](v)
	}
}

// buildable: something useful exists — any attributes, commands or
// generated commands (ClientStructure.ts:946-953).
func (c *Cluster) buildable() bool {
	return len(c.in.attributes) > 0 || len(c.in.commands) > 0 || len(c.in.generated) > 0
}

// analyse is DiscoveredShapeAnalysis (PeerBehavior.ts:422-467): the
// revision (a reported one below 1 is none, :429-434), the features the
// FeatureMap names, and the ids the definition does not know (:443-455).
// The caller holds the lock.
func (c *Cluster) analyse() *shape {
	def := c.Definition()
	s := &shape{
		featureMap:            c.in.featureMap,
		attributes:            slices.Clone(c.in.attributes),
		attributeListReported: c.in.attributeListReported,
		accepted:              slices.Clone(c.in.commands),
		generated:             slices.Clone(c.in.generated),
	}
	if c.in.hasRevision && c.in.revision >= 1 && c.in.revision <= 0xFFFF {
		s.revision = uint16(c.in.revision)
	}
	// The features are named by the schema, which knows every snapshot
	// cluster, generated definition or not (matter.clusters(shape.id) at
	// PeerBehavior.ts:425-426 resolves a named cluster's model).
	s.features = c.version().ClusterFeatureNames(c.id, c.in.featureMap)
	for _, id := range s.attributes {
		if isGlobal(id) || (def != nil && def.Attribute(id) != nil) {
			continue
		}
		s.extraAttrs = append(s.extraAttrs, id)
	}
	for _, id := range s.accepted {
		if def != nil && (def.Command(id, spec.Request) != nil || def.Command(id, spec.Response) != nil) {
			continue
		}
		s.extraCmds = append(s.extraCmds, id)
	}
	return s
}

// isGlobal is AttributeModel.isGlobal / AttributeId.isGlobal: the global
// attribute ids (Matter Core §7.13).
func isGlobal(id datatype.AttributeID) bool {
	return id >= spec.AttrGeneratedCommandList && id <= spec.AttrClusterRevision
}

func isUint(n spec.Node) bool {
	return n.El.Type >= tlv.TypeUnsignedInt1 && n.El.Type <= tlv.TypeUnsignedInt8
}

func isList(n spec.Node) bool { return n.El.Type == tlv.TypeArray || n.El.Type == tlv.TypeList }

// idList is the sorted numeric entries of a list node — the
// filter(typeof === "number") and sort of ClientStructure.ts:918-942; nil
// for a node that is not a list.
func idList[T ~uint32](n spec.Node) []T {
	if !isList(n) {
		return nil
	}
	out := make([]T, 0, len(n.Children))
	for _, e := range n.Children {
		if isUint(e) && e.El.Uint <= 0xFFFF_FFFF {
			out = append(out, T(e.El.Uint))
		}
	}
	slices.Sort(out)
	return out
}

// ID is the cluster id.
func (c *Cluster) ID() datatype.ClusterID { return c.id }

// version is the Matter version the cluster is described in.
func (c *Cluster) version() *schema.VersionProfile { return c.desc.Load().version }

// Name is the cluster's name: its definition's, the schema's for a named
// cluster, "Cluster$<hex>" for an unknown one.
func (c *Cluster) Name() string { return c.desc.Load().name }

// Definition is the cluster's generated definition in the Matter version the
// peer is described in ([Node.Version]), nil for a named or unknown cluster
// and on nil, a cluster the endpoint does not have.
func (c *Cluster) Definition() *spec.Cluster {
	if c == nil {
		return nil
	}
	return c.desc.Load().def
}

// exposed is the shape the endpoint exposes, nil when not ready.
func (c *Cluster) exposed() *shape {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.injected
}

// Ready reports whether the cluster has a shape: something useful arrived
// (ClientStructure.ts:946-953). A cluster that is not ready is not
// announced.
func (c *Cluster) Ready() bool { return c.exposed() != nil }

// Revision is the peer's ClusterRevision; when it reported none or one
// below 1 the model's — the snapshot's revision of the cluster, 1 for a
// cluster the snapshot does not know (PeerBehavior.ts:426-434 at
// 2fc8945be: the revision override only for a valid, differing one;
// PeerBehaviorTest "tolerates a peer that does not report a revision").
// 0 while the cluster has no shape.
func (c *Cluster) Revision() uint16 {
	s := c.exposed()
	if s == nil {
		return 0
	}
	if s.revision != 0 {
		return s.revision
	}
	if rev, ok := c.version().ClusterRevision(c.id); ok {
		return rev
	}
	return 1
}

// FeatureMap is the peer's FeatureMap.
func (c *Cluster) FeatureMap() uint32 {
	if s := c.exposed(); s != nil {
		return s.featureMap
	}
	return 0
}

// Features are the codes of the features the FeatureMap sets
// (schema.VersionProfile.ClusterFeatureNames), nil for a cluster the snapshot does not
// know or whose FeatureMap sets none.
func (c *Cluster) Features() []string {
	if s := c.exposed(); s != nil {
		return slices.Clone(s.features)
	}
	return nil
}

// AttributeList is the peer's AttributeList, sorted — or, when
// AttributeListReported is false, the ids of the values received
// (ClientStructure.ts:915-931).
func (c *Cluster) AttributeList() []datatype.AttributeID {
	if s := c.exposed(); s != nil {
		return slices.Clone(s.attributes)
	}
	return nil
}

// AttributeListReported reports whether AttributeList is the peer's list.
func (c *Cluster) AttributeListReported() bool {
	if s := c.exposed(); s != nil {
		return s.attributeListReported
	}
	return false
}

// AcceptedCommands is the peer's AcceptedCommandList, sorted.
func (c *Cluster) AcceptedCommands() []datatype.CommandID {
	if s := c.exposed(); s != nil {
		return slices.Clone(s.accepted)
	}
	return nil
}

// GeneratedCommands is the peer's GeneratedCommandList, sorted.
func (c *Cluster) GeneratedCommands() []datatype.CommandID {
	if s := c.exposed(); s != nil {
		return slices.Clone(s.generated)
	}
	return nil
}

// Supports reports whether the peer supports the attribute. A global
// attribute always is. Of any other the peer's list decides, and in a cluster
// of the model its conformance too, taken with the peer's features and
// revision: listed though deprecated it is optional, disallowed or excluded
// by the features it is not there at all. Mirrors matter.js
// packages/node/src/node/client/PeerBehavior.ts:386-397 and
// PeerBehavior.ts:478-507 at 2fc8945be; the cases are in
// PeerBehaviorTest.ts:275-351.
func (c *Cluster) Supports(attr datatype.AttributeID) bool {
	if isGlobal(attr) {
		return true
	}
	s := c.exposed()
	if s == nil || !slices.Contains(s.attributes, attr) {
		return false
	}
	def := c.Definition()
	if def == nil {
		return true
	}
	a := def.Attribute(attr)
	if a == nil {
		return true
	}
	ctx := peerContext{FeatureContext: spec.Context(def, s.featureMap), revision: c.Revision()}
	return a.Conformance.Applicability(ctx) != schema.ApplicabilityNone ||
		a.Conformance.ApplicabilityDeprecatedOptional(ctx) != schema.ApplicabilityNone
}

// peerContext is a cluster definition's conformance context under the
// peer's features and the revision it reported (a "Rev >= vN" element is
// judged against it, PeerBehaviorTest "judges a revision-conformant
// element against the revision the peer sent").
type peerContext struct {
	schema.FeatureContext
	revision uint16
}

func (p peerContext) Revision() uint16 { return p.revision }

// SupportsCommand reports whether the peer accepts the command: it lists
// it in its AcceptedCommandList (PeerBehavior.ts:450-455,
// ClientBehaviorBacking.ts:37-43).
func (c *Cluster) SupportsCommand(cmd datatype.CommandID) bool {
	s := c.exposed()
	return s != nil && slices.Contains(s.accepted, cmd)
}

// Extra returns the attribute and command ids the peer lists and the
// definition does not know — every id of a named or unknown cluster
// (PeerBehavior.ts:444-455), global attributes aside. matter.js names them
// "attr$<hex>" (:252-255).
func (c *Cluster) Extra() (attrs []datatype.AttributeID, cmds []datatype.CommandID) {
	if s := c.exposed(); s != nil {
		return slices.Clone(s.extraAttrs), slices.Clone(s.extraCmds)
	}
	return nil, nil
}

// Version is the cluster's DataVersion; ok false is an unknown version
// (DatasourceCache.ts:87-88).
func (c *Cluster) Version() (version datatype.DataVersion, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cache.version, c.cache.hasVersion
}

// Value returns the attribute's value as the peer reported it; false for
// a nil Cluster — an [Endpoint.Cluster] the image does not hold — so a
// generated <cluster>def.StateFrom over it reports every attribute absent.
// It implements [spec.Values].
func (c *Cluster) Value(attr datatype.AttributeID) (spec.Node, bool) {
	if c == nil {
		return spec.Node{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.cache.values[attr]
	return v, ok
}

// Decoded returns the attribute's value decoded by its type
// ([spec.DecodeAttribute]): a global attribute by its own type, whatever
// the cluster (InputChunk.ts:105-110); a struct, or a list of structs,
// through the definition as the generated type; every other value at its
// widest Go type — an unsigned integer, enum or bitmap as uint64, a
// signed integer as int64, a list as []any, whatever the attribute's
// width (a uint8 attribute of 20 is uint64(20)). A value without a type —
// of a named or unknown cluster, or an attribute the definition does not
// know — is the node with [ErrUntyped]; TLV null is nil.
//
// It is the untyped form, for a cluster without a definition and for one
// attribute at a time. The typed form is the generated package's
// StateFrom over the cluster (onoffdef.StateFrom(ep.Cluster(onoffdef.ClusterID))):
// every attribute in its field's type, and the ones the image lacks.
func (c *Cluster) Decoded(attr datatype.AttributeID) (any, error) {
	n, ok := c.Value(attr)
	if !ok {
		return nil, ErrNoValue
	}
	return spec.DecodeAttribute(c.Definition(), attr, n)
}
