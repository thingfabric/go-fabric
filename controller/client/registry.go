// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/store"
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
	// matter.js NetworkServer.autoStartCommissionedPeers (NetworkServer.ts:248,
	// read by Peers.#nodeOnline, Peers.ts:170-181 at 2fc8945be). A disabled
	// node stays stopped, where matter.js's connect() enables it
	// (packages/matter.js/src/CommissioningController.ts:679-680). matter.js
	// defaults it to true; the registry, a seam below the controller,
	// leaves it to its composer. controller.New always sets it:
	// controller.Config.ManualStart decides only whether New calls Start,
	// and a ManualStart program's own Start then starts the nodes, as
	// matter.js's autoConnect: false leaves them to a later connect()
	// (packages/matter.js/src/CommissioningController.ts:878-880; #729).
	AutoStart bool
	// Node is the template of every node: its FlushInterval,
	// EventHistory, Logger, Clock and Rand.
	Node Config
	// Logger receives the registry's diagnostics; nil discards them.
	Logger *slog.Logger
	// Clock paces the expiry of discovered addresses and nodes; nil is the
	// system clock.
	Clock clock.Clock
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
	// ErrFabricOperationInProgress: the node has a fabric operation running,
	// and takes one at a time — matter.js FabricOperationInProgressError
	// (packages/node/src/node/client/Peers.ts:92, thrown at Peers.ts:642-647,
	// 2fc8945be).
	ErrFabricOperationInProgress = errors.New("client: a commission, decommission or certificate update of the node is already in progress")
	// ErrNotCommissioned: the node has no peer address
	// (CommissioningClient.ts:391-393); an unbound node's interactions
	// fail with it too.
	ErrNotCommissioned = errors.New("client: node is not commissioned")
	// ErrAlreadyCommissioned: a commission of a node with a peer address
	// (CommissioningClient.ts:221-223).
	ErrAlreadyCommissioned = errors.New("client: node is already commissioned")
	// ErrNotLocated: a commission without an address
	// (CommissioningClient.ts:268-271).
	ErrNotLocated = errors.New("client: node has not been located")
	// ErrForeignFabric: a peer address of a fabric that is not ours
	// (Peers.ts:464-466).
	ErrForeignFabric = errors.New("client: the peer address names a fabric that is not ours")
)

// idPrefix is the prefix of an allocated local id — matter.js
// CLIENT_ID_PREFIX (storage/client/ClientNodeStores.ts:23).
const idPrefix = "peer"

// Registry is the controller's set of client nodes — matter.js Peers
// (node/client/Peers.ts:99-949 at 2fc8945be), the ServerNode's container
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
// 2fc8945be: a leave event without an active subscription is ignored
// (Peers.ts:874-881), Peers.forDescriptor hands out the node the
// descriptor matches (Peers.ts:377-396; its `find` is Peers.ts:997-1007,
// the ClientNodeFactory implementation),
// and CommissioningClient.commission refuses a node with a peer address
// (CommissioningClient.ts:218-223).
type Registry struct {
	cfg RegistryConfig
	// on are the observers of every node the registry holds
	// (observers.go).
	on    registryObservers
	log   *slog.Logger
	clock clock.Clock
	store Store
	// inflight counts the registry's reactions (internal/inflight
	// RegistryReactions): the group the clock carries, nil outside a
	// fabrictest site.
	inflight *inflight.Group
	// mu guards the registry's table: closed, held, creating, joined,
	// nextID, timer, work, operations and peersGoing (held.go). Where matter.js queues its
	// work on Peers.#mutex (Peers.ts:102), the entries of the table keep
	// out of each other's way.
	mu sync.Mutex
	// held are the nodes in the order they joined; joined counts them.
	held   ordered.Map[string, *held] // by local id, in the order they joined
	joined uint64
	// addresses finds the nodes of held by their peer address. It has a lock
	// of its own, taken under mu or a node's.
	addresses addressIndex
	creating  []*creation
	nextID    int
	// work counts the reactions, the removals and the creations.
	work activity
	// operations counts the fabric operations.
	operations activity
	// peersGoing are the addresses whose protocol peer is being deleted.
	peersGoing map[PeerAddress]chan struct{}
	timer      clock.Timer
	closed     bool

	// icdMu guards icdTables, the ICD state of our fabrics — matter.js
	// Fabric.icd (FabricIcd.ts), one peer table per fabric.
	icdMu     sync.Mutex
	icdTables map[datatype.FabricIndex]*icd.PeerTable

	// ctx ends the registry's background work on Close.
	ctx    context.Context
	cancel context.CancelFunc
}

