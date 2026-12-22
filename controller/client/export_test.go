// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"log/slog"
	"net/netip"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// ConnectionStateFor exposes the connection-state decision to the tests.
var ConnectionStateFor = connectionStateFor

// ObserveRequests sets the test seam that sees every subscription request
// the node hands to its interaction — the first one and each refreshed one.
func ObserveRequests(n *Node, f func(interaction.SubscribeRequest)) {
	n.mu.Lock()
	n.requestObserver = f
	n.mu.Unlock()
}

// SaveRecord stores rec as node id's commissioning record.
func SaveRecord(st Store, id string, rec Record) error {
	values, err := rec.encode()
	if err != nil {
		return err
	}
	return st.SaveEntries(context.Background(), id, map[store.SettingKey]entryFields{entryRecord: values})
}

// WaitRegistry waits for the registry's background work (the reactions
// and the label reconciliation) to end. The work it is to cover must have
// started before the call: an Add from a zero counter concurrent with
// Wait is a misuse of sync.WaitGroup ("calls with a positive delta that
// occur when the counter is zero must happen before a Wait",
// sync/waitgroup.go:68-69 at go1.27.4), which the race detector reports
// as a read in Registry.goWork against the write in Wait. In a synctest
// bubble, call synctest.Wait first: a bubble goroutine that parks or
// exits happens before it returns (runtime/synctest.go:89-93,
// runtime/proc.go:4491-4494, and the Wait's acquire at
// runtime/synctest.go:307-311, go1.27.4). Review II, phase 5: the
// alive-order tests waited right after the subscribe, while the
// going-live alive could still start the label reconciliation.
func WaitRegistry(r *Registry) { r.work.Wait() }

// HoldOperation registers a fabric operation of kind on n, as Commission
// and Decommission do, until release is called.
func HoldOperation(r *Registry, n *Node, kind string) (release func(), err error) {
	op, err := r.registerOperation(n, kind)
	if err != nil {
		return nil, err
	}
	return func() {
		r.mu.Lock()
		delete(r.ops, n)
		r.mu.Unlock()
		close(op.done)
	}, nil
}

// SaveSettingsAutoSubscribe sets and stores the node's autoSubscribe.
func SaveSettingsAutoSubscribe(n *Node) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.autoSubscribe = true
	n.saveSettingsLocked()
	return nil
}

// KnownVersions is the version filters a read of req sends — matter.js
// clientStructureOf(peer).injectVersionFilters(request)
// (node/src/testing/node-helpers.ts:544-546, ClientStructure.ts:300-338).
func KnownVersions(n *Node, req interaction.ReadRequest) []im.DataVersionFilter {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.withKnownVersions(newScope(req.Attributes, req.NoFabricFilter), req.DataVersionFilters, false)
}

// CacheFabricFiltered is the fabric filter of the interactions the cache
// takes data from — matter.js clientStructureOf(peer).cacheFabricFiltered.
func CacheFabricFiltered(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.cacheFabricFiltered()
}

// UpdateRecord edits the node's commissioning record and stores it — what
// matter.js does with peer.set({ commissioning: … }).
func UpdateRecord(n *Node, f func(r *Record)) { n.updateRecord(f) }

// MaxEventNumber is the highest event number the node stored —
// matter.js peer.stateOf(NetworkClient).maxEventNumber.
func MaxEventNumber(n *Node) datatype.EventNumber {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.settings.maxEventNumber
}

// DeliverEvent hands e to the node as an event of a report.
func DeliverEvent(n *Node, e interaction.EventData) { n.deliverEvent(context.Background(), &e) }

// ICDTable is the registry's ICD peer table of a fabric — matter.js
// FabricManager.for(index).icd in the IcdClient tests.
func ICDTable(r *Registry, fabricIndex datatype.FabricIndex) *icd.PeerTable {
	return r.icdTable(fabricIndex)
}

// SetICDCounterStart moves the stored registration's counter start, as
// IcdClientTest.ts:188-194 writes state.counterStart.
func SetICDCounterStart(n *Node, start uint32) {
	n.icd.mu.Lock()
	if n.icd.reg != nil {
		n.icd.reg.CounterStart = start
	}
	n.icd.mu.Unlock()
}

