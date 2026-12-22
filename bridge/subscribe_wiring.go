// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	clusterpkg "thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// wireMeasurementListeners binds every bridged endpoint whose
// Source or Measurement implements [contract.ChangeNotifier] — and then
// every mounted cluster server of the endpoint that does, whether or not
// the source notifies — to the subscription manager's OnAttributeChanged
// hook. On a value push
// from the CCU the notifier fires, the bridge marks every
// (endpoint, cluster, attribute) path advertised by the cluster
// server's the description's Reportable() set dirty, and the manager's next tick
// ships a fresh ReportData via [Bridge.reportSubscription]. Without
// this hop the Subscribe pipeline emits only empty heartbeats and
// Apple Home flags bridged sensors as "not responding" once the
// initial ReportData expires.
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
// effbe2151. Translated to Go: the cluster server is a struct, not a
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
	set := &listenerSet{}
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
			// only OnOff actually moved. Apple Home's HMOutlet treats
			// such bursty same-DataVersion reports as noisy and
			// suppresses the UI refresh. matter.js ships one attribute
			// report per real cluster-attribute change; mirror that.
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
		// Datasource.ts:1494-1534 at effbe2151, onChange then the $Changed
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
			if !isNotifier || (ok && sameNotifier(subNotifier, notifier)) {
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
			slog.Int("registered", len(set.unsubs)))
	}
	// The throttles of quiet paths this wiring did not take up belong to
	// paths it no longer serves; the ones it took up are parked when it is
	// torn down, after every notifier that feeds them was detached.
	b.dropParkedQuietPaths()
	for _, qp := range set.quiet {
		set.unsubs = append(set.unsubs, func() { b.parkQuietPath(qp) })
	}
	return set
}

// listenerSet collects the unsubscribe closures of one wiring of the
// host's notifiers.
type listenerSet struct {
	unsubs []func()
	// quiet holds the throttle of each quieter path of the wiring
	// ([listenerSet.quietPathFor]).
	quiet map[im.ConcreteAttributePath]*quietPath
	// values holds the last values of each endpoint's paths of the
	// wiring ([listenerSet.pathValuesFor]).
	values map[datatype.EndpointNumber]*pathMemory
	// reclaimed holds, per endpoint, the clusters whose DataVersion the
	// wiring advanced for a quieter path it took up changed
	// ([listenerSet.quietPathFor]): the changes of the gap are one
	// commit per cluster, as a notification's are.
	reclaimed map[datatype.EndpointNumber]map[datatype.ClusterID]struct{}
}

