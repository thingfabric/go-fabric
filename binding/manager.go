// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package binding

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Kind is what a binding entry resolved to.
type Kind uint8

// Kinds.
const (
	// KindClient: another node, reached over a CASE session.
	KindClient Kind = iota + 1
	// KindGroup: a group, reached by group-addressed messages.
	KindGroup
	// KindServer: another endpoint of this node (a self-binding).
	KindServer
)

// String is the kind's name in the logs: client, group or server.
func (k Kind) String() string {
	switch k {
	case KindClient:
		return "client"
	case KindGroup:
		return "group"
	case KindServer:
		return "server"
	default:
		return "unknown"
	}
}

// Resolution is a binding entry resolved into the peer it directs, with the
// target endpoint and the clients to use on it. matter.js hands over an
// endpoint object that has the client behaviors on it instead
// (packages/node/src/behaviors/binding/BindingManager.ts:25-28 at
// 2fc8945be).
type Resolution struct {
	Kind Kind
	// Entry is the binding entry.
	Entry bindingdef.TargetStruct
	// SourceEndpoint is the endpoint whose Binding server holds the entry.
	SourceEndpoint datatype.EndpointNumber
	// Peer is the bound node's peer (KindClient).
	Peer *peer.Peer
	// Interaction is the interaction with Peer, connecting when it has no
	// session (KindClient).
	Interaction *interaction.Interaction
	// Endpoint is the target endpoint: the bound node's (KindClient), ours
	// (KindServer), or the source endpoint (KindGroup): a group has none of
	// its own.
	Endpoint datatype.EndpointNumber
	// Group sends to the bound group (KindGroup).
	Group GroupTarget
	// Clients are the source endpoint's declared client clusters the entry
	// directs, without those no binding ever directs.
	Clients []datatype.ClusterID
}

// Peers is where the manager takes the peer of a node entry from;
// client/peer.Set satisfies it. A Peers that also reports whether it holds
// a peer (`Has(exchange.PeerAddress) bool`, as client/peer.Set does) lets
// the manager release the peers it created once no entry names their node
// any more; with any other Peers it releases none.
type Peers interface {
	For(addr exchange.PeerAddress) (*peer.Peer, error)
}

// peerSet is the optional face of [Peers] that tells a peer the manager
// creates from one the set already held.
type peerSet interface {
	Has(addr exchange.PeerAddress) bool
}

// GroupTarget sends to one group: commands only, group-addressed, and
// nobody answers. The group sender of package groups provides it. req names the
// cluster and the command (a generated <Command>Request or a
// [spec.CustomRequest]); a group path carries no endpoint.
type GroupTarget interface {
	Invoke(ctx context.Context, req spec.RequestPayload) error
}

