// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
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

// testRequests stands in for a node's requests: what a case does not set
// goes to the peer.
type testRequests struct {
	peerRequests
	mu        sync.Mutex // guards the fields below
	observe   func(interaction.SubscribeRequest)
	intercept func(r SubscribeRequest, subscribe func() (*Subscription, error)) (*Subscription, error)
	remove    func(fabricIndex datatype.FabricIndex, invoke func(fabricIndex datatype.FabricIndex) (Result, error)) (Result, error)
}

func (q *testRequests) subscribe(ctx context.Context, ia *interaction.Interaction, r SubscribeRequest) (*Subscription, error) {
	if r.Sustain != nil {
		sustain, refresh := *r.Sustain, r.Sustain.RefreshRequest
		sustain.RefreshRequest = func(x SubscribeRequest) SubscribeRequest {
			x = refresh(x)
			q.see(x)
			return x
		}
		r.Sustain = &sustain
	}
	q.see(r)
	q.mu.Lock()
	intercept := q.intercept
	q.mu.Unlock()
	if intercept != nil {
		return intercept(r, func() (*Subscription, error) { return q.peerRequests.subscribe(ctx, ia, r) })
	}
	return q.peerRequests.subscribe(ctx, ia, r)
}

func (q *testRequests) see(r SubscribeRequest) {
	q.mu.Lock()
	observe := q.observe
	q.mu.Unlock()
	if observe != nil {
		observe(r)
	}
}

func (q *testRequests) removeFabric(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) (Result, error) {
	invoke := func(fabricIndex datatype.FabricIndex) (Result, error) {
		return q.peerRequests.removeFabric(ctx, n, fabricIndex)
	}
	q.mu.Lock()
	remove := q.remove
	q.mu.Unlock()
	if remove != nil {
		return remove(fabricIndex, invoke)
	}
	return invoke(fabricIndex)
}

// setRequests changes what stands in for n's requests.
func setRequests(n *Node, set func(q *testRequests)) {
	n.mu.Lock()
	q, ok := n.requests.(*testRequests)
	if !ok {
		q = &testRequests{}
		n.requests = q
	}
	n.mu.Unlock()
	q.mu.Lock()
	defer q.mu.Unlock()
	set(q)
}

// ObserveRequests shows f every subscription request the node makes — the
// first one and each refreshed one. The refreshed requests of a subscription
// made before the first ObserveRequests of n are not seen: a case that needs
// them calls it, with nil, when the node is commissioned.
func ObserveRequests(n *Node, f func(interaction.SubscribeRequest)) {
	setRequests(n, func(q *testRequests) { q.observe = f })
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
// started before the call. In a synctest bubble, call synctest.Wait first:
// the going-live alive could still start the label reconciliation.
func WaitRegistry(r *Registry) { _ = r.work.wait(context.Background(), &r.mu) }

// HoldOperation registers a fabric operation of kind on n, as Commission
// and Decommission do, until release is called.
func HoldOperation(r *Registry, n *Node, kind string) (release func(), err error) {
	for _, k := range []operationKind{opCommission, opDecommission, opCertificateUpdate} {
		if k.String() == kind {
			h, op, err := r.registerOperation(context.Background(), n, k)
			return func() { r.endOperation(h, op) }, err
		}
	}
	return nil, fmt.Errorf("no operation %q", kind)
}

// SaveSettingsAutoSubscribe sets and stores the node's autoSubscribe.
func SaveSettingsAutoSubscribe(n *Node) error {
	n.mu.Lock()
	n.settings.autoSubscribe = true
	w := n.saveSettingsLocked()
	n.mu.Unlock()
	return n.settingsSaved(context.Background(), w)
}

// KnownVersions is the version filters a read of req sends — matter.js
// clientStructureOf(peer).injectVersionFilters(request)
// (node/src/testing/node-helpers.ts:551-553, ClientStructure.ts:300-338).
func KnownVersions(n *Node, req interaction.ReadRequest) []im.DataVersionFilter {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.withKnownVersions(newScope(req.Attributes, req.NoFabricFilter), req.DataVersionFilters, false)
}

// CacheFabricFiltered is matter.js's
// clientStructureOf(peer).cacheFabricFiltered.
func CacheFabricFiltered(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.cacheFabricFiltered()
}

// UpdateRecord edits the node's commissioning record and stores it — what
// matter.js does with peer.set({ commissioning: … }).
func UpdateRecord(n *Node, f func(r *Record)) { _ = n.updateRecord(context.Background(), f) }

// MaxEventNumber is the highest event number the node stored —
// matter.js peer.stateOf(NetworkClient).maxEventNumber.
func MaxEventNumber(n *Node) datatype.EventNumber {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.settings.maxEventNumber
}

// DeliverEvent hands e to the node as an event of a report.
func DeliverEvent(n *Node, e interaction.EventData) { n.deliverEvent(context.Background(), &e, false) }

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
	fed, h := c.fed, c.onCheckIn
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
	fed, h := c.fed, c.onCheckIn
	c.mu.Unlock()
	t := c.env.table(fed.FabricIndex)
	if e, ok := t.PeerFor(fed.NodeID); ok {
		e.LastOffset = lastOffset
		t.AddPeer(e, h)
	}
}