// pathValuesFor returns a pathValues of paths over the set's memory of
// ep's paths, made on first use, so the notifiers of one wiring that cover
// a path share its last value.
func (l *listenerSet) pathValuesFor(ep *endpointpkg.Endpoint, paths []im.ConcreteAttributePath) *pathValues {
	mem, ok := l.values[ep.ID]
	if !ok {
		mem = &pathMemory{ep: ep, last: make(map[im.ConcreteAttributePath]attributeReading, len(paths))}
		if l.values == nil {
			l.values = make(map[datatype.EndpointNumber]*pathMemory)
		}
		l.values[ep.ID] = mem
	}
	return newPathValuesIn(mem, ep, paths)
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
// for the current subscription manager. Every call into the host — the
// stale unsubscribers and the registrations — runs with no bridge lock
// held: a notifier may call the callback back while it registers, and an
// unsubscribe may wait for a callback in flight, and the callback
// re-enters the bridge ([Bridge.EmitEvent] reads the manager under b.mu).
// Before, both ran under b.mu held for writing and such a notifier
// stopped the bridge (review II, W2-conc-07). The wiring's own lock
// guards the list and the generation only — taken under b.mu where the
// wiring starts, so the manager it records is the one b.mu held: a wiring
// a later one overtook while it registered is detached again instead of
// installed, so the last one wins. It returns the generation it wired
// under.
//
// Wirings run one after the other (rewireMu): one that starts while
// another registers waits for it and then detaches what it installed, so
// it takes up the quieter paths that wiring parks, with the changes their
// throttles hold back, and the host's notifiers never hold the listeners
// of two wirings. Before, two wirings at once left the later one with
// fresh throttles while the earlier one, overtaken, parked its paths
// where nothing took them up (review II, N4-rwsub-2). A host's notifier
// does not re-wire from inside its registration or its unsubscribe
// closure: the second wiring would wait for the first on the same
// goroutine (contract.ChangeNotifier; Fable's read of sub round 2, R-1).
func (b *Bridge) rewireMeasurementListeners() (generation uint64) {
	if !b.wiring.rewireMu.TryLock() {
		if hook := b.wiring.rewireQueuedForTest; hook != nil {
			hook()
		}
		b.wiring.rewireMu.Lock()
	}
	defer b.wiring.rewireMu.Unlock()
	b.mu.Lock()
	mgr, topology := b.subManager, b.topology
	stale, generation := b.wiring.beginWiring(mgr)
	b.mu.Unlock()
	runUnsubscribers(stale)
	if mgr == nil || topology == nil {
		return generation
	}
	set := b.wireMeasurementListeners(mgr, topology)
	if b.wiring.install(generation, set) {
		runUnsubscribers(set.unsubs)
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
// stopped bridge is not called into (review II, W2-conc-10). The next
// Start reassembles and wires them again. The unsubscribers run with no
// bridge lock held.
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
	// The change's ctx is not read: the version bump and the dirty
	// marks are the module's and run whatever becomes of it.
	set.add(notifier.OnMatterValueChanged(func(context.Context) {
		// A command running against the cluster advances the
		// version once when it ends (invokeCommitTable).
		if b.wiring.invokeCommits.hold(ep.ID, clusterID, attrs) {
			return
		}
		// A controller's write being applied to the endpoint settles
		// them when it ends (writeHoldTable): one commit, one
		// advance (review II, R2-P5-write-03).
		if len(paths) > 0 && len(b.wiring.writeHolds.holdPaths(ep, mgr, paths)) == 0 {
			return
		}
		ep.BumpDataVersionOf(clusterID)
		for _, p := range paths {
			mgr.OnAttributeChanged(p)
		}
	}))
}

// wireAttributeNotifiers subscribes every cluster server that
// implements [contract.AttributeChangeNotifier] — the servers that keep
// their own attribute state, such as cluster/opstate and cluster/modebase
// on a bridged endpoint or the OTA Software Update Requestor on the root —
// independently of whether the endpoint's source has a notifier of its
// own. On a bridged endpoint a fire advances the cluster's endpoint-hosted
// DataVersion once, before the named attributes are marked dirty, so the
// report carries the post-change version (matter.js Datasource.ts
// advanceVersion, then broadcastChanges for the changed properties only)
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
// (OtaSoftwareUpdateRequestorServer.ts #updateState :1164-1204). A root
// server that is also a [contract.ChangeNotifier] is wired by
// wireRootNotifiers already and is skipped here. A server that is a
// [contract.AttributeReportNotifier] has its attributes marked dirty
// through its report view — a quieter attribute by its throttle, as
// matter.js's ServerBehaviorBacking subscribes a QuietEvent's `quiet`
// observable (ServerBehaviorBacking.ts:256-264 at effbe2151) — and the version
// advanced through OnAttributeChange, which tells of every change at once
// ([quieterVersion]); any other server is subscribed through
// OnAttributeChange alone. It takes no lock of b's; the rewire calls it
// without b.mu (review II, R2-P6-doc-0515).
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
			if !reports {
				set.add(notifier.OnAttributeChange(func(ctx context.Context, change contract.Change) {
					b.reportServerChange(ctx, mgr, ep, clusterID, change, true)
				}))
				continue
			}
			// The change listener first: a change told to both views at
			// once advances the version before its report marks it dirty.
			// The report advances nothing ([Bridge.quieterChanged]).
			settle := set.settlerFor(ep, clusterID)
			// The change listener takes nothing from the change's ctx:
			// the version advance is the module's.
			set.add(notifier.OnAttributeChange(func(_ context.Context, change contract.Change) {
				b.quieterChanged(ep, clusterID, change, settle)
			}))
			set.add(r.OnAttributeReport(func(ctx context.Context, change contract.Change) {
				b.reportServerChange(ctx, mgr, ep, clusterID, change, false)
			}))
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
// Datasource.ts:1662-1673 at effbe2151, advanceVersion once per commit),
// and a change with another origin made while a write to the endpoint is
// applied is held and settled against the write's record when it ends
// ([Bridge.holdWritten]).
//
// ctx is the change's, as the server's notify seam handed it (its
// cancellation stripped there): it reaches the host's hook and nothing
// else. The hold, the advance and the marks are decided by the change's
// origin and the bridge's tables, never by a value of ctx, and run to
// their end whatever becomes of it; the report itself goes out under the
// subscription's run context.
func (b *Bridge) reportServerChange(ctx context.Context, mgr *subscription.Manager, ep *endpointpkg.Endpoint, clusterID datatype.ClusterID, change contract.Change, advance bool) {
	attrIDs := change.Attributes
	if len(attrIDs) == 0 {
		return
	}
	// A report view's mark waits for a write applied meanwhile, the
	// write's own change included: the write's report marks it after the
	// dispatcher's advance (Fable read 5b-write R3). A write's own change
	// told by a server without a report view waits the same way: matter.js
	// advances the version before the commit's changes are handed on
	// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673,
	// :1527 at effbe2151), so no report carries the written value under the
	// version from before the write (review II, F-db021da0-59).
	if change.Origin != contract.OriginControllerWrite && (b.wiring.invokeCommits.hold(ep.ID, clusterID, attrIDs) || b.holdWritten(mgr, ep, clusterID, attrIDs, !advance)) ||
		change.Origin == contract.OriginControllerWrite && b.holdWritten(mgr, ep, clusterID, attrIDs, true) {
		if hook := b.onAttributeChange.Load(); hook != nil {
			(*hook)(b.hookContext(ctx), ep.ID, clusterID, change)
		}
		return
	}
	if advance && change.Origin != contract.OriginControllerWrite {
		ep.BumpDataVersionOf(clusterID)
	}
	if b.obs.tracer.Load() != nil {
		b.markChangedLinked(ctx, mgr, ep.ID, clusterID, attrIDs)
	} else {
		for _, attr := range attrIDs {
			mgr.OnAttributeChanged(im.ConcreteAttributePath{
				Endpoint: ep.ID, Cluster: clusterID, Attribute: attr,
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
			})
		}
	}
	if hook := b.onAttributeChange.Load(); hook != nil {
		(*hook)(b.hookContext(ctx), ep.ID, clusterID, change)
	}
}

// markChangedLinked marks the paths of one change dirty, as
// reportServerChange does without a tracer, and hands the manager ctx —
// the change's — for the next report of each subscription it marks to
// link to (concept v16 §E, [subscription.Report.Links]). Only the
// changes told through a server's notify seam carry a context; the
// marks a write's or an invoke's commit settles link nothing.
func (b *Bridge) markChangedLinked(ctx context.Context, mgr *subscription.Manager, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attrIDs []datatype.AttributeID) {
	paths := make([]im.ConcreteAttributePath, len(attrIDs))
	for i, attr := range attrIDs {
		paths[i] = im.ConcreteAttributePath{
			Endpoint: endpoint, Cluster: cluster, Attribute: attr,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		}
	}
	mgr.OnAttributesChangedLinked(ctx, paths)
}

// holdWritten holds a change of attrs of cluster on ep while a
// controller's write to ep is applied ([writeHoldTable]): the write's end
// settles it against the write's record, so a change the host made from
// inside the write — reported with its own origin — is not advanced and
// reported beside the write's commit (review II, R2-P5-write-03).
//
// markOnly is a server's report view, which advances nothing: its mark
// waits for the write's end too, so a report built meanwhile cannot carry
// the change with the version from before the write's commit — a
// generated server on the root advances its version only at the write's
// own store, after its Sink's Set reported the sibling (review II, Fable
// read 5b-write R3). The settle marks such a path and advances nothing
// for it.
func (b *Bridge) holdWritten(mgr *subscription.Manager, ep *endpointpkg.Endpoint, cluster datatype.ClusterID, attrs []datatype.AttributeID, markOnly bool) bool {
	if markOnly {
		return b.wiring.writeHolds.holdMarks(ep, mgr, cluster, attrs)
	}
	paths := make([]im.ConcreteAttributePath, len(attrs))
	for i, a := range attrs {
		paths[i] = attributeOf(ep.ID, cluster, a)
	}
	return len(b.wiring.writeHolds.holdPaths(ep, mgr, paths)) == 0
}

// quieterChanged advances the DataVersion of a cluster whose server
// reports a quieter attribute later than it changes it
// ([contract.AttributeReportNotifier]) when the change happens, not when
// its report goes out: one advance per change, for a quieter and a plain
// attribute changed together too, and none at the throttle's report.
// matter.js advances the version at the commit that changed a value, a
// quieter property's included
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// effbe2151), and at a quiet emit only for a dynamic property
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-262
// at effbe2151 calls advanceVersionFor, Datasource.ts:845-854) — of the reporting
// servers here, LevelControl's and ColorControl's remainingTime
// (LevelControlServer.ts:932-948, ColorControlServer.ts:2128-2145), which
// those servers report with their change. A change made while a command
// runs against the cluster is the command's commit's: the commit advances
// the version when it ends, whether or not the change's report went out
// inside it, and the report waits for the throttle (review II,
// R2-P4-fr-im-02). A controller's write advanced it already.
//
// A change a notification of the endpoint's source, or of a server that
// forwards its port's, saw already advanced the version there; settle
// ([listenerSet.settlerFor]) tells it, and remembers a change it did not
// see, so that notification does not advance or report it again — one
// change of a value, one advance (Datasource.ts:1672-1673 at effbe2151).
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
// [listenerSet.pathValuesFor]): the memory takes the current value of
// each named path it holds, and the answer is whether the change is new
// to it — a path it holds moved since its last reading, or a path it does
// not hold. A false answer means a notification read every named value
// already and advanced the version for it. nil when the wiring covers no
// path of the cluster. Called after the notifications are wired: the
// memory it reads is complete and no longer grows.
func (l *listenerSet) settlerFor(ep *endpointpkg.Endpoint, cluster datatype.ClusterID) func([]datatype.AttributeID) bool {
	mem := l.values[ep.ID]
	quiet := map[datatype.AttributeID]*quietPath{}
	for p, qp := range l.quiet {
		if p.Endpoint == ep.ID && p.Cluster == cluster {
			quiet[p.Attribute] = qp
		}
	}
	covered := len(quiet) > 0
	if mem != nil && !covered {
		mem.mu.Lock()
		for p := range mem.last {
			if p.Cluster == cluster {
				covered = true
				break
			}
		}
		mem.mu.Unlock()
	}
	if !covered {
		return nil
	}
	return func(attrs []datatype.AttributeID) bool {
		moved := false
		for _, attr := range attrs {
			if qp, ok := quiet[attr]; ok {
				moved = qp.settle() || moved
				continue
			}
			if mem == nil || mem.settle(im.ConcreteAttributePath{
				Endpoint: ep.ID, Cluster: cluster, Attribute: attr,
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
			}) {
				moved = true
			}
		}
		return moved
	}
}

// isOpen reports whether a command's commit of (endpoint, cluster) is open.
func (t *invokeCommitTable) isOpen(endpoint datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.open[invokedCluster{endpoint, cluster}]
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
// Datasource.ts:1672-1673 at effbe2151, where a commit advances the version in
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
// effbe2151, #noteIfChanged :1692-1709), and broadcasts a quieter property
// only when its QuietEvent emits
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:254-265),
// whose advanceVersionFor adds an advance for a dynamic property alone
// (Datasource.ts:845-854). Review II, R2-P4-nv-05b, R2-P4-dr-sub-03.
func (b *Bridge) wireMeasurementNotifier(set *listenerSet, mgr *subscription.Manager, ep *endpointpkg.Endpoint, notifier contract.ChangeNotifier, pathSet []im.ConcreteAttributePath) {
	epID := ep.ID
	energy := newElectricalEnergyEvents(b, ep, notifier)
	var quiet []*quietPath
	direct := make([]im.ConcreteAttributePath, 0, len(pathSet))
	for _, p := range pathSet {
		if quieterAttribute(p.Cluster, p.Attribute) {
			quiet = append(quiet, set.quietPathFor(b, mgr, ep, p))
			continue
		}
		direct = append(direct, p)
	}
	values := set.pathValuesFor(ep, direct)
	// The notification's ctx reaches the event the energy check emits and
	// the throttles of the quieter paths; the bump and the marks take
	// nothing from it.
	set.add(notifier.OnMatterValueChanged(func(ctx context.Context) {
		defer energy.check(ctx)
		// Only the attributes whose value moved are reported, and only
		// their clusters' DataVersions advance: matter.js Datasource
		// compares the new state with the old one and broadcasts the
		// changed properties alone (Datasource.ts, broadcastChanges). A
		// source that notifies once per change of any of its values
		// otherwise reported every attribute each time — FanMode on every
		// SpeedSetting step (TC-FAN-3.2).
		changed := values.changed()
		if b.logger != nil {
			b.logger.Debug("matter.bridge.measurement.notify",
				slog.Int("endpoint", int(epID)),
				slog.Int("paths", len(pathSet)),
				slog.Int("changed", len(changed)))
		}
		// A command running against a cluster advances its version
		// once when it ends (invokeCommitTable): its paths are held.
		changed = slices.DeleteFunc(changed, func(p im.ConcreteAttributePath) bool {
			return b.wiring.invokeCommits.hold(epID, p.Cluster, []datatype.AttributeID{p.Attribute})
		})
		// A controller's write being applied to the endpoint settles
		// them when it ends (writeHoldTable): the memory holds the new
		// values already.
		changed = b.wiring.writeHolds.holdPaths(ep, mgr, changed)
		bumped := make(map[datatype.ClusterID]struct{}, 1)
		for _, p := range changed {
			if _, done := bumped[p.Cluster]; !done {
				ep.BumpClusterDataVersion(p.Cluster)
				bumped[p.Cluster] = struct{}{}
			}
		}
		for _, p := range changed {
			mgr.OnAttributeChanged(p)
		}
		for _, qp := range quiet {
			// A command running against the cluster advances its version
			// once when it ends; the report still waits for the throttle,
			// so the commit owes the advance alone (advanceAtEnd), not a
			// mark that would pass the throttle (review II, N4-x3-1).
			if b.wiring.invokeCommits.isOpen(epID, qp.path.Cluster) {
				inCommit := map[datatype.ClusterID]struct{}{qp.path.Cluster: {}}
				if qp.check(ctx, inCommit) && !b.wiring.invokeCommits.advanceAtEnd(epID, qp.path.Cluster) {
					// The commit ended meanwhile: the change is its own.
					if _, done := bumped[qp.path.Cluster]; !done {
						ep.BumpClusterDataVersion(qp.path.Cluster)
						bumped[qp.path.Cluster] = struct{}{}
					}
				}
				continue
			}
			if !b.wiring.writeHolds.holdQuiet(epID, qp) {
				qp.check(ctx, bumped)
			}
		}
	}))
}

// quieterAttribute reports whether the attribute's definition gives it the
// quieter quality ("Q", matter.js effectiveQuality.quieter); a cluster no
// definition is registered for has none.
func quieterAttribute(clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	def := spec.Lookup(clusterID)
	if def == nil {
		return false
	}
	a := def.Attribute(attrID)
	return a != nil && a.Quality.Quieter
}

// powerSourceBatteryQuietInterval is the throttle interval matter.js gives
// PowerSource's BatPercentRemaining, BatTimeRemaining and
// BatTimeToFullCharge: "According to specs changes to these attributes
// should not occur more often than every 10 seconds"
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:25-34 at
// effbe2151, minimumEmitInterval = Seconds(10)).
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
// with a change it held back, and the path starts a new throttle
// (R5-par-5109).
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
// Behaviors.ts:486-489) — at effbe2151.
//
// Parked, it reads nothing and reports nothing: a notification that still reaches it
// is left to the next wiring, which compares the value with the last one
// when it takes the path up ([listenerSet.quietPathFor]), and a report
// its throttle sends is owed to that wiring (review II, R2-P4-dr-sub-01,
// R2-P4-dr-sub-05, R2-P4-rr-im-04).
type quietPath struct {
	path im.ConcreteAttributePath
	q    *clusterpkg.Quieter
	// mu guards ep, last and had and orders the readings and the
	// throttle's calls.
	mu sync.Mutex
	ep *endpointpkg.Endpoint // nil while parked
	// parkedFrom is the endpoint the path served when it was parked.
	parkedFrom *endpointpkg.Endpoint
	last       attributeReading
	had        bool // last holds a reading
	// sinkMu guards mgr and owed; taken under mu, or alone by the
	// throttle's report.
	sinkMu sync.Mutex
	mgr    *subscription.Manager // nil while parked
	owed   bool                  // the throttle reported while parked
}

// quietPathFor returns the set's quietPath of p: the one a torn-down
// wiring parked for p, taken up and compared once with its last value — a
// change no live wiring saw advances the version and goes to the throttle,
// as a notification's would ([quietPath.check]) —, or a new one, reading
// its first value. A change found in the gap has no request behind it: its
// throttle is told under the run's values.
//
//nolint:contextcheck // the rewiring gap's change has no request: the run's values, not the reassembly's caller
func (l *listenerSet) quietPathFor(b *Bridge, mgr *subscription.Manager, ep *endpointpkg.Endpoint, p im.ConcreteAttributePath) *quietPath {
	if qp, ok := l.quiet[p]; ok {
		return qp
	}
	qp := b.reclaimQuietPath(p)
	if qp != nil && !qp.servesInstanceOf(ep) {
		// A new instance behind the path: the old one's throttle goes,
		// with what it held back.
		qp.q.Stop()
		qp = nil
	}
	fresh := qp == nil
	if fresh {
		qp = &quietPath{path: p}
		qp.q = &clusterpkg.Quieter{
			Clock:    b.clk(),
			Interval: quietIntervalOf(p.Cluster, p.Attribute),
			Report:   qp.reported,
		}
	}
	qp.attach(ep, mgr, fresh)
	if !fresh {
		// One advance per cluster for the changes of the gap, however
		// many of its quieter paths moved (review II, R2-P4-fr-im-04).
		bumped, ok := l.reclaimed[ep.ID]
		if !ok {
			bumped = make(map[datatype.ClusterID]struct{}, 1)
			if l.reclaimed == nil {
				l.reclaimed = make(map[datatype.EndpointNumber]map[datatype.ClusterID]struct{})
			}
			l.reclaimed[ep.ID] = bumped
		}
		// No request: the gap's change is found at the rewire, under the
		// run's values.
		qp.check(b.runValues(), bumped)
	}
	if l.quiet == nil {
		l.quiet = make(map[im.ConcreteAttributePath]*quietPath)
	}
	l.quiet[p] = qp
	return qp
}

// attach binds qp to a wiring's endpoint and manager, reading its first
// value when fresh, and marks the path dirty when its throttle reported
// while qp was parked.
func (qp *quietPath) attach(ep *endpointpkg.Endpoint, mgr *subscription.Manager, fresh bool) {
	qp.mu.Lock()
	qp.ep = ep
	if fresh {
		qp.last, qp.had = qp.read()
	}
	qp.sinkMu.Lock()
	qp.mgr = mgr
	owed := qp.owed
	qp.owed = false
	qp.sinkMu.Unlock()
	qp.mu.Unlock()
	if owed {
		mgr.OnAttributeChanged(qp.path)
	}
}

// servesInstanceOf reports whether the parked qp was parked from the
// instance ep serves ([endpointpkg.Endpoint.SameInstance]).
func (qp *quietPath) servesInstanceOf(ep *endpointpkg.Endpoint) bool {
	qp.mu.Lock()
	defer qp.mu.Unlock()
	return ep.SameInstance(qp.parkedFrom)
}

// park unbinds qp from its wiring; its throttle runs on.
func (qp *quietPath) park() {
	qp.mu.Lock()
	if qp.ep != nil {
		qp.parkedFrom = qp.ep
	}
	qp.ep = nil
	qp.sinkMu.Lock()
	qp.mgr = nil
	qp.sinkMu.Unlock()
	qp.mu.Unlock()
}

// reported is the throttle's report: the path marked dirty on the wiring's
// manager, or owed to the next wiring while qp is parked. The throttle's
// ctx is not read: the mark is the module's.
func (qp *quietPath) reported(context.Context) {
	qp.sinkMu.Lock()
	mgr := qp.mgr
	if mgr == nil {
		qp.owed = true
	}
	qp.sinkMu.Unlock()
	if mgr != nil {
		mgr.OnAttributeChanged(qp.path)
	}
}

// parkQuietPath parks qp for the next wiring to take up
// ([listenerSet.quietPathFor]). A path parked already by a wiring that was
// overtaken while it registered gives its place to qp, and its throttle is
// stopped.
func (b *Bridge) parkQuietPath(qp *quietPath) {
	qp.park()
	b.wiring.quietMu.Lock()
	prev := b.wiring.quietParked[qp.path]
	if b.wiring.quietParked == nil {
		b.wiring.quietParked = make(map[im.ConcreteAttributePath]*quietPath)
	}
	b.wiring.quietParked[qp.path] = qp
	b.wiring.quietMu.Unlock()
	if prev != nil && prev != qp {
		prev.q.Stop()
	}
}

// reclaimQuietPath takes the quietPath parked for p, nil when none is.
func (b *Bridge) reclaimQuietPath(p im.ConcreteAttributePath) *quietPath {
	b.wiring.quietMu.Lock()
	defer b.wiring.quietMu.Unlock()
	qp := b.wiring.quietParked[p]
	delete(b.wiring.quietParked, p)
	return qp
}

// dropParkedQuietPaths stops the throttle of every parked quietPath and
// forgets it: a wiring that did not take one up serves its path no more,
// and a change the throttle held back is dropped with the path.
func (b *Bridge) dropParkedQuietPaths() {
	b.wiring.quietMu.Lock()
	parked := b.wiring.quietParked
	b.wiring.quietParked = nil
	b.wiring.quietMu.Unlock()
	for _, qp := range parked {
		qp.q.Stop()
	}
}

// read is the path's current value; false when no server answers it.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (qp *quietPath) read() (attributeReading, bool) {
	for _, srv := range endpointpkg.ClusterServers(qp.ep) {
		if srv == nil || srv.MatterDescribe().ID != qp.path.Cluster {
			continue
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), qp.path.Attribute)
		if !ok {
			return attributeReading{}, false
		}
		return readingOf(im.AttributeValue{Value: v}), true
	}
	return attributeReading{}, false
}