// RebaseICDPeer sets the fed peer's counter state and the stored
// registration's, as IcdClientTest.ts:188-194 and :701 write them.
func RebaseICDPeer(n *Node, counterStart, lastOffset uint32) {
	c := n.icd
	c.mu.Lock()
	fed, h := c.fed, c.handler
	if c.reg != nil {
		c.reg.CounterStart, c.reg.LastOffset = counterStart, lastOffset
	}
	c.mu.Unlock()
	if fed == nil {
		return
	}
	t := c.env.table(fed.FabricIndex)
	if e, ok := t.PeerFor(fed.NodeID); ok {
		e.CounterStart, e.LastOffset = counterStart, lastOffset
		t.AddPeer(e, h)
	}
}

// SetICDFedOffset raises the fed peer's replay floor alone, as
// IcdClientTest.ts:698-701 writes fabric.icd.peerFor(..).lastOffset.
func SetICDFedOffset(n *Node, lastOffset uint32) {
	c := n.icd
	c.mu.Lock()
	fed, h := c.fed, c.handler
	c.mu.Unlock()
	t := c.env.table(fed.FabricIndex)
	if e, ok := t.PeerFor(fed.NodeID); ok {
		e.LastOffset = lastOffset
		t.AddPeer(e, h)
	}
}

// SetNewlyCommissioned marks n newly commissioned, so its next Start runs
// the initial read that emits events (NetworkClient.ts:303-308).
func SetNewlyCommissioned(n *Node) {
	n.mu.Lock()
	n.newlyCommissioned = true
	n.mu.Unlock()
}

// PatchRemoveFabric makes r's decommissions call fn in place of their
// RemoveFabric invoke — matter.js patchRemoveFabric
// (DecommissionTest.ts:48-58 at effbe2151), which replaces the peer's
// OperationalCredentialsClient.removeFabric. fn gets the fabric index the
// decommission removes and the invoke it replaces, which it may call with
// any index. The returned restore removes the patch.
func PatchRemoveFabric(r *Registry, fn func(fabricIndex datatype.FabricIndex, invoke func(fabricIndex datatype.FabricIndex) (Result, error)) (Result, error)) (restore func()) {
	r.mu.Lock()
	r.removeFabric = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		r.removeFabric = nil
		r.mu.Unlock()
	}
}

// SetReactionGate sets the test seam every reaction of r to a
// BasicInformation event calls, with the node and the event id, before it
// runs.
func SetReactionGate(r *Registry, gate func(n *Node, event datatype.EventID)) {
	r.mu.Lock()
	r.reactionGate = gate
	r.mu.Unlock()
}

// NoteLeaveOnLatch arms a decommission's leave latch for fabricIndex on n,
// delivers a Leave of fabricIndex to it as a report does — live as the
// report's — and reports whether the latch saw it.
func NoteLeaveOnLatch(r *Registry, n *Node, fabricIndex datatype.FabricIndex, live bool) bool {
	latch := &leaveLatch{fabricIndex: fabricIndex}
	r.mu.Lock()
	r.leaves[n] = latch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.leaves, n)
		r.mu.Unlock()
	}()
	r.noteLeave(n, fabricIndex, live)
	return latch.seen.Load()
}

// EmitLeave delivers a BasicInformation Leave event of fabricIndex to r as
// n's established subscription does (onEvent) and waits for the reaction it starts —
// matter.js's leave.emit on the peer's BasicInformationClient events
// (DecommissionTest.ts:239 at effbe2151).
func EmitLeave(r *Registry, n *Node, fabricIndex datatype.FabricIndex) {
	r.onEvent(n, 0, basicinformation.ClusterID, basicinformation.EventLeave, basicinformation.LeaveEvent{FabricIndex: fabricIndex}, true)
	r.work.Wait()
}

// HoldsDefaultSubscription reports whether n holds a default subscription,
// established or being established; Stop clears it first.
func HoldsDefaultSubscription(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.subOwner != nil
}

// Started reports whether n is started.
func Started(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.started
}

// StoredDefaultSubscription is the default subscription st holds in node
// id's settings, nil when it holds none.
func StoredDefaultSubscription(st Store, id string) (*SubscribeOptions, error) {
	values, err := st.LoadEntry(context.Background(), id, entrySettings)
	if err != nil {
		return nil, err
	}
	s, err := decodeSettings(values)
	return s.defaultSubscription, err
}

