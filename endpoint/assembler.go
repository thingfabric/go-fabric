// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
)

// Config tunes the assembler. The zero value is *not* valid — a non-zero
// VendorID and ProductID must be supplied: bridged endpoints serve them.
// The node's own label is not the assembler's: the root's BasicInformation
// server (cluster/core) serves it.
type Config struct {
	// Version is the profile of the Matter version the topology is built
	// for; required. Every Descriptor lists its device types at its
	// revisions. A node passes its own; a host with an assembler of its own
	// passes that of its node's version, which the bridge holds it to.
	Version *schema.VersionProfile
	// VendorID is the bridge's IANA-assigned vendor identifier.
	VendorID datatype.VendorID
	// ProductID is the bridge's vendor-assigned product identifier.
	ProductID uint16
	// Groups is the node's group state. When set, every bridged endpoint
	// whose device type mandates the Groups cluster (an on-off light, a
	// plug-in unit, … — schema.VersionProfile.DeviceTypeRequiresServerCluster)
	// serves a real Groups server over it, and a Groups server a source
	// supplies itself is replaced by one: group membership is stack state,
	// as in matter.js (GroupsServer keeps it in the root's
	// GroupKeyManagementServer). nil keeps whatever the source supplies.
	Groups *groups.Manager
	// Fabrics is the node's fabric list (the node passes its store): the
	// assembler hands it to every Binding server an endpoint serves
	// ([mattercore.Binding.SetFabricSource]), which checks a request's
	// write against it. nil leaves the Binding servers without a source,
	// and they refuse every request write — fail closed.
	Fabrics mattercore.FabricSource
	// Persistence keeps a bridged endpoint's controller-written
	// NodeLabel and its scene table across restarts ([Persistence]); the
	// host hands a restored label back as [Spec.NodeLabel]. With Groups
	// set, every bridged endpoint whose device type mandates
	// ScenesManagement (the light device types) serves the stack's
	// ScenesManagement server, in place of any a source supplies — as
	// matter.js mounts ScenesManagementServer for those device types. nil
	// keeps both for the life of the process.
	Persistence Persistence
	// RootDeviceConditions are the device-type conditions the host states
	// for the root endpoint ([Endpoint.DeviceConditions]) — the node's own
	// facts no topology shows, such as LanguageLocale, TimeLocale or
	// UnitLocale. nil states none.
	RootDeviceConditions []string
	// Clock is the time source of the stateful servers the assembler
	// builds per bridged endpoint — the Identify server's IdentifyTime
	// countdown (cluster/core.IdentifyConfig.Clock); nil is [clock.System].
	// A node passes its own (node.Config.Clock).
	Clock clock.Clock
	// UniqueIDSalt is mixed into the UniqueID of every bridged endpoint
	// whose host states none ([Spec.BridgedBasicInformation]). The zero value — the default and
	// the only production setting — keeps each such UniqueID a
	// stable function of its [Spec.StableKey]. A non-zero salt is a
	// development aid: a fresh one per start makes a controller see new devices
	// every time. Never set it in production: Apple Home was observed to
	// recognise accessories by their UniqueIDs across restarts
	// (docs/matter-ecosystem-observations.md). A node sets it from
	// node.Config.RotateUniqueIDs.
	UniqueIDSalt [16]byte
}