// check reads the value of a bound quietPath and, on a change, advances the cluster's
// DataVersion — unless bumped holds the cluster, advanced by this
// notification already (or owed by a command's commit), which check adds
// it to — and tells the throttle, with the nullness of the old and the new
// value; a value no server answers counts as null. It reports whether the
// value changed. ctx is the change's: the throttle reports under it
// ([clusterpkg.Quieter.Changed]); the reading takes nothing from it.
func (qp *quietPath) check(ctx context.Context, bumped map[datatype.ClusterID]struct{}) bool {
	qp.mu.Lock()
	defer qp.mu.Unlock()
	if qp.ep == nil {
		return false // parked: the next wiring sees the change
	}
	cur, ok := qp.read()
	wasNull := !qp.had || qp.last.raw == nil
	isNull := !ok || cur.raw == nil
	if (wasNull && isNull) || (ok && qp.had && qp.last.equal(cur)) {
		return false
	}
	qp.last, qp.had = cur, ok
	if _, done := bumped[qp.path.Cluster]; !done {
		qp.ep.BumpClusterDataVersion(qp.path.Cluster)
		bumped[qp.path.Cluster] = struct{}{}
	}
	qp.q.Changed(ctx, wasNull, isNull)
	return true
}

// settle reads the value of a bound quietPath into its memory without
// telling the throttle, and reports whether it moved since the last
// reading: the server reports the change itself ([Bridge.quieterChanged]).
// A parked path counts as moved.
func (qp *quietPath) settle() bool {
	qp.mu.Lock()
	defer qp.mu.Unlock()
	if qp.ep == nil {
		return true
	}
	cur, ok := qp.read()
	wasNull := !qp.had || qp.last.raw == nil
	isNull := !ok || cur.raw == nil
	if (wasNull && isNull) || (ok && qp.had && qp.last.equal(cur)) {
		return false
	}
	qp.last, qp.had = cur, ok
	return true
}

