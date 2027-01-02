// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// Node is the image of one remote node — matter.js ClientNode
// (node/ClientNode.ts:59-455 at 2fc8945be) with the subscription and
// connection-state half of NetworkClient. It is safe for concurrent use.
type Node struct {
	cfg nodeSpec
	// on are the node's own observers, all its registry's (observers.go);
	// owner is that registry, nil for a node no registry holds.
	on nodeObservers
	// base is the values of the context newNode was given (values).
	base    context.Context
	all     *registryObservers
	owner   *Registry
	log     *slog.Logger
	clock   clock.Clock
	rand    func() float64
	store   Store
	persist *persister
	// entries are the saves of the settings, the record and the ICD
	// registration.
	entries entryWrites
	// jobs runs subscription reports' store writes and hooks off their
	// exchanges, in order (applyDeferred).
	jobs *jobQueue
	// finalFlush is set while the store's final flush of a Stop whose
	// context ended is queued on jobs and has not begun.
	finalFlush atomic.Bool
	s          *structure
	// subSync serialises the default subscription's synchronisation
	// ([Node.syncAutoSubscribe]) — matter.js's subscriptionChanges queue
	// (NetworkClient.ts:114-116 at 2fc8945be) — so Start and
	// SetAutoSubscribe do not both establish one.
	subSync sync.Mutex
	// adoptMu runs the cache's fabric filter adoptions one after the
	// other (ClientStructure.#adoptions, ClientStructure.ts:129, :371-372
	// at 2fc8945be).
	adoptMu sync.Mutex

	// mu guards the node's mutable state, every field below it, and the
	// image: the structure, its Endpoints and Clusters all share this lock.
	// What the structure emits is delivered after it is released.
	//
	// loadErr is why the stored node failed to load ([Node.LoadError]);
	// storedAddr is, for such a node, the peer address its stored record
	// names, read on its own ([Node.PeerAddress]).
	mu         sync.RWMutex
	loadErr    error
	storedAddr *PeerAddress
	settings   settings
	record     Record
	started    bool
	// disabling counts the [Node.Disable] calls stopping the node, before
	// the disabled mark is set; a Start in that window is refused.
	disabling int
	connState ConnectionState
	// states carries the ConnectionStateChanged announcements, one added
	// with each transition under mu: they are told in the order the state
	// moved, and an observer may call the node.
	states outbox.Queue
	// props are the physical properties, nil until computed after a change;
	// frozen while the node is stopped (ClientNodePhysicalProperties.ts:99-133).
	props  *Properties
	frozen bool
	// closing: Close began; events are dropped.
	closing bool
	// erased: Erase forgot the node, its store included. The record and
	// the settings are saved no longer: a peer's descriptor save runs its
	// observers on the peer's worker goroutine from a snapshot taken
	// before the registry unbound the node, and its record write would
	// land after the erase and bring the node back into the store (the
	// TestRegistryDecommission flake).
	erased bool
	// newlyCommissioned makes the next start read the node first
	// (NetworkClient.ts:570-576).
	newlyCommissioned bool
	// noInitialRead leaves out the read a newly commissioned node starts
	// with ([CommissionOptions].NoInitialRead).
	noInitialRead bool
	// boundPeer is the remote node and ia the interaction with it, nil while
	// the node is not commissioned ([Node.bind]). Without a peer the
	// connection state follows the subscription alone (NetworkClient.ts:382).
	boundPeer *peer.Peer
	ia        *interaction.Interaction
	// defaultSub is the default subscription being established or held, nil
	// for none — matter.js internal.subscriptionOwner and
	// activeSubscription (NetworkClient.ts:165-167, :208, :246, :552-554).
	defaultSub *defaultSub
	// statuses carries the announcements of the default subscription's
	// status, each added under mu with the change it tells: they are told
	// in the order the status changed, whichever goroutine changed it.
	statuses outbox.Queue
	// likelyOffline is the latch of NetworkClient.ts:404-407 at 2fc8945be, set
	// by an unresponsive establishment and by a missed Check-In.
	likelyOffline bool
	// sessionsAdded counts the sessions the bound peer took, each before it
	// clears the latch ([Node.observeCheckInMissed]).
	sessionsAdded atomic.Uint64
	seeded        bool
	// labelTried is the fabric label the peer was brought to, or its one
	// try at a SubscriptionAlive was for; nil before the first after Start
	// and after a [Registry.SetFabricLabel] that did not reach the node.
	// NetworkClient's fabricLabelReconciled latch (NetworkClient.ts:428-433
	// at 2fc8945be) with the label it was set for (label.go).
	labelTried *string
	// labelSent is the last UpdateFabricLabel made for the peer, nil before
	// the first: until a report follows it, the image shows an older label.
	labelSent *labelUpdate
	// labelTurn holds the one place of an update of the peer's label.
	labelTurn   chan struct{}
	stopObserve func()
	warned      map[[2]uint64]bool
	warnedFull  bool // warned reached maxUnknownWarned, and that was logged
	// requests sends the node's subscriptions and its RemoveFabric.
	requests requests
	// icd is the ICD client a [Registry] gives its nodes, nil otherwise;
	// storedICD its stored registration until the registry built it.
	icd       *ICDClient
	storedICD entryFields
	// onboarding is the stored onboarding code, nil for none; under mu.
	onboarding *OnboardingCode

	// stated is what the Matter version of the node's data is taken from.
	stated peerStatement

	// events is the node's bounded event history ([Node.EventHistory]).
	events *eventHistory
}

