// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/deviceseam"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// ErrPolicyMismatch is the refusal of [Aggregator.Add] (or Replace) of an
// endpoint composed under surface policies other than the node's
// [Config].Surface — a
// device built with another device.Options.Surface. Policies hold for the
// whole node; a rule for one device is a policy that judges by
// [surface.Element].Endpoint.
var ErrPolicyMismatch = errors.New("node: the endpoint was composed under other surface policies than the node's")

// AggregatorSurfaceKey is the key the Aggregator endpoint has in
// [Node.Surface]. It is reserved: [Aggregator.Add] refuses an endpoint, or
// a part, whose rendered StableKey equals it ([ErrReservedKey]).
const AggregatorSurfaceKey = "aggregator"

// ErrReservedKey is the refusal of [Aggregator.Add] (or Replace) of an
// endpoint, or a part, whose rendered StableKey is [AggregatorSurfaceKey].
var ErrReservedKey = errors.New("node: the endpoint's key is reserved")

// aheadByCluster are the root servers' declarations of their
// ahead-of-matter.js elements (surface.AheadSet), by cluster id: the node
// tags each root feature its configuration selects and a declaration
// names with its register row, which the reference policy refuses unless
// [Config].Surface enables it.
var aheadByCluster = map[datatype.ClusterID]surface.AheadSet{
	tsdef.ClusterID:      mattercore.TimeSynchronizationAhead,
	netcommdef.ClusterID: mattercore.NetworkCommissioningAhead,
	gencommdef.ClusterID: mattercore.GeneralCommissioningAhead,
}

// AheadRows returns every "Ahead of matter.js" register ID the module's
// server declarations name — the root servers' and the device layer's —
// sorted and once each: the rows a host enables in [Config].Surface's
// Extensions (surface.Policies.Extensions) to select their elements on
// the root and on a device. The one answer to "which extensions exist"
// (ADR 0030 Consequences; ADR 0025 principle 2). It lists the open rows
// only: a row that closed because matter.js caught up leaves the list
// with the release that closes it.
func AheadRows() []string {
	var out []string
	for _, s := range aheadByCluster {
		out = append(out, s.IDs()...)
	}
	out = append(out, deviceseam.AheadRows()...)
	slices.Sort(out)
	return slices.Compact(out)
}

// rootFeatures is the FeatureMap selection cfg makes for each root server
// [aheadByCluster] names: TimeSynchronization's features
// ([Config].TimeSynchronization; none without it, no entry when it is
// disabled) and NetworkCommissioning's network interface — Wi-Fi with
// the Wi-Fi commissioning seam, Ethernet otherwise.
func rootFeatures(cfg *Config) map[datatype.ClusterID]uint32 {
	out := map[datatype.ClusterID]uint32{}
	if off, tc := timeSynchronizationOf(cfg.TimeSynchronization); !off {
		var f uint32
		if tc != nil {
			f = uint32(tc.Features)
		}
		out[tsdef.ClusterID] = f
	}
	if cfg.Commissioning.TermsAndConditions != nil {
		out[gencommdef.ClusterID] = uint32(gencommdef.FeatureTermsAndConditions)
	}
	if cfg.Network.WiFi != nil && cfg.Network.WiFi.Driver != nil {
		out[netcommdef.ClusterID] = mattercore.NetworkCommFeatureWiFi
	} else {
		out[netcommdef.ClusterID] = mattercore.NetworkCommFeatureEthernet
	}
	return out
}

// rootCandidates are the root's candidate elements: one feature per bit
// cfg selects that a root server's declaration names, tagged with its
// register row, host-declared and not mandatory, by cluster then bit.
// A selected element no declaration names is no candidate.
func rootCandidates(cfg *Config) []surface.Element {
	selected := rootFeatures(cfg)
	ids := slices.Sorted(maps.Keys(aheadByCluster))
	var out []surface.Element
	for _, cid := range ids {
		set := aheadByCluster[cid]
		for x := selected[cid]; x != 0; x &= x - 1 {
			bit := uint32(1) << bits.TrailingZeros32(x)
			row := set.Row(surface.KindFeature, bit)
			if row == "" {
				continue
			}
			out = append(out, surface.Element{
				Cluster: cid, Kind: surface.KindFeature, ID: bit,
				Provenance: surface.ProvenanceHostDeclared, Reference: surface.Reference{Ahead: row},
			})
		}
	}
	return out
}

