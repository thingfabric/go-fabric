// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/internal/inflight"
)

// RegistryConfig is what a [Registry] works with.
type RegistryConfig struct {
	// Store holds every node's image, settings and record; nil is a
	// [MemoryStore].
	Store Store
	// Commissioner commissions the nodes and binds their interactions.
	// Required.
	Commissioner *commissioner.Commissioner
	// Peers is the peer set the commissioner works on. Required.
	Peers *peer.Set
	// Exchanges is the controller's exchange manager. Required.
	Exchanges *exchange.Manager
	// Fabrics are our fabrics — matter.js FabricManager for the registry;
	// the first is the default of a commission. At least one is required.
	Fabrics []*commissioner.Fabric
	// Subscriptions is the controller's subscription registry, the one
	// the commissioner binds.
	Subscriptions *interaction.Subscriptions
	// AutoStart starts every commissioned, enabled node in Start —
	// matter.js NetworkServer.autoStartCommissionedPeers (NetworkServer.ts:242,
	// read by Peers.#nodeOnline, Peers.ts:164-175 at db021da0). matter.js
	// defaults it to true; the registry, a seam below the controller,
	// leaves it to its composer: controller.New sets it unless
	// controller.Config.ManualStart, so the controller's default is
	// matter.js's.
	AutoStart bool
	// Node is the template of every node: its Hooks, Logger, Clock, Rand
	// and FlushInterval. ID, Peer, Interaction and Store are the
	// registry's; the commissioning choices (AutoSubscribe,
	// DefaultSubscription, NewlyCommissioned, NoInitialRead) are a
	// commission's ([CommissionOptions]).
	Node Config
	// HooksFor, when set, returns the hooks of the node with local id in
	// place of Node.Hooks, so a host tells its nodes' callbacks apart.
	HooksFor func(id string) Hooks
	// Logger receives the registry's diagnostics; nil discards them.
	Logger *slog.Logger
	// Clock paces the expiry of discovered addresses and nodes; nil is the
	// system clock.
	Clock exchange.Clock
	// MaxImageBytesPerNode is each node's image quota: the bytes its
	// image is charged, its attribute values in their stored form and what
	// each endpoint, cluster, attribute and TLV element of it holds in
	// memory ([DefaultMaxImageBytesPerNode]). A report
	// that would raise a node's image above it is not applied, and an
	// image stored above it is cut back to what the node's structure
	// names when it loads. Zero or less is [DefaultMaxImageBytesPerNode].
	MaxImageBytesPerNode int
}

// Errors of a [Registry].
var (
	// ErrFabricOperationInProgress: a commission, decommission or
	// certificate update of the node is already running — matter.js
	// FabricOperationInProgressError (packages/node/src/node/client/Peers.ts:88-92,
	// :642-647 at b25ed960).
	ErrFabricOperationInProgress = errors.New("client: a commission, decommission or certificate update of the node is already in progress")
	// ErrNotCommissioned: the node has no peer address
	// (CommissioningClient.ts:343-345); an unbound node's interactions
	// fail with it too.
	ErrNotCommissioned = errors.New("client: node is not commissioned")
	// ErrAlreadyCommissioned: a commission of a node with a peer address
	// (CommissioningClient.ts:173-175).
	ErrAlreadyCommissioned = errors.New("client: node is already commissioned")
	// ErrNotLocated: a commission without an address
	// (CommissioningClient.ts:220-223).
	ErrNotLocated = errors.New("client: node has not been located")
	// ErrForeignFabric: a peer address of a fabric we do not belong to
	// (Peers.ts:446-448).
	ErrForeignFabric = errors.New("client: peer address of a fabric we do not belong to")
)

// idPrefix is the prefix of an allocated local id — matter.js
// CLIENT_ID_PREFIX (storage/client/ClientNodeStores.ts:23).
const idPrefix = "peer"

