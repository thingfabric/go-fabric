// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
)

// reassembleLocked is the shared implementation behind initial
// assembly (Start) and re-assembly (Reassemble). The locking is
// intentionally narrow — the snapshot+assemble work happens off b.mu,
// and only the swap into b.topology / b.dispatcher takes the write
// lock — but the assemblies themselves run one at a time, from the
// snapshot to the swap and the listener wiring that follows it
// ([Bridge.assembly]): a Reassemble whose snapshot was taken first is
// installed first, and a later one replaces it, never the other way
// round. What follows the wiring — the superseded hooks drained, the
// quiescers reconciled, the PartsList changes announced, the host's
// hook — runs outside it, so a host hook that reassembles again does
// not wait for itself. run is the run a Reassemble began in
// ([Bridge.runEndedLocked]); nil for Start's assembly.
func (b *Bridge) reassembleLocked(ctx context.Context, run *uint64) error { //nolint:gocognit,gocyclo,funlen // single-purpose bridge topology reassembly with many endpoint/cluster branches
	releaseAssembly, err := b.enterAssembly(ctx)
	if err != nil {
		return err
	}
	defer releaseAssembly()
	// A Reassemble that waited for the slot across a Stop takes no
	// snapshot of the host's for a run that is over.
	b.mu.RLock()
	queuedPastStop := b.runEndedLocked(run)
	b.mu.RUnlock()
	if queuedPastStop {
		return ErrNotStarted
	}
	topology, err := b.snapshotter(ctx)
	if err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// A nil topology would surface much later as a nil dereference deep
	// in the dispatcher, on whichever commissioner request arrived first.
	// Fail where the mistake was made instead.
	if topology == nil {
		return errors.New("bridge: snapshotter returned a nil topology")
	}
	// An endpoint at another version than the bridge's: refused as any
	// topology is that the bridge cannot serve, and the served one stays.
	if err := b.foreignVersion(topology); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// Reattach the daemon-supplied root cluster servers to the fresh
	// root endpoint so reads on endpoint 0 (BasicInformation,
	// GeneralCommissioning, OperationalCredentials, …) keep resolving
	// after a Reassemble. Without this every Reassemble would clear
	// the root attribute surface and any in-flight commissioning
	// would fall through to UnsupportedCluster.
	//
	// Both sets are read under one lock so the fresh topology cannot mix
	// a root set from before an [Bridge.AttachRootClusters] with an
	// aggregator set from after the paired
	// [Bridge.AttachAggregatorClusters].
	b.mu.RLock()
	rootClusters := append([]contract.ClusterServer(nil), b.rootClusters...)
	aggregatorClusters := append([]contract.ClusterServer(nil), b.aggregatorClusters...)
	b.mu.RUnlock()
	if root := topology.FindByID(0); root != nil && len(rootClusters) > 0 {
		root.PublishClusterServers(rootClusters)
	}
	// Reattach the daemon-supplied Aggregator cluster servers to the
	// fresh Aggregator so its reads (Descriptor) keep resolving after a
	// Reassemble. Onto the endpoint with the Aggregator role only: a
	// topology without one mounts nothing, and a host endpoint numbered 1
	// keeps its own clusters.
	if agg := topology.Aggregator(); agg != nil && len(aggregatorClusters) > 0 {
		agg.PublishClusterServers(aggregatorClusters)
	}
	// A Groups server without group messaging: at Start as at a
	// Reassemble that brings the first one (the usual case of a bridge
	// whose devices appear after Start), the topology is refused and the
	// served one stays (C3 L5).
	if err := b.missingGroupMessaging(topology); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// A GeneralCommissioning server the snapshot put on the root, not
	// AttachRootClusters: it holds no commissioning-sessions port, so the
	// topology is refused as one without group messaging is.
	if err := b.unattachedRootGeneralCommissioning(topology, len(rootClusters) > 0); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// Every endpoint's servers — a host snapshotter's own topology, the
	// root and Aggregator sets included — require only View, Operate,
	// Manage or Administer of an element; the topology is refused otherwise
	// and the served one stays.
	for _, ep := range topology.Endpoints {
		if err := endpoint.CheckRequirementPrivileges(endpoint.ClusterServers(ep)); err != nil {
			return fmt.Errorf("bridge: assemble: endpoint %d: %w", ep.ID, err)
		}
	}
	if err := b.validateDeviceTypes(topology); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	dispatcher := endpoint.NewTopologyDispatcher(topology)
	// Wire ACL enforcement onto the fresh dispatcher (Matter §6.6). A nil
	// lister leaves CheckACL denying every operational request — production
	// daemons attach a store-backed lister via AttachACLLister.
	b.mu.RLock()
	aclLister := b.aclLister
	auxACL := b.auxACL
	b.mu.RUnlock()
	dispatcher.SetACLLister(aclLister)
	dispatcher.SetAuxiliaryACL(auxACL)
	// The response check after each server judges a cluster/core server's
	// hand-written response as the InvokeResponse carries it: through the
	// writer that encodes it.
	dispatcher.SetResponseWriter(defaultCommandFieldsWriter)

	// Wire MatterEventReceiver-aware cluster servers so they can fire
	// events through the bridge's event emitter pipeline. The
	// materialised cluster slice is the authoritative set; walk every
	// endpoint (root + bridged) and inject ourselves as the emitter
	// on each receiver. Sources that implement the model-side wiring
	// helper (the per-channel button group's WireMatterSwitchHandler)
	// are subscribed to the cluster's Fire* surface so HM-pushed press
	// events flow through to subscribed Matter commissioners.
	//
	// Each wiring below registers an update hook on the underlying
	// press DP(s). The PREVIOUS topology's hooks are exchanged and
	// drained inside the swap section further down (under b.mu), not
	// here: two concurrent reassembles both wire fresh hooks off-lock,
	// and only the swap decides whose list survives — draining the
	// swapped-out list there guarantees every superseded hook set is
	// torn down exactly once (the loser's hooks are removed by the
	// winner's swap), so no stale hook keeps firing through its old
	// cluster instance and no physical press emits duplicate events.
	hooks := b.wiring.newSwitchHooks()
	for _, ep := range topology.Endpoints {
		if ep == nil {
			continue
		}
		// Root endpoint carries singleton clusters (BasicInformation,
		// GeneralDiagnostics, AccessControl) that emit StartUp /
		// ShutDown / BootReason / AccessControlEntryChanged events.
		// Bridged endpoints carry per-device clusters (GenericSwitch,
		// BridgedDeviceBasicInformation) that emit press / Reachable
		// events.
		//
		// ClusterServers resolves all three cases: the published set on
		// the root / aggregator, the materialised set everywhere else.
		servers := endpoint.ClusterServers(ep)
		b.wiring.noteEventAccess(ep.ID, servers...)
		for _, srv := range servers {
			recv, ok := srv.(contract.EventReceiver)
			if !ok {
				continue
			}
			recv.SetMatterEventEmitter(b)
			if endpointSetter, ok := srv.(matterEndpointReceiver); ok {
				endpointSetter.SetEndpoint(ep.ID)
			}
			// If the cluster server exposes the GenericSwitch Fire*
			// surface and the endpoint's measurement source implements
			// the model-side wiring helper, subscribe so HM press
			// updates fan out as Matter events. The unsubscribe is
			// retained so the next reassemble tears the hook down.
			if !ep.IsRoot() {
				if emitter, ok := srv.(contract.SwitchEventEmitter); ok {
					if subscriber, ok := ep.Measurement.(matterSwitchSubscribable); ok {
						hooks.unsubs = append(hooks.unsubs, subscriber.WireMatterSwitchHandler(hooks.gestures(emitter)))
					}
				}
				// A source that reports positions instead of gestures gets
				// the server's position input (cluster/switch), with the
				// same teardown on the next reassemble.
				if sink, ok := srv.(contract.SwitchPositionSink); ok {
					if reporter, ok := ep.Measurement.(matterSwitchPositionReporter); ok {
						hooks.unsubs = append(hooks.unsubs, reporter.WireMatterSwitchPositions(hooks.positions(sink)))
					}
				}
			}
		}
	}

	// Before the swap: no command reaches a server that does not know of the
	// attempts at the one it replaces.
	b.mu.RLock()
	replaced := b.servedTopology
	b.mu.RUnlock()
	shareLockouts(ctx, reconciled(replaced), reconciled(topology))

	b.mu.Lock()
	if b.runEndedLocked(run) {
		// Stop ran while this was assembled: nothing is swapped into the
		// stopped bridge, and the switch hooks wired for it go again. The
		// SetEndpoint above re-armed a server a quiesce had stopped; the
		// reconcile quiesces it again unless a later run serves it.
		b.mu.Unlock()
		runUnsubscribers(hooks.unsubs)
		b.logLifecycle(b.reconcileQuiescers(ctx, topology))
		return ErrNotStarted
	}
	prevTopology := b.topology
	b.topology = topology
	b.servedTopology = topology
	b.servedGen++
	// The sources once more, under the lock of the swap: an Attach… that
	// ran since they were read above applied to the dispatcher this one
	// replaces.
	dispatcher.SetACLLister(b.aclLister)
	dispatcher.SetAuxiliaryACL(b.auxACL)
	// The cluster spans go to the bridge's tracer; an AttachTracer after
	// this swap reaches the dispatcher through [Bridge.propagateTracer].
	dispatcher.SetTracer(b.trace().Tracer())
	b.dispatcher = dispatcher
	staleSwitchUnsubs := b.wiring.serveSwitchHooks(hooks)
	hook := b.onReassembled
	b.mu.Unlock()
	// The topology is served: its assembly's commit runs now, before the
	// next assembly can take a snapshot. Outside b.mu: releasing a removed
	// key's state closes its Identify, which waits for a countdown whose
	// listeners may re-enter the bridge.
	topology.Commit()

	// The value listeners follow the swap, outside the lock: the host's
	// notifiers are called to unregister and to register, and their
	// callbacks re-enter the bridge.
	//nolint:contextcheck // a change found while nobody listened has no request: it is told under the run's values, not the caller's
	generation := b.rewireMeasurementListeners()
	// A Stop that set in after the swap detaches what it finds; one that
	// set in before this wiring was installed missed it, so the wiring
	// goes again here — this wiring only: a Stop and the next Start that
	// ran meanwhile wired the new run's listeners, which stay. The switch
	// hooks need nothing here: the swap installed them under the lock, so a
	// Stop after it finds them and one before it was refused above.
	b.mu.RLock()
	ended := b.runEndedLocked(run)
	b.mu.RUnlock()
	if ended {
		b.detachListenersOfGeneration(generation)
	}
	// The next assembly may take its snapshot now: this one is installed
	// and wired.
	releaseAssembly()

	// Drain the swapped-out press-DP hooks now that the new topology
	// is live. Doing this after the swap (instead of before wiring)
	// keeps concurrent reassembles safe: whichever swap runs last
	// drains its predecessor's list, so superseded hooks never leak.
	// From the swap on they tell nothing ([switchHooks]), so a press
	// that reaches both is told once.
	runUnsubscribers(staleSwitchUnsubs)

	// A server the new topology no longer carries stops whatever it runs
	// on its own (a transition), as matter.js closes a removed endpoint's
	// behaviors. Judged against the topology served when it runs, not this
	// one: a concurrent Reassemble may have swapped in after this one.
	b.logLifecycle(b.reconcileQuiescers(ctx, prevTopology, topology))

	// A removed endpoint ends no subscription: the paths that name it
	// select nothing from then on, and the subscription's other paths go
	// on being reported. Mirrors matter.js
	// packages/node/src/node/integration/ProtocolService.ts:230-234 at
	// 2fc8945be (deleteEndpoint drops the endpoint from the protocol
	// collections and nothing else; called at :316).

	// Notify active subscribers that Descriptor.PartsList has changed
	// on the endpoints that list the parts that moved. Mirrors
	// matter.js packages/node/src/behaviors/descriptor/DescriptorServer.ts:29
	// at 2fc8945be — `this.reactTo(this.agent.get(IndexBehavior)
	// .events.change, this.#updatePartsList)` which writes
	// `this.state.partsList = numbers` on every topology mutation and the
	// reactive state engine automatically marks the attribute dirty for all
	// active subscriptions.
	//
	// In go-fabric the state is not reactive (Go structs have no
	// observable fields), so we call OnAttributeChanged explicitly after
	// the topology swap. The manager propagates the dirty mark to every
	// wildcard or concrete subscription that covers (endpoint, 0x001D,
	// 0x0003); the next Tick flushes the report. Covers both the ADD case (new
	// endpoint appeared) and the REMOVE case (endpoint vanished) — any
	// topology change triggers the notification. chip equivalent:
	// src/app/clusters/descriptor/DescriptorCluster.cpp:267-308 at 043d5633
	// (OnEndpointChanged calls NotifyAttributeChanged for PartsList).
	//
	// The endpoints marked are the root, the Aggregator by its role — not
	// endpoint 1 — and every endpoint whose own parts changed, with its
	// ancestors.
	if m := b.subscriptionManagerLocked(); m != nil {
		for _, epID := range partsListOwnersChanged(prevTopology, topology) {
			m.OnAttributeChanged(im.ConcreteAttributePath{
				Endpoint:     epID,
				Cluster:      0x001D, // Descriptor
				Attribute:    0x0003, // PartsList
				HasEndpoint:  true,
				HasCluster:   true,
				HasAttribute: true,
			})
		}
	}

	// An endpoint the new topology adds announces every attribute of its
	// clusters as changed, so a subscription that covers it reports the
	// endpoint's data, not only the PartsList that names it — and so does
	// an endpoint whose number stays but whose instance is new (a same-key
	// Replace, a Remove and an Add of the key in one batch: its clusters
	// are at new DataVersions, endpoint.Endpoint.SameInstance; issue #589).
	// Judged once per reassembly, against the topology this one replaces.
	// Mirrors matter.js
	// packages/node/src/node/integration/ProtocolService.ts:290-296 at
	// 2fc8945be (addCluster: the readable attributes without changes-omitted
	// ones — OnAttributeChanged drops those).
	if prevTopology != nil {
		b.announceNewEndpoints(ctx, prevTopology, topology, dispatcher)
	}

	// Topology.Bridged() is the authoritative bridged set: the assembler
	// always seeds root (EP 0) AND aggregator (EP 1), so any arithmetic
	// on len(Endpoints) drifts the moment a structural tier is added or
	// removed. The count leaves the daemon as the SPA-facing
	// `matter.endpoint_assembled` payload, so an off-by-one shows up as
	// a bridged device that does not exist.
	count := len(topology.Bridged())
	b.logger.InfoContext(ctx, "matter.bridge.reassembled",
		slog.Int("bridged_endpoints", count),
		slog.Int("total_endpoints", len(topology.Endpoints)))

	if hook != nil {
		// The reassembly's context without its cancellation: the
		// topology is served whatever the hook does with it.
		hook(context.WithoutCancel(ctx), count)
	}
	return nil
}