// newNode builds the node cfg describes and loads its image from the
// store; ctx bounds the load from cfg.Store. Only a [Registry] builds a
// node (go-fabric#169): it supplies the id, the store and the owner, and
// gives the node its ICD client after the build ([Registry.build]), as
// matter.js's own tree builds a ClientNode only in the default factory of
// its Peers, a replaceable seam (ClientNodeFactory.ts:13-22; Peers
// installs it only when none is present, Peers.ts:111-113), which sets the
// owner and, where the options carry no id, the id the owner's client
// stores allocate (Peers.ts:974-978 at 2fc8945be). Like
// ClientNode.initialize (packages/node/src/node/ClientNode.ts:128-157 at
// 2fc8945be), synchronous; here nothing is installed but the image. An
// uncommissioned node is built unbound and bound when it is commissioned.
func newNode(ctx context.Context, cfg nodeSpec) (*Node, error) {
	n := unloadedNode(ctx, cfg)
	if err := n.load(ctx); err != nil {
		return nil, err
	}
	return n, nil
}

// unloadedNode is the node cfg describes, its store not read yet.
func unloadedNode(ctx context.Context, cfg nodeSpec) *Node {
	n := &Node{requests: peerRequests{}, base: context.WithoutCancel(ctx), cfg: cfg, log: cfg.Logger, clock: cfg.Clock, rand: cfg.Rand, store: cfg.Store, connState: Disconnected, warned: map[[2]uint64]bool{}, owner: cfg.owner, all: &noRegistry, labelTurn: make(chan struct{}, 1)}
	if cfg.owner != nil {
		n.all = &cfg.owner.on
	}
	if n.log == nil {
		n.log = slog.New(slog.DiscardHandler)
	}
	n.log = n.log.With(slog.String("node", cfg.ID))
	if n.clock == nil {
		n.clock = clock.System{}
	}
	if n.rand == nil {
		n.rand = mrand.Float64
	}
	if n.store == nil {
		n.store = &MemoryStore{}
	}
	n.jobs = newJobQueue()
	n.events = newEventHistory(cfg.EventHistory)
	io := context.Background()
	if cfg.owner != nil {
		io = cfg.owner.storeIO()
	}
	n.persist = &persister{store: n.store, nodeID: cfg.ID, interval: cfg.FlushInterval, clock: n.clock, log: n.log, writes: storeWrites{io: io, inflight: inflight.Of(n.clock)}, image: &n.mu}
	n.entries = entryWrites{writes: &n.persist.writes, clock: n.clock, log: n.log}
	n.persist.entries = &n.entries
	return n
}

// load reads the node's image and entries from the store and tells its
// observers what the image installs.
func (n *Node) load(ctx context.Context) error {
	cfg := &n.cfg
	stored, err := n.store.Load(ctx, cfg.ID)
	if err != nil {
		return fmt.Errorf("client: loading node %q: %w", cfg.ID, err)
	}
	if err := n.loadEntries(ctx); err != nil {
		return fmt.Errorf("client: loading node %q: %w", cfg.ID, err)
	}
	n.s = newStructure(&n.mu, n.log, n.persist, &n.stated)
	n.s.maxImageBytes = n.cfg.maxImageBytes
	if err := n.s.loadCache(stored); err != nil { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		return fmt.Errorf("client: loading node %q: %w", cfg.ID, err)
	}
	_ = n.persist.writes.drain(ctx) // what the load dropped from the store; a failure is logged
	n.s.recordedFabricFiltered = n.settings.cacheFabricFiltered
	n.deliver(n.values(), n.s.takeEmissions(), false) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	n.backfillFabricIndexOnPeer()                     //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	return nil
}