// SetNewlyCommissioned marks n newly commissioned, so its next Start runs
// the initial read that emits events (NetworkClient.ts:304-308).
func SetNewlyCommissioned(n *Node) {
	n.mu.Lock()
	n.newlyCommissioned = true
	n.mu.Unlock()
}

// PatchRemoveFabric makes the decommissions of r's nodes call fn in place of their
// RemoveFabric invoke — matter.js patchRemoveFabric
// (DecommissionTest.ts:48-58 at 2fc8945be), which replaces the peer's
// OperationalCredentialsClient.removeFabric. fn gets the fabric index the
// decommission removes and the invoke it replaces, which it may call with
// any index. The returned restore removes the patch.
func PatchRemoveFabric(r *Registry, fn func(fabricIndex datatype.FabricIndex, invoke func(fabricIndex datatype.FabricIndex) (Result, error)) (Result, error)) (restore func()) {
	patch := func(fn func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error)) {
		for _, n := range r.Nodes() {
			setRequests(n, func(q *testRequests) { q.remove = fn })
		}
	}
	patch(fn)
	return func() { patch(nil) }
}

// LateReaction is r's reaction to the event n is just telling its observers
// of, for the case to run whenever it likes — nil when there is none.
func LateReaction(r *Registry, n *Node, e RecordedEvent) func() {
	return r.reactionTo(n, e.Path.Event, e.Decoded, e.live)
}

// NoteLeaveOnLatch arms a decommission's leave latch for fabricIndex on n,
// delivers a Leave of fabricIndex to it as a report does — live as the
// report's — and reports whether the latch saw it.
func NoteLeaveOnLatch(r *Registry, n *Node, fabricIndex datatype.FabricIndex, live bool) bool {
	r.mu.Lock()
	h := r.heldLocked(n)
	r.mu.Unlock()
	latch, stop := r.watchLeave(h, fabricIndex)
	defer stop()
	r.noteLeave(n, fabricIndex, live)
	return latch.seen.Load()
}

// EmitLeave delivers a BasicInformation Leave event of fabricIndex to r as
// n's established subscription does (onEvent) and waits for the reaction it starts —
// matter.js's leave.emit on the peer's BasicInformationClient events
// (DecommissionTest.ts:239 at 2fc8945be).
func EmitLeave(r *Registry, n *Node, fabricIndex datatype.FabricIndex) {
	r.onEvent(n, 0, basicinformation.ClusterID, basicinformation.EventLeave, basicinformation.LeaveEvent{FabricIndex: fabricIndex}, true)
	WaitRegistry(r)
}

// HoldsDefaultSubscription reports whether n holds a default subscription,
// established or being established; Stop clears it first.
func HoldsDefaultSubscription(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.defaultSub != nil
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

	// observe registers observers before the node reads its store, so a
	// case sees the events of the load (loadCache, ClientStructure.ts:223-276).
	observe func(*Node)
}

