// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	clusterpkg "thingfabric.dev/go-fabric/cluster"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/observe"
)

// wireMeasurementListeners binds every bridged endpoint whose
// Source or Measurement implements [contract.ChangeNotifier] — and then
// every mounted cluster server of the endpoint that does, whether or not
// the source notifies — to the subscription manager's OnAttributeChanged
// hook. On a value push
// from the CCU the notifier fires, the bridge marks every
// (endpoint, cluster, attribute) path in the Reportable set of the
// cluster server's description dirty, and the manager's next tick
// ships a fresh ReportData via [Bridge.reportSubscription]. Without this hop
// the Subscribe pipeline emits only empty heartbeats and a controller keeps the
// values of the initial ReportData.
//
// The path a change takes to the subscriptions follows matter.js's chain:
// the behavior backing filters a committed change and broadcasts it
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:167-172),
// the protocol service turns the property names into attribute ids and
// emits them on the node-wide attrsChanged observable
// (packages/node/src/node/integration/ProtocolService.ts:134-144), and
// a ServerSubscription that has attribute paths attaches itself to
// that observable
// (packages/node/src/node/server/ServerSubscription.ts:752-756), all at
// 2fc8945be. Translated to Go: the cluster server is a struct, not a
// behavior with attached observables, so the source notifies, the bridge
// looks up the reportable paths via [endpoint.ReportablePaths] and hands
// them to the subscription manager (OnAttributeChanged), which finds the
// subscriptions whose paths cover them.
//
// The bridge runs this through [Bridge.rewireMeasurementListeners] on
// every reassemble (topology may add or remove bridged endpoints) and
// whenever a fresh subscription manager is attached. It calls the host's
// notifiers, so the caller holds no bridge lock; it returns the wiring,
// with the unsubscribe closures of what it registered.
func (b *Bridge) wireMeasurementListeners(mgr *subscription.Manager, topology *endpointpkg.Topology) *listenerSet {
	set := &listenerSet{kept: b.takeParkedEndpoints()}
	b.wireRootNotifiers(set, mgr, topology)
	var (
		examined, notifierOK, withPaths int
		sourceSeen, measurementSeen     int
	)
	for _, ep := range topology.Endpoints {
		if ep == nil || ep.IsRoot() || ep.IsAggregator() {
			continue
		}
		examined++
		if ep.Source != nil {
			sourceSeen++
		}
		if ep.Measurement != nil {
			measurementSeen++
		}
		// Custom-DP-backed endpoints (Source set, e.g. Switch wrapping
		// generic.Switch via custom/switch) carry their notifier on
		// the Source. Measurement-only endpoints (TempSensor /
		// HumiditySensor / Contact / …) carry it on Measurement. Try
		// Source first because custom DPs subsume the measurement
		// surface (e.g. a HmIP-PSM Switch also has POWER / ENERGY
		// sub-sensors attached) and the bridge prefers the richer
		// notifier when both are present.
		var notifier contract.ChangeNotifier
		var ok bool
		if ep.Source != nil {
			notifier, ok = ep.Source.(contract.ChangeNotifier)
		}
		if !ok && ep.Measurement != nil {
			notifier, ok = ep.Measurement.(contract.ChangeNotifier)
		}
		paths := endpointpkg.ReportablePaths(ep)
		if len(paths) == 0 {
			continue
		}
		primaryCluster := datatype.ClusterID(0)
		if ok {
			notifierOK++
			// Narrow the dirty-mark set to the paths that BELONG to the
			// firing source's own cluster. The notifier reports "my value
			// changed" — it does not say "every cluster on this endpoint
			// changed". Marking the full reportable-path set dirty makes
			// every STATE flip emit a 5-attribute report (OnOff +
			// Identify.IdentifyTime + Descriptor.PartsList +
			// BridgedDeviceBasicInformation.{Reachable,NodeLabel}) where
			// only OnOff actually moved. matter.js ships one attribute report
			// per real cluster-attribute change; mirror that.
			if pathSet := filterPathsByNotifierCluster(notifier, paths); len(pathSet) > 0 {
				withPaths++
				b.wireMeasurementNotifier(set, mgr, ep, notifier, pathSet)
			}
			if srv, isSrv := notifier.(contract.ClusterServer); isSrv {
				primaryCluster = srv.MatterDescribe().ID
			}
		}

		// Then every mounted cluster server that notifies its own changes
		// — whether or not the source notifies: matter.js reports a
		// change of any behavior's state through that behavior's own
		// Datasource (packages/node/src/behavior/state/managed/
		// Datasource.ts:1494-1534 at 2fc8945be, onChange then the $Changed
		// events), so a server need not be relayed by its source to be heard.
		// A metering switch hosts sub-cluster servers (ElectricalPower /
		// ElectricalEnergy) backed by sibling meter-channel sensors in
		// addition to its primary OnOff; a device-layer device mounts
		// host servers that forward their port's notifier. Each is wired
		// to its own cluster's reportable paths. A server that is the
		// source's notifier itself, or serves the source's own cluster, is
		// subscribed once, above.
		for _, srv := range endpointpkg.ClusterServers(ep) {
			if srv == nil || srv.MatterDescribe().ID == primaryCluster {
				continue
			}
			subNotifier, isNotifier := srv.(contract.ChangeNotifier)
			if !isNotifier || (ok && sameValue(subNotifier, notifier)) {
				continue
			}
			subPaths := filterPathsByNotifierCluster(subNotifier, paths)
			if len(subPaths) == 0 {
				continue
			}
			withPaths++
			b.wireMeasurementNotifier(set, mgr, ep, subNotifier, subPaths)
		}
	}
	// The servers' own change notifiers last: each settles its changes
	// against the memory of the change notifications wired above
	// ([listenerSet.settlerFor]), which is complete by now.
	b.wireAttributeNotifiers(set, mgr, topology)
	if b.logger != nil {
		b.logger.Info("matter.bridge.measurement_listeners_wired",
			slog.Int("examined", examined),
			slog.Int("measurement_seen", measurementSeen),
			slog.Int("notifier_ok", notifierOK),
			slog.Int("with_paths", withPaths),
			slog.Int("registered", len(set.unsubs)+set.toldCount()))
	}
	// The throttles of quiet paths this wiring did not take up belong to
	// paths it no longer serves; the ones it took up are parked when it is
	// torn down, after every notifier that feeds them was detached, and so
	// are the last values of its endpoints.
	b.dropParkedQuietPaths()
	for _, w := range set.order {
		for _, qp := range w.quiet {
			set.unsubs = append(set.unsubs, func() { b.parkQuietPath(qp) })
		}
	}
	set.unsubs = append(set.unsubs, func() { b.parkEndpoints(set) })
	// Every listener is registered now: what changed since the last wiring
	// told of it is found by its value.
	b.tellMissedChanges(mgr, set)
	return set
}