// applyIn applies the answer of the read in to the image under the lock and
// delivers what it produced after — ClientStructure.mutate with options.epoch
// (ClientStructure.ts:423, :441 at 2fc8945be); nil is a read that starts now.
// emitEvents is mutate's options.emitEvents (ClientStructure.ts:426): the
// report's events reach OnEvent and the cursor only when it is set. A read
// applies after its exchange ended, so it writes and delivers on the caller's
// goroutine — when the node's job queue is idle. With a subscription report's
// job pending, its writes and hooks take their place behind it, so every apply
// of the node writes and delivers in the order it changed the image; it does
// not wait for them, since a hook that runs on the queue may read. An answer
// that comes after [Node.Erase] is dropped, its events too: the image it
// belongs to is gone.
func (n *Node) applyIn(ctx context.Context, sc scope, r *Report, emitEvents bool, in *origin) {
	n.applyWith(ctx, sc, r, emitEvents, false, in)
}

// applyDeferred is apply for a subscription report, inside its exchange:
// the image changes under the lock now, so the caller's Updated sees it;
// the store writes and the hooks run on the node's ordered job queue, so
// the report's final StatusResponse waits for neither. Mirrors matter.js
// ClientStructure.ts:417-439 (the deferred persist/emit queue, bounded at
// :57, :483-485) and InteractionMessenger.ts:1038-1075 (the status sent
// once the consumer took the chunk).
func (n *Node) applyDeferred(ctx context.Context, sc scope, r *Report, emitEvents bool, in *epoch) {
	n.applyWith(ctx, sc, r, emitEvents, true, &origin{epoch: in, subscription: true})
}

func (n *Node) applyWith(ctx context.Context, sc scope, r *Report, emitEvents, deferred bool, in *origin) {
	// Whether the report arrived on an established subscription is read
	// now, as it arrives: its hooks run on jobs, after it, and a priming
	// report's events are delivered once the subscription is established
	// (RecordedEvent.live).
	live := n.SubscriptionActive()
	n.mu.Lock()
	if in != nil && in.image != nil && in.image != n.s {
		n.mu.Unlock()
		return
	}
	before := n.configurationVersionsLocked()
	icdBefore := n.icdModeLocked()
	n.s.mutate(sc, r, emitEvents, in) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	r.Version = n.s.version           // what the caller reads of the report, in the version the report itself may have stated
	em, saves := n.s.takeEmissions(), n.s.takeSaves()
	if !n.frozen {
		n.props = nil
	}
	changed := n.changedConfigurationVersionsLocked(before)
	icdAfter := n.icdModeLocked()
	job := func() {
		n.persist.write(saves) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.deliverApplied(ctx, em, live, icdBefore != icdAfter, changed)
	}
	// The job takes its place in the queue under the lock, so two applies
	// that run concurrently write and deliver in the order they changed
	// the image.
	held := jobCharge(em, saves)
	if !deferred {
		claimed := n.jobs.claim(job, held)
		n.mu.Unlock()
		if claimed {
			n.jobs.runClaimed(job)
		}
		return
	}
	// The back-pressure wait comes after the lock, since a job may need it.
	full := n.jobs.addHolding(job, held)
	n.mu.Unlock()
	n.jobs.throttle(full)
}

// jobCharge is what a report's job holds until it ran: its events
// ([eventCharge]) and the stored form of the values it writes.
func jobCharge(em []emission, saves []saveJob) int {
	charge := 0
	for i := range em {
		if em[i].kind == emitEvent {
			charge += eventCharge(&em[i].event)
		}
	}
	for i := range saves {
		for _, b := range saves[i].values {
			charge += len(b)
		}
	}
	return charge
}

// deliverApplied runs the hooks of one applied report: the structure's
// emissions, the ICD operating-mode change and the endpoints whose
// ConfigurationVersion moved.
func (n *Node) deliverApplied(ctx context.Context, em []emission, live, icdChanged bool, changed []*Endpoint) {
	n.deliver(ctx, em, live)
	n.backfillFabricIndexOnPeer() //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	// IcdManagementClient.operatingMode$Changed (IcdClient.ts:118-123).
	if n.icd != nil && icdChanged {
		n.icd.onOperatingModeChanged() //nolint:contextcheck // the ICD client works under its own lifetime, not this report's
	}
	for _, ep := range changed {
		fire(ctx, n, "configuration_version_changed", &n.on.configurationVersionChanged, &n.all.configurationVersionChanged, ep)
	}
}

// Clusters whose ConfigurationVersion (0x0018) [Node.OnConfigurationVersionChanged]
// follows: the node's BasicInformation and a bridged endpoint's
// BridgedDeviceBasicInformation.
const (
	basicInformationCluster        datatype.ClusterID   = 0x0028
	bridgedBasicInformationCluster datatype.ClusterID   = 0x0039
	attrConfigurationVersion       datatype.AttributeID = 0x0018
)