// refresh reads the value of a bound quietPath again without telling the
// throttle: a controller's write changed it and was reported
// ([Bridge.settleWrite]).
func (qp *quietPath) refresh() {
	qp.mu.Lock()
	defer qp.mu.Unlock()
	if qp.ep == nil {
		return // parked: the next wiring compares with the value
	}
	qp.last, qp.had = qp.read()
}

// sameNotifier reports whether a and b are the same notifier — the
// source that is also one of its endpoint's cluster servers. A notifier
// that is a value that cannot be compared is never the same; the value is
// judged, not its type (review II, R4-api-4753, decision 618).
func sameNotifier(a, b contract.ChangeNotifier) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) || !comparableValue(a) || !comparableValue(b) {
		return false
	}
	return a == b
}

// comparableValue reports whether x can be compared with == and used as a
// map key without a panic: the value is judged, not its type — a struct of
// a comparable type whose interface field holds a slice panics on ==
// (review II, R4-api-4753, decision 618; node's predicate of the same
// name). A nil x is not comparable.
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
// ones. A future per-cluster-attribute refinement can tighten this
// further if Apple turns out to dislike the static-attr noise on sensor
// endpoints too.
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

// pathValues remembers the last value of each path a change notifier
// covers, so a notification reports only the paths that moved.
type pathValues struct {
	ep    *endpointpkg.Endpoint
	paths []im.ConcreteAttributePath
	mem   *pathMemory
}