// validateAndComposeRoot validates cfg, its surface policies included
// ([Config.Validate]), then decides the
// root's feature surface ([composeRoot]).
func validateAndComposeRoot(cfg *Config) ([]surface.Decision, []surface.Element, error) {
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	return composeRoot(cfg)
}

// composeRoot judges the root's feature candidates by cfg.Surface before
// the root servers are built: a refusal fails [New]; a feature a policy
// removes — a custom one, or the level — leaves cfg's selection
// (TimeSynchronization's features, copied first). It returns the
// decisions, which [Node.Surface] reports, and the candidates.
func composeRoot(cfg *Config) ([]surface.Decision, []surface.Element, error) {
	cands := rootCandidates(cfg)
	for i := range cands {
		cands[i].Levels = surface.ElementLevels(cands[i])
	}
	kept, decisions, err := surface.Evaluate(cands, cfg.Surface)
	if err != nil {
		return decisions, cands, fmt.Errorf("node: the root endpoint: %w", err)
	}
	keep := make(map[surface.Element]bool, len(kept))
	for _, e := range kept {
		keep[e] = true
	}
	for _, e := range cands {
		if keep[e] {
			continue
		}
		switch e.Cluster {
		case tsdef.ClusterID:
			if ts, ok := cfg.TimeSynchronization.(TimeSynchronizationFeatures); ok {
				ts.Features &^= tsdef.Feature(e.ID)
				cfg.TimeSynchronization = ts
			}
		case gencommdef.ClusterID:
			// The one selectable bit is the feature itself.
			cfg.Commissioning.TermsAndConditions = nil
		}
		// The Thread bit is never selected (rootFeatures).
	}
	return decisions, cands, nil
}

// rootNodeType is the Matter RootNode device type (0x0016).
const rootNodeType datatype.DeviceTypeID = 0x0016

// rootClusterElement is the candidate of the root cluster id that
// [Node.levelRootClusters] judges: mandatory when the RootNode device type
// may mandate it at the pin, host-declared when the configuration adds
// it (configured), a kit default otherwise.
func rootClusterElement(version *schema.VersionProfile, id datatype.ClusterID, configured bool) surface.Element {
	el := surface.Element{Cluster: id, Kind: surface.KindCluster, ID: uint32(id), Provenance: surface.ProvenanceKitDefault}
	switch {
	case rootMandatory(version, id):
		el.Provenance, el.Mandatory = surface.ProvenanceDeviceType, true
	case configured:
		el.Provenance = surface.ProvenanceHostDeclared
	default:
	}
	el.Levels = surface.ElementLevels(el)
	return el
}

// rootMandatory reports whether the RootNode device type may mandate the
// server cluster id at the pin: its requirement's conformance
// (schema.VersionProfile.DeviceTypeClusterRequirement) is "M", or mandatory under a
// condition — a name, a negated name, "|" or "&" of those, or an otherwise
// list with such a term. Groupcast's "GroupcastListenerCond,
// GroupcastSenderCond, O" is one: the device types a host adds later
// assert GroupcastListenerCond on the root (schema/devicetype_requirements_gen.go),
// which the root's clusters are judged before. An element the pin may
// mandate is never removed by an operator-side policy (ADR 0030
// decision 3); the level keeps it.
func rootMandatory(version *schema.VersionProfile, id datatype.ClusterID) bool {
	r, ok := version.DeviceTypeClusterRequirement(rootNodeType, id, schema.RequirementServerCluster)
	return ok && mayBeMandatory(r.Conformance)
}

// mayBeMandatory reports whether a device-type conformance makes its
// element mandatory under some set of conditions.
func mayBeMandatory(c schema.Conformance) bool {
	switch c.Op {
	case schema.ConfMandatory, schema.ConfName, schema.ConfNot, schema.ConfOr, schema.ConfAnd:
		return true
	case schema.ConfOtherwise:
		return slices.ContainsFunc(c.Args, mayBeMandatory)
	default:
		return false
	}
}

// buildLevelledRoot builds the root's servers (buildRoot) and judges its
// clusters ([Node.levelRootClusters]).
func (n *Node) buildLevelledRoot(ctx context.Context, d rootDeps) error {
	root, err := buildRoot(ctx, d)
	if err != nil {
		return fmt.Errorf("node: %w", err)
	}
	n.root = root
	return n.levelRootClusters()
}