// configurationVersionsLocked is every endpoint's ConfigurationVersion in
// the image. The caller holds the lock.
func (n *Node) configurationVersionsLocked() map[datatype.EndpointNumber]uint64 {
	out := map[datatype.EndpointNumber]uint64{}
	for no, ep := range n.s.endpoints {
		for _, id := range []datatype.ClusterID{basicInformationCluster, bridgedBasicInformationCluster} {
			if c := ep.clusters[id]; c != nil {
				if v, ok := c.cache.values[attrConfigurationVersion]; ok {
					out[no] = v.El.Uint
				}
			}
		}
	}
	return out
}

// changedConfigurationVersionsLocked is the endpoints whose
// ConfigurationVersion the image held before and holds changed now —
// matter.js Peers #instrumentBasicInformation and
// #instrumentBridgedConfigurationVersion, configurationVersion$Changed
// emitting the endpoint's lifecycle.configurationVersionChanged
// (packages/node/src/node/client/Peers.ts:775, :822-832 at 2fc8945be).
// The caller holds the lock.
func (n *Node) changedConfigurationVersionsLocked(before map[datatype.EndpointNumber]uint64) []*Endpoint {
	var out []*Endpoint
	for no, v := range n.configurationVersionsLocked() {
		if old, ok := before[no]; ok && old != v {
			if ep := n.s.endpoints[no]; ep != nil && ep.installed {
				out = append(out, ep)
			}
		}
	}
	slices.SortFunc(out, func(a, b *Endpoint) int { return int(a.number) - int(b.number) })
	return out
}

// Properties are the node's physical properties, computed from the image
// after each change and frozen while the node is stopped — matter.js
// ClientNodePhysicalProperties (node/client/ClientNodePhysicalProperties.ts:18-133).
func (n *Node) Properties() Properties {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.propertiesLocked()
}

func (n *Node) propertiesLocked() Properties {
	if n.props == nil {
		p := n.s.computeProperties()
		n.props = &p
	}
	return *n.props
}

// pathLimits are the numbers of paths the node states in the CapabilityMinima
// of its BasicInformation, 0 for one it does not.
func (n *Node) pathLimits() (l peer.PathLimits) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	bi := readyCluster(n.s.root, basicinformation.ClusterID)
	if bi == nil {
		return l
	}
	minima, err := spec.DecodeStruct[basicinformation.CapabilityMinimaStruct](bi.cache.values[basicinformation.AttrCapabilityMinima])
	if err != nil {
		return l
	}
	if v := minima.ReadPathsSupported; v != nil {
		l.Read = int(*v)
	}
	if v := minima.SubscribePathsSupported; v != nil {
		l.Subscribe = int(*v)
	}
	return l
}

// IntervalBounds are the reporting interval bounds of a subscription to the
// node, the caller's floor and ceiling (left, the node's default)
// adjusted to its physical properties —
// PhysicalDeviceProperties.subscriptionIntervalBoundsFor
// (PhysicalDeviceProperties.ts:64-177), as ClientNodeInteraction.subscribe
// applies it (ClientNodeInteraction.ts:137-141).
func (n *Node) IntervalBounds(floor, ceiling peer.Setting[time.Duration]) (minFloor, maxCeiling time.Duration) {
	return intervalBounds(n.Properties(), floor, ceiling, n.rand, n.log)
}