// parkEndpoints hands what set knows of its endpoints to the next wiring, once
// its change notifiers' listeners are off: a notification that still reaches one
// of them is left to that wiring.
func (b *Bridge) parkEndpoints(set *listenerSet) {
	for _, w := range set.order {
		w.values.park()
		w.energy.park()
	}
	b.wiring.parkedMu.Lock()
	b.wiring.parkedEndpoints = set.endpoints
	b.wiring.parkedMu.Unlock()
}

// takeParkedEndpoints returns, and forgets, what the last wiring knew of its
// endpoints.
func (b *Bridge) takeParkedEndpoints() map[datatype.EndpointNumber]*wiredEndpoint {
	b.wiring.parkedMu.Lock()
	defer b.wiring.parkedMu.Unlock()
	kept := b.wiring.parkedEndpoints
	b.wiring.parkedEndpoints = nil
	return kept
}

// tellMissedChanges compares the values of every endpoint set wired with the
// last ones told of, and tells each that moved as its notification would have
// done: between the last wiring's teardown and this one's registration nobody
// listened. Called with every listener registered, so a change is either found
// here or heard by one of them, and one that both see is told once.
//
// A change found here has no request behind it: it is told under the run's
// values, not the reassembly's caller's.
func (b *Bridge) tellMissedChanges(mgr *subscription.Manager, set *listenerSet) {
	set.kept = nil
	ctx := b.runValues()
	for _, w := range set.order {
		w.before = nil
		// What a server tells itself is its word, not the comparison's.
		moved := slices.DeleteFunc(w.values.moved(), func(p im.ConcreteAttributePath) bool {
			t := w.told[p.Cluster]
			return t != nil && t.mem.coversPath(p)
		})
		for cluster, t := range w.told {
			if !t.fresh {
				continue // it listened all the time
			}
			named := t.mem.moved()
			moved = append(moved, named...)
			if len(named) > 0 {
				b.tellAttributeHook(ctx, w.ep.ID, cluster, contract.Change{Attributes: attributesOf(named), Origin: contract.OriginUnknown})
			}
		}
		b.tellMoved(ctx, mgr, w.ep, moved, slices.Collect(maps.Values(w.quiet)))
		w.energy.check(ctx)
	}
}

// attributesOf are the attribute ids of paths of one cluster, ascending.
func attributesOf(paths []im.ConcreteAttributePath) []datatype.AttributeID {
	ids := make([]datatype.AttributeID, len(paths))
	for i, p := range paths {
		ids[i] = p.Attribute
	}
	slices.Sort(ids)
	return ids
}

// tellMoved reports the values of ep that moved, as one commit: each of their
// clusters advances its DataVersion once and marks its paths, and the quieter
// paths are looked at with them.
func (b *Bridge) tellMoved(ctx context.Context, mgr *subscription.Manager, ep *endpointpkg.Endpoint, moved []im.ConcreteAttributePath, quiet []*quietPath) {
	var advanced versionAdvances
	for len(moved) > 0 {
		cluster := moved[0].Cluster
		var paths, rest []im.ConcreteAttributePath
		for _, p := range moved {
			if p.Cluster == cluster {
				paths = append(paths, p)
			} else {
				rest = append(rest, p)
			}
		}
		if b.markChanged(ctx, mgr, ep, cluster, paths, changeAdvances) {
			advanced.note(cluster)
		}
		moved = rest
	}
	for _, qp := range quiet {
		// A change made while a command runs against the cluster, or while
		// a controller's write is applied to the endpoint, is looked at
		// when that ends: the throttle is told once the version moved, so
		// no report carries the value under the version before it.
		if !b.wiring.invokeCommits.holdQuiet(qp) && !b.wiring.writeHolds.holdQuiet(ep.ID, qp) {
			qp.check(ctx, &advanced)
		}
	}
}

// listenerSet collects the unsubscribe closures of one wiring of the
// host's notifiers, and what the wiring knows of each endpoint.
type listenerSet struct {
	unsubs []func()
	// endpoints holds what the wiring keeps per endpoint, order the same in
	// the order the endpoints were wired.
	endpoints map[datatype.EndpointNumber]*wiredEndpoint
	order     []*wiredEndpoint
	// kept is what the wiring before this one parked; an endpoint that
	// serves the same instance goes on from it ([listenerSet.endpointOf]).
	kept map[datatype.EndpointNumber]*wiredEndpoint
}

// wiredEndpoint is what one wiring knows of one endpoint: what was told of its
// values so far. It is what a change is judged against, and what the next wiring
// finds a change by that no listener heard: the bridge has none between the
// last wiring's teardown and its own registrations.
type wiredEndpoint struct {
	ep *endpointpkg.Endpoint
	// values are the last values of the paths a [contract.ChangeNotifier]
	// covers: the notifiers of one wiring that cover a path share it.
	values *valueMemory
	// told holds, per cluster, the listener of a server that says itself what
	// it changed.
	told map[datatype.ClusterID]*toldListener
	// quiet holds the throttle of each quieter path ([listenerSet.quietPathFor]).
	quiet map[im.ConcreteAttributePath]*quietPath
	// energy is the endpoint's cumulative energy, nil without an event for it.
	energy *electricalEnergyEvents
	// before is what the last wiring knew of the same instance, nil without
	// one; it is let go once the wiring is complete.
	before *wiredEndpoint
}

// endpointOf returns the set's record of ep, made on first use.
func (l *listenerSet) endpointOf(ep *endpointpkg.Endpoint) *wiredEndpoint {
	if w, ok := l.endpoints[ep.ID]; ok {
		return w
	}
	w := &wiredEndpoint{ep: ep}
	// A new instance behind the number is announced whole
	// ([Bridge.announceNewEndpoints]): the old one's values say nothing of it.
	if before := l.kept[ep.ID]; before != nil && ep.SameInstance(before.ep) {
		w.before = before
	}
	if l.endpoints == nil {
		l.endpoints = make(map[datatype.EndpointNumber]*wiredEndpoint)
	}
	l.endpoints[ep.ID] = w
	l.order = append(l.order, w)
	return w
}

// valuesOf returns the memory the endpoint's change notifications are judged
// against, with paths covered.
func (w *wiredEndpoint) valuesOf(paths []im.ConcreteAttributePath) *valueMemory {
	if w.values == nil {
		w.values = newValueMemory(w.ep)
		if w.before != nil {
			w.values.goOnFrom(w.before.values)
		}
	}
	w.values.cover(paths)
	return w.values
}