// Registry is the controller's set of client nodes — matter.js Peers
// (node/client/Peers.ts:93-933 at db021da0), the ServerNode's container
// of ClientNodes: it restores every stored node, starts the commissioned
// ones, allocates local ids, finds or creates a node for a discovered
// device or a peer address, serializes commission and decommission per
// node, culls expired commissionable nodes and addresses, and reacts to a
// peer's BasicInformation events. It owns its nodes: a node is created
// and deleted through it. It is safe for concurrent use.
//
// A node whose fabric another administrator removed while no subscription
// to it was active stays commissioned, and commissioning the device again
// finds that node by its commissionable instance and is refused with
// [ErrAlreadyCommissioned] until the node is erased — as matter.js at
// db021da0: a leave event without an active subscription is ignored
// (Peers.ts:856-863), Peers.forDescriptor hands out the node the
// descriptor matches (Peers.ts:371-390; its `find` is Peers.ts:981-991,
// the ClientNodeFactory implementation),
// and CommissioningClient.commission refuses a node with a peer address
// (CommissioningClient.ts:204-209).
type Registry struct {
	cfg   RegistryConfig
	log   *slog.Logger
	clock exchange.Clock
	store Store
	// inflight counts the registry's reactions (internal/inflight
	// RegistryReactions): the group the clock carries, nil outside a
	// fabrictest site.
	inflight *inflight.Group
	// reactionGate is a test seam, under mu, nil in production: a
	// reaction to a BasicInformation event (goReaction) calls it with the
	// node and the event id before it runs, so a test can hold the
	// reaction past the moment the node's subscription became
	// established (issue #628).
	reactionGate func(n *Node, event datatype.EventID)

	// op is matter.js Peers.#mutex (Peers.ts:91): it serializes the
	// registration of a fabric operation, ForAddress's creation, the cull,
	// a leave and Erase (D8).
	op sync.Mutex

	// mu guards bound, closed, nextID and nodes.
	mu     sync.Mutex
	nodes  []*Node
	bound  map[*Node]func()
	ops    map[*Node]*fabricOp
	leaves map[*Node]*leaveLatch
	nextID int
	timer  exchange.Timer
	closed bool
	// removeFabric, when set, stands between a decommission and its
	// RemoveFabric invoke: the test seam of matter.js's patchRemoveFabric
	// (DecommissionTest.ts:48-58 at db91886c), set only by
	// export_test.go's PatchRemoveFabric. Nil invokes directly.
	removeFabric func(fabricIndex datatype.FabricIndex, invoke func(fabricIndex datatype.FabricIndex) (Result, error)) (Result, error)

	// icdMu guards icdTables, the ICD state of our fabrics — matter.js
	// Fabric.icd (FabricIcd.ts), one peer table per fabric.
	icdMu     sync.Mutex
	icdTables map[datatype.FabricIndex]*icd.PeerTable

	// ctx ends the registry's background work on Close.
	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup
}