// deliver tells the observers what the structure emitted, in order; live
// is whether the default subscription was active when the report arrived
// (applyWith). A panic in an observer is logged, never raised
// (ClientStructureEvents.ts:155-161).
func (n *Node) deliver(ctx context.Context, em []emission, live bool) {
	raised := false
	for i := range em {
		e := &em[i]
		switch e.kind {
		case emitEndpointInstalled:
			fire(ctx, n, "endpoint_installed", &n.on.endpointInstalled, &n.all.endpointInstalled, e.ep)
		case emitClusterInstalled:
			fire(ctx, n, "cluster_installed", &n.on.clusterInstalled, &n.all.clusterInstalled, clusterChange{ep: e.ep, c: e.c})
		case emitClusterReplaced:
			fire(ctx, n, "cluster_replaced", &n.on.clusterReplaced, &n.all.clusterReplaced, clusterChange{ep: e.ep, c: e.c})
		case emitClusterDeleted:
			fire(ctx, n, "cluster_deleted", &n.on.clusterDeleted, &n.all.clusterDeleted, clusterChange{ep: e.ep, c: e.c})
		case emitChanged:
			fire(ctx, n, "changed", &n.on.changed, &n.all.changed, struct{}{})
			n.evaluateSeeded(ctx)
		case emitEvent:
			raised = n.deliverEvent(ctx, &e.event, live) || raised
		}
	}
	if raised {
		n.saveEventCursor() //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
}

// Endpoints are the image's installed endpoints in number order, endpoint
// 0 first.
func (n *Node) Endpoints() []*Endpoint {
	n.mu.RLock()
	defer n.mu.RUnlock()
	var out []*Endpoint
	for _, no := range slices.Sorted(maps.Keys(n.s.endpoints)) {
		if ep := n.s.endpoints[no]; ep.installed {
			out = append(out, ep)
		}
	}
	return out
}

// Endpoint is installed endpoint number, nil when the image has none.
func (n *Node) Endpoint(number datatype.EndpointNumber) *Endpoint {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if ep := n.s.endpoints[number]; ep != nil && ep.installed {
		return ep
	}
	return nil
}

// loadEntries restores the node's own entries: the settings, the record,
// the ICD registration (built into the ICD client by the registry) and the
// onboarding code.
func (n *Node) loadEntries(ctx context.Context) error {
	values, err := loadEntries(ctx, n.store, n.cfg.ID, entrySettings)
	if err == nil {
		n.settings, err = decodeSettings(values)
	}
	if err == nil {
		values, err = loadEntries(ctx, n.store, n.cfg.ID, entryRecord)
	}
	if err == nil {
		n.record, err = decodeRecord(values)
	}
	if err == nil {
		n.storedICD, err = loadEntries(ctx, n.store, n.cfg.ID, entryICD, entryICDKeys)
	}
	if err == nil {
		values, err = loadEntries(ctx, n.store, n.cfg.ID, entryOnboarding, entryOnboardingCode)
	}
	if err != nil {
		return err
	}
	// A code that cannot be read is a lost slip of paper, not a node that
	// cannot load.
	if n.onboarding, err = decodeOnboarding(values); err != nil {
		n.log.WarnContext(ctx, "matter.controller.client.onboarding_code_unreadable", slog.String("node", n.cfg.ID), slog.Any("err", err))
	}
	return nil
}

// saveSettingsLocked adds the write of the settings; settingsSaved is its
// outcome, and one the store refuses is made again ([entryWrites]). The caller holds n.mu (or owns n exclusively).
func (n *Node) saveSettingsLocked() *storeWrite {
	if n.erased {
		return nil
	}
	values, err := n.settings.encode()
	if err != nil {
		return notStored(err)
	}
	return n.entries.save(settingsEntry, func(io context.Context) error {
		return n.store.SaveEntries(io, n.cfg.ID, map[store.SettingKey]entryFields{entrySettings: values})
	})
}

// settingsSaved waits within ctx for w, a write of the settings; one that
// failed, or whose end ctx did not see, is [ErrNotPersisted]. The caller
// holds no lock of the node.
func (n *Node) settingsSaved(ctx context.Context, w *storeWrite) error {
	if err := w.wait(ctx); err != nil {
		return fmt.Errorf("%w: settings of node %q: %w", ErrNotPersisted, n.cfg.ID, err)
	}
	return nil
}

// Start brings the node online — ClientNode start through
// NetworkClient.startup (NetworkClient.ts:64-112): the peer's signals are
// bound (:81-89), the default subscription established when AutoSubscribe
// (:93-98, a newly commissioned node reading first), and the connection state
// recomputed (:108). A disabled node does not start: [ErrDisabled]
// (ClientNetworkRuntime.ts:41-43). An error of the initial read is
// returned; the node stays started.
//
// Before anything else Start waits, within ctx, for the node's queued
// report jobs — their store writes and hooks (the observers) — which the
// cache's adoption of the default subscription's fabric filter follows,
// so a hook must not call it on a stopped node. When ctx ends while jobs
// are still queued — a hook that blocks, the one a [Node.Stop] that timed
// out left behind included — Start returns ctx's error and nothing has
// begun: the node is not started, the cache keeps its fabric filter, and
// a later Start starts it.
func (n *Node) Start(ctx context.Context) error {
	started, err := n.start(ctx)
	if started {
		n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
	}
	return err
}

// startDecidedLocked reports whether Start has nothing to do, and with
// what answer: a node that failed to load, is closing or disabled does
// not start, a started one is started. The caller holds the lock.
func (n *Node) startDecidedLocked() (decided bool, err error) {
	switch {
	case n.loadErr != nil:
		return true, n.loadErr
	case n.closing:
		return true, ErrClosed
	case n.settings.disabled, n.disabling > 0:
		return true, ErrDisabled
	case n.started:
		return true, nil
	}
	return false, nil
}

// start is Start without the closing recompute; started reports whether
// this call brought the node online.
func (n *Node) start(ctx context.Context) (started bool, err error) {
	// Asked without subSync first: a hook that runs under a
	// synchronisation may call Start on its started node.
	n.mu.RLock()
	decided, err := n.startDecidedLocked()
	n.mu.RUnlock()
	if decided {
		return false, err
	}
	// The cache adopts the default subscription's fabric filter before
	// the default subscription syncs, one reaction at a time
	// (NetworkClient.ts:93-98 at 2fc8945be). matter.js binds the peer's
	// signals before that reaction and awaits it without a deadline
	// (NetworkClient.ts:85-88, :93-98 at 2fc8945be); here the adoption,
	// whose drain ends with ctx, comes before the node goes online, so a
	// Start that returns ctx's error has started nothing it would have to
	// take back.
	n.subSync.Lock()
	defer n.subSync.Unlock()
	if err := n.adoptDefaultFabricFilter(ctx); err != nil {
		return false, err
	}
	n.mu.Lock()
	// Asked again: a Close, a Disable or another Start ran meanwhile.
	if decided, err := n.startDecidedLocked(); decided {
		n.mu.Unlock()
		return false, err
	}
	n.started = true
	n.frozen, n.props = false, nil
	n.mu.Unlock()
	n.persist.restart() //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	if n.icd != nil {
		// A started node counts as heard from (IcdClient.ts:156-158).
		n.icd.noteActive()
	}
	stop := n.observePeer() //nolint:contextcheck // the observation outlives Start's ctx; Stop ends it

	n.mu.Lock()
	n.stopObserve = stop
	n.mu.Unlock()
	return true, n.syncToSettings(ctx)
}