// toldListener is the bridge's listener of a server that says itself what it
// changed ([contract.AttributeChangeNotifier], or a server that keeps its
// DataVersion). Its word counts, a value that went back included, so nothing is
// judged against a last value while it listens. It stays registered as long as
// the same server serves the same endpoint instance: a reassembly only points it
// at the new topology, and no change of that server goes unheard.
//
// Where the server is replaced, or the bridge was stopped, there is a time
// without a listener; the next one finds what changed in it by the values told
// last ([Bridge.tellMissedChanges]).
type toldListener struct {
	cluster datatype.ClusterID
	// srv is the server listened to; only a wiring looks at it.
	srv contract.ClusterServer
	// target is where a change goes now.
	target atomic.Pointer[toldTarget]
	// mem holds the values told last. It is the listener's own, not shared with
	// the endpoint's other servers, because a server is read under its lock.
	mem *valueMemory
	// unsubs are nil once the listener is detached; the wirings, which run one
	// after the other, and the teardown of the last one touch them under mu.
	mu     sync.Mutex
	unsubs []func()
	// owner is the wiring that detaches it: the one that registered it, or the
	// last that took it over.
	owner *listenerSet
	// fresh is a listener its owner registered; only a wiring looks at it.
	fresh bool
}

// toldTarget is what a wiring points a [toldListener] at; a detached listener has
// none, and a change that still reaches it is left to the next wiring.
type toldTarget struct {
	mgr *subscription.Manager
	ep  *endpointpkg.Endpoint
	// settle is [listenerSet.settlerFor]'s, nil without.
	settle func([]datatype.AttributeID) bool
}

// toldBy points the listener of srv at target: the one the last wiring
// registered with the same server for the same manager, or a new one, for which
// register subscribes.
func (l *listenerSet) toldBy(defs *spec.Definitions, srv contract.ClusterServer, target *toldTarget, register func(*toldListener) []func()) {
	desc, w := srv.MatterDescribe(), l.endpointOf(target.ep)
	if w.told == nil {
		w.told = make(map[datatype.ClusterID]*toldListener)
	}
	var last *toldListener
	if w.before != nil {
		last = w.before.told[desc.ID]
	}
	if last != nil && last.keepFor(l, srv, target) {
		w.told[desc.ID] = last
		return
	}
	t := &toldListener{cluster: desc.ID, srv: srv, mem: newValueMemory(w.ep), owner: l, fresh: true}
	if last != nil {
		last.detach(last.owner)
		t.mem.goOnFrom(last.mem)
	}
	// An attribute that is never reported on change is not covered: a counter
	// or a clock moves without a word, and no subscriber waits for it.
	paths := make([]im.ConcreteAttributePath, 0, len(desc.Reportable))
	for _, attr := range desc.Reportable {
		if !changesOmitted(defs, desc.ID, attr) {
			paths = append(paths, attributeOf(w.ep.ID, desc.ID, attr))
		}
	}
	t.mem.cover(paths)
	t.target.Store(target)
	unsubs := register(t)
	t.mu.Lock()
	t.unsubs = unsubs
	t.mu.Unlock()
	w.told[desc.ID] = t
}

// keepFor points a listener that is still registered at target, for owner, and
// reports true, when srv is its server and target names its manager.
func (t *toldListener) keepFor(owner *listenerSet, srv contract.ClusterServer, target *toldTarget) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unsubs == nil || t.target.Load().mgr != target.mgr || !sameValue(toldThrough(t.srv), toldThrough(srv)) {
		return false
	}
	t.srv = srv
	t.mem.attach(target.ep)
	t.target.Store(target)
	t.owner, t.fresh = owner, false
	return true
}

// toldThrough is what srv's changes are told through: srv itself, but for the
// ScenesManagement server, which is built anew for every assembly over the scene
// table the endpoint keeps, and listened to there.
func toldThrough(srv contract.ClusterServer) any {
	if s, ok := srv.(*mattercore.ScenesManagement); ok {
		return s.State()
	}
	return srv
}

// told takes the values of attrs, which the server says it changed, and returns
// where the change goes; nil for a detached listener. The values are read before
// the caller advances and marks: the mark then covers whatever the memory holds,
// and a change it does not hold is one the next wiring finds.
func (t *toldListener) told(attrs []datatype.AttributeID) *toldTarget {
	target := t.target.Load()
	if target != nil {
		t.mem.refresh(attributePaths(target.ep.ID, t.cluster, attrs)...)
	}
	return target
}

// detach ends the listener, if owner still has it; further calls do nothing.
func (t *toldListener) detach(owner *listenerSet) {
	t.mu.Lock()
	if t.owner != owner {
		t.mu.Unlock()
		return
	}
	unsubs := t.unsubs
	t.unsubs = nil
	t.mu.Unlock()
	runUnsubscribers(unsubs)
	t.target.Store(nil)
	t.mem.park()
}

// toldCount counts the set's listeners of servers that tell their own changes.
func (l *listenerSet) toldCount() int {
	n := 0
	for _, w := range l.order {
		n += len(w.told)
	}
	return n
}

// detachTold ends the listeners of the set's servers that tell their own
// changes, but those a later wiring took over. A nil set has none.
func (l *listenerSet) detachTold() {
	if l == nil {
		return
	}
	for _, w := range l.order {
		l.detachToldOf(w)
	}
}

func (l *listenerSet) detachToldOf(w *wiredEndpoint) {
	for _, t := range w.told {
		t.detach(l)
	}
}

// detachToldNotIn is [listenerSet.detachTold] for the endpoints next does not
// serve, by number or by instance: none of their servers' listeners is taken
// over, and a server that serves another endpoint now is not listened to twice.
func (l *listenerSet) detachToldNotIn(next *endpointpkg.Topology) {
	if l == nil {
		return
	}
	served := make(map[datatype.EndpointNumber]*endpointpkg.Endpoint, len(next.Endpoints))
	for _, ep := range next.Endpoints {
		if ep != nil {
			served[ep.ID] = ep
		}
	}
	for _, w := range l.order {
		if ep := served[w.ep.ID]; ep == nil || !ep.SameInstance(w.ep) {
			l.detachToldOf(w)
		}
	}
}

// changesOmitted reports whether the attribute's definition rules out a report
// of its change (quality "C").
func changesOmitted(defs *spec.Definitions, clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	def := defs.Cluster(clusterID)
	if def == nil {
		return false
	}
	a := def.Attribute(attrID)
	return a != nil && a.Quality.ChangesOmitted
}

// add keeps unsub; a notifier that returns none has nothing to detach.
func (l *listenerSet) add(unsub func()) {
	if unsub == nil {
		unsub = func() {}
	}
	l.unsubs = append(l.unsubs, unsub)
}