// NewRegistry builds the registry and restores every node its store holds
// — Peers.initialize (Peers.ts:139-168): synchronous, nothing started. A
// commissioned node's protocol peer is bound from its record
// (CommissioningClient.ts:187-190, #bindPeer :810-839). A node that fails
// to load is logged and kept, unavailable (Peers.ts:157-166). The id counter
// moves past every stored "peerN" (ClientNodeStores.ts:44-54). ctx bounds the
// load from cfg.Store.
func NewRegistry(ctx context.Context, cfg RegistryConfig) (*Registry, error) {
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
	r := &Registry{cfg: cfg, log: cfg.Logger, clock: cfg.Clock, store: cfg.Store, nextID: 1, peersGoing: map[PeerAddress]chan struct{}{}}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.clock == nil {
		r.clock = clock.System{}
	}
	r.inflight = inflight.Of(r.clock)
	if r.store == nil {
		r.store = &MemoryStore{}
	}
	r.ctx, r.cancel = context.WithCancel(context.WithoutCancel(ctx))
	r.icdTables = map[datatype.FabricIndex]*icd.PeerTable{}
	// Check-Ins arrive unsecured on the exchange manager
	// (SecureChannelProtocol.ts:135-166).
	cfg.Exchanges.SetCheckInReceiver(r.receiveCheckIn)
	ids, err := r.store.NodeIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("client: registry: %w", err)
	}
	for _, id := range ids {
		r.reserveID(id)
		h, stored, err := r.restore(ctx, id)
		if err != nil {
			// A node that cannot load is kept, unavailable, with the
			// cause — its id stays visible and the others load
			// (Peers.ts:150-167 at 2fc8945be).
			r.log.WarnContext(ctx, "matter.controller.client.registry.load_failed", slog.String("node", id), slog.Any("err", err))
			if h, err = r.unavailable(ctx, id, stored, err); err != nil {
				continue
			}
		}
		r.add(h)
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

// allocateIDLocked is the counter's next id, past any a node already holds or
// is being created with; allocateId, ClientNodeStores.ts:77-81 at 2fc8945be.
// The caller holds mu.
func (r *Registry) allocateIDLocked() string {
	for {
		id := idPrefix + strconv.Itoa(r.nextID)
		r.nextID++
		if !r.idTakenLocked(id) {
			return id
		}
	}
}

// nodeSpec is the template with the registry's fields: every node the
// registry builds is the registry's — its events reach the registry's
// observers — a node that failed to load as well, so a registry observer
// sees its Deleted. values is the context of the registry's observers when
// no host operation caused the event: the handler base of its subscription
// registry ([interaction.Subscriptions.BaseContext]), or the values of the
// context NewRegistry was given when it has none — never a cancellation.
func (r *Registry) values() context.Context {
	if r.cfg.Subscriptions != nil {
		return r.cfg.Subscriptions.BaseContext()
	}
	return context.WithoutCancel(r.ctx)
}

func (r *Registry) nodeSpec(id string) nodeSpec {
	cfg := nodeSpec{Config: r.cfg.Node, ID: id, Store: r.store, owner: r, maxImageBytes: r.cfg.MaxImageBytesPerNode}
	if cfg.Logger == nil {
		cfg.Logger = r.log
	}
	return cfg
}

// restore builds a stored node, bound to its peer when its record has a
// peer address. addr is the record's peer address field decoded alone,
// also when restore fails on another field or on the peer.
func (r *Registry) restore(ctx context.Context, id string) (h *held, addr *PeerAddress, err error) {
	values, err := r.store.LoadEntry(ctx, id, entryRecord)
	if err != nil {
		return nil, nil, err
	}
	addr = storedPeerAddress(values)
	rec, err := decodeRecord(values)
	if err != nil {
		return nil, addr, err
	}
	var p *peer.Peer
	if rec.PeerAddress != nil {
		if rec.leaving {
			r.log.WarnContext(ctx, "matter.controller.client.registry.decommission_unfinished", slog.String("node", id), slog.String("peer", peerAddressString(*rec.PeerAddress)))
		}
		if rec.commissioning && !rec.leaving {
			r.log.WarnContext(ctx, "matter.controller.client.registry.commissioning_unfinished", slog.String("node", id), slog.String("peer", peerAddressString(*rec.PeerAddress)))
		}
		if p, err = r.cfg.Peers.AddKnownPeer(rec.knownDescriptor()); err != nil { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
			return nil, addr, err
		}
	}
	h, err = r.build(ctx, id, p)
	return h, addr, err
}

// storedPeerAddress is the peer address field of a stored record decoded
// on its own, nil when it is absent or does not decode. Mirrors matter.js
// packages/node/src/node/ClientNode.ts:408-418 at 2fc8945be
// (ClientNode.peerAddress): with the commissioning state not loaded, the
// address is read from storage, whatever else the state holds.
func storedPeerAddress(values entryFields) *PeerAddress {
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
// stored record names (nil for none), the registry's as any other.
func (r *Registry) unavailable(ctx context.Context, id string, stored *PeerAddress, cause error) (*held, error) {
	cfg := r.nodeSpec(id)
	cfg.Store = unavailableStore{r.store}
	n, err := newNode(ctx, cfg)
	if err != nil {
		return nil, err
	}
	n.loadErr = fmt.Errorf("%w: %q: %w", ErrLoadFailed, id, cause)
	n.storedAddr = stored
	return &held{node: n}, nil
}

// unavailableStore is a failed node's view of the store: it reads and
// writes nothing, so the stored data stays as it was, and erases.
type unavailableStore struct{ Store }

func (unavailableStore) Load(context.Context, string) ([]StoredEndpoint, error) { return nil, nil }

func (unavailableStore) Save(context.Context, string, datatype.EndpointNumber, datatype.ClusterID, map[datatype.AttributeID][]byte, *datatype.DataVersion) error {
	return nil
}

func (unavailableStore) EraseCluster(context.Context, string, datatype.EndpointNumber, datatype.ClusterID) error {
	return nil
}

func (unavailableStore) EraseEndpoint(context.Context, string, datatype.EndpointNumber) error {
	return nil
}

func (unavailableStore) LoadEntry(context.Context, string, store.SettingKey) (map[uint32][]byte, error) {
	return map[uint32][]byte{}, nil
}

func (unavailableStore) SaveEntries(context.Context, string, map[store.SettingKey]map[uint32][]byte) error {
	return nil
}

func (unavailableStore) EraseEntries(context.Context, string, ...store.SettingKey) error {
	return nil
}

// build creates a node of id, bound to p when it is not nil, the
// registry's.
func (r *Registry) build(ctx context.Context, id string, p *peer.Peer) (*held, error) {
	n, err := newNode(ctx, r.nodeSpec(id))
	if err != nil {
		return nil, err
	}
	n.icd = newICDClient(n, icdEnv{table: r.icdTable, ownNodeID: r.ownNodeID})
	if err := n.icd.load(n.storedICD); err != nil {
		return nil, fmt.Errorf("client: loading node %q: icd registration: %w", id, err)
	}
	n.storedICD = nil
	if n.Record().DiscoveredAt.IsZero() {
		// CommissioningClient.initialize (CommissioningClient.ts:173-175).
		now := r.clock.Now()
		n.warnUnsaved(n.updateRecord(ctx, func(rec *Record) { rec.DiscoveredAt = now }))
	}
	h := &held{node: n}
	if p != nil {
		r.bindPeer(h, p) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		// The Check-In receive path of a stored registration is re-armed
		// with the registry (IcdClient.ts:107-115, :413-420).
		n.icd.restoreReceivePath()
	} else if n.icd.Registered() {
		// A decommission ended between the record and the registration.
		_ = n.icd.onDecommissioned(ctx) // logged
	}
	return h, nil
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
		t = icd.NewPeerTable(r.clock, r.log.With(slog.Int("fabric_index", int(fabricIndex))))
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

// bindPeer couples the node with its protocol peer — #bindPeer
// (CommissioningClient.ts:810-839): the node's peer and interaction are
// set, and the record follows the peer's descriptor (#update, :846-866)
// on every descriptor save (peer.updated, :836) and whenever the peer
// takes a session.
func (r *Registry) bindPeer(h *held, p *peer.Peer) {
	n := h.node
	n.bind(p, r.cfg.Commissioner.Interaction(p))
	// The peer's physical property the session parameters read
	// (Peer.ts:305-315).
	p.SetLongIdleTimeOperating(func() bool { return n.Properties().LongIdleTimeOperating })
	// The peer's medium selects its network profile: matter.js sets the
	// peer's physicalProperties from the client node at startup
	// (packages/node/src/behavior/system/network/NetworkClient.ts:71 at
	// 2fc8945be).
	p.SetMedium(func() peer.Medium { return n.Properties().Medium() })
	p.SetPathLimits(n.pathLimits)
	follow := func() {
		d := p.Descriptor()
		n.warnUnsaved(n.updateRecord(r.ctx, func(rec *Record) { rec.applyPeer(d) }))
	}
	stopAdded := p.OnSessionAdded(func(*exchange.Session) {
		n.describe()
		follow()
	})
	stopUpdated := p.OnUpdated(follow)
	n.describe()
	stop := func() { stopAdded(); stopUpdated() }
	r.mu.Lock()
	old := h.unfollow
	h.unfollow = stop
	closed := r.closed
	r.mu.Unlock()
	if closed {
		// Bound by an operation that ended with the registry, maybe after
		// closeNodes: nothing follows the peer once it is closed.
		r.unbindPeer(h)
	}
	if old != nil {
		old()
	}
}

// unbindPeer stops following the peer of h's node
// (CommissioningClient.ts:871-888 at 2fc8945be).
func (r *Registry) unbindPeer(h *held) {
	r.mu.Lock()
	stop := h.unfollow
	h.unfollow = nil
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// add makes h's node one of the registry's and manages the expiry timer
// (Peers.ts:451-455, #handlePeerAdded :554-560).
func (r *Registry) add(h *held) {
	r.mu.Lock()
	r.held.Set(h.node.ID(), h)
	r.mu.Unlock()
	h.node.enterIndex(&r.addresses)
	r.mu.Lock()
	r.joined++ // once the address is found, for claimPeer
	if h.dropped {
		// Dropped since the first lock, before it was in the index.
		r.addresses.leave(h.node)
	}
	r.mu.Unlock()
	r.manageExpiration()
}

// drop takes n out of the registry and manages the expiry timer
// (Peers.ts:118 at 2fc8945be); false when the registry did not hold it, so
// a node's deleted observers are told once.
func (r *Registry) drop(n *Node) bool {
	r.mu.Lock()
	h := r.heldLocked(n)
	if h != nil {
		h.dropped = true
		r.held.Delete(n.ID())
		r.addresses.leave(n)
	}
	r.mu.Unlock()
	r.manageExpiration()
	if h != nil && n.icd != nil {
		n.icd.onDeleted() // a failed delete beside this one may have opened it
	}
	return h != nil
}

// tellDeleted tells n's deleted observers. It runs after what deleted the
// node ended, so an observer may call the registry.
func tellDeleted(ctx context.Context, n *Node) {
	fire(ctx, n, "deleted", &n.on.deleted, &n.all.deleted, struct{}{})
}

// Forget drops n from the registry and the database without reaching it:
// its subscriptions close, its rows and its peer go. For a node that no
// longer exists — the controller's former own node — or a node that failed to load, which no fabric operation touches; not for a node
// still on the fabric, which [Node.Decommission] removes from both sides. A store that fails to erase the rows is returned and the node,
// closed, stays in the registry, so a Forget again retries the erase.
func (r *Registry) Forget(ctx context.Context, n *Node) error {
	dropped, err := r.deleteNode(ctx, n, nil)
	if dropped {
		tellDeleted(ctx, n)
	}
	return err
}

// deleteNode deletes a node — matter.js ClientNode.delete
// (packages/node/src/node/ClientNode.ts:251-263 at 2fc8945be; the protocol
// peer of the address read first, :252, deleted in the finally, :256-262):
// it is closed and forgotten, its store erased, and the protocol peer of
// addr (the node's peer address when nil) deleted even when the teardown
// failed. A node whose teardown failed stays in the registry. dropped
// reports that this call took the node out of it; the caller tells the
// observers (tellDeleted) once it let go of the node.
func (r *Registry) deleteNode(ctx context.Context, n *Node, addr *PeerAddress) (dropped bool, err error) {
	if addr == nil {
		addr = addressOf(n)
	}
	r.mu.Lock()
	h := r.heldLocked(n)
	if h != nil {
		h.deleting++
	}
	r.mu.Unlock()
	if h != nil {
		defer func() {
			r.mu.Lock()
			h.deleting--
			r.mu.Unlock()
		}()
		r.unbindPeer(h)
	}
	// The node leaves without a decommission here as well: its ICD client
	// takes the peer out of the fabric's ICD table, before the steps that
	// can fail, so no Check-In starts anything on a node being deleted; it
	// opens again when one of them does.
	var was icdReception
	if n.icd != nil {
		was = n.icd.onDeleted()
	}
	err = n.Close(ctx)
	// The node's interaction closes with it (ClientNode.ts:326-340,
	// cancelWithMutex: interaction.close()): every subscription of the peer
	// goes — the default one closed with Stop, the host's own here, a
	// sustained one included. ClientInteraction.close closes those
	// established through it, a sustained one included, which would go on
	// retrying (ClientInteraction.ts:286-299); CloseForPeer would only
	// close the inner subscriptions so they are re-established
	// (ClientSubscriptions.ts:160-171).
	if ia, ierr := n.interaction(); ierr == nil {
		ia.CloseSubscriptions()
	}
	if err == nil {
		err = n.Erase(ctx)
	}
	if addr != nil {
		r.deletePeer(ctx, n, *addr)
	}
	if err != nil {
		// A node erased in memory has no record its Check-In counters could
		// be stored with: a client that took Check-Ins for it would take the
		// same ones again after a restart. It stays closed.
		if n.icd != nil && !n.isErased() && r.holds(n) {
			n.icd.reopen(was) //nolint:contextcheck // the client's own lifetime, not this caller's
			if !r.holds(n) {
				n.icd.onDeleted() // dropped, or the registry closed, meanwhile
			}
		}
		return false, err
	}
	return r.drop(n), nil
}

// deletePeer deletes the protocol peer of addr, which n had, unless another
// node has the address now, or one is being created for it.
func (r *Registry) deletePeer(ctx context.Context, n *Node, addr PeerAddress) {
	gone := r.claimPeer(n, addr)
	if gone == nil {
		return
	}
	if p := r.cfg.Peers.Get(addr); p != nil {
		p.Delete(ctx)
	}
	r.mu.Lock()
	delete(r.peersGoing, addr)
	r.mu.Unlock()
	close(gone)
}

// claimPeer enters the delete of addr's protocol peer, nil when the peer is
// in use by another node than n, or is being deleted. A node's address is
// its record's, read without mu: the table is asked again until no node
// joined meanwhile. One that is joining now, not in the index yet, is no joined
// one; the creation it has an address by ([Registry.ForAddress]) is what
// refuses the claim, as it stands until the node has joined.
func (r *Registry) claimPeer(n *Node, addr PeerAddress) chan struct{} {
	for {
		r.mu.Lock()
		joined := r.joined
		r.mu.Unlock()
		if r.addresses.find(addr, n) != nil {
			return nil
		}
		r.mu.Lock()
		if r.joined != joined {
			r.mu.Unlock()
			continue
		}
		creating := slices.ContainsFunc(r.creating, func(c *creation) bool { return c.addr != nil && *c.addr == addr })
		if creating || r.peersGoing[addr] != nil {
			r.mu.Unlock()
			return nil
		}
		gone := make(chan struct{})
		r.peersGoing[addr] = gone
		r.mu.Unlock()
		return gone
	}
}

// holds reports n in the registry and the registry open.
func (r *Registry) holds(n *Node) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && r.heldLocked(n) != nil
}

// Start brings the registry online — Peers.#nodeOnline (Peers.ts:170-185
// at 2fc8945be): with AutoStart (autoStartCommissionedPeers, Peers.ts:171)
// every node is visited in turn (the loop, Peers.ts:172-182), one not
// commissioned or disabled skipped (Peers.ts:173-175), the others
// started, an error logged and the next one started (the try/catch,
// Peers.ts:176-181); then the expiry timer is managed (Peers.ts:184). A
// node whose decommission is unfinished ([Node.DecommissionUnfinished]) is
// left to the host as well: its device may have left the fabric. So is one
// whose commissioning is unfinished ([Node.CommissioningUnfinished]): its
// device may never have joined.
// One deliberate difference: matter.js's catch accepts only a MatterError
// (MatterError.accept, Peers.ts:179) and rethrows any other, ending the
// loop, where Start logs every node's error and goes on. ErrClosed has
// no counterpart in #nodeOnline.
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
			if n.DecommissionUnfinished() {
				r.log.WarnContext(ctx, "matter.controller.client.registry.not_started", slog.String("node", n.ID()),
					slog.String("reason", "its decommission is unfinished: decommission it again, forget it or keep it commissioned"))
				continue
			}
			if n.CommissioningUnfinished() {
				r.log.WarnContext(ctx, "matter.controller.client.registry.not_started", slog.String("node", n.ID()),
					slog.String("reason", "its commissioning is unfinished: resume it, decommission it or forget it"))
				continue
			}
			if err := n.Start(ctx); err != nil {
				r.log.WarnContext(ctx, "matter.controller.client.registry.start_failed", slog.String("node", n.ID()), slog.Any("err", err))
			}
		}
	}
	r.manageExpiration()
	return nil
}