// partsListOwnersChanged names the endpoints whose Descriptor.PartsList a
// reassembly from prev to next may have moved: the root and the
// Aggregator always, and every endpoint whose direct parts — the
// endpoints that name it as their parent — differ, with its ancestors in
// next, whose PartsList lists descendants. prev may be nil.
func partsListOwnersChanged(prev, next *endpoint.Topology) []datatype.EndpointNumber {
	out := []datatype.EndpointNumber{0}
	if agg := next.Aggregator(); agg != nil && agg.ID != 0 {
		out = append(out, agg.ID)
	}
	directParts := func(t *endpoint.Topology) map[datatype.EndpointNumber][]uint16 {
		parts := map[datatype.EndpointNumber][]uint16{}
		if t == nil {
			return parts
		}
		for _, ep := range t.Endpoints {
			if ep != nil && ep.HasParentEndpointID && ep.ParentEndpointID != ep.ID {
				parts[ep.ParentEndpointID] = append(parts[ep.ParentEndpointID], uint16(ep.ID))
			}
		}
		for id := range parts {
			slices.Sort(parts[id])
		}
		return parts
	}
	before, after := directParts(prev), directParts(next)
	parentOf := map[datatype.EndpointNumber]uint16{}
	for _, ep := range next.Endpoints {
		if ep != nil && ep.HasParentEndpointID {
			parentOf[ep.ID] = uint16(ep.ParentEndpointID)
		}
	}
	seen := map[datatype.EndpointNumber]bool{}
	for _, id := range out {
		seen[id] = true
	}
	mark := func(id datatype.EndpointNumber) {
		for !seen[id] {
			seen[id] = true
			out = append(out, id)
			parent, ok := parentOf[id]
			if !ok {
				return
			}
			id = datatype.EndpointNumber(parent)
		}
	}
	owners := make([]uint16, 0, len(before)+len(after))
	for id := range before {
		owners = append(owners, uint16(id))
	}
	for id := range after {
		owners = append(owners, uint16(id))
	}
	slices.Sort(owners)
	for _, id := range slices.Compact(owners) {
		if !slices.Equal(before[datatype.EndpointNumber(id)], after[datatype.EndpointNumber(id)]) && next.FindByID(datatype.EndpointNumber(id)) != nil {
			mark(datatype.EndpointNumber(id))
		}
	}
	return out
}

