// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// changeWiring is the wiring of the host's change notifiers to the
// subscriptions, a state component of the Bridge (ADR 0005, amendment of
// 2026-12-11): the unsubscribers of the value listeners and switch hooks,
// the wirings' generation and manager, the quiet paths a torn-down wiring
// parks, and the tables that hold a cluster's changes while a command or
// a controller's write runs, so it advances the cluster's DataVersion
// once. It ends where a change reaches the subscription manager
// (OnAttributeChanged). Its fields are touched only in the files
// TestBridgeComponentStateIsPrivate lists for it — this file and the
// wiring, subscribe_wiring.go — and elsewhere
// through its methods; the fields mu guards only through the methods of
// this file.
//
// mu guards measurementUnsubscribers, listenerWiring, listenerGeneration,
// listenerManager, switchHooks (its writes) and turn. It is a leaf lock, taken alone
// or under the Bridge's mu (lock order b.mu → mu, never the reverse):
// nothing of the Bridge and no host notifier is called under it — the
// unsubscribers it hands out run after it is released. takeTurn
// serialises the wirings, parkedMu (a leaf) guards what a torn-down wiring
// parked, and the two tables lock themselves.
type changeWiring struct {
	// eventAccess is what the servers stated of their events when they were
	// wired to the bridge's emitter; it has a lock of its own.
	eventAccess eventAccess

	mu sync.Mutex
	// measurementUnsubscribers holds the unsubscribe closures returned
	// by [contract.ChangeNotifier.OnMatterValueChanged] for
	// every bridged endpoint whose source pushes value changes. Called
	// and cleared at each reassemble + when a fresh subscription manager
	// is attached, then re-populated — and called at Stop — by
	// [Bridge.rewireMeasurementListeners], outside the locks. Without
	// re-wiring on reassemble the listeners would either leak (no
	// cleanup) or point at stale topology entries (cleanup but no
	// re-bind).
	measurementUnsubscribers []func()
	// turn is open while a wiring of the host's value listeners runs
	// ([changeWiring.takeTurn]), nil while none does.
	turn chan struct{}
	// listenerWiring is the wiring measurementUnsubscribers detach: its
	// memory of the notifiers' last values, which a controller's write
	// brings up to date ([Bridge.settleWrite]).
	listenerWiring *listenerSet
	// quietParked holds the quiet paths a torn-down wiring parked for the
	// next one to take up ([Bridge.parkQuietPath]), and parkedEndpoints what
	// it knew of its endpoints ([Bridge.parkEndpoints]); guarded by parkedMu,
	// a leaf lock.
	parkedMu        sync.Mutex
	quietParked     map[im.ConcreteAttributePath]*quietPath
	parkedEndpoints map[datatype.EndpointNumber]*wiredEndpoint
	// listenerGeneration counts the wirings of the host's notifiers; a
	// wiring that finds it moved while it registered was overtaken and
	// detaches what it registered ([Bridge.rewireMeasurementListeners]).
	listenerGeneration uint64
	// listenerManager is the subscription manager the latest wiring read
	// ([Bridge.rewireMeasurementListeners]); Start wires again when the
	// manager attached since its initial assembly is another one.
	listenerManager *subscription.Manager
	// switchHooks are the hooks of the served topology: those a gesture
	// source's WireMatterSwitchHandler (contract.SwitchGestureSource) and a
	// position source's WireMatterSwitchPositions
	// (contract.SwitchPositionSource) registered for every bridged
	// GenericSwitch endpoint; nil while the bridge serves none. Exchanged
	// with the topology at each reassemble and taken off after it: they sit
	// on the underlying press DP(s), and without teardown they would
	// accumulate across reassemblies — every physical press would then emit
	// one duplicate Matter event per prior topology rebuild. Written under
	// mu; a press reads it without ([changeWiring.serves]).
	switchHooks atomic.Pointer[switchHooks]

	// invokeCommits holds the changes cluster servers report while a
	// command runs against their cluster, so the command advances the
	// cluster's DataVersion once ([invokeCommitTable]).
	invokeCommits invokeCommitTable

	// writeHolds holds the changes a host's notifier reports while a
	// controller's write is applied to their endpoint, so the write
	// advances each cluster's DataVersion once ([writeHoldTable]).
	writeHolds writeHoldTable
}

// takeTurn waits until no wiring runs and starts one: the wirings of the host's
// value listeners run one after the other
// ([Bridge.rewireMeasurementListeners]). done ends it.
func (w *changeWiring) takeTurn() (done func()) {
	for {
		w.mu.Lock()
		running := w.turn
		if running == nil {
			mine := make(chan struct{})
			w.turn = mine
			w.mu.Unlock()
			return func() {
				w.mu.Lock()
				w.turn = nil
				w.mu.Unlock()
				close(mine)
			}
		}
		w.mu.Unlock()
		<-running
	}
}