// Stop takes the node offline: the default subscription closes and, when
// it was reported subscribed, [Node.OnSubscriptionStatusChanged] gets
// false, the peer's signals are released, the properties freeze, the store is
// flushed (ClientCacheBuffer.ts:98-108) and the connection state is recomputed.
// It waits, within ctx, for the subscription to end and for the node's queued
// report jobs — their store writes and hooks (the observers) — to drain, so a
// hook must not call it.
//
// Whatever ctx does, the node is offline when Stop returns and the store's
// flush timer is stopped: a stopped node arms none, so nothing of its image is
// written to the store on a timer until [Node.Start]. A change of its record or
// settings that the store refused is saved again on a timer until [Node.Close]
// ([ErrNotPersisted]).
//
// When ctx ends while jobs are still queued — a hook that blocks, on the
// host's own I/O or on a lock the caller of Stop holds — Stop returns
// ctx's error and hands the rest of the stop to the queue. What it leaves
// behind: the queue's goroutine, which runs the jobs to their end, hooks
// included, and then the store's final flush as its last job (it follows
// the drain, so no queued write lands behind it); a flush the timer had
// already started; and, until that last job has run, the cache's
// unflushed changes. A final flush the store refuses — the host closed
// its database meanwhile — is logged and not retried. The stop completes
// by itself when the hook returns. Stop is safe to call again: a second
// Stop (or Close) waits within its own ctx for the queue and the final
// flush and returns nil once the stop is complete. Erase and the
// registry's delete stop first and do nothing after a Stop that failed.
func (n *Node) Stop(ctx context.Context) error {
	n.mu.Lock()
	n.started = false
	n.labelTried = nil
	sub, stop := n.takeDefaultSubLocked(ctx), n.stopObserve
	n.stopObserve = nil
	if !n.frozen {
		n.propertiesLocked()
		n.frozen = true
	}
	n.mu.Unlock()
	if stop != nil {
		stop()
	}
	// A default subscription reported active is reported not subscribed
	// when the node goes offline. matter.js announces it through the
	// subscription's own active observer
	// (packages/node/src/behavior/system/network/NetworkClient.ts:227-231
	// at 2fc8945be), fed by the sustained subscription going not live
	// (packages/protocol/src/action/client/subscription/
	// SustainedSubscription.ts:329-331, :422-431) when ClientNode's
	// cancelWithMutex closes the interaction
	// (packages/node/src/node/ClientNode.ts:326-335), and through
	// #endDefaultSubscription when the behaviour is disposed still reported
	// active (NetworkClient.ts:469-471, :243-251). Here Stop clears the default
	// first, so the subscription's own ActiveChanged(false) says nothing and
	// Stop announces it itself.
	told := n.tellStatuses()
	// The flush timer stops before anything is waited for: no path out of
	// Stop leaves it armed.
	n.persist.halt()
	err := until(ctx, told)
	if sub != nil {
		sub.Close()
		select {
		case <-sub.Done():
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	// The deferred report jobs drain before the store's final flush, so
	// none lands after a stop (or the erase that follows a delete) —
	// ClientStructure.ts:496-500 drains its queue on every exit path.
	// matter.js has no deadline there; this drain ends with ctx, and the
	// flush then is the queue's own last job.
	if werr := n.jobs.waitContext(ctx); werr != nil {
		n.queueFinalFlush() //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.recompute()       //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
		return werr
	}
	if serr := n.persist.stop(ctx); serr != nil {
		err = serr
	}
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
	return err
}

// queueFinalFlush makes the store's final flush the last job of the
// node's queue, once however many Stops ask while it waits there. The
// flush writes what is dirty and arms nothing on a stopped node; on a
// node started again meanwhile it is an early flush.
func (n *Node) queueFinalFlush() {
	if !n.finalFlush.CompareAndSwap(false, true) {
		return
	}
	n.jobs.add(func() {
		n.finalFlush.Store(false)
		n.persist.flush()
	})
}

// Close stops the node and releases it; it is idempotent. Events that
// arrive meanwhile are dropped. A Close that returns its context's error
// has closed the node — it starts no more, and its ICD client is released
// — and left the stop to the node's queue as [Node.Stop] describes; a
// second Close waits for it.
func (n *Node) Close(ctx context.Context) error {
	n.mu.Lock()
	n.closing = true
	n.mu.Unlock()
	err := n.Stop(ctx)
	if n.icd != nil {
		n.icd.close()
	}
	n.entries.end()
	return err
}

// online is a started, commissioned node — matter.js's ClientNode
// lifecycle.isOnline as the ICD client reads it.
func (n *Node) online() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.started && n.record.PeerAddress != nil
}

// icdModeLocked is the image's IcdManagement OperatingMode, -1 when it
// has none. The caller holds the lock.
func (n *Node) icdModeLocked() int64 {
	if n.s == nil {
		return -1
	}
	ic := readyCluster(n.s.root, icdmanagementClusterID)
	if ic == nil {
		return -1
	}
	if v, ok := uintOf(ic, icdmanagementAttrOperatingMode); ok {
		return int64(v) //nolint:gosec // an enum8
	}
	return -1
}

// SetAutoSubscribe switches the node's default subscription on or off
// and persists the choice with the node's settings: a started node
// establishes the sustained default subscription at once (reading first
// when newly commissioned) or closes it; a stopped one follows the choice
// at its next start — matter.js NetworkClient's autoSubscribe state, whose
// change runs #syncAutoSubscribe (NetworkClient.ts:46, :114-116, :131-238
// at 2fc8945be). An unchanged choice is nothing, unless it is not saved yet. A
// choice that could not be saved takes effect all the same and returns
// [ErrNotPersisted].
func (n *Node) SetAutoSubscribe(ctx context.Context, on bool) error {
	n.mu.Lock()
	if n.settings.autoSubscribe == on {
		n.mu.Unlock()
		return n.settingsSaved(ctx, n.entries.unsaved(settingsEntry))
	}
	n.settings.autoSubscribe = on
	w := n.saveSettingsLocked()
	started := n.started && !n.closing
	n.mu.Unlock()
	perr := n.settingsSaved(ctx, w)
	if !started {
		return perr
	}
	err := n.syncAutoSubscribe(ctx)
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
	return errors.Join(err, perr)
}

// AutoSubscribe reports whether the node keeps the default subscription
// ([Node.SetAutoSubscribe]).
func (n *Node) AutoSubscribe() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.settings.autoSubscribe
}