// GroupSender gives the [GroupTarget] of a fabric's group.
type GroupSender interface {
	Sender(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (GroupTarget, error)
}

// GroupSenderFunc adapts a function to [GroupSender].
type GroupSenderFunc func(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (GroupTarget, error)

// Sender implements [GroupSender].
func (f GroupSenderFunc) Sender(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (GroupTarget, error) {
	return f(ctx, fabricIndex, groupID)
}

// Topology is what the manager reads of this node: its fabrics, its
// endpoints and their servers, each endpoint's declared client clusters
// and the fabrics' group keys.
type Topology interface {
	// NodeID is our node id on the fabric; false when the fabric is not
	// ours.
	NodeID(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool)
	// HasEndpoint reports whether the endpoint exists.
	HasEndpoint(endpoint datatype.EndpointNumber) bool
	// HasServer reports whether the endpoint serves the cluster.
	HasServer(endpoint datatype.EndpointNumber, cluster datatype.ClusterID) bool
	// ClientClusters are the endpoint's declared client clusters.
	ClientClusters(endpoint datatype.EndpointNumber) []datatype.ClusterID
	// HasGroupKey reports whether the fabric has a key for the group: a
	// mapping of the group to a key set, and the key set itself.
	HasGroupKey(fabricIndex datatype.FabricIndex, groupID datatype.GroupID) bool
}

// Config configures a [Manager].
type Config struct {
	// Version is the profile of the Matter version the node is built at;
	// required.
	Version *schema.VersionProfile
	// Topology is this node; required.
	Topology Topology
	// Peers gives the peer of a node entry; nil is a node without its
	// client stack, whose node entries are dropped.
	Peers Peers
	// Groups gives the sender of a group entry; nil drops group entries
	// once their key exists.
	Groups GroupSender
	// Interaction configures the interaction of a client resolution.
	Interaction interaction.Config
	// Logger receives the diagnostics; nil discards them.
	Logger *slog.Logger
}

// ErrNoTopology is [New] without a Topology.
var ErrNoTopology = errors.New("binding: a Manager needs a Topology")

// sessionWait is a client entry's wait for its peer's session. Its address
// identifies it: a session that comes for a wait that was replaced
// establishes nothing.
type sessionWait struct {
	cancel func()
	peer   *peer.Peer
}

// stop ends the wait; a nil wait has none.
func (w *sessionWait) stop() {
	if w != nil && w.cancel != nil {
		w.cancel()
	}
}

// createdPeer is a peer the manager created for a client entry. The
// record outlives a release, as the peer stays in the set, so a later
// entry for the node is the manager's again. period is the current
// binding period — from the first entry naming the node to the release
// after its last — nil between periods. released is the last ended
// period's release, which the next period's Connect calls wait for, so a
// release that runs late cannot stop the next period's process. The
// record is dropped once the set no longer holds the node's address (the
// peer was closed) or holds another peer there.
type createdPeer struct {
	peer     *peer.Peer
	period   *bindingPeriod
	released <-chan struct{}
}

// bindingPeriod is one binding period of a created peer: the context its
// entries' Connect calls run on, and those calls, which the release waits
// for before it stops the connection process — a Connect call starts the
// process again when it finds it stopped.
//
// after is the previous period's release (nil for the first period and for
// a peer the manager did not create): a Connect call waits for it, for a
// Disconnect that ran after this period's call began would stop the
// process the call started. released is closed once this period's release
// ran (nil for a period no release ends).
type bindingPeriod struct {
	ctx      context.Context //nolint:containedctx // ends the entries' Connect calls at the release
	cancel   context.CancelFunc
	calls    sync.WaitGroup
	after    <-chan struct{}
	released chan struct{}
}

// connect runs one counted Connect call of the period on its context:
// none once the period ended, none before the previous period's release
// ran, and no error for a call the end interrupted.
func (b *bindingPeriod) connect(link peerLink, p *peer.Peer) error {
	defer b.calls.Done()
	if b.after != nil {
		select {
		case <-b.after:
		case <-b.ctx.Done():
			return nil
		}
	}
	if b.ctx.Err() != nil {
		return nil // released before the call began
	}
	if err := link.connect(b.ctx, p); err != nil && b.ctx.Err() == nil {
		return err
	}
	return nil
}

// event is one emission to the OnEstablished or OnRemoved handlers: the
// resolution, and what a handler that panics is logged with.
type event struct {
	res    Resolution
	item   *item
	reason string
	level  slog.Level
}

// attachment is a Binding server the manager listens to.
type attachment struct {
	b    *mattercore.Binding
	stop func()
}

// Manager resolves the entries of the node's Binding servers. Entries are
// resolved and forgotten on one worker goroutine, in the order that was
// asked for; the OnEstablished and OnRemoved handlers run there too, so a
// handler that blocks delays the manager's other work — long work belongs
// in a goroutine of its own. It has the behaviour of matter.js's
// BindingManager
// (packages/node/src/behaviors/binding/BindingManager.ts:46-693 at
// effbe2151).
// It is safe for concurrent use.
type Manager struct {
	cfg  Config
	log  *slog.Logger
	link peerLink

	life   context.Context //nolint:containedctx // the manager's lifetime, cancelled by Close
	cancel context.CancelFunc
	// unbound is life without its cancel: a release (releaseUnbound)
	// outlives Close's cancel, and Close waits for it.
	unbound context.Context //nolint:containedctx // see above
	wg      sync.WaitGroup
	// workerOnce starts the worker with the first queued work (startWorker).
	workerOnce sync.Once

	established observe.Listeners[event]
	removed     observe.Listeners[event]

	// mu guards everything below. No handler, peer or set is called with it
	// held; a Binding server is, for the registration of its listener alone
	// (Attach).
	mu       sync.Mutex
	queue    []func()
	wake     chan struct{}
	closing  bool
	closed   bool
	attached map[datatype.EndpointNumber]attachment
	rechecks map[datatype.FabricIndex]bool
	// The entries' states in table change on the worker only; its registered
	// group entries change where Register, Unregister, Attach and Detach are
	// called, so a resolution under way on the worker sees an unregister or
	// a disposal that came in meanwhile, as in matter.js
	// (packages/node/src/behaviors/binding/BindingManager.ts:119-136,
	// :191-195, :527-532 at 2fc8945be).
	table table
	// created are the peers the manager made for a client entry — the set
	// held none for the node before (peerSet.Has) — by node address, with
	// their binding periods (releaseUnbound).
	created map[exchange.PeerAddress]*createdPeer
}

// New returns a manager over cfg. Its worker starts with the first work
// queued for it, so a manager built and dropped runs no goroutine (ADR
// 0026 principle 5); [Manager.Close] ends it.
func New(cfg Config) (*Manager, error) {
	if err := versiondef.Check(cfg.Version, "binding.Config"); err != nil {
		return nil, err
	}
	if cfg.Topology == nil {
		return nil, ErrNoTopology
	}
	m := &Manager{
		cfg: cfg, log: cfg.Logger, link: realLink{},
		wake: make(chan struct{}, 1), attached: map[datatype.EndpointNumber]attachment{}, rechecks: map[datatype.FabricIndex]bool{},
		created: map[exchange.PeerAddress]*createdPeer{},
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.cfg.Interaction.Logger == nil {
		m.cfg.Interaction.Logger = m.log
	}
	m.life, m.cancel = context.WithCancel(context.Background())
	m.unbound = context.WithoutCancel(m.life)
	return m, nil
}

// startWorker starts the worker once.
func (m *Manager) startWorker() {
	m.workerOnce.Do(func() {
		m.wg.Add(1)
		go m.run()
	})
}

// run is the worker: it runs the queued work in order until Close.
func (m *Manager) run() {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		if len(m.queue) == 0 {
			if m.closed {
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			<-m.wake
			continue
		}
		fn := m.queue[0]
		m.queue[0] = nil
		m.queue = m.queue[1:]
		m.mu.Unlock()
		fn()
		m.releaseUnbound()
	}
}

// post queues fn for the worker; once Close began it is dropped.
func (m *Manager) post(fn func()) {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	m.queue = append(m.queue, fn)
	m.mu.Unlock()
	m.startWorker()
	m.signal()
}

func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Attach makes the manager resolve the entries of the Binding server on
// endpoint: every entry it holds now and every entry a later write adds or
// removes. A server already attached to the endpoint is detached first
// ([Manager.Detach]); attaching the same server again does nothing.
func (m *Manager) Attach(endpoint datatype.EndpointNumber, b *mattercore.Binding) {
	if b == nil {
		return
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	prev, had := m.attached[endpoint]
	if had && prev.b == b {
		m.mu.Unlock()
		return
	}
	stop := b.OnChange(func(_ context.Context, _ datatype.FabricIndex, added, removed []bindingdef.TargetStruct) {
		// The added ones first, as matter.js's server does
		// (packages/node/src/behaviors/binding/BindingServer.ts:136-148 at
		// 2fc8945be).
		for _, e := range added {
			m.Register(endpoint, e)
		}
		for _, e := range removed {
			m.Unregister(endpoint, e)
		}
	})
	m.attached[endpoint] = attachment{b: b, stop: stop}
	if had {
		m.table.unregisterAll(endpoint)
	}
	m.mu.Unlock()
	if had {
		prev.stop()
		m.post(func() { m.disposeServer(endpoint) })
	}
	for _, e := range b.Entries() {
		m.Register(endpoint, e)
	}
}

// Detach stops resolving the entries of endpoint's Binding server and
// emits removed for each of its established bindings.
func (m *Manager) Detach(endpoint datatype.EndpointNumber) {
	m.mu.Lock()
	a, had := m.attached[endpoint]
	delete(m.attached, endpoint)
	m.table.unregisterAll(endpoint)
	m.mu.Unlock()
	if had {
		a.stop()
	}
	m.post(func() { m.disposeServer(endpoint) })
}

// Attached are the endpoints whose Binding server the manager listens
// to, ascending.
func (m *Manager) Attached() []datatype.EndpointNumber {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]datatype.EndpointNumber, 0, len(m.attached))
	for ep := range m.attached {
		out = append(out, ep)
	}
	slices.Sort(out)
	return out
}

// Register resolves entry of the Binding server on sourceEndpoint in the
// background. A group entry counts as registered from the call on. An entry
// already registered under its key is left alone.
func (m *Manager) Register(sourceEndpoint datatype.EndpointNumber, entry bindingdef.TargetStruct) {
	it := &item{source: sourceEndpoint, entry: entry, key: mattercore.BindingKey(entry)}
	m.mu.Lock()
	if entry.Group != nil && entry.Node == nil && !m.closing {
		m.table.register(it)
	}
	m.mu.Unlock()
	m.post(func() {
		if m.known(sourceEndpoint, it.key) {
			return
		}
		m.resolveAndEmit(it)
	})
}

// known reports whether an entry of key is in a state.
func (m *Manager) known(source datatype.EndpointNumber, key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.table.get(source, key).state != 0
}

// Unregister forgets entry of the Binding server on sourceEndpoint in the
// background, emitting removed when it was established.
func (m *Manager) Unregister(sourceEndpoint datatype.EndpointNumber, entry bindingdef.TargetStruct) {
	key := mattercore.BindingKey(entry)
	// The group entry is no longer registered from now on, also for a
	// resolution under way.
	m.mu.Lock()
	m.table.unregister(sourceEndpoint, key)
	m.mu.Unlock()
	m.post(func() { m.forget(sourceEndpoint, key) })
}

// OnEstablished registers fn to learn every binding established from now
// on, and returns the function that removes it. Entries are dormant while
// no handler is registered; the first one wakes them.
func (m *Manager) OnEstablished(fn func(Resolution)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	stop = m.established.Add(m.handler(fn))
	m.post(m.wakeAll) // nothing to do unless this handler is the first
	return stop
}

// OnRemoved registers fn to learn every established binding that is
// removed, also those a [Manager.Detach] or [Manager.Close] ends, and
// returns the function that removes it.
func (m *Manager) OnRemoved(fn func(Resolution)) (stop func()) {
	return m.removed.Add(m.handler(fn))
}

// handler is fn as a listener; a panic of it is logged with the event's reason
// and goes no further: the next handler and the entry's state do not depend on
// it. A nil fn is no listener.
func (m *Manager) handler(fn func(Resolution)) func(event) {
	if fn == nil {
		return nil
	}
	return func(ev event) {
		defer func() {
			if r := recover(); r != nil {
				m.log.Log(m.life, ev.level, "binding.handler.failed",
					append([]any{slog.String("reason", ev.reason), slog.String("kind", ev.res.Kind.String()), slog.Any("panic", r)}, m.entryAttrs(ev.item)...)...)
			}
		}()
		fn(ev.res)
	}
}

// Established returns the established bindings, by source endpoint and
// entry key.
func (m *Manager) Established() []Resolution {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Resolution
	for _, endpoint := range slices.Sorted(m.table.sources.Keys()) {
		s, _ := m.table.sources.Get(endpoint)
		for _, key := range slices.Sorted(s.entries.Keys()) {
			if e, _ := s.entries.Get(key); e.state == established {
				out = append(out, *e.res)
			}
		}
	}
	return out
}

// GroupKeysChanged tells the manager that a fabric's group key map or key
// sets changed: the group entries of the fabric that now hold a key
// resolve. Calls coalesce into one recheck, run after the change is
// complete.
func (m *Manager) GroupKeysChanged(fabricIndex datatype.FabricIndex) {
	m.mu.Lock()
	if m.closing || m.rechecks[fabricIndex] {
		m.mu.Unlock()
		return
	}
	m.rechecks[fabricIndex] = true
	m.mu.Unlock()
	m.post(func() {
		m.mu.Lock()
		delete(m.rechecks, fabricIndex)
		m.mu.Unlock()
		m.recheckGroups(fabricIndex)
	})
}

// Close detaches every Binding server, emitting removed for each
// established binding, stops the worker and the background connections, and
// waits for them. Work asked for before Close runs first; work asked for
// after it is dropped. Idempotent; not to be called from a handler.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		m.wg.Wait()
		return
	}
	m.closing = true
	atts := m.attached
	m.attached = map[datatype.EndpointNumber]attachment{}
	// The disposal is the last work: post refuses everything from here on.
	m.queue = append(m.queue, func() {
		m.mu.Lock()
		eps := slices.Sorted(m.table.sources.Keys())
		m.mu.Unlock()
		for _, ep := range eps {
			m.disposeServer(ep)
		}
		m.mu.Lock()
		m.table.sources.Clear()
		m.closed = true
		m.mu.Unlock()
		m.cancel()
	})
	m.mu.Unlock()
	for _, a := range atts {
		a.stop()
	}
	m.startWorker() // the disposal runs on the worker, started or not
	m.signal()
	m.wg.Wait()
}