// announceNewEndpoints marks every attribute of each endpoint in next
// that prev does not hold — by number, or by instance
// ([endpoint.Endpoint.SameInstance]) — changed on the subscription
// manager; see the call in reassembleLocked.
//
// The attributes are listed by a read under ctx without its values
// ([withoutValues]): ctx is the reassembly caller's, and a caller that
// reassembles from a command handler hands over the handler's ctx, whose
// request — its access check, its fabric filter — must not decide what
// every subscriber is told; each subscription's report is read under its
// own identity.
func (b *Bridge) announceNewEndpoints(ctx context.Context, prev, next *endpoint.Topology, dispatcher im.Dispatcher) {
	m := b.subscriptionManagerLocked()
	if m == nil || dispatcher == nil {
		return
	}
	ctx = withoutValues{ctx}
	known := make(map[datatype.EndpointNumber]*endpoint.Endpoint, len(prev.Endpoints))
	for _, ep := range prev.Endpoints {
		if ep != nil {
			known[ep.ID] = ep
		}
	}
	for _, ep := range next.Endpoints {
		if ep == nil {
			continue
		}
		if old, ok := known[ep.ID]; ok && ep.SameInstance(old) {
			continue
		}
		for _, rr := range dispatcher.Read(ctx, contract.InternalSubject(), im.ConcreteAttributePath{Endpoint: ep.ID, HasEndpoint: true}) { //nolint:contextcheck // ctx is the caller's without its values (withoutValues): its deadline and cancellation are inherited, its request is not
			if rr.Status == contract.StatusSuccess {
				m.OnAttributeChanged(rr.Path)
			}
		}
	}
}