// rewireMeasurementListeners detaches the listeners of the last wiring
// and registers the bridge with the notifiers of the current topology,
// for the current subscription manager. A listener of a server that tells its own
// changes stays on a server the topology serves as before ([toldListener]); what
// any other source changed while it had no listener is found by its values once
// it has one again ([Bridge.tellMissedChanges]). Every call into the host — the
// stale unsubscribers and the registrations — runs with no bridge lock
// held: a notifier may call the callback back while it registers, and an
// unsubscribe may wait for a callback in flight, and the callback
// re-enters the bridge ([Bridge.EmitEvent] reads the manager under b.mu).
// Before, both ran under b.mu held for writing and such a notifier
// stopped the bridge. The wiring's own lock guards the list and the
// generation only — taken under b.mu where the wiring starts, so the
// manager it records is the one b.mu held: a wiring a later one overtook
// while it registered is detached again instead of installed, so the last
// one wins. It returns the generation it wired under.
//
// Wirings run one after the other ([changeWiring.takeTurn]): one that starts while
// another registers waits for it and then detaches what it installed, so
// it takes up the quieter paths that wiring parks, with the changes their
// throttles hold back, and the host's notifiers never hold the listeners
// of two wirings. Before, two wirings at once left the later one with
// fresh throttles while the earlier one, overtaken, parked its paths
// where nothing took them up. A host's notifier does not re-wire from inside its
// registration or its unsubscribe closure: the second wiring would wait for the
// first on the same goroutine (contract.ChangeNotifier).
func (b *Bridge) rewireMeasurementListeners() (generation uint64) {
	defer b.wiring.takeTurn()()
	b.mu.Lock()
	mgr, topology := b.subManager, b.topology
	stale, last, generation := b.wiring.beginWiring(mgr)
	b.mu.Unlock()
	runUnsubscribers(stale)
	// What no wiring took over goes: a server that left the topology, or all of
	// them without a topology or a manager to tell.
	defer last.detachTold()
	if mgr == nil || topology == nil {
		return generation
	}
	last.detachToldNotIn(topology)
	set := b.wireMeasurementListeners(mgr, topology)
	if b.wiring.install(generation, set) {
		runUnsubscribers(set.unsubs)
		set.detachTold()
	}
	return generation
}

// detachListenersOfGeneration detaches the value listeners while they are
// still the ones [Bridge.rewireMeasurementListeners] installed under
// generation: a later wiring or detach moved the generation on and owns
// what is installed now.
func (b *Bridge) detachListenersOfGeneration(generation uint64) {
	runUnsubscribers(b.wiring.detachGeneration(generation))
}

// detachHostListeners unregisters the bridge from every host notifier —
// the value listeners and the switch hooks — for [Bridge.Stop]: a
// stopped bridge is not called into. The next Start reassembles and
// wires them again. The unsubscribers run with no bridge lock held.
func (b *Bridge) detachHostListeners() {
	measurements, switches := b.wiring.detachAll()
	runUnsubscribers(measurements)
	runUnsubscribers(switches)
}

// runUnsubscribers calls every closure of unsubs.
func runUnsubscribers(unsubs []func()) {
	for _, unsub := range unsubs {
		if unsub != nil {
			unsub()
		}
	}
}

// wireRootNotifiers subscribes every cluster server of the root and the
// Aggregator that implements [contract.ChangeNotifier] to its own
// reportable attributes.
//
// A server without a DataVersion of its own — a host's measurement server
// (cluster/measurement) on a battery node's root — is wired as a bridged
// endpoint's is ([Bridge.wireMeasurementNotifier]): the attributes that
// moved are reported, under the endpoint-held version the change advanced.
//
// A server that keeps its version ([contract.ClusterDataVersion]) —
// the Groupcast server, whose Membership and counts move with the group
// state — advances it itself, so nothing is advanced twice
// ([endpointpkg.Endpoint.BumpDataVersionOf]); its reportable attributes are
// marked dirty, and so is it with none to mark. A fire while a command
// runs against the cluster does neither: the command advances the version
// once when it ends (invokeCommitTable); a fire while a controller's write
// is applied to the endpoint is held and settled when the write ends
// (writeHoldTable). Mirrors the reactive state
// matter.js keeps for root behaviors. The caller holds no bridge lock.
func (b *Bridge) wireRootNotifiers(set *listenerSet, mgr *subscription.Manager, topology *endpointpkg.Topology) {
	for _, ep := range topology.Endpoints {
		if ep == nil || !ep.IsRoot() && !ep.IsAggregator() {
			continue
		}
		for _, srv := range endpointpkg.ClusterServers(ep) {
			notifier, ok := srv.(contract.ChangeNotifier)
			if !ok {
				continue
			}
			if _, named := srv.(contract.AttributeChangeNotifier); named && !ep.IsRoot() {
				continue // wired by wireAttributeNotifiers
			}
			b.wireRootNotifier(set, mgr, ep, srv.MatterDescribe(), srv, notifier)
		}
	}
}