// pathMemory is the last value of each path of one endpoint, shared by
// the [pathValues] of every notifier that covers the path in one wiring
// ([listenerSet.pathValuesFor]): an endpoint's measurement source and a
// cluster server that forwards its notifier are told of one change twice,
// and the first to read it reports it — one change, one DataVersion
// advance, as one matter.js commit advances a cluster's version once
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// effbe2151).
type pathMemory struct {
	// ep is the endpoint whose paths the memory holds.
	ep *endpointpkg.Endpoint
	// mu guards last and orders the readings (check, changed, refresh).
	mu   sync.Mutex
	last map[im.ConcreteAttributePath]attributeReading
}

func newPathValues(ep *endpointpkg.Endpoint, paths []im.ConcreteAttributePath) *pathValues {
	return newPathValuesIn(&pathMemory{ep: ep, last: make(map[im.ConcreteAttributePath]attributeReading, len(paths))}, ep, paths)
}

// refresh reads p again into the memory when the memory holds a value of
// it: a controller's write changed it and was reported
// ([Bridge.settleWrite]), so the next notification compares with the
// written value.
func (m *pathMemory) refresh(p im.ConcreteAttributePath) {
	key := im.ConcreteAttributePath{
		Endpoint: p.Endpoint, Cluster: p.Cluster, Attribute: p.Attribute,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, held := m.last[key]; !held || m.ep == nil {
		return
	}
	now := (&pathValues{ep: m.ep, paths: []im.ConcreteAttributePath{key}}).read()
	if v, ok := now[key]; ok {
		m.last[key] = v
	}
}

// settle reads p into the memory and reports whether it moved since the
// last reading; a path the memory holds no value of counts as moved and
// stays unheld, so the notifications that cover it compare as before.
func (m *pathMemory) settle(p im.ConcreteAttributePath) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, held := m.last[p]
	if !held || m.ep == nil {
		return true
	}
	now := (&pathValues{ep: m.ep, paths: []im.ConcreteAttributePath{p}}).read()
	cur, ok := now[p]
	if ok && prev.equal(cur) {
		return false
	}
	if ok {
		m.last[p] = cur
	}
	return true
}