// NewRegistry builds the registry and restores every node its store holds
// — Peers.initialize (Peers.ts:123-152): synchronous, nothing started. A
// commissioned node's protocol peer is bound from its record
// (CommissioningClient.ts:139-142, #bindPeer :685-714). A node that fails
// to load is logged and skipped (:141-147). The id counter moves past
// every stored "peerN" (ClientNodeStores.ts:44-54).
func NewRegistry(cfg RegistryConfig) (*Registry, error) {
	switch {
	case cfg.Commissioner == nil:
		return nil, fmt.Errorf("%w: no Commissioner", ErrConfig)
	case cfg.Peers == nil:
		return nil, fmt.Errorf("%w: no Peers", ErrConfig)
	case cfg.Exchanges == nil:
		return nil, fmt.Errorf("%w: no Exchanges", ErrConfig)
	case len(cfg.Fabrics) == 0 || slices.Contains(cfg.Fabrics, nil):
		return nil, fmt.Errorf("%w: no Fabrics", ErrConfig)
	}
	r := &Registry{cfg: cfg, log: cfg.Logger, clock: cfg.Clock, store: cfg.Store, bound: map[*Node]func(){}, ops: map[*Node]*fabricOp{}, leaves: map[*Node]*leaveLatch{}, nextID: 1}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.clock == nil {
		r.clock = exchange.SystemClock{}
	}
	r.inflight = inflight.Of(r.clock)
	if r.store == nil {
		r.store = &MemoryStore{}
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.icdTables = map[datatype.FabricIndex]*icd.PeerTable{}
	// Check-Ins arrive unsecured on the exchange manager
	// (SecureChannelProtocol.ts:135-166).
	cfg.Exchanges.SetCheckInReceiver(r.receiveCheckIn)
	ids, err := r.store.NodeIDs()
	if err != nil {
		return nil, fmt.Errorf("client: registry: %w", err)
	}
	for _, id := range ids {
		r.reserveID(id)
		n, stored, err := r.restore(id)
		if err != nil {
			// A node that cannot load is kept, unavailable, with the
			// cause — its id stays visible and the others load
			// (Peers.ts:144-161 at db021da0).
			r.log.Warn("matter.controller.client.registry.load_failed", slog.String("node", id), slog.Any("err", err))
			if n, err = r.unavailable(id, stored, err); err != nil {
				continue
			}
		}
		r.add(n)
	}
	return r, nil
}

// reserveID keeps the counter ahead of a stored "peerN" — the leading
// digits, as Number.parseInt reads them (ClientNodeStores.ts:48-54).
func (r *Registry) reserveID(id string) {
	rest, ok := strings.CutPrefix(id, idPrefix)
	if !ok {
		return
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if num, err := strconv.Atoi(rest[:end]); err == nil && r.nextID <= num {
		r.nextID = num + 1
	}
}

// allocateIDLocked is ClientNodeStores.allocateId (:77-81), past any id
// a node already holds (review II, R2-P1-ctl-01). The caller holds mu.
func (r *Registry) allocateIDLocked() string {
	for {
		id := idPrefix + strconv.Itoa(r.nextID)
		r.nextID++
		if !slices.ContainsFunc(r.nodes, func(n *Node) bool { return n.ID() == id }) {
			return id
		}
	}
}

// nodeConfig is the template with the registry's fields and hooks
// (hooksFor): every node the registry builds carries them, a node that
// failed to load as well (R3-fsm-3801), so a chain the host passes as
// HooksFor sees its Deleted. The caller sets holder to the node it built.
func (r *Registry) nodeConfig(id string) (Config, *nodeHolder) {
	cfg := r.cfg.Node
	cfg.ID, cfg.Store, cfg.Peer, cfg.Interaction = id, r.store, nil, nil
	holder := &nodeHolder{}
	cfg.Hooks = r.hooksFor(id, holder)
	cfg.maxImageBytes = r.cfg.MaxImageBytesPerNode
	cfg.AutoSubscribe, cfg.DefaultSubscription, cfg.NewlyCommissioned, cfg.NoInitialRead = false, nil, false, false
	if cfg.Logger == nil {
		cfg.Logger = r.log
	}
	return cfg, holder
}

// restore builds a stored node, bound to its peer when its record has a
// peer address. addr is the record's peer address field decoded alone,
// also when restore fails on another field or on the peer.
func (r *Registry) restore(id string) (n *Node, addr *PeerAddress, err error) {
	stored, err := r.store.Load(id)
	if err != nil {
		return nil, nil, err
	}
	var rec Record
	for _, ep := range stored {
		for _, c := range ep.Clusters {
			if ep.Number == 0 && c.ID == recordCluster {
				addr = storedPeerAddress(c.Values)
				if rec, err = decodeRecord(c.Values); err != nil {
					return nil, addr, err
				}
			}
		}
	}
	var p *peer.Peer
	if rec.PeerAddress != nil {
		if p, err = r.cfg.Peers.AddKnownPeer(rec.knownDescriptor()); err != nil {
			return nil, addr, err
		}
	}
	n, err = r.build(id, p)
	return n, addr, err
}

// storedPeerAddress is the peer address field of a stored record decoded
// on its own, nil when it is absent or does not decode. Mirrors matter.js
// packages/node/src/node/ClientNode.ts:408-418 at db91886c
// (ClientNode.peerAddress): with the commissioning state not loaded, the
// address is read from storage, whatever else the state holds.
func storedPeerAddress(values map[datatype.AttributeID][]byte) *PeerAddress {
	b := values[recPeerAddress]
	if b == nil {
		return nil
	}
	v, err := decodeValue(b)
	if err != nil {
		return nil
	}
	var rec Record
	if rec.decodeField(recPeerAddress, v) != nil {
		return nil
	}
	return rec.PeerAddress
}

// unavailable is the node of id that failed to load with cause: no image,
// no peer, its store untouched until it is erased (Delete, Forget), its
// Start and LoadError the cause, its PeerAddress stored, the address its
// stored record names (nil for none), its hooks the registry's.
func (r *Registry) unavailable(id string, stored *PeerAddress, cause error) (*Node, error) {
	cfg, holder := r.nodeConfig(id)
	cfg.Store = unavailableStore{r.store}
	n, err := newNode(cfg)
	if err != nil {
		return nil, err
	}
	holder.set(n)
	n.loadErr = fmt.Errorf("%w: %q: %w", ErrLoadFailed, id, cause)
	n.storedAddr = stored
	return n, nil
}

// unavailableStore is a failed node's view of the store: it reads and
// writes nothing, so the stored data stays as it was, and erases.
type unavailableStore struct{ Store }

func (unavailableStore) Load(string) ([]StoredEndpoint, error) { return nil, nil }

func (unavailableStore) Save(string, datatype.EndpointNumber, datatype.ClusterID, map[datatype.AttributeID][]byte, *datatype.DataVersion) error {
	return nil
}

func (unavailableStore) EraseCluster(string, datatype.EndpointNumber, datatype.ClusterID) error {
	return nil
}

func (unavailableStore) EraseEndpoint(string, datatype.EndpointNumber) error { return nil }

// build creates a node of id, bound to p when it is not nil, its hooks
// the registry's.
func (r *Registry) build(id string, p *peer.Peer) (*Node, error) {
	cfg, holder := r.nodeConfig(id)
	n, err := newNode(cfg)
	if err != nil {
		return nil, err
	}
	holder.set(n)
	n.icd = newICDClient(n, icdEnv{table: r.icdTable, ownNodeID: r.ownNodeID})
	if err := n.icd.load(n.storedICD); err != nil {
		return nil, fmt.Errorf("client: loading node %q: icd registration: %w", id, err)
	}
	n.storedICD = nil
	if n.Record().DiscoveredAt.IsZero() {
		// CommissioningClient.initialize (CommissioningClient.ts:125-127).
		now := r.clock.Now()
		n.warnUnsaved(n.updateRecord(func(rec *Record) { rec.DiscoveredAt = now }))
	}
	if p != nil {
		r.bindPeer(n, p)
		// The Check-In receive path of a stored registration is re-armed
		// with the registry (IcdClient.ts:107-115, :413-420).
		n.icd.restoreReceivePath()
	}
	return n, nil
}

// icdTable is the ICD peer table of our fabric index, nil for a fabric we
// do not have.
func (r *Registry) icdTable(fabricIndex datatype.FabricIndex) *icd.PeerTable {
	if r.fabricByIndex(fabricIndex) == nil {
		return nil
	}
	r.icdMu.Lock()
	defer r.icdMu.Unlock()
	t := r.icdTables[fabricIndex]
	if t == nil {
		t = icd.NewPeerTable(r.clock, r.log)
		r.icdTables[fabricIndex] = t
	}
	return t
}

// ownNodeID is our node id on the fabric (IcdClient.ts:715-724, fabric.nodeId).
func (r *Registry) ownNodeID(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool) {
	f := r.fabricByIndex(fabricIndex)
	if f == nil || f.Identity == nil {
		return 0, false
	}
	return f.Identity.NodeID, true
}

// receiveCheckIn trial-decrypts a Check-In against every fabric with ICD
// peers and reports whether one matched. Mirrors matter.js
// SecureChannelProtocol.ts:150-166 (#handleIcdCheckIn).
func (r *Registry) receiveCheckIn(payload []byte) bool {
	r.icdMu.Lock()
	tables := make([]*icd.PeerTable, 0, len(r.icdTables))
	for _, t := range r.icdTables {
		tables = append(tables, t)
	}
	r.icdMu.Unlock()
	for _, t := range tables {
		if !t.HasPeers() {
			continue
		}
		ok, err := t.ProcessCheckIn(payload)
		if err != nil {
			r.log.Warn("matter.controller.client.icd_checkin_failed", slog.Any("err", err))
			continue
		}
		if ok {
			return true
		}
	}
	return false
}

// nodeHolder hands a node's wrapped hooks the node they belong to.
type nodeHolder struct {
	// mu guards n.
	mu sync.Mutex
	n  *Node
}

func (h *nodeHolder) set(n *Node) {
	h.mu.Lock()
	h.n = n
	h.mu.Unlock()
}

func (h *nodeHolder) get() *Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// bindPeer couples the node with its protocol peer — #bindPeer
// (CommissioningClient.ts:685-714): the node's peer and interaction are
// set, and the record follows the peer's descriptor (#update, :721-741)
// on every descriptor save (peer.updated, :711) and whenever the peer
// takes a session.
func (r *Registry) bindPeer(n *Node, p *peer.Peer) {
	n.bind(p, r.cfg.Commissioner.Interaction(p))
	// The peer's physical property the session parameters read
	// (Peer.ts:305-315).
	p.SetLongIdleTimeOperating(func() bool { return n.Properties().LongIdleTimeOperating })
	// The peer's medium selects its network profile: matter.js sets the
	// peer's physicalProperties from the client node at startup
	// (packages/node/src/behavior/system/network/NetworkClient.ts:71 at
	// db91886c).
	p.SetMedium(func() peer.Medium { return n.Properties().Medium() })
	follow := func() {
		d := p.Descriptor()
		n.warnUnsaved(n.updateRecord(func(rec *Record) { rec.applyPeer(d) }))
	}
	stopAdded := p.OnSessionAdded(func(*exchange.Session) { follow() })
	stopUpdated := p.OnUpdated(follow)
	stop := func() { stopAdded(); stopUpdated() }
	r.mu.Lock()
	if old := r.bound[n]; old != nil {
		old()
	}
	r.bound[n] = stop
	r.mu.Unlock()
}

// unbindPeer stops following the node's peer (#unbindPeer, :746-763).
func (r *Registry) unbindPeer(n *Node) {
	r.mu.Lock()
	stop := r.bound[n]
	delete(r.bound, n)
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// add makes n one of the registry's nodes and manages the expiry timer
// (Peers.ts:433-437, #handlePeerAdded :536-541).
func (r *Registry) add(n *Node) {
	r.mu.Lock()
	r.nodes = append(r.nodes, n)
	r.mu.Unlock()
	r.manageExpiration()
}

// remove drops n and manages the expiry timer (Peers.ts:112 at db021da0),
// then runs n's Deleted hook — once, for a node the registry held (review
// II, R2-P1-ctl-05).
func (r *Registry) remove(n *Node) {
	r.mu.Lock()
	held := len(r.nodes)
	r.nodes = slices.DeleteFunc(r.nodes, func(x *Node) bool { return x == n })
	removed := len(r.nodes) < held
	r.mu.Unlock()
	r.manageExpiration()
	if h := n.cfg.Hooks.Deleted; removed && h != nil {
		h()
	}
}

// Forget drops n from the registry and the database without reaching it:
// its subscriptions close, its rows and its peer go. For a node that no
// longer exists — the controller's former own node (phase 37) — or a node
// that failed to load, which no fabric operation touches; not for a node
// still on the fabric, which [Node.Decommission] removes from both sides. A store that fails to erase the rows is returned and the node,
// closed, stays in the registry, so a Forget again retries the erase.
func (r *Registry) Forget(ctx context.Context, n *Node) error { return r.deleteNode(ctx, n, nil) }

// deleteNode deletes a node — matter.js ClientNode.delete
// (packages/node/src/node/ClientNode.ts:251-263 at b25ed960; the protocol
// peer of the address read first, :252, deleted in the finally, :256-262):
// it is closed and forgotten, its store erased, and the protocol peer of
// addr (the node's peer address when nil) deleted even when the teardown
// failed. A node whose teardown failed stays in the registry.
func (r *Registry) deleteNode(ctx context.Context, n *Node, addr *PeerAddress) error {
	if addr == nil {
		if a, ok := n.PeerAddress(); ok {
			addr = &a
		}
	}
	r.unbindPeer(n)
	// The node leaves without a decommission here as well: its ICD client
	// takes the peer out of the fabric's ICD table (review II,
	// R2-P6-store-2354).
	if n.icd != nil {
		n.icd.onDeleted()
	}
	err := n.Close(ctx)
	// The node's interaction closes with it (ClientNode.ts:291-300,
	// cancelWithMutex: interaction.close()): every subscription of the peer
	// goes — the default one closed with Stop, the host's own here, a
	// sustained one included. ClientInteraction.close closes the active,
	// user-facing set (ClientInteraction.ts:264-282, "a sustained
	// subscription would otherwise retry forever"); CloseForPeer would only
	// close the inner subscriptions so they are re-established
	// (ClientSubscriptions.ts:160-171) (W4-ctlim-03).
	if ia, ierr := n.interaction(); ierr == nil {
		ia.CloseSubscriptions()
	}
	if err == nil {
		err = n.Erase(ctx)
	}
	if addr != nil {
		if p := r.cfg.Peers.Get(*addr); p != nil {
			p.Delete(ctx)
		}
	}
	if err != nil {
		return err
	}
	r.remove(n)
	return nil
}

// Start brings the registry online — Peers.#nodeOnline (Peers.ts:154-169):
// with AutoStart every commissioned, enabled node is started in turn, an
// error logged and the next one started (:157-165); then the expiry timer
// is managed (:168).
func (r *Registry) Start(ctx context.Context) error {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if r.cfg.AutoStart {
		for _, n := range r.Nodes() {
			if !n.IsCommissioned() || n.Disabled() {
				continue
			}
			if err := n.Start(ctx); err != nil {
				r.log.Warn("matter.controller.client.registry.start_failed", slog.String("node", n.ID()), slog.Any("err", err))
			}
		}
	}
	r.manageExpiration()
	return nil
}

// Stop takes the registry offline — Peers.#nodeOffline (Peers.ts:171-176):
// the expiry timer is cancelled and every node stopped in turn. It returns
// the nodes' errors joined: a node whose stop outlasted ctx is offline and
// completes its stop by itself ([Node.Stop]); a second Stop stops every
// node again and waits, within its own ctx, for those.
func (r *Registry) Stop(ctx context.Context) error {
	r.cancelExpiration()
	nodes := r.Nodes()
	errs := make([]error, 0, len(nodes))
	for _, n := range nodes {
		errs = append(errs, n.Stop(ctx))
	}
	return errors.Join(errs...)
}

// Close closes the registry and its nodes — Peers.close (Peers.ts:516-527):
// closed, the expiry timer cancelled, the running fabric operations'
// registrations and the cull drained, every node closed. The stored nodes
// stay. It is idempotent.
//
// It returns the nodes' errors joined. A node whose stop outlasted ctx is
// closed and offline, with no flush timer armed, and completes its stop —
// the queued report jobs, then the store's final flush — by itself
// ([Node.Stop]); a host that closes its database right after such a Close
// loses that flush, and nothing of the registry writes to the database
// again once the node's queue has ended. A second Close closes the nodes
// again and waits, within its own ctx, for the stops the first could not
// wait for; it returns nil once every node's stop is complete.
func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return r.closeNodes(ctx)
	}
	r.closed = true
	r.mu.Unlock()
	r.cancelExpiration()
	// The registry's context ends before the drain: a reaction holds the
	// fabric-operation lock while it deletes its node on that context, and
	// a node whose stop is held would keep it, and this Close, past ctx
	// (review II, R2-P6-err-2309). Such a node stays closed and in the
	// registry, its delete left to a later Forget.
	r.cancel()
	// The drain of Peers.ts:522: no registration, cull or leave runs past
	// this point.
	func() {
		r.op.Lock()
		defer r.op.Unlock()
	}()
	r.work.Wait()
	err := r.closeNodes(ctx)
	// The fabrics' ICD state goes with the registry (Fabric.ts:308-311).
	r.cfg.Exchanges.SetCheckInReceiver(nil)
	r.icdMu.Lock()
	for _, t := range r.icdTables {
		t.Close()
	}
	r.icdMu.Unlock()
	return err
}

// closeNodes stops following each node's peer and closes the node, in
// turn, and joins the nodes' errors. Closing a closed node waits for what
// is left of its stop ([Node.Close]).
func (r *Registry) closeNodes(ctx context.Context) error {
	nodes := r.Nodes()
	errs := make([]error, 0, len(nodes))
	for _, n := range nodes {
		r.unbindPeer(n)
		errs = append(errs, n.Close(ctx))
	}
	return errors.Join(errs...)
}

// Erase deletes every node — Peers.erase (Peers.ts:495-514): one that
// cannot be deleted is closed and dropped instead, its stored data left,
// the failures logged.
func (r *Registry) Erase(ctx context.Context) {
	r.op.Lock()
	defer r.op.Unlock()
	for _, n := range r.Nodes() {
		err := r.deleteNode(ctx, n, nil)
		if err == nil {
			continue
		}
		r.log.Warn("matter.controller.client.registry.delete_failed", slog.String("node", n.ID()), slog.Any("err", err))
		if err := n.Close(ctx); err != nil {
			r.log.Warn("matter.controller.client.registry.close_failed", slog.String("node", n.ID()), slog.Any("err", err))
		}
		r.remove(n)
	}
}

// Nodes are the registry's nodes in the order they joined.
func (r *Registry) Nodes() []*Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.nodes)
}