// manager returns the subscription manager the latest wiring read.
func (w *changeWiring) manager() *subscription.Manager {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.listenerManager
}

// newSwitchHooks returns the hooks of an assembly, which tell nothing until
// its topology is served ([changeWiring.serveSwitchHooks]).
func (w *changeWiring) newSwitchHooks() *switchHooks { return &switchHooks{wiring: w} }

// serveSwitchHooks makes next, the hooks of a new assembly, the ones that tell
// and returns the unsubscribers of the previous ones, which tell nothing from
// then on.
func (w *changeWiring) serveSwitchHooks(next *switchHooks) (stale []func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if prev := w.switchHooks.Swap(next); prev != nil {
		return prev.unsubs
	}
	return nil
}

// serves reports whether h are the hooks of the served topology. It takes no
// lock: a host's source asks under whatever it holds.
func (w *changeWiring) serves(h *switchHooks) bool { return w.switchHooks.Load() == h }

// beginWiring starts a wiring for mgr ([Bridge.rewireMeasurementListeners]):
// it takes the installed value listeners' unsubscribers for the caller to
// run, and the wiring last, whose listeners of a server that tells its own changes
// stay until the new one took over what it serves too; it moves the generation
// on and records mgr. The caller holds the Bridge's mu, so mgr is the manager
// attached at this moment.
func (w *changeWiring) beginWiring(mgr *subscription.Manager) (stale []func(), last *listenerSet, generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	stale, last = w.measurementUnsubscribers, w.listenerWiring
	w.measurementUnsubscribers = nil
	w.listenerWiring = nil
	w.listenerGeneration++
	w.listenerManager = mgr
	return stale, last, w.listenerGeneration
}

// install installs set, the wiring made under generation, unless a later
// wiring or detach moved the generation on; then it reports overtaken,
// and the caller runs set's unsubscribers.
func (w *changeWiring) install(generation uint64, set *listenerSet) (overtaken bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.listenerGeneration != generation {
		return true
	}
	w.measurementUnsubscribers = set.unsubs
	w.listenerWiring = set
	return false
}

// detachGeneration takes the value listeners' unsubscribers while they are
// still the ones installed under generation, and moves the generation on;
// nil when a later wiring or detach owns what is installed now.
func (w *changeWiring) detachGeneration(generation uint64) []func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.listenerGeneration != generation {
		return nil
	}
	unsubs := w.takeListenersLocked()
	w.listenerGeneration++
	return unsubs
}

// takeListenersLocked takes the unsubscribers of every installed value
// listener; the caller holds w.mu.
func (w *changeWiring) takeListenersLocked() []func() {
	unsubs := w.measurementUnsubscribers
	if w.listenerWiring != nil {
		unsubs = append(slices.Clip(unsubs), w.listenerWiring.detachTold)
	}
	w.measurementUnsubscribers = nil
	w.listenerWiring = nil
	return unsubs
}

// detachAll takes the unsubscribers of the value listeners and of the
// switch hooks, and moves the generation on, so a wiring still
// registering detaches itself ([Bridge.detachHostListeners]).
func (w *changeWiring) detachAll() (measurements, switches []func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	measurements = w.takeListenersLocked()
	if hooks := w.switchHooks.Swap(nil); hooks != nil {
		switches = hooks.unsubs
	}
	w.listenerGeneration++
	return measurements, switches
}

// currentSet returns the installed wiring, nil while none is.
func (w *changeWiring) currentSet() *listenerSet {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.listenerWiring
}

// beginInvoke opens the commit of a command against cluster key
// ([invokeCommitTable.begin]).
func (w *changeWiring) beginInvoke(key invokedCluster) { w.invokeCommits.begin(key) }

// endInvoke closes the commit of a command against cluster key
// ([invokeCommitTable.end]).
func (w *changeWiring) endInvoke(key invokedCluster) invokeEnd {
	return w.invokeCommits.end(key)
}

// holds returns the table that holds a controller's write's changes
// ([writeHoldTable]), which locks itself.
func (w *changeWiring) holds() *writeHoldTable { return &w.writeHolds }

// noteEventAccess takes what servers on endpoint state of their events, in
// place of what a server of the same cluster stated there before.
func (w *changeWiring) noteEventAccess(endpoint datatype.EndpointNumber, servers ...contract.ClusterServer) {
	w.eventAccess.note(endpoint, servers...)
}

// eventAccessOf is what the server of cluster on endpoint stated of event,
// zero for nothing.
func (w *changeWiring) eventAccessOf(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) contract.EventAccess {
	return w.eventAccess.of(endpoint, cluster, event)
}