// withoutValues is a context that keeps its parent's deadline and
// cancellation and carries none of its values.
type withoutValues struct{ context.Context }

// Value implements [context.Context]: no value.
func (withoutValues) Value(any) any { return nil }

// AttachRootClusters wires the cluster servers the dispatcher answers
// for endpoint 0. Pass nil to clear (root endpoint reverts to no
// cluster servers — every read returns UnsupportedCluster). The
// supplied slice is defensively copied; subsequent mutations by the
// caller do not affect the bridge. A server whose description requires
// an element level outside View, Operate, Manage and Administer is
// refused with [endpoint.ErrPrivilegeNotRequirement] before anything is
// attached.
//
// Calling this after [Bridge.Start] swaps in the new servers on the
// next [Bridge.Reassemble] *and* on the live topology immediately —
// chip-tool that has already established a session and started
// reading must see the cluster set without waiting for a topology
// re-roll.
//
// The root's Descriptor among servers gets the bridge's live PartsList, as
// [Bridge.Start] installs it — before Start and after it alike.
//
// A server of GeneralCommissioning among servers must implement
// [contract.GeneralCommissioningServer]: the bridge attaches its
// [contract.CommissioningSessions] port, through which the server's
// fail-safe and its CommissioningComplete close the PASE sessions, its
// fail-safe counts a failed commissioning attempt, and — with a
// commissioning window attached ([Bridge.AttachCommissioningWindow],
// before this call or after it) — its CommissioningComplete ends the
// window. Without that the commissioning channel's implicit Administer
// grant would outlive the commissioning. One that does not is an error.
// The server keeps the first port attached: attaching it again from this
// bridge is a no-op, and a server that holds another bridge's port is
// refused with [contract.ErrCommissioningSessionsAttached]. With
// OperationalCredentials and AccessControl both among servers, they must
// implement [contract.AdminEntrySource] and [contract.AdminEntryReporter], which the bridge
// connects so the Administer entry AddNOC installs is reported as an ACL
// change — one registration of the bridge's, replaced by a later attach;
// one that does not is an error too. On an error no server is published:
// every capability check runs before the first server is touched, and the
// port is attached before anything else is wired. With several
// GeneralCommissioning servers among servers the port is attached to each
// in turn, so a refusal by a later one leaves the earlier ones holding
// the port.
func (b *Bridge) AttachRootClusters(servers []contract.ClusterServer) error {
	cp := append([]contract.ClusterServer(nil), servers...)
	if err := endpoint.CheckRequirementPrivileges(cp); err != nil {
		return fmt.Errorf("bridge: AttachRootClusters: %w", err)
	}
	gcs, err := rootGeneralCommissioning(cp)
	if err != nil {
		return err
	}
	connectAdminEntry, err := rootAdminEntryLink(cp, b.eventLog)
	if err != nil {
		return err
	}
	if err := b.attachGeneralCommissioning(gcs); err != nil {
		return err
	}
	// The bridge's admin-entry registration is its own: a second attach
	// replaces it, so the change is reported once.
	var stopAdminEntry func()
	if connectAdminEntry != nil {
		stopAdminEntry = connectAdminEntry()
	}
	b.mu.Lock()
	previousAdminEntry := b.stopAdminEntry
	b.stopAdminEntry = stopAdminEntry
	b.mu.Unlock()
	if previousAdminEntry != nil {
		previousAdminEntry()
	}
	b.wireDeviceLoad(cp)
	b.wiring.noteEventAccess(0, cp...)
	b.mu.Lock()
	b.rootClusters = cp
	setPartsListProvider(cp, b.rootPartsList)
	var replaced []contract.ClusterServer
	running := b.servedTopology != nil
	runCtx := b.serve.handler
	if b.topology != nil {
		if root := b.topology.FindByID(0); root != nil {
			replaced = root.AttachedClusterServers()
			root.PublishClusterServers(cp)
		}
	}
	b.mu.Unlock()
	// On a running bridge the servers this attach took off the root are
	// closed and the ones it put there started, as a Reassemble that swaps
	// them does ([Bridge.reconcileQuiescers]): a replaced server's timer
	// would otherwise run on past Stop, which closes only what the
	// topology serves. Before Start, Start reconciles; after Stop nothing
	// runs. No ctx reaches this call: it runs on the run's context without
	// its cancellation, so the closes wait for their servers' own work as
	// long as it takes, as the attach did not bound them before either.
	if running && runCtx != nil {
		b.logLifecycle(b.reconcileWith(context.WithoutCancel(runCtx), reconcilable(replaced, 0, nil), b.Topology()))
	}
	return nil
}