// Commissioned are the commissioned operational nodes ([Node.IsCommissioned])
// — a group address names no commissioned node, and a node that failed to
// load is none — Peers.commissioned (packages/node/src/node/client/
// Peers.ts:416-419 at db91886c: nodeType "client" and
// lifecycle.isCommissioned).
func (r *Registry) Commissioned() []*Node {
	var out []*Node
	for _, n := range r.Nodes() {
		if a, ok := n.commissionedAddress(); ok && !isGroupNodeID(a.NodeID) {
			out = append(out, n)
		}
	}
	return out
}

// isGroupNodeID reports a Group Node ID, 0xFFFF_FFFF_FFFF_xxxx — matter.js
// NodeId.fromGroupId (packages/types/src/datatype/NodeId.ts:62-64).
func isGroupNodeID(id datatype.NodeID) bool { return id&0xFFFF_FFFF_FFFF_0000 == 0xFFFF_FFFF_FFFF_0000 }

// Get is the node of local id, nil when there is none.
//
// A local id is not an identity: once a node is gone and its data erased,
// a node created later may receive the same id (ClientNodeStores.ts:71-75).
// Hold a node by its peer address ([Registry.GetByAddress]) for anything
// that outlives a commissioning — and even an address names one device
// only while it stays commissioned (Peers.ts:402-411).
func (r *Registry) Get(id string) *Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.nodes {
		if n.ID() == id {
			return n
		}
	}
	return nil
}