// wireRootNotifier is [Bridge.wireRootNotifiers] for one server of ep.
func (b *Bridge) wireRootNotifier(set *listenerSet, mgr *subscription.Manager, ep *endpointpkg.Endpoint, desc contract.ClusterDescription, srv contract.ClusterServer, notifier contract.ChangeNotifier) {
	clusterID, attrs := desc.ID, desc.Reportable
	paths := make([]im.ConcreteAttributePath, 0, len(attrs))
	for _, attr := range attrs {
		paths = append(paths, im.ConcreteAttributePath{
			Endpoint: ep.ID, Cluster: clusterID, Attribute: attr,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
	}
	if _, own := srv.(contract.ClusterDataVersion); !own && len(paths) > 0 {
		b.wireMeasurementNotifier(set, mgr, ep, notifier, paths)
		return
	}
	set.toldBy(b.definitions(), srv, &toldTarget{mgr: mgr, ep: ep}, func(t *toldListener) []func() {
		return []func(){notifier.OnMatterValueChanged(func(ctx context.Context) {
			if to := t.told(attrs); to != nil {
				b.markChanged(ctx, to.mgr, to.ep, clusterID, attributePaths(to.ep.ID, clusterID, attrs), changeAdvances)
			}
		})}
	})
}

// wireAttributeNotifiers subscribes every cluster server that
// implements [contract.AttributeChangeNotifier] — the servers that keep
// their own attribute state, such as cluster/opstate and cluster/modebase
// on a bridged endpoint or the OTA Software Update Requestor on the root —
// independently of whether the endpoint's source has a notifier of its
// own. On a bridged endpoint a fire advances the cluster's endpoint-hosted
// DataVersion once, before the named attributes are marked dirty, so the
// report carries the post-change version (matter.js Datasource.ts:1673
// advanceVersion, then its onChange, BehaviorBacking.broadcastChanges, for
// the changed properties only, Datasource.ts:1527, BehaviorBacking.ts:312)
// — but for a change from a controller's write, whose version the
// dispatcher advanced already: one write, one advance.
// A root or aggregator server with a tracker of its own
// (contract.ClusterDataVersion) is a persistent instance whose tracker is
// the DataVersion the dispatcher reports (endpoint/dispatcher.go
// clusterDataVersionFor), so it bumps that itself before it fires and
// nothing is bumped here; one without has the endpoint-held version
// advanced as a bridged endpoint's is ([endpointpkg.Endpoint.BumpDataVersionOf]).
// matter.js reports a state change of every
// behavior on every endpoint the same way, the root's included — the OTA
// requestor's UpdateState is plain behavior state
// (OtaSoftwareUpdateRequestorServer.ts #updateState :1208-1248). A root
// server that is also a [contract.ChangeNotifier] is wired by
// wireRootNotifiers already and is skipped here. A server that is a
// [contract.AttributeReportNotifier] has its attributes marked dirty
// through its report view — a quieter attribute by its throttle, as
// matter.js's ServerBehaviorBacking subscribes a QuietEvent's `quiet`
// observable (ServerBehaviorBacking.ts:256-264 at 2fc8945be) — and the version
// advanced through OnAttributeChange, which tells of every change at once
// ([quieterVersion]); any other server is subscribed through
// OnAttributeChange alone. It takes no lock of b's; the rewire calls it
// without b.mu.
//
// The listener of a server that serves the endpoint on stays registered across
// the wirings ([toldListener]).
func (b *Bridge) wireAttributeNotifiers(set *listenerSet, mgr *subscription.Manager, topology *endpointpkg.Topology) {
	for _, ep := range topology.Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpointpkg.ClusterServers(ep) {
			notifier, ok := srv.(contract.AttributeChangeNotifier)
			if !ok {
				continue
			}
			if _, wired := srv.(contract.ChangeNotifier); wired && ep.IsRoot() {
				continue
			}
			clusterID := srv.MatterDescribe().ID
			r, reports := srv.(contract.AttributeReportNotifier)
			target := &toldTarget{mgr: mgr, ep: ep}
			if reports {
				target.settle = set.settlerFor(ep, clusterID)
			}
			set.toldBy(b.definitions(), srv, target, func(t *toldListener) []func() {
				report := func(advance bool) func(context.Context, contract.Change) {
					return func(ctx context.Context, change contract.Change) {
						observe.LogTo(ctx, b.logger)
						if to := t.told(change.Attributes); to != nil {
							b.reportServerChange(ctx, to.mgr, to.ep, clusterID, change, advance)
						}
					}
				}
				if !reports {
					return []func(){notifier.OnAttributeChange(report(true))}
				}
				// The change listener first: a change told to both views at
				// once advances the version before its report marks it dirty.
				// The report advances nothing ([Bridge.quieterChanged]), and
				// the version advance is the module's and takes nothing from
				// the change's ctx.
				return []func(){
					notifier.OnAttributeChange(func(ctx context.Context, change contract.Change) {
						observe.LogTo(ctx, b.logger)
						if to := t.target.Load(); to != nil {
							b.quieterChanged(to.ep, clusterID, change, to.settle)
						}
					}),
					r.OnAttributeReport(report(false)),
				}
			})
		}
	}
}

// reportServerChange marks the attributes of a server's change dirty,
// advancing the cluster's DataVersion before when advance holds, and tells
// the host's hook. A command running against the cluster advances the
// version once when it ends (invokeCommitTable): its servers' changes are
// held there. A controller's write is one commit with one advance, the
// dispatcher's (endpoint/dispatcher.go WriteAuthorized), so the change the
// write itself reports does not advance it again (matter.js
// Datasource.ts:1662-1673 at 2fc8945be, advanceVersion once per commit),
// and a change with another origin made while a write to the endpoint is
// applied is held and settled against the write's record when it ends
// ([Bridge.markChanged]).
//
// ctx is the change's, as the server's notify seam handed it (its
// cancellation stripped there): it reaches the host's hook, and the
// reports link to it ([Bridge.mark]). The hold, the advance and the marks are decided by the change's
// origin and the bridge's tables, never by a value of ctx, and run to
// their end whatever becomes of it; the report itself goes out under the
// subscription's run context.
func (b *Bridge) reportServerChange(ctx context.Context, mgr *subscription.Manager, ep *endpointpkg.Endpoint, clusterID datatype.ClusterID, change contract.Change, advance bool) {
	attrIDs := change.Attributes
	if len(attrIDs) == 0 {
		return
	}
	by := changeAdvances
	switch {
	case change.Origin == contract.OriginControllerWrite:
		by = changeWritten
	case !advance:
		by = changeAdvanced
	}
	b.markChanged(ctx, mgr, ep, clusterID, attributePaths(ep.ID, clusterID, attrIDs), by)
	b.tellAttributeHook(ctx, ep.ID, clusterID, change)
}

// tellAttributeHook tells the host's hook of a change of cluster on endpoint.
func (b *Bridge) tellAttributeHook(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change) {
	if hook := b.onAttributeChange.Load(); hook != nil {
		change.Values = nil // the hook hears names ([Bridge.SetOnAttributeChange])
		(*hook)(b.hookContext(ctx), endpoint, cluster, change)
	}
}

// attributePaths are the concrete paths of attrs of cluster on endpoint.
func attributePaths(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attrs []datatype.AttributeID) []im.ConcreteAttributePath {
	paths := make([]im.ConcreteAttributePath, len(attrs))
	for i, attr := range attrs {
		paths[i] = attributeOf(endpoint, cluster, attr)
	}
	return paths
}

// changeKind says what a change of a cluster's attributes still owes its
// DataVersion.
type changeKind uint8

const (
	// changeAdvances is a change nothing advanced the version for yet.
	changeAdvances changeKind = iota
	// changeAdvanced is a server's report view of a change whose advance came
	// or comes by another way ([Bridge.quieterChanged]): it marks only.
	changeAdvanced
	// changeWritten is a controller's write's own change: the dispatcher
	// advances it.
	changeWritten
)

// markChanged is the one way a change of paths, attributes of cluster on ep,
// reaches the subscriptions: the version advances once, then the paths are
// marked dirty, so no report carries the change under the version before it.
// It returns whether it advanced the version now.
//
// A change made while a command runs against the cluster is the command's: its
// end advances and marks ([invokeCommitTable]). One made while a controller's
// write to the endpoint is applied is settled against the write's record when
// the write ends ([writeHoldTable]), so a change the host made from inside the
// write is not advanced and reported beside the write's commit; a mark alone waits
// the same way, or a report built meanwhile would carry the change with the
// version from before the write's commit — a generated server on the root advances
// its version only at the write's own store, after its Sink's Set reported the
// sibling. The write's own change is not the command's and waits for the write's
// end too: matter.js advances the version before the commit's changes are handed
// on (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673, :1527 at
// 2fc8945be).
//
// ctx is the change's, which the reports link to ([Bridge.mark]); the marks of a
// held change link to the command or the write that settles it. Nothing else is
// read of it: the hold, the advance and the marks run to their end whatever
// becomes of it.
func (b *Bridge) markChanged(ctx context.Context, mgr *subscription.Manager, ep *endpointpkg.Endpoint, cluster datatype.ClusterID, paths []im.ConcreteAttributePath, kind changeKind) (advanced bool) {
	attrs := make([]datatype.AttributeID, len(paths))
	for i, p := range paths {
		attrs[i] = p.Attribute
	}
	if kind != changeWritten {
		if len(attrs) == 0 {
			if b.wiring.invokeCommits.advanceAtEnd(ep.ID, cluster) {
				return false
			}
		} else if b.wiring.invokeCommits.hold(ep.ID, cluster, attrs) {
			return false
		}
	}
	if len(paths) > 0 {
		if kind == changeAdvances {
			if len(b.wiring.writeHolds.holdPaths(ep, mgr, paths)) == 0 {
				return false
			}
		} else if b.wiring.writeHolds.holdMarks(ep, mgr, cluster, attrs) {
			return false
		}
	}
	if kind == changeAdvances {
		ep.BumpDataVersionOf(cluster)
	}
	b.mark(ctx, mgr, paths)
	return kind == changeAdvances
}

// mark marks paths dirty for one change or commit made under ctx. With a tracer
// attached the next report of each subscription it marks links to ctx
// ([subscription.Report.Links]).
func (b *Bridge) mark(ctx context.Context, mgr *subscription.Manager, paths []im.ConcreteAttributePath) {
	if b.obs.tracer.Load() != nil {
		mgr.OnAttributesChangedLinked(ctx, paths)
		return
	}
	for _, p := range paths {
		mgr.OnAttributeChanged(p)
	}
}

// quieterChanged advances the DataVersion of a cluster whose server
// reports a quieter attribute later than it changes it
// ([contract.AttributeReportNotifier]) when the change happens, not when
// its report goes out: one advance per change, for a quieter and a plain
// attribute changed together too, and none at the throttle's report.
// matter.js advances the version at the commit that changed a value, a
// quieter property's included
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be), and at a quiet emit only for a dynamic property
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-262
// at 2fc8945be calls advanceVersionFor, Datasource.ts:845-854) — of the reporting
// servers here, LevelControl's and ColorControl's remainingTime
// (LevelControlServer.ts:932-948, ColorControlServer.ts:2128-2145), which
// those servers report with their change. A change made while a command
// runs against the cluster is the command's commit's: the commit advances
// the version when it ends, whether or not the change's report went out
// inside it, and the report waits for the throttle. A controller's write advanced
// it already.
//
// A change a notification of the endpoint's source, or of a server that
// forwards its port's, saw already advanced the version there; settle
// ([listenerSet.settlerFor]) tells it, and remembers a change it did not
// see, so that notification does not advance or report it again — one
// change of a value, one advance (Datasource.ts:1672-1673 at 2fc8945be).
func (b *Bridge) quieterChanged(ep *endpointpkg.Endpoint, clusterID datatype.ClusterID, change contract.Change, settle func([]datatype.AttributeID) bool) {
	if len(change.Attributes) == 0 || change.Origin == contract.OriginControllerWrite {
		return
	}
	if b.wiring.invokeCommits.advanceAtEnd(ep.ID, clusterID) {
		return
	}
	if settle != nil && !settle(change.Attributes) {
		return
	}
	// A controller's write being applied to the endpoint settles the
	// advance when it ends (writeHoldTable); the report waits for the
	// throttle as before.
	if b.wiring.writeHolds.holdAdvance(ep, clusterID, change.Attributes) {
		return
	}
	ep.BumpDataVersionOf(clusterID)
}