// newPathValuesIn is a pathValues over mem: it remembers the current
// value of each of its paths mem holds none for.
func newPathValuesIn(mem *pathMemory, ep *endpointpkg.Endpoint, paths []im.ConcreteAttributePath) *pathValues {
	v := &pathValues{ep: ep, paths: paths, mem: mem}
	mem.mu.Lock()
	defer mem.mu.Unlock()
	for p, val := range v.read() {
		if _, had := mem.last[p]; !had {
			mem.last[p] = val
		}
	}
	return v
}

// read captures every path's current value; a path no server answers is
// left out, so it counts as changed on every notification.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (v *pathValues) read() map[im.ConcreteAttributePath]attributeReading {
	servers := map[datatype.ClusterID]contract.ClusterServer{}
	for _, srv := range endpointpkg.ClusterServers(v.ep) {
		if srv != nil {
			servers[srv.MatterDescribe().ID] = srv
		}
	}
	out := make(map[im.ConcreteAttributePath]attributeReading, len(v.paths))
	for _, p := range v.paths {
		srv := servers[p.Cluster]
		if srv == nil {
			continue
		}
		if val, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), p.Attribute); ok {
			out[p] = readingOf(im.AttributeValue{Value: val})
		}
	}
	return out
}

// changed returns the paths whose value differs from the last
// notification's, compared by value ([attributeReading]), and remembers
// the new values. The values are read under the memory's lock, so of two
// notifications that overlap the later reading is remembered last
// (review II, R2-P1-req2-10).
func (v *pathValues) changed() []im.ConcreteAttributePath {
	v.mem.mu.Lock()
	defer v.mem.mu.Unlock()
	now := v.read()
	out := make([]im.ConcreteAttributePath, 0, len(v.paths))
	for _, p := range v.paths {
		cur, ok := now[p]
		if prev, had := v.mem.last[p]; ok && had && prev.equal(cur) {
			continue
		}
		out = append(out, p)
		if ok {
			v.mem.last[p] = cur
		}
	}
	return out
}