// levelRootClusters judges the root's clusters once they are built: one
// KindCluster candidate per mounted root server — mandatory when the
// RootNode device type may mandate it at the pin ([rootMandatory]),
// host-declared for the servers the configuration adds
// ([RootClusters.configured]), a kit default otherwise. A cluster a policy
// removes is not mounted: the level removes an optional root cluster it
// does not know. The root is never withheld: a cluster the pin may mandate
// is kept, "kept: mandatory at pin (absent at level <L>)" — Groupcast below
// 1.6.0 (parity/levels, measured).
// The root servers' own optional elements are not level-controlled
// ([Node.Surface] records them, surface.Policies.ServerInternal).
func (n *Node) levelRootClusters() error {
	configured := map[datatype.ClusterID]bool{}
	for _, s := range n.root.configured() {
		configured[s.MatterDescribe().ID] = true
	}
	absent := endpoint.VersionDecisions(n.version, "", n.root.servers)
	foreign := map[datatype.ClusterID]bool{}
	for _, d := range absent {
		if d.Kind == surface.KindCluster {
			foreign[d.Cluster] = true
		}
	}
	cands := make([]surface.Element, 0, len(n.root.servers))
	for _, s := range n.root.servers {
		if foreign[s.MatterDescribe().ID] {
			continue
		}
		id := s.MatterDescribe().ID
		cands = append(cands, rootClusterElement(n.version, id, configured[id]))
	}
	kept, decisions, err := surface.Evaluate(cands, n.cfg.Surface)
	if err != nil {
		return fmt.Errorf("node: the root endpoint: %w", err)
	}
	keep := map[datatype.ClusterID]bool{}
	for _, e := range kept {
		keep[datatype.ClusterID(e.ID)] = true
	}
	servers := slices.DeleteFunc(slices.Clone(n.root.servers), func(s contract.ClusterServer) bool { return !keep[s.MatterDescribe().ID] })
	if len(servers) != len(n.root.servers) {
		n.root.servers = servers
		n.root.Descriptor.SetServerListProvider(clusterIDsOf(servers))
	}
	n.rootDecisions = append(append(n.rootDecisions, absent...), decisions...)
	n.rootCandidates = append(n.rootCandidates, cands...)
	return nil
}

// surfaceEntry is one endpoint an added [Endpoint] brings: the endpoint
// itself or one of its parts, with its rendered key and its reporter when
// it has one.
type surfaceEntry struct {
	key      string
	spec     EndpointSpec
	reporter surface.Reporter
}

// surfaceEntries are ep and its parts, depth first: ep reports through
// itself or its Spec's source, a part through its Spec's source.
func surfaceEntries(ep Endpoint) []surfaceEntry {
	spec := ep.Spec()
	top := surfaceEntry{key: endpoint.RenderSourceKey(spec.StableKey), spec: spec}
	if r, ok := ep.(surface.Reporter); ok {
		top.reporter = r
	} else if r, ok := spec.Source.(surface.Reporter); ok {
		top.reporter = r
	}
	out := []surfaceEntry{top}
	var parts func([]EndpointSpec)
	parts = func(specs []EndpointSpec) {
		for i := range specs {
			p := &specs[i]
			e := surfaceEntry{key: endpoint.RenderSourceKey(p.StableKey), spec: *p}
			if r, ok := p.Source.(surface.Reporter); ok {
				e.reporter = r
			}
			out = append(out, e)
			parts(p.Parts)
		}
	}
	parts(spec.Parts)
	return out
}

// duplicateKey returns the first key entries — an endpoint and its parts
// — hold twice.
func duplicateKey(entries []surfaceEntry) (string, bool) {
	seen := make(map[string]bool, len(entries))
	for i := range entries {
		if seen[entries[i].key] {
			return entries[i].key, true
		}
		seen[entries[i].key] = true
	}
	return "", false
}

// uniqueIDOf is the UniqueID the endpoint of entries serves, its own or
// derived; its parts serve none.
func (n *Node) uniqueIDOf(entries []surfaceEntry) string {
	return entries[0].spec.UniqueID(n.persisted.salt)
}