// Stop takes the registry offline — Peers.#nodeOffline (Peers.ts:187-192
// at 2fc8945be): the expiry timer is cancelled (Peers.ts:188) and every
// node stopped in turn (Peers.ts:189-191). The rest is Go's own, where
// matter.js catches nothing and a failed peer.stop() ends the loop: Stop
// stops every node and returns their errors joined; a node whose stop
// outlasted ctx is offline and completes its stop by itself
// ([Node.Stop]); a second Stop stops every node again and waits, within
// its own ctx, for those.
func (r *Registry) Stop(ctx context.Context) error {
	r.cancelExpiration()
	nodes := r.Nodes()
	errs := make([]error, 0, len(nodes))
	for _, n := range nodes {
		errs = append(errs, n.Stop(ctx))
	}
	return errors.Join(errs...)
}

// Close closes the registry and its nodes — Peers.close (Peers.ts:534-545
// at 2fc8945be): closed, the expiry timer cancelled, the reactions,
// removals and creations under way waited for, every node closed, and then
// the fabric operations waited for, whose contexts end with the registry
// and which find their nodes closed. matter.js does not wait for an
// operation that runs. The stored nodes stay. It is idempotent.
//
// Every wait ends with ctx: a store that hangs does not hold Close past it.
// An observer of [Registry.OnNodeCommissioned],
// [Registry.OnNodeDecommissioned] or [Registry.OnNodeDeleted] must not call
// it: it can run inside a reaction or an operation Close waits for, until
// ctx ends.
//
// It returns the nodes' errors joined. A node whose stop outlasted ctx is
// closed and offline, with no flush timer armed, and completes its stop —
// the queued report jobs, then the store's final flush — by itself
// ([Node.Stop]); a host that closes its database right after such a Close
// loses that flush. After a Close that returned nil nothing of the registry
// writes to the database again. A second Close closes the nodes again and
// waits, within its own ctx, for what the first could not wait for.
func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return r.finishClose(ctx)
	}
	r.closed = true
	r.mu.Unlock()
	r.cancelExpiration()
	// The registry's context ends before the wait: a reaction deletes its
	// node on that context, and a node whose stop is held would keep it, and
	// this Close, until ctx ends. Such a node stays closed and in the
	// registry, its delete left to a later Forget.
	r.cancel()
	err := r.finishClose(ctx)
	// The fabrics' ICD state goes with the registry (Fabric.ts:308-311).
	r.cfg.Exchanges.SetCheckInReceiver(nil)
	r.icdMu.Lock()
	for _, t := range r.icdTables {
		t.Close()
	}
	r.icdMu.Unlock()
	return err
}