// GetByAddress is the node with peer address addr ([Node.PeerAddress]),
// nil when there is none: a commissioned node, or a node that failed to
// load whose stored record names addr. Mirrors matter.js
// packages/node/src/node/client/Peers.ts:421-445 at db91886c (Peers.get by
// address, through ClientNode.peerAddress).
func (r *Registry) GetByAddress(addr PeerAddress) *Node {
	for _, n := range r.Nodes() {
		if a, ok := n.PeerAddress(); ok && a == addr {
			return n
		}
	}
	return nil
}

// Size is the number of nodes.
func (r *Registry) Size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.nodes)
}

// fabricByIndex is the fabric of our index, nil when we have none —
// FabricManager.maybeFor (NetworkClient.ts:443).
func (r *Registry) fabricByIndex(index datatype.FabricIndex) *commissioner.Fabric {
	for _, f := range r.cfg.Fabrics {
		if f.FabricIndex == index {
			return f
		}
	}
	return nil
}

// ForAddress is the node of peer address addr, created when there is none
// — Peers.forAddress (Peers.ts:458-499 at db021da0): the address must be
// on one of our fabrics (:459-461); the creation is serialized (:468-471);
// a new node takes id when given (:477-483, :960; reserved, so no
// allocation hands it out again) and an allocated one otherwise, joins
// the registry and takes the address, bound to its peer but neither
// started nor auto-subscribed (:487-495). A record that could not be saved
// returns the node with [ErrNotPersisted]; it is in the registry all the
// same.
func (r *Registry) ForAddress(addr PeerAddress, id string) (*Node, error) {
	if r.fabricByIndex(addr.FabricIndex) == nil {
		return nil, ErrForeignFabric
	}
	if n := r.GetByAddress(addr); n != nil {
		return n, nil
	}
	r.op.Lock()
	defer r.op.Unlock()
	if n := r.GetByAddress(addr); n != nil {
		return n, nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrClosed
	}
	if id == "" {
		id = r.allocateIDLocked()
	} else if slices.ContainsFunc(r.nodes, func(n *Node) bool { return n.ID() == id }) {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: id %q is taken", ErrConfig, id)
	} else {
		// A caller-chosen id is reserved as a stored one is, so the
		// counter never hands it to a second node (review II,
		// R2-P1-ctl-01; ahead of matter.js, whose Peers.ts:960 takes
		// options.id and whose ClientNodeStores.ts:77-81 allocateId
		// reserves no preassigned id, at db021da0; by_design
		// BD-Matter-ReservedLocalIDs).
		r.reserveID(id)
	}
	r.mu.Unlock()
	p, err := r.cfg.Peers.For(addr)
	if err != nil {
		return nil, err
	}
	n, err := r.build(id, nil)
	if err != nil {
		return nil, err
	}
	perr := n.updateRecord(func(rec *Record) {
		a := addr
		rec.PeerAddress = &a
	})
	r.bindPeer(n, p)
	r.add(n)
	return n, perr
}

// hooksFor are a node's hooks: the host's, wrapped by the registry's
// reactions (D6 of brief AL): the registry's work for an event runs
// before the host's Event.
func (r *Registry) hooksFor(id string, holder *nodeHolder) Hooks {
	h := r.cfg.Node.Hooks
	if r.cfg.HooksFor != nil {
		h = r.cfg.HooksFor(id)
	}
	host := h.Event
	h.Event = func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e EventData, value any) {
		if n := holder.get(); n != nil {
			r.onEvent(n, endpoint, cluster, event, value, n.deliveryLive.Load())
		}
		if host != nil {
			host(endpoint, cluster, event, e, value)
		}
	}
	hostAlive := h.SubscriptionAlive
	h.SubscriptionAlive = func() {
		if n := holder.get(); n != nil && n.latchLabel() {
			r.goWork(func() { r.reconcileLabel(n) })
		}
		if hostAlive != nil {
			hostAlive()
		}
	}
	return h
}