// Disable takes the node offline and keeps it so, persisted —
// ClientNode.disable (ClientNode.ts:274-288 at 2fc8945be).
//
// The mark is set and saved once the node is stopped. While the stop is under
// way the node is disabling: a Start that runs then — the registry's
// AutoStart, a host's Start on another goroutine, a hook — is refused with
// [ErrDisabled] instead of bringing back online a node that ends up persisted
// as disabled. An [Node.Enable] in that window finds the node not yet
// disabled and returns without starting it, so the node ends disabled. A Stop
// that fails returns its error and leaves the node enabled as before. A mark
// that could not be saved leaves the node disabled and returns
// [ErrNotPersisted]; a Disable of a disabled node saves a mark that is not
// saved yet.
func (n *Node) Disable(ctx context.Context) error {
	n.mu.Lock()
	if n.settings.disabled {
		n.mu.Unlock()
		return n.settingsSaved(ctx, n.entries.unsaved(settingsEntry))
	}
	n.disabling++
	n.mu.Unlock()
	if err := n.Stop(ctx); err != nil {
		n.mu.Lock()
		n.disabling--
		n.mu.Unlock()
		return err
	}
	// Every subscription of the node goes, not only the default one:
	// ClientNode.disable cancels the node's interaction, which closes the
	// subscriptions it established (packages/node/src/node/ClientNode.ts:274-288,
	// :326-340, ClientInteraction.ts:294-299 at 2fc8945be; ClientConnectivityTest
	// "closes a non-sustained subscription when the node is disabled").
	if ia, err := n.interaction(); err == nil {
		ia.CloseSubscriptions()
	}
	n.mu.Lock()
	n.disabling--
	n.settings.disabled = true
	w := n.saveSettingsLocked()
	n.mu.Unlock()
	perr := n.settingsSaved(ctx, w)
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
	return perr
}