// finishClose waits for the closed registry's work (Peers.ts:540 at
// 2fc8945be), closes the nodes and waits for the fabric operations and what
// they still had to store.
func (r *Registry) finishClose(ctx context.Context) error {
	err := errors.Join(r.work.wait(ctx, &r.mu), r.closeNodes(ctx), r.operations.wait(ctx, &r.mu))
	for _, n := range r.Nodes() {
		err = errors.Join(err, n.persist.writes.drain(ctx))
	}
	return err
}

// closeNodes stops following each node's peer and closes the node, in
// turn, and joins the nodes' errors. Closing a closed node waits for what
// is left of its stop ([Node.Close]).
func (r *Registry) closeNodes(ctx context.Context) error {
	entries := r.entries()
	errs := make([]error, 0, len(entries))
	for _, h := range entries {
		r.unbindPeer(h)
		errs = append(errs, h.node.Close(ctx))
	}
	return errors.Join(errs...)
}

// Erase deletes every node — Peers.erase (Peers.ts:506-532 at 2fc8945be):
// one that cannot be deleted is closed and dropped instead, its stored data
// left, the failures logged. It takes the nodes one by one.
func (r *Registry) Erase(ctx context.Context) {
	for _, h := range r.entries() {
		r.eraseNode(ctx, h)
	}
}