// setPartsListProvider installs provider on the cluster/core Descriptor
// among servers (internal/coreseam.SetPartsListProvider); a server set
// without one gets nothing.
func setPartsListProvider(servers []contract.ClusterServer, provider func() []datatype.EndpointNumber) {
	for _, s := range servers {
		if d, ok := s.(*mattercore.Descriptor); ok && d != nil {
			setDescriptorPartsList(d, provider)
			return
		}
	}
}

// installDefaultPartsListProviders gives the root's and the Aggregator's
// Descriptor the live PartsList — both full-family, computed from the
// bridge's own topology on every read. The Aggregator's list leaves out the root's other
// children (an endpoint whose parent is the root, such as an OTA
// provider's), which are the root's parts, not its. A Descriptor that is
// not mounted gets nothing.
func (b *Bridge) installDefaultPartsListProviders() {
	b.mu.Lock()
	defer b.mu.Unlock()
	setPartsListProvider(b.rootClusters, b.rootPartsList)
	setPartsListProvider(b.aggregatorClusters, b.aggregatorPartsList)
}

// rootPartsList is the root Descriptor's default PartsList
// ([Bridge.installDefaultPartsListProviders]): every endpoint of the live
// topology but the root.
func (b *Bridge) rootPartsList() []datatype.EndpointNumber {
	return b.liveEndpointIDs(func(ep *endpoint.Endpoint) bool { return !ep.IsRoot() })
}