// NodeConfig is a node a test builds on its own, outside a registry: the
// per-node fields of nodeSpec beside the template's, flat.
type NodeConfig struct {
	ID                  string
	Peer                *peer.Peer
	Interaction         *interaction.Interaction
	Store               Store
	FlushInterval       time.Duration
	AutoSubscribe       bool
	DefaultSubscription *SubscribeOptions
	NewlyCommissioned   bool
	NoInitialRead       bool
	EventHistory        int
	Logger              *slog.Logger
	Clock               clock.Clock
	Rand                func() float64
	// MaxImageBytes is the node's image quota, as
	// [RegistryConfig].MaxImageBytesPerNode sets it for a registry's.
	MaxImageBytes int

	observe func(*Node)
}

// NewNode builds the node c describes without a registry: no owner and no
// ICD client.
func NewNode(ctx context.Context, c NodeConfig) (*Node, error) {
	return newNode(ctx, nodeSpec{
		Config: Config{FlushInterval: c.FlushInterval, EventHistory: c.EventHistory, Logger: c.Logger, Clock: c.Clock, Rand: c.Rand},
		ID:     c.ID, Peer: c.Peer, Interaction: c.Interaction, Store: c.Store,
		AutoSubscribe: c.AutoSubscribe, DefaultSubscription: c.DefaultSubscription,
		NewlyCommissioned: c.NewlyCommissioned, NoInitialRead: c.NoInitialRead,
		observe: c.observe, maxImageBytes: c.MaxImageBytes,
	})
}

// ApplyBridge hands n a wildcard report of a bridge of plugs plugs: the
// root, an aggregator on endpoint 1, plugs 2 to plugs+1 below it.
func ApplyBridge(n *Node, plugs int) { n.apply(wildcard, &bridge(plugs).r, true) }

// ApplyAsked hands n attribute 0 of ep/cluster holding v, from a read
// whose request names that endpoint and cluster.
func ApplyAsked(n *Node, ep datatype.EndpointNumber, cluster datatype.ClusterID, v spec.Node) {
	b := &report{}
	b.attr(ep, cluster, 0, v, 1)
	n.apply(askedFor(ep, cluster), &b.r, true)
}

// OnRegisterChecked sets the test seam Register calls once its checks
// outside the ICD client's lock passed, before it starts the operation.
func OnRegisterChecked(c *ICDClient, fn func()) {
	c.mu.Lock()
	c.registerChecked = fn
	c.mu.Unlock()
}

// DefaultSubscriptionLatched reports whether the default subscription's
// ActiveChanged latched true before its adoption.
func DefaultSubscriptionLatched(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.subLatched
}

// OnAdoptAnnouncing sets the test seam adoptDefaultSubscription calls
// between adopting a subscription that latched true and announcing it.
func OnAdoptAnnouncing(n *Node, fn func()) {
	n.mu.Lock()
	n.adoptAnnouncing = fn
	n.mu.Unlock()
}

// OnSubOwnerLocking sets the test seam an ender (Stop,
// endDefaultSubscription) calls before it takes the current default
// subscription owner's announce lock.
func OnSubOwnerLocking(n *Node, fn func()) {
	n.mu.Lock()
	n.subOwnerLocking = fn
	n.mu.Unlock()
}

// AwaitICDCommit waits until the registration commit in flight on c, if
// any, has finished: Registered reads true from the commit's persist on,
// before the commit fed the peer to the fabric's table (registerOnPeer).
func AwaitICDCommit(c *ICDClient) {
	c.commitMu.Lock()
	c.commitMu.Unlock() //nolint:gocritic,staticcheck // badLock, SA2001: the empty critical section is the barrier
}

// ICDRegistering reports a registration operation in flight.
func ICDRegistering(c *ICDClient) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.op != nil && c.op.kind == icdRegistering
}

// CompleteOperation runs CompleteCommissioning's fabric operation on n, as
// a second call that passed its check before the first's ForAddress does.
func CompleteOperation(ctx context.Context, r *Registry, n *Node, o CompleteOptions) error {
	addr, _ := n.PeerAddress()
	return r.completeOperation(ctx, n, addr, o)
}

// AddRecordAddress adds a to n's record addresses, as a discovery would.
func AddRecordAddress(n *Node, a netip.AddrPort) {
	n.updateRecord(func(r *Record) {
		r.Addresses = append(r.Addresses, NetworkAddress{IP: a.Addr(), Port: a.Port()})
	})
}