// Nodes are the registry's nodes in the order they joined.
func (r *Registry) Nodes() []*Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held.Len() == 0 {
		return nil
	}
	out := make([]*Node, 0, r.held.Len())
	for h := range r.held.Values() {
		out = append(out, h.node)
	}
	return out
}

// Commissioned are the commissioned operational nodes ([Node.IsCommissioned])
// — a group address names no commissioned node, and a node that failed to
// load is none — Peers.commissioned (packages/node/src/node/client/
// Peers.ts:416-419 at 2fc8945be: nodeType "client" and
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
// NodeId.fromGroupId (packages/types/src/datatype/NodeId.ts:62-64) — the null group's included.
func isGroupNodeID(id datatype.NodeID) bool {
	c := id.Class()
	return c == datatype.NodeIDGroup || c == datatype.NodeIDNullGroup
}

// Get is the node of local id, nil when there is none.
//
// A local id is not an identity: once a node is gone and its data erased,
// a node created later may receive the same id (ClientNodeStores.ts:71-75).
// Hold a node by its peer address ([Registry.GetByAddress]) for anything
// that outlives a commissioning — and even an address names one device
// only while it stays commissioned (Peers.ts:421-445).
func (r *Registry) Get(id string) *Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok := r.held.Get(id); ok {
		return h.node
	}
	return nil
}