// checkSurface refuses ep when it, or one of its parts, has a reserved
// key ([ErrReservedKey]): [AggregatorSurfaceKey], or the stable key of the
// node's own OTA provider endpoint, which the default snapshot would hold
// twice; or when it reports a surface composed under policies other than the node's
// ([ErrPolicyMismatch]). An endpoint without a reporter — a host's own Spec type —
// passes the second check. A tree that holds one key twice — ep and a part, or two
// parts — is refused with [ErrDuplicateKey]: its assembly, and every later one, would
// fail on two Specs under one key, as matter.js refuses an inserted tree whose
// endpoints claim one number (packages/node/src/endpoint/properties/Parts.ts:195-203 at
// 2fc8945be, #validateInsertion; on a ready owner, :54-57). An entry whose key renders
// empty — a nil part key, or a key whose String is "" — is refused first with
// [ErrNoStableKey]: the assembly refuses a Spec without a StableKey, so such a tree
// would fail the node's start or every later reassembly. A stated UniqueID that is the
// OTA provider endpoint's is refused with [endpoint.ErrUniqueIDShared], whether the
// node serves the provider or not, as its key is. It returns ep's surface entries,
// which the caller hands [Node.recordWithheld] once its set accepted ep's key.
func (n *Node) checkSurface(ep Endpoint) ([]surfaceEntry, error) {
	entries := surfaceEntries(ep)
	for i := range entries {
		if entries[i].key != "" {
			continue
		}
		if i == 0 {
			return nil, fmt.Errorf("%w: its key renders empty", ErrNoStableKey)
		}
		return nil, fmt.Errorf("%w: part %d of %q (depth first)", ErrNoStableKey, i, entries[0].key)
	}
	if k, ok := duplicateKey(entries); ok {
		return nil, fmt.Errorf("%w: %s twice in one endpoint's tree", ErrDuplicateKey, k)
	}
	for i := range entries {
		e := &entries[i]
		if e.key == AggregatorSurfaceKey {
			return nil, fmt.Errorf("%w: %q is the Aggregator's key in Node.Surface (node.AggregatorSurfaceKey)", ErrReservedKey, e.key)
		}
		if e.key == otaProviderKey.String() {
			return nil, fmt.Errorf("%w: %q is the key of the node's OTA provider endpoint", ErrReservedKey, e.key)
		}
		if e.reporter == nil {
			continue
		}
		if got := e.reporter.Surface().Policies; got != n.surfaceDigest {
			return nil, fmt.Errorf("%w: endpoint %q (policies %x…, the node's %x…)", ErrPolicyMismatch, e.key, got[:4], n.surfaceDigest[:4])
		}
	}
	if uid := n.uniqueIDOf(entries); uid == (&EndpointSpec{StableKey: otaProviderKey}).UniqueID(n.persisted.salt) {
		return nil, fmt.Errorf("%w: %s and the node's OTA provider endpoint: %q", endpoint.ErrUniqueIDShared, entries[0].key, uid)
	}
	return entries, nil
}

// recordWithheld records each entry the specification level withheld
// (its report lists withheld elements; device.New returned the device
// with a surface.WithheldError) for [Node.Surface], drops the surface
// persisted for it, and returns a *surface.WithheldError naming the
// first; an entry that is not withheld clears an earlier record under its
// key. An entry whose key held reports as one the set serves — a refused
// duplicate Add, a refused Replace — is neither recorded nor has its
// surface dropped: the refused call leaves the served endpoint's record
// as it was, and its error is still returned. The caller holds the
// Aggregator's lock, so the set does not change in between.
func (n *Node) recordWithheld(ctx context.Context, entries []surfaceEntry, held func(key string) bool) error {
	n.withheldMu.Lock()
	defer n.withheldMu.Unlock()
	var first error
	for i := range entries {
		e := &entries[i]
		if e.reporter == nil {
			continue
		}
		r := e.reporter.Surface()
		served := held != nil && held(e.key)
		if len(r.Withheld) == 0 {
			if !served {
				delete(n.withheld, e.key)
			}
			continue
		}
		if served {
			if first == nil {
				first = &surface.WithheldError{Endpoint: e.key, Elements: slices.Clone(r.Withheld), Report: r}
			}
			continue
		}
		if n.withheld == nil {
			n.withheld = map[string]SurfaceReport{}
		}
		n.withheld[e.key] = r
		// A withheld endpoint serves nothing: no surface is persisted for
		// it, and its return is a first assembly (surface_stability.go).
		n.persisted.forgetSurface(ctx, e.key)
		if first == nil {
			first = &surface.WithheldError{Endpoint: e.key, Elements: slices.Clone(r.Withheld), Report: r}
		}
	}
	return first
}