// settlerFor returns how a server's own change of attributes of cluster
// on ep is settled against the memory of the change notifications the
// wiring covers its paths with ([listenerSet.quietPathFor],
// [wiredEndpoint.valuesOf]): the memory takes the current value of
// each named path it holds, and the answer is whether the change is new
// to it — a path it holds moved since its last reading, or a path it does
// not hold. A false answer means a notification read every named value
// already and advanced the version for it. nil when the wiring covers no
// path of the cluster. Called after the notifications are wired: the
// memory it reads is complete and no longer grows.
func (l *listenerSet) settlerFor(ep *endpointpkg.Endpoint, cluster datatype.ClusterID) func([]datatype.AttributeID) bool {
	w := l.endpointOf(ep)
	mem := w.values
	quiet := map[datatype.AttributeID]*valueMemory{}
	for p, qp := range w.quiet {
		if p.Cluster == cluster {
			quiet[p.Attribute] = qp.values
		}
	}
	if len(quiet) == 0 && (mem == nil || !mem.covers(cluster)) {
		return nil
	}
	return func(attrs []datatype.AttributeID) bool {
		moved := false
		for _, attr := range attrs {
			held := quiet[attr]
			if held == nil {
				held = mem
			}
			if held == nil || held.settle(attributeOf(ep.ID, cluster, attr)) {
				moved = true
			}
		}
		return moved
	}
}

// holdQuiet leaves qp to the end of the open commit of its cluster and reports
// true; false when no commit is open.
func (t *invokeCommitTable) holdQuiet(qp *quietPath) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.open[invokedCluster{qp.path.Endpoint, qp.path.Cluster}]
	if ok && !slices.Contains(c.quiet, qp) {
		c.quiet = append(c.quiet, qp)
	}
	return ok
}

// advanceAtEnd records in the open commit of (endpoint, cluster) that it
// advances the version when it ends, marking nothing dirty for it, and
// reports true; false when no commit is open.
func (t *invokeCommitTable) advanceAtEnd(endpoint datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.open[invokedCluster{endpoint, cluster}]
	if ok {
		c.advance = true
	}
	return ok
}