// aggregatorPartsList is the Aggregator Descriptor's default PartsList
// ([Bridge.installDefaultPartsListProviders]): every endpoint of the live
// topology but the root, the Aggregator and the root's other children.
func (b *Bridge) aggregatorPartsList() []datatype.EndpointNumber {
	return b.liveEndpointIDs(func(ep *endpoint.Endpoint) bool {
		return !ep.IsRoot() && !ep.IsAggregator() && (!ep.HasParentEndpointID || ep.ParentEndpointID != 0)
	})
}

// liveEndpointIDs returns the ids of the live topology's endpoints that
// pass keep, ascending; nil before the first assembly.
func (b *Bridge) liveEndpointIDs(keep func(*endpoint.Endpoint) bool) []datatype.EndpointNumber {
	topology := b.Topology()
	if topology == nil {
		return nil
	}
	ids := make([]datatype.EndpointNumber, 0, len(topology.Endpoints))
	for _, ep := range topology.Endpoints {
		if ep != nil && keep(ep) {
			ids = append(ids, ep.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// AttachAggregatorClusters wires the cluster servers the dispatcher answers for
// endpoint 1 (Aggregator). matter.js's bridge pattern always lands the
// Aggregator on its own endpoint with Descriptor (mandatory) + optionally
// Identify, and its ECOSYSTEMS page has Alexa need an endpoint 1, the main
// device or an aggregator (docs/ECOSYSTEMS.md:128 at 2fc8945be). A controller
// walks RootNode.PartsList → Aggregator → Aggregator.PartsList → bridged
// devices; that Apple Home shows a bridge without the Aggregator endpoint as
// empty is assumed.
//
// Pass nil to clear. Calling this after [Bridge.Start] swaps in the
// new servers on the next [Bridge.Reassemble] and on the live topology
// immediately.
//
// A server whose description requires an element level outside View,
// Operate, Manage and Administer is refused with
// [endpoint.ErrPrivilegeNotRequirement] and nothing is attached, as
// [Bridge.AttachRootClusters] refuses it.
//
// The Aggregator's Descriptor among servers gets the bridge's live
// PartsList, as [Bridge.Start] installs it — before Start and after it
// alike.
func (b *Bridge) AttachAggregatorClusters(servers []contract.ClusterServer) error {
	cp := append([]contract.ClusterServer(nil), servers...)
	if err := endpoint.CheckRequirementPrivileges(cp); err != nil {
		return fmt.Errorf("bridge: AttachAggregatorClusters: %w", err)
	}
	if topology := b.Topology(); topology != nil { // else the assembly notes them
		if agg := topology.Aggregator(); agg != nil {
			b.wiring.noteEventAccess(agg.ID, cp...)
		}
	}
	b.mu.Lock()
	b.aggregatorClusters = cp
	setPartsListProvider(cp, b.aggregatorPartsList)
	if b.topology != nil {
		if agg := b.topology.Aggregator(); agg != nil {
			agg.PublishClusterServers(cp)
		}
	}
	b.mu.Unlock()
	return nil
}

// reconcileQuiescers brings the servers with a [contract.Lifecycle] and
// the event-emitting ones of the topologies in touched in line with the
// topology the bridge serves now — none once Stop ended the run. A server
// it does not carry is closed (MatterClose) and loses its event emitter
// (SetMatterEventEmitter(nil), [contract.EventReceiver]), so an event it
// emits afterwards reaches no event log. One it carries that takes events
// gets the emitter back, and one with a lifecycle its endpoint again
// (SetEndpoint), which re-arms a server a close stopped (cluster/energy
// EvseServer, cluster/thermo ThermostatServer) and stamps the number it
// serves at; then it is started (MatterStart; idempotent, so a server
// already running is not disturbed), so an event its start emits reaches
// the log. A kept server a materialisation retired is closed
// ([retiredServers]). Both calls take ctx; it returns their errors
// joined, each naming its cluster and endpoint.
//
// Reassembles are not serialised and each SetEndpoints the servers of its
// topology before it swaps it in, so a quiesce or a re-arm decided from
// one Reassemble's own topology goes wrong when another swaps in after it
// or a Stop ends the run meanwhile. This decides from the topology served
// when it runs, acts without a lock — a server may call back into the
// bridge — and decides again when the served topology changed while it
// acted: whichever swap or Stop changed it last leaves each server it
// touched as that topology serves it.
//
// The servers that left are closed before any is started, and the time a
// command's state had left in one of them goes to the server that serves the same
// cluster of the same endpoint now ([contract.TimedStateKeeper]); without one it
// is dropped. A lockout is shared and dropped likewise ([contract.LockoutKeeper]), and
// so goes any other state; without such a server the closed one ends what it has
// ([contract.StateKeeper]). Stop leaves all with the server, which a later Start
// starts again.
func (b *Bridge) reconcileQuiescers(ctx context.Context, touched ...*endpoint.Topology) error {
	return b.reconcileWith(ctx, nil, touched...)
}

// reconcileWith is [Bridge.reconcileQuiescers] over extra as well — servers
// no topology holds any more, such as the root servers an
// [Bridge.AttachRootClusters] replaced on the live topology — judged first.
func (b *Bridge) reconcileWith(ctx context.Context, extra []reconciledServer, touched ...*endpoint.Topology) error {
	var errs []error
	timed := timedStates{}
	var closed []reconciledServer
	var states handOvers
	for {
		b.mu.RLock()
		served, gen := b.servedTopology, b.servedGen
		b.mu.RUnlock()
		at := map[contract.ClusterServer]uint16{}
		now := reconciled(served)
		for _, srv := range now {
			at[srv.server] = uint16(srv.endpoint)
		}
		done := map[contract.ClusterServer]bool{}
		lists := make([][]reconciledServer, 0, 1+len(touched))
		lists = append(lists, extra)
		for _, topo := range touched {
			lists = append(lists, reconciled(topo))
		}
		// The kept servers a materialisation retired — a new source
		// under the same key, a cluster no longer built — are no
		// topology's any more: closed like a server a reassembly dropped
		// (endpoint.Endpoint.TakeRetiredServers). Taken after the lists
		// above, whose materialisations may retire them.
		lists = append(lists, retiredServers(served, touched))
		all := slices.Concat(lists...)
		for _, r := range all {
			if _, serves := at[r.server]; serves || done[r.server] {
				continue
			}
			done[r.server] = true
			errs = append(errs, b.reconcileServer(ctx, r, 0, false)...)
			if served != nil {
				closed = append(closed, r)
				timed.take(ctx, r, b.continueTimed(timedPlaceOf(r)))
				states.add(r)
			}
		}
		timed.hand(ctx, now)
		left := shareLockouts(ctx, closed, now)
		states.hand(ctx, now)
		for _, r := range all {
			if done[r.server] {
				continue
			}
			done[r.server] = true
			errs = append(errs, b.reconcileServer(ctx, r, at[r.server], true)...)
		}
		b.mu.RLock()
		moved := b.servedGen != gen
		b.mu.RUnlock()
		if !moved {
			for _, k := range left {
				k.MatterShareLockoutRecord(ctx, nil)
			}
			states.end(ctx)
			return errors.Join(errs...)
		}
	}
}

// timedStates are what closed servers had left of the times their commands gave
// ([contract.TimedStateKeeper]), by the place they served.
type timedStates map[timedPlace]contract.TimedState

// timedPlace is a cluster of an endpoint, known by its stable key as well: a host
// that numbers its endpoints itself may give one's number to another device, which
// takes over no time. Nor does an endpoint without a key, since nothing says that it
// is the same.
type timedPlace struct {
	endpoint datatype.EndpointNumber
	key      string
	cluster  datatype.ClusterID
}

func timedPlaceOf(r reconciledServer) timedPlace {
	return timedPlace{r.endpoint, r.key, r.server.MatterDescribe().ID}
}

// take takes what the closed server r had; late gets what it limits afterwards.
func (t timedStates) take(ctx context.Context, r reconciledServer, late func(ctx context.Context, state contract.TimedState)) {
	k, ok := r.server.(contract.TimedStateKeeper)
	if !ok {
		return
	}
	if state := k.MatterTakeTimedState(ctx, late); state.Running || state.Duration > 0 {
		t[timedPlaceOf(r)] = state
	}
}

// hand gives each state to the server of its place among served. One nobody serves
// stays for a topology swapped in meanwhile, and goes with the reconcile.
func (t timedStates) hand(ctx context.Context, served []reconciledServer) {
	if len(t) == 0 {
		return
	}
	for _, r := range served {
		k, ok := r.server.(contract.TimedStateKeeper)
		if !ok {
			continue
		}
		if state, ok := t[timedPlaceOf(r)]; ok && r.key != "" {
			delete(t, timedPlaceOf(r))
			k.MatterContinueTimedState(ctx, state)
		}
	}
}

// shareLockouts has each server of a place in served count in the record of the one
// in from ([contract.LockoutKeeper]); a server that did already goes on as it is. It
// returns the keepers of from that served has no server for and does not serve
// itself.
func shareLockouts(ctx context.Context, from, served []reconciledServer) (left []contract.LockoutKeeper) {
	places := map[timedPlace]contract.LockoutKeeper{}
	serves := map[contract.ClusterServer]bool{}
	for _, r := range served {
		if k, ok := r.server.(contract.LockoutKeeper); ok {
			serves[r.server] = true
			if r.key != "" {
				places[timedPlaceOf(r)] = k
			}
		}
	}
	for _, r := range from {
		k, ok := r.server.(contract.LockoutKeeper)
		if !ok || serves[r.server] {
			continue
		}
		if next, ok := places[timedPlaceOf(r)]; ok {
			next.MatterShareLockoutRecord(ctx, k.MatterLockoutRecord())
		} else {
			left = append(left, k)
		}
	}
	return left
}

// continueTimed gives a state to the server of place at that time: a command that
// outlasted the close of its server left it. None there, the endpoint is gone and
// the state is dropped. Once the bridge stopped it waits with the server, and in
// the node's store, for the next start.
func (b *Bridge) continueTimed(place timedPlace) func(ctx context.Context, state contract.TimedState) {
	return func(ctx context.Context, state contract.TimedState) {
		state.Late = true
		b.mu.RLock()
		served := b.servedTopology
		b.mu.RUnlock()
		if served == nil {
			served, state.Running = b.Topology(), false
		}
		for _, r := range reconciled(served) {
			if k, ok := r.server.(contract.TimedStateKeeper); ok && r.key != "" && timedPlaceOf(r) == place {
				k.MatterContinueTimedState(context.WithoutCancel(ctx), state)
				return
			}
		}
	}
}

// retiredServers takes the retired kept servers of every endpoint of the
// served and the touched topologies (endpoint.Endpoint.TakeRetiredServers).
func retiredServers(served *endpoint.Topology, touched []*endpoint.Topology) []reconciledServer {
	var out []reconciledServer
	for _, topo := range append([]*endpoint.Topology{served}, touched...) {
		if topo == nil {
			continue
		}
		for _, ep := range topo.Endpoints {
			if ep != nil {
				out = append(out, reconcilable(ep.TakeRetiredServers(), ep.ID, ep.SourceKey)...)
			}
		}
	}
	return out
}

// reconcileServer is [Bridge.reconcileQuiescers]' step for one server
// r: closed and cut from the event log when the served topology does not
// carry it (serves false), else started, given the emitter back and, with
// a lifecycle, its endpoint id. It returns the start's or close's error.
func (b *Bridge) reconcileServer(ctx context.Context, r reconciledServer, id uint16, serves bool) []error {
	srv := r.server
	recv, receives := srv.(contract.EventReceiver)
	life, lives := srv.(contract.Lifecycle)
	var errs []error
	if !serves {
		if lives {
			if err := life.MatterClose(ctx); err != nil {
				errs = append(errs, fmt.Errorf("bridge: close the cluster 0x%04X server of endpoint %d: %w", uint32(srv.MatterDescribe().ID), r.endpoint, err))
			}
		}
		if receives {
			recv.SetMatterEventEmitter(nil)
		}
		return errs
	}
	// The emitter and the endpoint first: a server that stores a value
	// when it starts — a sourced BooleanState or OccupancySensing taking
	// its source's reading — emits that change's event.
	b.wiring.noteEventAccess(datatype.EndpointNumber(id), srv)
	if receives {
		recv.SetMatterEventEmitter(b)
		if e, ok := srv.(matterEndpointReceiver); ok && lives {
			e.SetEndpoint(datatype.EndpointNumber(id))
		}
	}
	if lives {
		if err := life.MatterStart(ctx); err != nil {
			errs = append(errs, fmt.Errorf("bridge: start the cluster 0x%04X server of endpoint %d: %w", uint32(srv.MatterDescribe().ID), r.endpoint, err))
		}
	}
	return errs
}

// reconciledServer is one server [Bridge.reconcileQuiescers] keeps in
// line, with the endpoint it is on.
type reconciledServer struct {
	server   contract.ClusterServer
	endpoint datatype.EndpointNumber
	key      string // the endpoint's stable key, "" for none
}

// reconciled lists the servers of topo that implement
// [contract.Lifecycle] or [contract.EventReceiver] and can be told
// apart: a value that can be compared — every pointer server. It judges
// the value, not its type: a server of a comparable type whose interface
// field holds a slice panics as a map key.
func reconciled(topo *endpoint.Topology) []reconciledServer {
	if topo == nil {
		return nil
	}
	var out []reconciledServer
	for _, ep := range topo.Endpoints {
		if ep == nil {
			continue
		}
		out = append(out, reconcilable(endpoint.ClusterServers(ep), ep.ID, ep.SourceKey)...)
	}
	return out
}

// reconcilable lists the servers among servers, on endpoint id with its stable key,
// that [reconciled] lists.
func reconcilable(servers []contract.ClusterServer, id datatype.EndpointNumber, stable endpoint.SourceKey) []reconciledServer {
	var out []reconciledServer
	var key string
	if stable != nil {
		key = stable.String()
	}
	for _, srv := range servers {
		_, lives := srv.(contract.Lifecycle)
		_, receives := srv.(contract.EventReceiver)
		if (lives || receives) && comparableValue(srv) {
			out = append(out, reconciledServer{srv, id, key})
		}
	}
	return out
}

// lifecycles lists the servers of topo that implement
// [contract.Lifecycle] and can be told apart ([reconciled]).
func lifecycles(topo *endpoint.Topology) []contract.Lifecycle {
	var out []contract.Lifecycle
	for _, r := range reconciled(topo) {
		if q, ok := r.server.(contract.Lifecycle); ok {
			out = append(out, q)
		}
	}
	return out
}