// NewNode builds the node c describes without a registry: no owner and no
// ICD client.
func NewNode(ctx context.Context, c NodeConfig) (*Node, error) {
	n := unloadedNode(ctx, nodeSpec{
		Config: Config{FlushInterval: c.FlushInterval, EventHistory: c.EventHistory, Logger: c.Logger, Clock: c.Clock, Rand: c.Rand},
		ID:     c.ID, Store: c.Store, maxImageBytes: c.MaxImageBytes,
	})
	n.bind(c.Peer, c.Interaction)
	n.newlyCommissioned, n.noInitialRead = c.NewlyCommissioned, c.NoInitialRead
	if c.observe != nil {
		c.observe(n)
	}
	if err := n.load(ctx); err != nil {
		return nil, err
	}
	n.mu.Lock()
	changed := c.AutoSubscribe && !n.settings.autoSubscribe || c.DefaultSubscription != nil
	n.settings.autoSubscribe = n.settings.autoSubscribe || c.AutoSubscribe
	if c.DefaultSubscription != nil {
		n.settings.defaultSubscription = c.DefaultSubscription.clone()
	}
	var w *storeWrite
	if changed {
		w = n.saveSettingsLocked()
	}
	n.mu.Unlock()
	err := n.settingsSaved(ctx, w)
	return n, err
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

// ApplyReported applies a subscription's report of attribute 0 of ep/cluster
// holding v with the given version.
func ApplyReported(n *Node, ep datatype.EndpointNumber, cluster datatype.ClusterID, v spec.Node, version uint32) {
	b := (&report{}).attr(ep, cluster, 0, v, version)
	n.applyDeferred(context.Background(), wildcard, &b.r, false, nil)
}

// RegisterChecked is [ICDClient.Register], with checked run between its
// checks of the node and the start of its operation.
func RegisterChecked(ctx context.Context, c *ICDClient, opts ICDRegisterOptions, checked func()) error {
	return c.register(ctx, opts, func() error {
		if err := c.registerPreconditions(); err != nil {
			return err
		}
		checked()
		return nil
	})
}

// DefaultSubscriptionLatched reports whether the default subscription's
// ActiveChanged latched true before its adoption.
func DefaultSubscriptionLatched(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.defaultSub != nil && n.defaultSub.sub == nil && n.defaultSub.active
}

// AwaitICDCommit waits until the registration commit in flight on c, if
// any, has finished: Registered reads true from the commit's persist on,
// before the commit fed the peer to the fabric's table (registerOnPeer).
func AwaitICDCommit(c *ICDClient) {
	c.commitMu.Lock()
	c.commitMu.Unlock() //nolint:gocritic,staticcheck // badLock, SA2001: the empty critical section is the barrier
}

// HoldICDCommits keeps c's registration from changing until release.
func HoldICDCommits(c *ICDClient) (release func()) {
	c.commitMu.Lock()
	return sync.OnceFunc(c.commitMu.Unlock)
}

// ICDUnregisterGoes reports an unregistration that no longer waits for the
// peer.
func ICDUnregisterGoes(c *ICDClient) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.op != nil && c.op.kind == icdUnregistering && c.op.isAwake
}

// ICDOperating reports any operation in flight.
func ICDOperating(c *ICDClient) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.op != nil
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
	unsaved, err := r.completeOperation(ctx, n, addr, o)
	return errors.Join(unsaved, err)
}

// AddRecordAddress adds a to n's record addresses, as a discovery would.
func AddRecordAddress(n *Node, a netip.AddrPort) {
	n.updateRecord(context.Background(), func(r *Record) {
		r.Addresses = append(r.Addresses, NetworkAddress{IP: a.Addr(), Port: a.Port()})
	})
}

// WithRecordAddress is AddRecordAddress until the returned func is called.
func WithRecordAddress(n *Node, a netip.AddrPort) (restore func()) {
	before := n.Record().Addresses
	AddRecordAddress(n, a)
	return func() {
		n.updateRecord(context.Background(), func(r *Record) { r.Addresses = before })
	}
}

// StoredAsLeft reports node id's stored record noting that its device left.
func StoredAsLeft(st Store, id string) (bool, error) {
	values, err := st.LoadEntry(context.Background(), id, entryRecord)
	if err != nil {
		return false, err
	}
	rec, err := decodeRecord(values)
	return rec.leaving, err
}

// PeerLimits are the limits n's interaction has of its peer.
func PeerLimits(n *Node) (interaction.PeerLimits, error) {
	ia, err := n.interaction()
	if err != nil {
		return interaction.PeerLimits{}, err
	}
	return ia.Provider().Limits(), nil
}

// HoldJobs queues a job of n that runs until release, as a host's hook that
// does not return.
func HoldJobs(n *Node, release <-chan struct{}) { n.jobs.add(func() { <-release }) }

// IsStarted reports whether n is online.
func IsStarted(n *Node) bool { return n.isStarted() }

// LoseSessions ends n's sessions with its peer.
func LoseSessions(ctx context.Context, n *Node) {
	n.peer().Disconnect(ctx, errors.New("the session is lost"))
}
