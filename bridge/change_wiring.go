// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"sync"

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
// TestBridgeComponentStateIsPrivate lists for it — the wiring of
// subscribe.go and write_hold.go until they are split — and elsewhere
// through its methods.
//
// measurementUnsubscribers, listenerWiring, listenerGeneration,
// listenerManager and switchUnsubscribers are guarded by the Bridge's mu;
// rewireMu serialises the wirings, quietMu (a leaf) guards quietParked,
// and the two tables lock themselves.
type changeWiring struct {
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
	// rewireMu runs the wirings of the host's value listeners one after
	// the other ([Bridge.rewireMeasurementListeners]); rewireQueuedForTest,
	// set by this package's tests only, is called when a wiring waits for
	// another.
	rewireMu            sync.Mutex
	rewireQueuedForTest func()
	// listenerWiring is the wiring measurementUnsubscribers detach: its
	// memory of the notifiers' last values, which a controller's write
	// brings up to date ([Bridge.settleWrite]).
	listenerWiring *listenerSet
	// quietParked holds the quiet paths a torn-down wiring parked for the
	// next one to take up ([Bridge.parkQuietPath]); guarded by quietMu, a
	// leaf lock.
	quietMu     sync.Mutex
	quietParked map[im.ConcreteAttributePath]*quietPath
	// listenerGeneration counts the wirings of the host's notifiers; a
	// wiring that finds it moved while it registered was overtaken and
	// detaches what it registered ([Bridge.rewireMeasurementListeners]).
	listenerGeneration uint64
	// listenerManager is the subscription manager the latest wiring read
	// ([Bridge.rewireMeasurementListeners]); Start wires again when the
	// manager attached since its initial assembly is another one.
	listenerManager *subscription.Manager
	// switchUnsubscribers holds the unsubscribe closures returned by a
	// gesture source's WireMatterSwitchHandler (contract.SwitchGestureSource)
	// and by a position source's WireMatterSwitchPositions
	// (contract.SwitchPositionSource) for every
	// bridged GenericSwitch endpoint. Drained at the start of each reassemble:
	// the wiring registers update hooks on the underlying press DP(s),
	// and without teardown the hooks would accumulate across
	// reassembles — every physical press would then emit one duplicate
	// Matter event per prior topology rebuild.
	switchUnsubscribers []func()

	// invokeCommits holds the changes cluster servers report while a
	// command runs against their cluster, so the command advances the
	// cluster's DataVersion once ([invokeCommitTable]).
	invokeCommits invokeCommitTable

	// writeHolds holds the changes a host's notifier reports while a
	// controller's write is applied to their endpoint, so the write
	// advances each cluster's DataVersion once ([writeHoldTable]).
	writeHolds writeHoldTable
}

// manager returns the subscription manager the latest wiring read. The
// caller holds the Bridge's mu.
func (w *changeWiring) manager() *subscription.Manager { return w.listenerManager }

// swapSwitchUnsubscribers installs the switch hooks' unsubscribers of a
// new assembly and returns the previous ones. The caller holds the
// Bridge's mu.
func (w *changeWiring) swapSwitchUnsubscribers(next []func()) (stale []func()) {
	stale = w.switchUnsubscribers
	w.switchUnsubscribers = next
	return stale
}

// beginInvoke opens the commit of a command against cluster key
// ([invokeCommitTable.begin]).
func (w *changeWiring) beginInvoke(key invokedCluster) { w.invokeCommits.begin(key) }

// endInvoke closes the commit of a command against cluster key
// ([invokeCommitTable.end]).
func (w *changeWiring) endInvoke(key invokedCluster) (held []datatype.AttributeID, advance bool) {
	return w.invokeCommits.end(key)
}