// Enable lifts Disable and starts the node — ClientNode.enable
// (ClientNode.ts:295-302 at 2fc8945be). A lift that could not be saved
// starts the node all the same and returns [ErrNotPersisted] with the
// start's error; an Enable of an enabled node saves a lift that is not saved
// yet.
func (n *Node) Enable(ctx context.Context) error {
	n.mu.Lock()
	if !n.settings.disabled {
		n.mu.Unlock()
		return n.settingsSaved(ctx, n.entries.unsaved(settingsEntry))
	}
	n.settings.disabled = false
	w := n.saveSettingsLocked()
	n.mu.Unlock()
	perr := n.settingsSaved(ctx, w)
	return errors.Join(n.Start(ctx), perr)
}

// LoadError is why a stored node failed to load ([ErrLoadFailed] with the
// cause), nil for a node that loaded — matter.js's construction error of
// a peer kept unavailable (Peers.ts:150-167 at 2fc8945be).
func (n *Node) LoadError() error {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.loadErr
}

// Disabled reports whether the node is disabled.
func (n *Node) Disabled() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.settings.disabled
}

// Erase stops the node and forgets its image, its store included —
// ClientNode.erase (ClientNode.ts:265-267, :304-309 at 2fc8945be). A store
// that fails to erase the node's rows is returned: the image is gone, the
// rows stay, and an Erase again retries them.
func (n *Node) Erase(ctx context.Context) error {
	if err := n.Stop(ctx); err != nil {
		return err
	}
	n.mu.Lock()
	n.settings = settings{}
	n.record = Record{}
	n.storedAddr = nil
	n.readdressedLocked()
	n.onboarding = nil
	for _, ep := range n.s.endpoints {
		for _, c := range ep.clusters {
			c.cache.discard()
		}
	}
	n.stated.basic.Store(0)
	n.s = newStructure(&n.mu, n.log, n.persist, &n.stated)
	n.s.maxImageBytes = n.cfg.maxImageBytes
	n.props = nil
	n.frozen = false
	n.erased = true
	// The rows go behind every write added before, and no write is added
	// after: the node is erased. An erase whose turn comes after ctx ended
	// is not begun.
	erase := n.persist.writes.add(func(context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n.entries.end() // a save made again would bring rows back
		return n.store.EraseNode(ctx, n.cfg.ID)
	})
	n.mu.Unlock()
	n.events.clear()
	if err := erase.wait(ctx); err != nil {
		return fmt.Errorf("client: erase node %s from the store: %w", n.cfg.ID, err)
	}
	return nil
}

// isErased reports that [Node.Erase] forgot the image and the record.
func (n *Node) isErased() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.erased
}

// ConnectionState is the node's connection state
// (ClientNodeLifecycle.ts:83-85).
func (n *Node) ConnectionState() ConnectionState {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.connState
}

// ID is the node's local id.
func (n *Node) ID() string { return n.cfg.ID }

// Version is the profile of the Matter version the node's data is described
// in — its clusters' definitions, the names and types of its values — from the
// SpecificationVersion it states, the higher of its BasicInformation's and its
// last session's ([peer.Peer.Version]): the served version nearest to it
// ([schema.VersionProfileNearest]). It says how the node's data is read, not
// what the node can do: that its own lists say.
func (n *Node) Version() *schema.VersionProfile {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.version
}

// bind sets the node's peer and interaction — a [Registry] binds a node
// it created unbound once the node is commissioned
// (CommissioningClient.ts:762-766, #bindPeer :810-839).
func (n *Node) bind(p *peer.Peer, ia *interaction.Interaction) {
	n.mu.Lock()
	n.boundPeer, n.ia = p, ia
	n.stated.peer = p
	n.mu.Unlock()
	if p != nil {
		p.SetSpecificationVersion(n.stated.basic.Load)
	}
}

// interaction is the node's interaction; [ErrNotCommissioned] while the
// node is unbound.
func (n *Node) interaction() (*interaction.Interaction, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.ia == nil {
		return nil, ErrNotCommissioned
	}
	return n.ia, nil
}

// values is the context of the node's observers when no host operation
// caused the event: its registry's handler base (Registry.values), or for
// a node no registry holds the values of the context [NewNode] was given —
// never a cancellation.
func (n *Node) values() context.Context {
	if n.owner != nil {
		return n.owner.values()
	}
	if n.base != nil {
		return n.base
	}
	return context.Background()
}

// peer is the node's peer, nil while it has none.
func (n *Node) peer() *peer.Peer {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.boundPeer
}