// GetByAddress is the node with peer address addr ([Node.PeerAddress]),
// nil when there is none: a commissioned node, or a node that failed to
// load whose stored record names addr. Mirrors matter.js
// packages/node/src/node/client/Peers.ts:421-445 at 2fc8945be (Peers.get by
// address, through ClientNode.peerAddress).
func (r *Registry) GetByAddress(addr PeerAddress) *Node {
	return r.addresses.find(addr, nil)
}

// Size is the number of nodes.
func (r *Registry) Size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held.Len()
}

// fabricByIndex is the fabric of our index, nil when we have none —
// FabricManager.maybeFor (NetworkClient.ts:445).
func (r *Registry) fabricByIndex(index datatype.FabricIndex) *commissioner.Fabric {
	for _, f := range r.cfg.Fabrics {
		if f.FabricIndex == index {
			return f
		}
	}
	return nil
}

// ForAddress is the node of peer address addr, created when there is none
// — Peers.forAddress (Peers.ts:463-504 at 2fc8945be): the address must be
// on one of our fabrics (:464-466); one node is created however many ask
// at a time (:473-476), the others waiting for it within ctx, as they do
// while the address's protocol peer is being deleted with an earlier node;
// a new node takes id when given (:482-488, :976; reserved, so no
// allocation hands it out again) and an allocated one otherwise, joins
// the registry and takes the address, bound to its peer but neither
// started nor auto-subscribed (:492-500). A record that could not be saved
// returns the node with [ErrNotPersisted]; it is in the registry all the
// same.
func (r *Registry) ForAddress(ctx context.Context, addr PeerAddress, id string) (*Node, error) {
	if r.fabricByIndex(addr.FabricIndex) == nil {
		return nil, ErrForeignFabric
	}
	c := &creation{id: id, addr: &addr}
	n, release, err := r.reserve(ctx, c, func() (*Node, <-chan struct{}) { return r.GetByAddress(addr), nil })
	if n != nil || err != nil {
		return n, err
	}
	defer release()
	p, err := r.cfg.Peers.For(addr) //nolint:contextcheck // the peer's service resolves under the DNS-SD cache's context
	if err != nil {
		return nil, err
	}
	h, err := r.build(ctx, c.id, nil)
	if err != nil {
		return nil, err
	}
	perr := h.node.updateRecord(ctx, func(rec *Record) {
		a := addr
		rec.PeerAddress = &a
	})
	r.bindPeer(h, p) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	r.add(h)
	return h.node, perr
}