// wireMeasurementNotifier subscribes notifier to pathSet: on each fire it
// advances the touched clusters' endpoint-hosted DataVersion BEFORE dirty-
// marking (so the shipped report carries the post-change version and a
// controller's DataVersionFilter misses on the next read — mirrors matter.js
// Datasource.ts:1672-1673 at 2fc8945be, where a commit advances the version in
// its first phase, ahead of the change notifications of postCommit,
// :1494-1534), then marks every path dirty on the Subscribe manager. The
// unsubscribe is tracked so a reassemble tears every listener down.
//
// A path whose attribute has the quieter quality ("Q" in its definition)
// is reported through its throttle instead ([quietPath]): its change
// advances the cluster's version at once, with the direct paths' changes
// of the same notification as one commit, and only the dirty-marking waits
// for the throttle. matter.js advances the version at the commit that
// changed a value, a quieter property's included
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// 2fc8945be, #noteIfChanged :1692-1709), and broadcasts a quieter property
// only when its QuietEvent emits
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:256-265),
// whose advanceVersionFor adds an advance for a dynamic property alone
// (Datasource.ts:845-854).
func (b *Bridge) wireMeasurementNotifier(set *listenerSet, mgr *subscription.Manager, ep *endpointpkg.Endpoint, notifier contract.ChangeNotifier, pathSet []im.ConcreteAttributePath) {
	epID := ep.ID
	wired := set.endpointOf(ep)
	energy := wired.energyOf(b, notifier)
	var quiet []*quietPath
	direct := make([]im.ConcreteAttributePath, 0, len(pathSet))
	for _, p := range pathSet {
		if quieterAttribute(b.definitions(), p.Cluster, p.Attribute) {
			quiet = append(quiet, set.quietPathFor(b, mgr, ep, p))
			continue
		}
		direct = append(direct, p)
	}
	values := wired.valuesOf(direct)
	// The notification's ctx reaches the event the energy check emits and
	// the throttles of the quieter paths; the bump and the marks take
	// nothing from it.
	set.add(notifier.OnMatterValueChanged(func(ctx context.Context) {
		defer energy.check(ctx)
		// Only the attributes whose value moved are reported, and only
		// their clusters' DataVersions advance: matter.js Datasource
		// compares the new state with the old one and broadcasts the
		// changed properties alone (Datasource.ts:1692-1697, :1527,
		// BehaviorBacking.ts:312 broadcastChanges). A source that notifies once
		// per change of any of its values otherwise reported every attribute
		// each time — FanMode on every SpeedSetting step (TC-FAN-3.2).
		changed := values.changed(direct)
		if b.logger != nil {
			b.logger.Debug("matter.bridge.measurement.notify",
				slog.Int("endpoint", int(epID)),
				slog.Int("paths", len(pathSet)),
				slog.Int("changed", len(changed)))
		}
		b.tellMoved(ctx, mgr, ep, changed, quiet)
	}))
}

// quieterAttribute reports whether the attribute's definition gives it the
// quieter quality ("Q", matter.js effectiveQuality.quieter); a cluster no
// definition is registered for has none.
func quieterAttribute(defs *spec.Definitions, clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	def := defs.Cluster(clusterID)
	if def == nil {
		return false
	}
	a := def.Attribute(attrID)
	return a != nil && a.Quality.Quieter
}

// powerSourceBatteryQuietInterval is the throttle interval matter.js gives
// PowerSource's BatPercentRemaining, BatTimeRemaining and
// BatTimeToFullCharge, where every other quieter attribute has a second
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:25-34 at
// 2fc8945be, minimumEmitInterval = Seconds(10)).
const powerSourceBatteryQuietInterval = 10 * time.Second

// quietIntervalOf is the throttle interval of a quieter attribute:
// [powerSourceBatteryQuietInterval] for PowerSource's three battery
// estimates, [clusterpkg.QuietMinimumInterval] for every other.
func quietIntervalOf(clusterID datatype.ClusterID, attrID datatype.AttributeID) time.Duration {
	if clusterID == psdef.ClusterID {
		switch attrID {
		case psdef.AttrBatPercentRemaining, psdef.AttrBatTimeRemaining, psdef.AttrBatTimeToFullCharge:
			return powerSourceBatteryQuietInterval
		}
	}
	return clusterpkg.QuietMinimumInterval
}

// quietPath reports one measurement-projected path of quality Q through a
// [clusterpkg.Quieter]: a change of its value advances the cluster's
// DataVersion and goes to the throttle, and the throttle's report marks the
// path dirty. One quietPath serves the path for every notifier that covers it
// in one wiring ([listenerSet.quietPathFor]) — an endpoint's source and the
// cluster server that forwards its notifier both do — so a change is
// told to the throttle once.
//
// It outlives a wiring that serves the path again: the wiring's teardown
// parks it ([Bridge.parkQuietPath]) and the next wiring takes it up with
// its last value, its throttle's last report and a report the throttle
// holds back, so a re-wiring neither drops a held change nor restarts the
// interval. A re-wiring of the same instance keeps the endpoint's cluster
// version, and the throttle is kept with it. A new instance behind the
// path (not [endpointpkg.Endpoint.SameInstance] with the endpoint the
// path was parked from) does not take it up: the parked one is stopped,
// with a change it held back, and the path starts a new throttle.
//
// Mirrors matter.js: the quieter throttle belongs to the Endpoint object.
// QuietEvent owns its QuietObservable (packages/node/src/behavior/Events.ts:274-306),
// whose last-emit time and deferred payload are its fields
// (packages/general/src/util/Observable.ts:1061-1063); a new Endpoint builds
// new Behaviors, backings and event emitters
// (packages/node/src/endpoint/Endpoint.ts:631,
// packages/node/src/endpoint/properties/Behaviors.ts:55-57, :777-803), so its
// first quieter change is emitted at once (Observable.ts:1238-1246) and a
// change the old instance held back is dropped with it (Observable.ts:1276-1280,
// Behaviors.ts:486-489) — at 2fc8945be.
//
// Parked, it reads nothing and reports nothing: a notification that still reaches it
// is left to the next wiring, which compares the value with the last one
// once it listens ([Bridge.tellMissedChanges]), and a report
// its throttle sends is owed to that wiring.
type quietPath struct {
	b    *Bridge
	path im.ConcreteAttributePath
	q    *clusterpkg.Quieter
	// values is the path's last value; its endpoint is nil while parked. Its
	// lock orders the readings and the throttle's calls.
	values *valueMemory
	// parkedFrom is the endpoint the path served when it was parked; guarded
	// by values.mu.
	parkedFrom *endpointpkg.Endpoint
	// sinkMu guards mgr and owed; taken under values.mu, or alone by the
	// throttle's report.
	sinkMu sync.Mutex
	mgr    *subscription.Manager // nil while parked
	owed   bool                  // the throttle reported while parked
}

// quietPathFor returns the set's quietPath of p: the one a torn-down
// wiring parked for p, taken up with its last value, or a new one, reading
// its first value. It is compared with the value now once every listener is
// registered ([Bridge.tellMissedChanges]).
func (l *listenerSet) quietPathFor(b *Bridge, mgr *subscription.Manager, ep *endpointpkg.Endpoint, p im.ConcreteAttributePath) *quietPath {
	w := l.endpointOf(ep)
	if qp, ok := w.quiet[p]; ok {
		return qp
	}
	qp := b.reclaimQuietPath(p)
	if qp != nil && !qp.servesInstanceOf(ep) {
		// A new instance behind the path: the old one's throttle goes,
		// with what it held back.
		qp.q.Stop()
		qp = nil
	}
	if qp == nil {
		qp = &quietPath{b: b, path: p, values: newValueMemory(nil)}
		qp.q = &clusterpkg.Quieter{
			Clock:    b.clk(),
			Interval: quietIntervalOf(p.Cluster, p.Attribute),
			Report:   qp.reported,
		}
	}
	qp.attach(ep, mgr)
	if w.quiet == nil {
		w.quiet = make(map[im.ConcreteAttributePath]*quietPath)
	}
	w.quiet[p] = qp
	return qp
}