// Persistence keeps a bridged endpoint's controller-written state across
// restarts, under the endpoint's stable key: its
// BridgedDeviceBasicInformation NodeLabel and its scene table — matter.js
// keeps both as nonvolatile endpoint state and stores a change in the
// commit's first phase (Datasource.ts:1420-1470 at 2fc8945be). A change a
// controller causes is stored with the change, and a refused store answers
// FAILURE with nothing applied (the store-error rule of store/doc.go;
// notes/parity/by_design.md BD-Matter-NonVolatileWrite-StoredBeforeApplied).
type Persistence interface {
	// SaveNodeLabel stores label, written to the endpoint key names. It
	// runs before the label is served: an error fails a controller's
	// write with FAILURE and the endpoint keeps serving the label it had.
	SaveNodeLabel(ctx context.Context, key SourceKey, label string) error
	// LoadScenes returns the scene table stored for key, nil for none. An
	// error leaves the table unloaded: every scene command answers FAILURE
	// and nothing is saved until a later load succeeds, so a failed load
	// never lets a save write over the stored table.
	LoadScenes(ctx context.Context, key SourceKey) ([]byte, error)
	// SaveScenes stores key's scene table after a change, before the
	// change is served: an error fails a scene command with FAILURE and
	// the previous table is kept. A change that is the consequence of
	// another (a group's or a fabric's removal) is kept and saved again
	// with the next change.
	SaveScenes(ctx context.Context, key SourceKey, table []byte) error
}

// persistence is the Persistence c's endpoints use, nil without one.
func (c Config) persistence() Persistence { return c.Persistence }

// Validate returns nil when the config is internally consistent.
func (c Config) Validate() error {
	if c.Version == nil {
		return errors.New("endpoint: Config.Version is required")
	}
	if c.VendorID == 0 {
		return errors.New("endpoint: Config.VendorID must be non-zero")
	}
	if c.ProductID == 0 {
		return errors.New("endpoint: Config.ProductID must be non-zero")
	}
	return nil
}

// Assembler turns snapshots of [Spec] values into a [Topology]. It is
// safe for concurrent use, one assembly at a time: [Assembler.Assemble]
// waits for one in progress, so a key's first state is built by one run
// and installed at its topology's commit ([Topology.Commit]) before the
// next looks for it (issue #618); a commit the next assembly began
// before is void ([Assembler.AssemblePending]).
type Assembler struct {
	store  Store
	cfg    Config
	logger *slog.Logger
	// assembly runs the assemblies one at a time, from the first spec to
	// the topology's return ([Assembler.enterAssembly]); the registry's
	// installs and retain follow at the topology's commit
	// ([Topology.Commit]), inside the slot for [Assembler.Assemble]. A
	// one-slot semaphore, so that the wait for it ends with the caller's
	// context; made by [New].
	assembly chan struct{}
	// states owns the per-endpoint state that must outlive a single
	// dispatch (DataVersion trackers, the Identify cluster server),
	// keyed by the stable [SourceKey]. It lives across every
	// [Assembler.Assemble] so a bridged endpoint's DataVersion and
	// running Identify survive reassembly — see
	// [endpointStateRegistry] and [Endpoint.state].
	states *endpointStateRegistry
	// rootState and aggregatorState are the root's and the Aggregator's
	// state — the DataVersion trackers of their clusters whose servers
	// keep none of their own — bound to every assembled root and
	// Aggregator, so a version survives reassembly as a bridged
	// endpoint's does.
	rootState, aggregatorState *endpointState
	// commitMu guards gen and every commit's run against the start of the
	// next assembly.
	commitMu sync.Mutex
	// gen counts the assemblies begun; a pending commit of an earlier one
	// is void ([Assembler.AssemblePending]).
	gen uint64
}