// dropWithheld forgets the withheld record under key — a Remove or Forget
// of a device the level withheld, which no partition ever held — and
// reports whether there was one.
func (n *Node) dropWithheld(key string) bool {
	n.withheldMu.Lock()
	defer n.withheldMu.Unlock()
	if _, ok := n.withheld[key]; !ok {
		return false
	}
	delete(n.withheld, key)
	return true
}

// Surface reports the node's surface: the digest of [Config].Surface, the
// root's decisions (its ahead-of-matter.js features, [AheadRows]), the
// effective surface — the root endpoint (key "") from the root's servers,
// the Aggregator endpoint ([AggregatorSurfaceKey]) from its servers, and
// every endpoint added to the [Aggregator] and each of its parts, ordered
// by key — and the decisions and withheld elements of every endpoint
// that reports its own surface (a device.Device), in the same order. An
// endpoint without a reporter is read from its source's servers, with no
// decisions.
//
// Once the node has assembled its topology (at [Node.Start]) the effective
// surface is the assembled one and the report says so (Assembled): every
// endpoint of the topology as a controller's wildcard read returns it —
// the clusters the endpoint assembler mounts on a bridged endpoint
// (Descriptor, BridgedDeviceBasicInformation, Identify, Groups,
// ScenesManagement, Binding), the measurement clusters and the device
// types its Descriptor lists, BridgedNode included — each with its number.
// An endpoint without a stable key other than the root and the Aggregator
// has the key "@" and its number. Before the first assembly it is the
// device-level view: as for a device, the clusters the endpoint assembler
// mounts are not part of it. Changed lists the surface changes the node
// announced ([Node.Start], [Aggregator.Add], Replace, Batch): the last 100.
//
// Under a specification level ([Config].Surface's Level) the report names
// the level; the root's decisions include its clusters (levelRootClusters)
// and, for the root and the Aggregator endpoint, a keep decision on every
// served element the level does not know that no candidate decided
// (surface.Policies.ServerInternal); and an endpoint the level withheld at
// Add or Replace appears with its decisions and withheld elements, not in
// the effective surface.
func (n *Node) Surface() SurfaceReport {
	policies := n.cfg.Surface
	rep := policies.Report()
	rep.Policies, rep.Decisions, rep.Changed = n.surfaceDigest, slices.Clone(n.rootDecisions), n.announcedChanges()
	if topo := n.br.Topology(); topo != nil {
		return n.assembledReport(rep, topo)
	}
	if n.root != nil {
		rep.Effective.Root = endpoint.SurfaceEndpoint(n.version, "", n.root.Servers())
		rep.Decisions = append(rep.Decisions, policies.ServerInternal(rep.Effective.Root, n.rootCandidates)...)
	}
	var entries []reportEntry
	if n.aggServers != nil {
		agg := endpoint.SurfaceEndpoint(n.version, AggregatorSurfaceKey, n.aggServers)
		entries = append(entries, reportEntry{ep: agg, decisions: policies.ServerInternal(agg, nil)})
	}
	if n.agg != nil {
		for _, ep := range n.agg.all() {
			own := surfaceEntries(ep)
			for i := range own {
				e := &own[i]
				if e.reporter == nil {
					entries = append(entries, reportEntry{ep: plainSurface(n.version, e.key, e.spec), decisions: plainDecisions(n.version, e.key, e.spec)})
					continue
				}
				r := e.reporter.Surface()
				for i, x := range r.Effective.Endpoints {
					en := reportEntry{ep: x}
					if i == 0 {
						en.decisions, en.withheld = r.Decisions, r.Withheld
					}
					entries = append(entries, en)
				}
			}
		}
	}
	return n.withEntries(rep, entries)
}