// attach binds qp to a wiring's endpoint and manager, a new one with the path's
// value now, and marks the path dirty when its throttle reported while qp was
// parked.
func (qp *quietPath) attach(ep *endpointpkg.Endpoint, mgr *subscription.Manager) {
	qp.values.mu.Lock()
	qp.values.ep = ep
	qp.values.mu.Unlock()
	qp.values.cover([]im.ConcreteAttributePath{qp.path})
	qp.sinkMu.Lock()
	qp.mgr = mgr
	owed := qp.owed
	qp.owed = false
	qp.sinkMu.Unlock()
	if owed {
		mgr.OnAttributeChanged(qp.path)
	}
}

// servesInstanceOf reports whether the parked qp was parked from the
// instance ep serves ([endpointpkg.Endpoint.SameInstance]).
func (qp *quietPath) servesInstanceOf(ep *endpointpkg.Endpoint) bool {
	qp.values.mu.Lock()
	defer qp.values.mu.Unlock()
	return ep.SameInstance(qp.parkedFrom)
}

// park unbinds qp from its wiring; its throttle runs on.
func (qp *quietPath) park() {
	qp.values.mu.Lock()
	defer qp.values.mu.Unlock()
	if qp.values.ep != nil {
		qp.parkedFrom = qp.values.ep
	}
	qp.values.ep = nil
	qp.sinkMu.Lock()
	qp.mgr = nil
	qp.sinkMu.Unlock()
}

// reported is the throttle's report: the path marked dirty on the wiring's
// manager, or owed to the next wiring while qp is parked. ctx is that of the
// change that made the throttle report.
func (qp *quietPath) reported(ctx context.Context) {
	qp.sinkMu.Lock()
	mgr := qp.mgr
	if mgr == nil {
		qp.owed = true
	}
	qp.sinkMu.Unlock()
	if mgr != nil {
		qp.b.mark(ctx, mgr, []im.ConcreteAttributePath{qp.path})
	}
}

// parkQuietPath parks qp for the next wiring to take up
// ([listenerSet.quietPathFor]). A path parked already by a wiring that was
// overtaken while it registered gives its place to qp, and its throttle is
// stopped.
func (b *Bridge) parkQuietPath(qp *quietPath) {
	qp.park()
	b.wiring.parkedMu.Lock()
	prev := b.wiring.quietParked[qp.path]
	if b.wiring.quietParked == nil {
		b.wiring.quietParked = make(map[im.ConcreteAttributePath]*quietPath)
	}
	b.wiring.quietParked[qp.path] = qp
	b.wiring.parkedMu.Unlock()
	if prev != nil && prev != qp {
		prev.q.Stop()
	}
}

// reclaimQuietPath takes the quietPath parked for p, nil when none is.
func (b *Bridge) reclaimQuietPath(p im.ConcreteAttributePath) *quietPath {
	b.wiring.parkedMu.Lock()
	defer b.wiring.parkedMu.Unlock()
	qp := b.wiring.quietParked[p]
	delete(b.wiring.quietParked, p)
	return qp
}

// dropParkedQuietPaths stops the throttle of every parked quietPath and
// forgets it: a wiring that did not take one up serves its path no more,
// and a change the throttle held back is dropped with the path.
func (b *Bridge) dropParkedQuietPaths() {
	b.wiring.parkedMu.Lock()
	parked := b.wiring.quietParked
	b.wiring.quietParked = nil
	b.wiring.parkedMu.Unlock()
	for _, qp := range parked {
		qp.q.Stop()
	}
}

// check looks at the value of a bound quietPath. A change advances the
// cluster's DataVersion as one of the commit advanced stands for, and then goes to
// the throttle, with the nullness of the old and the new value. ctx is the
// change's: the throttle reports under it ([clusterpkg.Quieter.Changed]); the
// reading takes nothing from it.
func (qp *quietPath) check(ctx context.Context, advanced *versionAdvances) {
	qp.values.follow(qp.path, func(ep *endpointpkg.Endpoint, s valueStep) {
		advanced.advance(ep, qp.path.Cluster)
		qp.q.Changed(ctx, s.was.null(), s.now.null())
	})
}

// sameValue reports whether a and b are the same notifier or server — the
// source that is also one of its endpoint's cluster servers, a server that the
// last topology served too. One that is a value that cannot be compared is never
// the same; the value is judged, not its type.
func sameValue(a, b any) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) || !comparableValue(a) || !comparableValue(b) {
		return false
	}
	return a == b
}

// comparableValue reports whether x can be compared with == and used as a
// map key without a panic: the value is judged, not its type — a struct of
// a comparable type whose interface field holds a slice panics on ==
// (node's predicate of the same name). A nil x is not comparable.
func comparableValue(x any) bool {
	v := reflect.ValueOf(x)
	return v.IsValid() && v.Comparable()
}

// filterPathsByNotifierCluster narrows reportable paths to only those
// whose cluster is owned by the notifier. A source typically also
// implements [contract.ClusterServer] (e.g. *switchdev.Switch
// is both the endpoint source and the OnOff cluster server), in which
// case its `the description's ID()` identifies the cluster whose attributes
// it can actually change. Paths on other clusters of the same
// endpoint (Identify, Descriptor, BridgedDeviceBasicInformation, …)
// are skipped because the notifier-fire signals a value change on the
// source's cluster only.
//
// When the notifier does not also implement
// [contract.ClusterServer] — the measurement-source path,
// where the source is a sensor-DP and the cluster server is materialised
// separately — we fall back to the full path set. Every reportable
// cluster on such an endpoint is derived from that one source (an
// air-quality endpoint serves both the concentration cluster and the
// AirQuality level computed from it), so the wider set still carries
// only attributes that genuinely moved, plus the static Descriptor/BDBI
// ones. A per-cluster-attribute refinement could tighten this further.
func filterPathsByNotifierCluster(notifier contract.ChangeNotifier, paths []im.ConcreteAttributePath) []im.ConcreteAttributePath {
	srv, ok := notifier.(contract.ClusterServer)
	if !ok {
		return append([]im.ConcreteAttributePath(nil), paths...)
	}
	clusterID := srv.MatterDescribe().ID
	out := make([]im.ConcreteAttributePath, 0, 1)
	for _, p := range paths {
		if p.Cluster == clusterID {
			out = append(out, p)
		}
	}
	return out
}