// New returns an assembler. logger may be nil; the assembler then
// uses [slog.Default]. Deciding *which* sources deserve a [Spec] — the
// operator's allowlist above all — happens before this point, in
// whatever walks the owner's model.
func New(s Store, cfg Config, logger *slog.Logger) (*Assembler, error) {
	if s == nil {
		return nil, errors.New("endpoint: store is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	a := &Assembler{
		store:    s,
		cfg:      cfg,
		logger:   logger,
		assembly: make(chan struct{}, 1),
		states:   newEndpointStateRegistry(cfg.Clock),
	}
	a.rootState = newEndpointState(cfg.Clock)
	a.aggregatorState = newEndpointState(cfg.Clock)
	return a, nil
}

// Assemble produces the topology from the given snapshots of
// [Spec] values. Endpoint IDs are looked up in the store; new
// sources receive a fresh ID allocated under a transaction. A stored
// source absent from the snapshots keeps its row and its number
// (see [Snapshot]); the owner removes one with [Store.RemoveEndpoint].
//
// Snapshots must have unique Scope values; the assembler does not
// deduplicate. The caller is expected to pass exactly one snapshot per
// scope.
//
// Assemble waits for an assembly in progress until ctx ends; the wait's
// error wraps ctx's.
//
// Assemble commits what the assembly changes in the assembler's per-key
// state before it returns; [Assembler.AssemblePending] leaves that to the
// caller.
func (a *Assembler) Assemble(ctx context.Context, snapshots []Snapshot) (*Topology, error) {
	release, err := a.enterAssembly(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	topology, err := a.assemble(ctx, snapshots)
	if err != nil {
		return nil, err
	}
	topology.Commit()
	return topology, nil
}

// AssemblePending is [Assembler.Assemble] without the commit: what the
// assembly changes in the per-key state the assembler keeps across
// assemblies — a key's first state, an adopted or new instance, the
// restored NodeLabel and ConfigurationVersion, the release of the keys the
// snapshots no longer carry — is applied by [Topology.Commit], so a
// topology its caller refuses leaves that state as the topology served
// before it. A bridge's Snapshotter returns it; the bridge commits the
// topology where it swaps it in. A pending commit is void once the
// assembler begins its next assembly: one assembler, one committer — an
// assembly begun before the commit leaves the pending topology's new keys
// unregistered (their restored NodeLabel and ConfigurationVersion are
// served all the same), and the next assembly gives them a state of their
// own.
func (a *Assembler) AssemblePending(ctx context.Context, snapshots []Snapshot) (*Topology, error) {
	release, err := a.enterAssembly(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return a.assemble(ctx, snapshots)
}

// assemble builds the topology with its commit pending; the caller holds
// the assembly slot.
func (a *Assembler) assemble(ctx context.Context, snapshots []Snapshot) (*Topology, error) {
	a.commitMu.Lock()
	a.gen++
	gen := a.gen
	a.commitMu.Unlock()
	// Three-tier topology (mirrors matter.js's `BridgedDevicesNode.ts`):
	//   EP 0 = RootNode  (DeviceType 0x0016) — system services
	//   EP 1 = Aggregator(DeviceType 0x000E) — Descriptor.PartsList enumerates bridged
	//   EP ≥ 2 = bridged devices
	root := &Endpoint{
		ID:               0,
		DeviceType:       deviceTypeRootNode,
		Version:          a.cfg.Version,
		Reachable:        true,
		DeviceConditions: append([]string(nil), a.cfg.RootDeviceConditions...),
		state:            a.rootState,
	}
	aggregator := &Endpoint{
		ID:         1,
		Aggregator: true,
		DeviceType: deviceTypeAggregator,
		Version:    a.cfg.Version,
		Reachable:  true,
		state:      a.aggregatorState,
	}
	topology := &Topology{
		Version:   a.cfg.Version,
		Endpoints: []*Endpoint{root, aggregator},
		VendorID:  a.cfg.VendorID,
		ProductID: a.cfg.ProductID,
	}

	run := &assemblyRun{seen: make(map[SourceKey]struct{}), uniqueIDs: make(map[string]uniqueIDHolder), gen: gen}
	for _, snap := range snapshots {
		if snap.Scope == "" {
			return nil, errors.New("endpoint: snapshot Scope is required")
		}
		for i := range snap.Endpoints {
			eps, err := a.buildEndpointTree(ctx, run, snap.Scope, &snap.Endpoints[i], 1, false, nil, "")
			if err != nil {
				return nil, err
			}
			topology.Endpoints = append(topology.Endpoints, eps...)
		}
	}
	seen := run.seen

	topology.pending = &pendingCommit{run: func() { //nolint:contextcheck // the commit runs at the caller's swap, after the assembly's ctx is done; Identify.Close bounds itself and takes no ctx by contract
		a.commitMu.Lock()
		if a.gen != gen {
			a.commitMu.Unlock()
			return
		}
		// The state of an endpoint is shared with the live topology's
		// endpoint of the same key, so what a spec restores into it is
		// written only once the whole assembly succeeded and its topology
		// is taken: a failed Assemble, or a topology its caller refused,
		// leaves the topology that keeps serving untouched.
		for _, restore := range run.restores {
			restore()
		}

		// Release the state of sources that vanished / were de-exposed
		// this run so a later re-add gets a fresh version (matches
		// matter.js destroying the Datasource on endpoint removal), a
		// running Identify countdown stops, and the registry stays bounded
		// to the live topology. State of endpoints still present in `seen`
		// is retained, keeping their version stable. The dropped states are
		// closed after commitMu is released: Identify.Close waits for its
		// countdown, whose attribute listener may call back into the
		// assembler.
		dropped := a.states.retain(seen)
		a.commitMu.Unlock()
		for _, s := range dropped {
			s.close()
		}
	}}

	sort.SliceStable(topology.Endpoints, func(i, j int) bool {
		return topology.Endpoints[i].ID < topology.Endpoints[j].ID
	})
	// Hand every bridged endpoint the node's fabrics for its Binding
	// servers. The node's VendorID, ProductID and VendorName are the
	// root's BasicInformation and are not stamped on a bridged endpoint:
	// its BridgedDeviceBasicInformation serves only what the host states.
	for _, ep := range topology.Endpoints {
		if ep == nil || ep.IsRoot() || ep.IsAggregator() {
			continue
		}
		ep.fabrics = a.cfg.Fabrics
	}
	return topology, nil
}

// enterAssembly waits for the assembly slot ([Assembler.assembly]) until
// ctx ends and returns its release. A free slot is always taken, whatever
// ctx's state, as the bridge's enterAssembly takes its own: a select over
// both would pick ctx.Done() at random.
func (a *Assembler) enterAssembly(ctx context.Context) (release func(), err error) {
	slot := a.assembly
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("endpoint: waiting for an assembly in progress: %w", ctx.Err())
	}
}

// deviceTypeRootNode is the Matter Device Type ID for the root
// endpoint of a Matter Node. Mirrors Matter Device Library §2.1
// ("Root Node" / 0x0016) and matter.js's `RootNodeDt.id`.
const deviceTypeRootNode = 0x0016

// deviceTypeAggregator is the Matter Device Type ID for the
// Aggregator endpoint (EP 1) that hosts bridged sub-endpoints in its
// Descriptor.PartsList. Mirrors Matter Device Library §11.2
// ("Aggregator" / 0x000E) and matter.js's `AggregatorDt.id`.
const deviceTypeAggregator = 0x000E

// buildEndpointTree assembles spec under parent and its [Spec.Parts] under
// it, depth first: the spec's endpoint first, then its parts' endpoints.
// Mirrors matter.js Endpoint parts: a part is a child endpoint, numbered
// like any other, in its parent's PartsList.
//
// The PartsList follows the endpoint's composition. An endpoint whose
// device-type list holds a full-family type — a bridged node, BridgedNode
// being full-family since matter.js #4735 (Device Library § 2.5.6) — lists
// every descendant; any other endpoint its direct parts. Mirrors matter.js
// packages/node/src/behaviors/descriptor/DescriptorServer.ts:227-254
// (#currentPartsListNumbers: the IndexBehavior's partsByNumber, the
// endpoint itself removed, for a full-family composer; endpoint.parts
// otherwise; ascending either way).
//
// instance is the parent's [Spec.Instance], which a part without one of
// its own takes.
func (a *Assembler) buildEndpointTree(ctx context.Context, run *assemblyRun, scope string, spec *Spec, parent datatype.EndpointNumber, part bool, instance any, uniqueID string) ([]*Endpoint, error) {
	if err := run.claimKey(spec.StableKey); err != nil {
		return nil, err
	}
	if err := checkBridgedInfo(a.cfg.Version, spec, part); err != nil {
		return nil, err
	}
	if servesBridgedInfo(spec, part) {
		if err := run.claimUniqueID(a.cfg.UniqueIDSalt, spec); err != nil {
			return nil, err
		}
	}
	if err := checkIdentifyType(spec); err != nil {
		return nil, err
	}
	if err := checkTags(spec); err != nil {
		return nil, err
	}
	if spec.Instance != nil {
		instance = spec.Instance
	}
	if !part {
		uniqueID = spec.UniqueID(a.cfg.UniqueIDSalt)
	}
	ep, err := a.buildEndpoint(ctx, run, scope, spec, instance, uniqueID, part)
	if err != nil {
		return nil, err
	}
	// An endpoint with no source serves only what its measurement and its
	// battery materialise. A spec with none of the three, or a Measurement
	// or PowerSource that materialises nothing — a host defect, such as an
	// unregistered measurement class — would leave an endpoint of the
	// topology, listed in its parent's PartsList, that serves no cluster,
	// not even a Descriptor; refused here, naming the key. A part is held
	// to the same rule: it serves nothing either ([ClusterServers]).
	measured := ep.measuredServers()
	if ep.Source == nil && len(measured) == 0 {
		return nil, fmt.Errorf("endpoint: %s: no Source, and no Measurement or PowerSource that materialises a cluster: the endpoint would serve nothing", spec.StableKey)
	}
	// The host's surface — its source's servers and what its measurement
	// and battery materialise — requires only View, Operate, Manage or
	// Administer of an element; a ProxyView, 0 or larger requirement is
	// refused here, naming the key, the cluster and the element
	// ([ErrPrivilegeNotRequirement]).
	var hostSurface []contract.ClusterServer
	if ep.Source != nil {
		hostSurface = ep.Source.MatterClusterServers()
	}
	if err := CheckRequirementPrivileges(append(slices.Clip(hostSurface), measured...)); err != nil {
		return nil, fmt.Errorf("endpoint: %s: %w", spec.StableKey, err)
	}
	ep.ParentEndpointID = parent
	ep.Part = part
	out := []*Endpoint{ep}
	for i := range spec.Parts {
		children, err := a.buildEndpointTree(ctx, run, scope, &spec.Parts[i], ep.ID, true, instance, uniqueID)
		if err != nil {
			return nil, err
		}
		ep.PartIDs = append(ep.PartIDs, children[0].ID)
		out = append(out, children...)
	}
	// Whoever below has no gate yet is reached through this endpoint.
	for _, d := range out[1:] {
		if d.gate == nil {
			d.gate = ep.deviceGate()
		}
	}
	if composesFullFamily(ep) {
		ep.PartIDs = ep.PartIDs[:0]
		for _, d := range out[1:] {
			ep.PartIDs = append(ep.PartIDs, d.ID)
		}
	}
	slices.Sort(ep.PartIDs)
	return out, nil
}

// buildEndpoint turns one [Spec] into the assembled endpoint:
// it resolves the persisted endpoint id for the spec's stable key and
// binds the per-identity state that has to survive a reassembly — a new
// one's trackers for a new instance ([Spec.Instance]).
func (a *Assembler) buildEndpoint(ctx context.Context, run *assemblyRun, scope string, spec *Spec, instance any, uniqueID string, part bool) (*Endpoint, error) {
	id, err := a.assignOrReuseID(ctx, scope, spec.StableKey, spec.DeviceType)
	if err != nil {
		return nil, err
	}
	reachable := true
	if spec.Availability != nil {
		reachable = spec.Availability()
	}
	return &Endpoint{
		ID:         id,
		DeviceType: spec.DeviceType,
		Version:    a.cfg.Version,
		Reachable:  reachable,
		// The 32-byte NodeLabel cap is Matter's constraint, so the
		// assembly enforces it however the label was produced.
		FriendlyName: truncateLabel(a.cfg.Version, spec.FriendlyName),
		Availability: spec.Availability,
		gate:         spec.DeviceGate,
		Source:       spec.Source,
		Measurement:  spec.Measurement,
		PowerSource:  spec.PowerSource,
		SourceKey:    spec.StableKey,
		Scope:        scope,
		DeviceKey:    deviceKeyFor(spec),
		VendorName:   spec.VendorName,
		// What the host states of the bridged device's basic information.
		BridgedBasicInformation: spec.BridgedBasicInformation,
		IdentifyType:            spec.IdentifyType,
		// Reuse the state bound to this stable source key so the
		// endpoint's per-cluster version and Identify server survive
		// reassembly.
		gen:   run.gen,
		state: a.restoredState(run, spec, instance, uniqueID, part), //nolint:contextcheck // the restore may close a replaced Identify (setIdentifyType); Identify.Close bounds itself and takes no ctx by contract, as at the commit
		// Bridged endpoints are children of the Aggregator (EP 1).
		// Mirrors chip examples/bridge-app/linux/main.cpp:265-280
		// AddDeviceEndpoint(..., parentEndpointId=1) and matter.js
		// aggregator.add(child) which establishes the same parent chain.
		ParentEndpointID:    1,
		HasParentEndpointID: true,
		DeviceConditions:    append([]string(nil), spec.DeviceConditions...),
		DeviceTypes:         append([]datatype.DeviceTypeID(nil), spec.DeviceTypes...),
		Tags:                append([]descdef.Semtag(nil), spec.Tags...),
		ClientClusters:      append([]datatype.ClusterID(nil), spec.ClientClusters...),
		OptIn:               append([]datatype.ClusterID(nil), spec.OptIn...),
		groups:              a.cfg.Groups,
		persistence:         a.cfg.persistence(),
		uniqueIDSalt:        a.cfg.UniqueIDSalt,
		log:                 a.logger,
	}, nil
}

// assemblyRun is what one [Assembler.Assemble] collects while it builds:
// the keys and UniqueIDs its specs claimed, and the installs and restores of the
// per-key state that wait for the topology's commit ([Topology.Commit]).
type assemblyRun struct {
	seen      map[SourceKey]struct{}
	uniqueIDs map[string]uniqueIDHolder
	restores  []func()
	gen       uint64 // the assembly's number, stamped on its endpoints
}

// claimKey holds the contract of [Spec.StableKey] — every spec of the
// assembly has a key, and no two share one, across every scope and
// part. A nil key, or one whose rendering is empty, cannot keep its
// endpoint number or a UniqueID of its own; a shared key would give two
// endpoints one endpoint id and one state.
func (r *assemblyRun) claimKey(key SourceKey) error {
	if key == nil || renderSourceKey(key) == "" {
		return errors.New("endpoint: a Spec without a StableKey (nil, or rendering empty)")
	}
	if _, dup := r.seen[key]; dup {
		return fmt.Errorf("endpoint: %s: two Specs share this StableKey", key)
	}
	r.seen[key] = struct{}{}
	return nil
}

// restoredState returns the state bound to spec's key and what the spec
// restores into it: the label the host restored for it (Spec.NodeLabel),
// installed unless a controller has written one during this process, and
// the ConfigurationVersion. A state shared with the live topology's
// endpoint of the same key gets the restore queued on run, applied at the
// topology's commit ([Topology.Commit]). A key's first state is private
// until its install, which stays in the commit, so it is restored here:
// the topology a bridge serves before it commits it already carries the
// restored values.
func (a *Assembler) restoredState(run *assemblyRun, spec *Spec, instance any, uniqueID string, part bool) *endpointState {
	label, identifyType := spec.NodeLabel, spec.IdentifyType
	bridged := servesBridgedInfo(spec, part)
	description := bridgedDescription(a.cfg.Version, a.cfg.UniqueIDSalt, spec.StableKey, spec.VendorName, spec.BridgedBasicInformation, spec.FriendlyName, labelStoreFor(a.cfg.persistence(), spec.StableKey), a.logger)
	description.ConfigurationVersion = spec.ConfigurationVersion
	if reachable := spec.Availability; reachable != nil {
		description.Reachable = reachable()
	} else {
		description.Reachable = true
	}
	st, install, first := a.states.stateFor(spec.StableKey, instance, uniqueID)
	if install != nil {
		run.restores = append(run.restores, install)
	}
	restore := func() {
		// The IdentifyType the Spec states, from the commit on: a new
		// instance stating another type gets an Identify server of it.
		st.setIdentifyType(identifyType)
		// The device's description is the Spec's from the commit on; its
		// state stays the server's. The host's name is the Spec's again:
		// a name set live (Endpoint.SetHostName) is what the Spec carries
		// by now, and a stale one must not outlive the device that set it.
		if bridged {
			st.describeBridged(description, truncateLabel(a.cfg.Version, label))
		}
	}
	if first {
		restore()
	} else {
		run.restores = append(run.restores, restore)
	}
	return st
}

// assignOrReuseID looks up the existing endpoint_id for sourceKey;
// allocates a fresh one otherwise. Updates device_type either way so
// a profile change in the model side migrates cleanly. A number outside
// [Record]'s range [2, 65534] is an error naming the key.
func (a *Assembler) assignOrReuseID(ctx context.Context, scope string, sourceKey SourceKey, deviceType datatype.DeviceTypeID) (datatype.EndpointNumber, error) {
	id, err := a.lookupOrAssignID(ctx, scope, sourceKey, deviceType)
	if err != nil {
		return 0, err
	}
	// A Store's number is held to [Record]'s range: 0 and 1 would put a
	// second root or Aggregator into the topology, 65535 is reserved.
	if id < FirstBridgedEndpoint || id > LastBridgedEndpoint {
		return 0, fmt.Errorf("endpoint: store answered endpoint id %d for %q, outside [%d, %d]", id, sourceKey.String(), FirstBridgedEndpoint, LastBridgedEndpoint)
	}
	return id, nil
}

// lookupOrAssignID is [Assembler.assignOrReuseID] before the range check.
func (a *Assembler) lookupOrAssignID(ctx context.Context, scope string, sourceKey SourceKey, deviceType datatype.DeviceTypeID) (datatype.EndpointNumber, error) {
	rec, err := a.store.GetEndpoint(ctx, sourceKey)
	switch {
	case err == nil:
		// Already assigned — refresh device_type if it drifted, and the
		// scope if the source moved to another snapshot: a record that
		// kept its old scope would never be listed by the new scope, nor
		// erased with it (node.Aggregator.RetirePartition).
		if rec.DeviceType != deviceType || rec.Scope != scope {
			rec.DeviceType = deviceType
			rec.Scope = scope
			if _, err := a.store.UpsertEndpointAssigning(ctx, rec); err != nil {
				return 0, fmt.Errorf("endpoint: refresh device_type: %w", err)
			}
		}
		return rec.EndpointID, nil
	case isNotFound(err):
		// Allocate a fresh ID under a transaction.
		id, err := a.store.UpsertEndpointAssigning(ctx, Record{
			Key:        sourceKey,
			Scope:      scope,
			DeviceType: deviceType,
		})
		if err != nil {
			return 0, fmt.Errorf("endpoint: assign new id: %w", err)
		}
		return id, nil
	default:
		return 0, fmt.Errorf("endpoint: lookup: %w", err)
	}
}