// assembledReport completes rep from the assembled topology
// ([Node.Surface]): the root and every endpoint of topo
// (assembledSurface), each with the decisions and withheld elements of
// its reporter and, under a specification level, a keep decision on every
// served element the level does not know that none of those decided
// (surface.Policies.ServerInternal) — on a bridged endpoint the elements
// of the clusters the endpoint assembler mounts, BridgedDeviceBasicInformation's
// ConfigurationVersion with the D.9 reason. The endpoints the level
// withheld follow as in the device-level view.
func (n *Node) assembledReport(rep SurfaceReport, topo *endpoint.Topology) SurfaceReport {
	policies := n.cfg.Surface
	rep.Assembled = true
	own := map[string]SurfaceReport{}
	plain := map[string][]surface.Decision{}
	if n.agg != nil {
		for _, ep := range n.agg.all() {
			entries := surfaceEntries(ep)
			for i := range entries {
				if e := &entries[i]; e.reporter != nil {
					own[e.key] = e.reporter.Surface()
				} else {
					plain[e.key] = plainDecisions(n.version, e.key, e.spec)
				}
			}
		}
	}
	var entries []reportEntry
	for _, a := range assembledSurface(topo) {
		switch {
		case a.ep.IsRoot():
			rep.Effective.Root = a.surface
			rep.Decisions = append(rep.Decisions, policies.ServerInternal(a.surface, n.rootCandidates)...)
		case a.ep.IsAggregator():
			entries = append(entries, reportEntry{ep: a.surface, decisions: policies.ServerInternal(a.surface, nil)})
		default:
			en := reportEntry{ep: a.surface, decisions: plain[a.key]}
			var decided []surface.Element
			if r, ok := own[a.key]; ok {
				en.decisions, en.withheld = r.Decisions, r.Withheld
				for _, d := range r.Decisions {
					decided = append(decided, d.Element)
				}
			}
			en.decisions = append(en.decisions, policies.ServerInternal(a.surface, decided)...)
			entries = append(entries, en)
		}
	}
	return n.withEntries(rep, entries)
}

// reportEntry is one endpoint of a [SurfaceReport].
type reportEntry struct {
	ep        surface.Endpoint
	decisions []surface.Decision
	withheld  []surface.Element
	// noEndpoint: a withheld endpoint, which serves nothing.
	noEndpoint bool
}

// withEntries is rep with entries and the endpoints the level withheld, in
// the order of their keys.
func (n *Node) withEntries(rep SurfaceReport, entries []reportEntry) SurfaceReport {
	n.withheldMu.Lock()
	for key := range n.withheld {
		r := n.withheld[key]
		entries = append(entries, reportEntry{ep: surface.Endpoint{Key: key}, decisions: r.Decisions, withheld: r.Withheld, noEndpoint: true})
	}
	n.withheldMu.Unlock()
	slices.SortStableFunc(entries, func(a, b reportEntry) int { return cmp.Compare(a.ep.Key, b.ep.Key) })
	for i := range entries {
		e := &entries[i]
		if !e.noEndpoint {
			rep.Effective.Endpoints = append(rep.Effective.Endpoints, e.ep)
		}
		rep.Decisions = append(rep.Decisions, e.decisions...)
		rep.Withheld = append(rep.Withheld, e.withheld...)
	}
	return rep
}

// plainSurface is the surface of an endpoint that does not report its
// own: its source's servers and its device type.
func plainSurface(version *schema.VersionProfile, key string, spec EndpointSpec) surface.Endpoint {
	var servers []contract.ClusterServer
	if spec.Source != nil {
		servers = spec.Source.MatterClusterServers()
	}
	ep := endpoint.SurfaceEndpoint(version, key, servers)
	ep.DeviceTypes = nil
	if spec.DeviceType != 0 {
		id := spec.DeviceType
		ep.DeviceTypes = []surface.DeviceTypeRef{{ID: id, Revision: deviceTypeRevision(version, id)}}
	}
	return ep
}

// plainDecisions are the decisions on what such an endpoint's source lists and
// the version does not have.
func plainDecisions(version *schema.VersionProfile, key string, spec EndpointSpec) []surface.Decision {
	if spec.Source == nil {
		return nil
	}
	return endpoint.VersionDecisions(version, key, spec.Source.MatterClusterServers())
}

// all returns every partition's endpoints, partitions in order, each in
// insertion order.
func (a *Aggregator) all() []Endpoint {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Endpoint
	for _, p := range a.parts {
		out = append(out, p.eps...)
	}
	return out
}
