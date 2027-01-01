// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/udpserve"

	"thingfabric.dev/go-fabric/binding"
	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// ClientConfig is the node's client stack: what a server node needs to
// reach other nodes of its fabrics — the peers its Binding entries
// direct. matter.js gives every ServerNode its peers (`node.peers`, the
// PeerSet BindingManager.ts:317 and :445 use); here the stack is opt-in,
// an optional sub-system a non-nil [Config].Client builds (ADR 0025
// principle 2).
type ClientConfig struct {
	// Listen is the client socket's bind address; empty is an ephemeral
	// port on every address ("[::]:0", "0.0.0.0:0" with
	// Network.PreferIPv4). The client stack initiates from its own socket:
	// an initiator's source port is free, and the peer answers the source
	// it saw.
	Listen string
	// Names is the DNS-SD cache the peers' operational records are looked
	// up in; nil opens one on the mDNS groups (discovery.Open), which the
	// node closes on Stop. A Names the host supplies stays the host's.
	Names *DiscoveryNames
	// OpenListener, when set, opens the client socket in place of binding
	// Listen: a socket the host bound itself, a userspace one, or an
	// in-memory network's (udp.NewFromConn). It is called when the stack is
	// built, and again, after a growing pause, whenever the socket failed for
	// good; the former one is closed then. The stack closes what it returned
	// last when the node stops.
	OpenListener func() (*UDPListener, error)
}

// clientStack is the running client stack.
type clientStack struct {
	socket    *udpserve.Socket
	exchanges *exchange.Manager
	names     *discovery.Names
	ownNames  bool
	peers     *PeerSet
	// resumption is the store's one resumption record per peer, which the
	// CASE responder keeps too (handshake.StoreResumption).
	resumption handshake.ResumptionStore
	// subs is the registry of the subscriptions the node holds on its
	// peers: a bound peer's interaction subscribes through it.
	subs   *interaction.Subscriptions
	stop   context.CancelFunc
	served chan struct{}
	// sessions joins the stack's sessions to the node's session table and
	// the bridge's subscription server.
	sessions *clientSessions
}

// newClientStack opens the client socket, its exchange manager and the
// peer set whose fabrics are the node's CASE identities.
//
// The stack states the node's own session parameters — the ones its CASE
// responder states (responderSessionParams): the MRP intervals of
// [Config].Sessions, [Limits].MaxPathsPerInvoke and the TCP roles of
// [Config].Network — so a peer learns one set of parameters for this node
// whichever side opened the session. With Network.TCP.Outgoing it dials
// TCP for a connection that requires it, a Large Message invoke above
// all; the connections hand their messages to the stack's exchanges, as
// the controller's do (controller/tcp.go).
func (n *Node) newClientStack(cfg ClientConfig) (*clientStack, error) {
	listen := cfg.Listen
	if listen == "" {
		listen = "[::]:0"
		if n.cfg.Network.PreferIPv4 {
			listen = "0.0.0.0:0"
		}
	}
	bind := func(addr string) (*UDPListener, error) {
		return udp.New(udp.Config{LocalAddr: addr, PreferIPv4: n.cfg.Network.PreferIPv4, Logger: n.logger})
	}
	open := cfg.OpenListener
	// The former address first: peers send their reports to it. Another port does
	// as well, as a peer answers the source it saw last.
	again := func(failed *UDPListener) (*UDPListener, error) {
		if l, err := bind(failed.LocalAddr().String()); err == nil {
			return l, nil
		}
		return bind(listen)
	}
	if open == nil {
		open = func() (*UDPListener, error) { return bind(listen) }
	} else {
		again = func(*UDPListener) (*UDPListener, error) { return open() }
	}
	l, err := open()
	if err != nil {
		return nil, fmt.Errorf("node: client socket: %w", err)
	}
	socket := udpserve.NewSocket(l, udpserve.Config{
		Clock: n.cfg.Clock, Logger: n.logger, Role: "client", PanicRecovered: n.panicRecovered,
		Open: again,
	})
	cs := &clientStack{socket: socket, names: cfg.Names, sessions: newClientSessions(n.sec, n.br, n.cfg.Clock, n.logger)}
	fail := func(err error) (*clientStack, error) {
		cs.close(n.life)
		return nil, err
	}
	cs.exchanges, err = exchange.NewManager(socket, exchange.Config{
		Version: n.version, Clock: n.cfg.Clock, Logger: n.logger, Retransmitted: n.retransmitted,
		LocalParameters: responderSessionParams(n.version, n.cfg.Network.TCP, n.cfg.Limits.MaxPathsPerInvoke, n.cfg.Sessions),
		// A session given up because an exchange this stack opened went
		// unanswered may leave a camera's requestor lost
		// ([Node.clientPeerLost], #590 item 2).
		PeerLost: n.clientPeerLost,
		// The stack's spans: its requests, handshakes and reliable sends
		// (Config.Tracer).
		Tracer: n.cfg.Tracer,
		// One id space, supersession and end with the bridge's sessions.
		Table: cs.sessions,
	})
	if err != nil {
		return fail(fmt.Errorf("node: client exchanges: %w", err))
	}
	cs.sessions.exchanges = cs.exchanges
	// The subscriptions a bound peer's interaction opens: matter.js's
	// client node of a server node's peers subscribes through its
	// interaction (NetworkClient.ts:169-211, the sustained default
	// subscription); the reports reach the environment's subscriptions.
	// Every exchange a peer opens on it — a report it pushes, a request
	// it sends — runs under the node's handler base, the host's values
	// of Config.HandlerContext.
	cs.subs = interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: n.cfg.Clock, Logger: n.logger, BaseContext: n.handlers})
	// The node's endpoint tree is served on the sessions this stack opens by
	// the bridge's server, as on the bridge's: a peer sends its next request on the session it
	// last received on, which may be one we opened. The server hands the reports on to the
	// registry.
	srv, err := interaction.NewServer(cs.subs, interaction.ServerConfig{Serve: n.serveClientSession})
	if err != nil {
		return fail(fmt.Errorf("node: client server: %w", err))
	}
	srv.Register(cs.exchanges)
	if n.bdx != nil {
		// A requestor downloads the image on the session it queried on,
		// which may be one this stack opened: matter.js's one BdxProtocol
		// takes the BDX exchanges of every session (BdxProtocol.ts:166-187
		// at 2fc8945be).
		cs.exchanges.SetProtocolHandler(bdx.ProtocolID, serveBDX(hostcall.WithHostValues(n.life, n.handlers), n.bdx))
	}
	if cs.names == nil {
		if cs.names, err = discovery.Open(n.logger); err != nil {
			return fail(fmt.Errorf("node: client discovery: %w", err))
		}
		cs.ownNames = true
	}
	// One resumption record per peer for both roles: the store's, which
	// the CASE responder reads and writes (matter.js SessionManager.ts:271,
	// :996-1008 at 2fc8945be). A node restarted resumes with a bound peer.
	cs.resumption = handshake.NewStoreResumption(n.caseIDs.currentRecords(n.st))
	pctx := peer.Context{
		Exchanges: cs.exchanges, Names: cs.names, Fabrics: n.clientFabric,
		Resumption: cs.resumption, Logger: n.logger, Clock: n.cfg.Clock,
	}
	if n.cfg.Network.TCP.Outgoing {
		pctx.DialTCP = dialTCP(cs.exchanges, n.logger)
	}
	cs.peers, err = peer.NewSet(pctx)
	if err != nil {
		return fail(fmt.Errorf("node: client peers: %w", err))
	}
	ctx, stop := context.WithCancel(n.life)
	cs.stop, cs.served = stop, make(chan struct{})
	go func() {
		defer close(cs.served)
		// In arrival order per secure session, as controller.New serves
		// its socket (controller/controller.go, openNetwork).
		mgr := cs.exchanges
		socket.Serve(ctx, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	return cs, nil
}

// dialTCP is the client stack's TCP dialer: each connection hands its
// messages to the stack's exchanges, as the controller's does
// (controller/tcp.go, dialTCP).
func dialTCP(mgr *exchange.Manager, logger *slog.Logger) peer.DialTCP {
	d := &tcp.Dialer{Logger: logger}
	return func(ctx context.Context, addr *net.UDPAddr) (exchange.Channel, error) {
		conn, err := d.Dial(ctx, addr.String(), func(conn *tcp.Conn, msg []byte, _ func()) { mgr.HandleChannelMessage(conn, msg) })
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
}

// peerClient is the client stack a node builds for its own peer path when
// [Config].Client is nil: built at the first call that needs it, closed
// with the node. [Node.Peers] does not return it and the binding manager
// does not use it.
type peerClient struct {
	mu     sync.Mutex
	cs     *clientStack
	closed bool
	// template is the stack's configuration ([Config].PeerClient); the
	// operational resolver puts the cache it opened into it.
	template ClientConfig
}

// errNodeStopped is a peer call after the node stopped.
var errNodeStopped = errors.New("node: stopped")

// peerStack is the client stack the node's peer path establishes on: the
// configured one ([Config].Client), else the node's own, built now when it
// does not exist yet.
func (n *Node) peerStack() (*clientStack, error) {
	if n.client != nil {
		return n.client, nil
	}
	n.peerClient.mu.Lock()
	defer n.peerClient.mu.Unlock()
	if n.peerClient.closed {
		return nil, errNodeStopped
	}
	if n.peerClient.cs == nil {
		cs, err := n.newClientStack(n.peerClient.template)
		if err != nil {
			return nil, err
		}
		n.peerClient.cs = cs
	}
	return n.peerClient.cs, nil
}

// existingPeerStack is the client stack the peer path would use, nil when
// none was built: a lookup of live sessions builds nothing.
func (n *Node) existingPeerStack() *clientStack {
	if n.client != nil {
		return n.client
	}
	n.peerClient.mu.Lock()
	defer n.peerClient.mu.Unlock()
	return n.peerClient.cs
}

// clientStacks is every client stack the node runs: the configured one and
// the peer path's own.
func (n *Node) clientStacks() []*clientStack {
	var out []*clientStack
	if n.client != nil {
		out = append(out, n.client)
	}
	n.peerClient.mu.Lock()
	if n.peerClient.cs != nil {
		out = append(out, n.peerClient.cs)
	}
	n.peerClient.mu.Unlock()
	return out
}

// closeClientStacks closes every client stack at Stop; none is built after.
// work is Stop's in-flight unit, paused while a stack drains.
func (n *Node) closeClientStacks(ctx context.Context, work *countedWork) {
	n.peerClient.mu.Lock()
	n.peerClient.closed = true
	own := n.peerClient.cs
	n.peerClient.cs = nil
	n.peerClient.mu.Unlock()
	if n.client == nil && own == nil {
		return
	}
	work.pause()
	if n.client != nil {
		n.client.close(ctx)
	}
	if own != nil {
		own.close(ctx)
	}
	work.resume()
}

// close releases the client stack: what its sessions' subscriptions owe
// goes out, then the peers, the exchanges, the socket and a DNS-SD cache the
// node opened.
func (cs *clientStack) close(ctx context.Context) {
	cs.sessions.flushAll(ctx)
	if cs.subs != nil {
		_ = cs.subs.Close(ctx)
	}
	if cs.peers != nil {
		cs.peers.Close(ctx)
	}
	if cs.exchanges != nil {
		_ = cs.exchanges.Close(ctx) // bounded by Stop's context; the socket closes regardless
	}
	if cs.stop != nil {
		cs.stop()
	}
	_ = cs.socket.Close()
	if cs.served != nil {
		<-cs.served
	}
	if cs.ownNames && cs.names != nil {
		_ = cs.names.Close()
	}
}

// attachOperationalResolver attaches the node's one operational
// resolution to the bridge's port: a [discovery.Names], adapted
// ([operationalNames]). The cache is the configured client
// stack's ([ClientConfig].Names, or the one that stack opened), else the
// one the host gave the peer path ([Config].PeerClient), else one
// the node opens now, keeps for its lifetime and closes at Stop — the peer
// path's own stack, when built later, looks its peers up in it too. A
// cache that cannot be opened leaves the port unattached: the former
// subscriptions are dropped (bridge.ErrOperationalResolverMissing) and an
// ICD check-in finds no address beyond a live session's. A resolver the
// host attached before Start stays, and the node opens no cache for it.
func (n *Node) attachOperationalResolver() {
	if n.br.OperationalResolverAttached() {
		return // the host's, attached before Start
	}
	n.peerClient.mu.Lock()
	defer n.peerClient.mu.Unlock()
	names := n.resolverCacheLocked()
	if names == nil {
		own, err := discovery.Open(n.logger)
		if err != nil {
			n.logger.Warn("operational_resolver.open_failed", slog.Any("err", err))
			return
		}
		n.resolverNames, names = own, own
		n.peerClient.template.Names = own
	}
	n.br.AttachOperationalResolver(operationalNames{names})
}

// operationalNames adapts a DNS-SD cache to the bridge's port
// bridge.OperationalResolver: the addresses as UDP addresses, the TXT
// record's SII, SAI and SAT as the stated intervals (absent keys stay
// zero, not stated). The bridge cannot name client/discovery's types
// (ADR 0032), so the composition translates.
type operationalNames struct{ names *discovery.Names }

func (o operationalNames) ResolveOperational(ctx context.Context, compressedFabricID [8]byte, nodeID datatype.NodeID) (bridge.OperationalInstance, error) {
	inst, err := o.names.ResolveOperational(ctx, compressedFabricID, nodeID)
	if err != nil {
		return bridge.OperationalInstance{}, err
	}
	return operationalInstanceOf(inst), nil
}

// operationalInstanceOf is [operationalNames]' translation of one
// resolution.
func operationalInstanceOf(inst discovery.OperationalInstance) bridge.OperationalInstance {
	out := bridge.OperationalInstance{Addresses: make([]*net.UDPAddr, len(inst.Addresses))}
	for i, a := range inst.Addresses {
		out.Addresses[i] = a.UDPAddr()
	}
	if inst.TXT.SII != nil {
		out.Intervals.Idle = *inst.TXT.SII
	}
	if inst.TXT.SAI != nil {
		out.Intervals.Active = *inst.TXT.SAI
	}
	if inst.TXT.SAT != nil {
		out.Intervals.ActiveThreshold = *inst.TXT.SAT
	}
	return out
}

// resolverCacheLocked is the DNS-SD cache a client stack brings for the
// operational resolver, nil when none does (attachOperationalResolver);
// n.peerClient.mu is held.
func (n *Node) resolverCacheLocked() *discovery.Names {
	if n.client != nil && n.client.names != nil {
		return n.client.names
	}
	if n.peerClient.template.Names != nil {
		return n.peerClient.template.Names
	}
	if n.peerClient.cs != nil {
		return n.peerClient.cs.names
	}
	return nil
}

// clientFabric is our side of a peer's fabric: the node's CASE identity
// on it, its root key and a verifier rooted there — matter.js
// SessionManager.fabricFor (peer.Context.Fabrics).
func (n *Node) clientFabric(addr exchange.PeerAddress) (handshake.Fabric, bool) {
	f, ok := n.caseIDs.forFabric(addr.FabricIndex)
	if !ok {
		return handshake.Fabric{}, false
	}
	verifier, isCert := f.verifier.(*mattercert.Verifier)
	if !isCert {
		var err error
		if verifier, err = peerVerifier(f.rootCert, f.rootPublicKey); err != nil {
			return handshake.Fabric{}, false
		}
	}
	return handshake.Fabric{Identity: f.identity, RootPublicKey: f.rootPublicKey, Verifier: verifier}, true
}

// forgetClientPeers deletes every client-stack peer of a removed fabric:
// its sessions close, its resumption record and its descriptor go
// (peer.Peer.Delete). Mirrors matter.js, where every NodeSession
// registers with its fabric whatever its role (NodeSession.ts:170-173),
// the fabric's deletion force-closes them all (Fabric.ts:487-497) and
// SessionManager deletes the fabric's resumption records
// (SessionManager.ts:318-320, :591-606 at 2fc8945be).
//
// A RemoveFabric invoked on one of the peer's own client-stack sessions
// gets its response first: that peer is deleted once the response is out
// ([im.DeferAfterResponse]), as the bridge closes its invoking session
// after the response.
//
// The peers go beside each other, and their farewells within
// [clientFarewellBudget]: a peer whose connection takes nothing holds the
// removal for that long, and none for the others.
func (n *Node) forgetClientPeers(ctx context.Context, fabricIndex datatype.FabricIndex) {
	invoking := invokingClientSession(ctx)
	bounded, cancel := clock.WithTimeout(ctx, clock.Or(n.cfg.Clock), clientFarewellBudget)
	defer cancel()
	var gone sync.WaitGroup
	defer gone.Wait() // before cancel
	for _, cs := range n.clientStacks() {
		for _, p := range cs.peers.Peers() {
			if p.Address().FabricIndex != fabricIndex {
				continue
			}
			if invoking != nil && slices.Contains(p.Sessions(), invoking) {
				later := context.WithoutCancel(ctx)
				if im.DeferAfterResponse(ctx, func() { p.Delete(later) }) {
					continue
				}
			}
			gone.Go(func() { n.contain("forget_client_peer", func() { p.Delete(bounded) }) })
		}
	}
}

// clientFarewellBudget bounds the CloseSessions a removed fabric's
// client-stack peers are sent: this module's judgement, what the bridge gives
// the fabric's own (package bridge, fabricLeavingBudget).
const clientFarewellBudget = 2500 * time.Millisecond

// invokingClientSession is the client-stack session the request of ctx
// arrived on ([mattercore.WithInvokeSession]), nil when it arrived on
// another stack or none.
func invokingClientSession(ctx context.Context) *exchange.Session {
	s, _ := mattercore.InvokeSessionFromContext(ctx).(*exchange.Session)
	return s
}

// closeClientFabricSessions ends the client stack's connection processes
// and sessions to the peers of a fabric whose operational identity
// UpdateNOC replaced, and forgets their resumption records, so no session
// or resumption made under the old NOC outlives it — it runs after the
// identity moved (Node.fabricUpdated); the peers stay and connect again under the new
// one. A record the store does not remove here goes with the fabric's sweep, which
// follows, and is not resumed from before. Mirrors matter.js FailsafeContext.ts:171-174 (replaceFabric →
// SessionManager.deleteResumptionRecordsForFabric) with the fabric's
// sessions, which every role registers with it (NodeSession.ts:170-173);
// the sessions are closed by the command itself, all but the one its
// response goes out on
// (packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:373-374
// at 2fc8945be).
func (n *Node) closeClientFabricSessions(ctx context.Context, fabricIndex datatype.FabricIndex) {
	invoking := invokingClientSession(ctx)
	for _, cs := range n.clientStacks() {
		for _, p := range cs.peers.Peers() {
			addr := p.Address()
			if addr.FabricIndex != fabricIndex {
				continue
			}
			// A handshake in flight ran under the old NOC: its connection
			// process ends first, then its sessions and record go. The wait
			// is not the command's context's: a teardown whose context has
			// ended would otherwise walk the sessions before a handshake
			// finishing in that instant adopts its own, which then outlives
			// the update; the process's end is bounded by its own waits
			// (dev6a R8).
			p.Disconnect(context.WithoutCancel(ctx), nil)
			for _, s := range cs.exchanges.SessionsFor(addr) {
				// The UpdateNOC's own session closes once its response is
				// out, as the bridge's invoking session does.
				if s == invoking {
					mgr, later := cs.exchanges, context.WithoutCancel(ctx)
					if im.DeferAfterResponse(ctx, func() { mgr.CloseSession(later, s) }) {
						continue
					}
				}
				cs.exchanges.CloseSession(ctx, s)
			}
			if _, err := cs.resumption.DeleteResumptionRecord(context.WithoutCancel(ctx), addr); err != nil {
				n.logger.WarnContext(ctx, "case.resumption.remove_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
			}
		}
	}
}

// Peers returns the client stack's peer set — the nodes of our fabrics
// the node talks to as a client — or nil when [Config].Client is off.
func (n *Node) Peers() *PeerSet {
	if n.client == nil {
		return nil
	}
	return n.client.peers
}

// Bindings returns the binding manager: it resolves the entries of the
// node's Binding servers into the peers they direct (package binding).
// Without the client stack, a node entry is dropped ("client stack
// disabled"); group and self-bindings resolve as ever.
func (n *Node) Bindings() *BindingManager { return n.bindings }

// newBindings builds the binding manager over the node.
func (n *Node) newBindings() (*BindingManager, error) {
	cfg := binding.Config{Version: n.version, Topology: nodeTopology{n}, Logger: n.logger, Interaction: interaction.Config{Logger: n.logger, Clock: n.cfg.Clock}}
	// A group entry resolves through the node's group sender: the target
	// invokes without an endpoint, suppressResponse forced.
	cfg.Groups = binding.GroupSenderFunc(func(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (binding.GroupTarget, error) {
		s, err := n.groups.Sender(ctx, fabricIndex, groupID)
		if err != nil {
			return nil, err
		}
		return groupTarget{s}, nil
	})
	if n.client != nil {
		cfg.Peers = n.client.peers
		cfg.Interaction.Subscriptions = n.client.subs
	}
	m, err := binding.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("node: bindings: %w", err)
	}
	// A GroupKeyMap or key-set change reloads the fabric's group state,
	// which the group manager announces; the group entries recheck.
	n.groups.OnGroupcastChanged(func(_ context.Context, fabricIndex datatype.FabricIndex) { m.GroupKeysChanged(fabricIndex) })
	return m, nil
}

// bindingSync attaches the Binding servers of the topology the bridge
// serves to the binding manager once the node runs.
type bindingSync struct {
	// mu guards topo and running. It is released before the topology is
	// synced to the binding manager.
	mu      sync.Mutex
	topo    *endpoint.Topology
	running bool
	// syncMu serialises the syncs to the binding manager; each reads topo
	// under it, so the last sync is of the newest topology.
	syncMu sync.Mutex

	// persistMu guards persisted: the Binding servers whose list the store
	// keeps (persistBindings).
	persistMu sync.Mutex
	persisted map[*mattercore.Binding]bool

	// testBeforeStartSync, a test seam, runs in startBindings once the
	// sync is running, before its first sync; nil outside tests.
	testBeforeStartSync func()
}

// observeTopology wraps the bridge's Snapshotter: every topology it hands
// the bridge is the one the binding manager reads and whose Binding
// servers it listens to — matter.js's BindingServer registers with the
// manager as its endpoint comes up and leaves it on disposal
// (BindingServer.ts:120-126, :160-163). Each Binding server's list is
// restored from the store before the bridge serves it and before the
// manager registers its entries (persistBindings).
func (n *Node) observeTopology(inner func(context.Context) (*endpoint.Topology, error)) func(context.Context) (*endpoint.Topology, error) {
	return func(ctx context.Context) (*endpoint.Topology, error) {
		t, err := inner(ctx)
		if err != nil || t == nil {
			return t, err
		}
		// A server the node cannot serve fails the topology before any
		// participant is wired (matter_time.go).
		if err := n.attachMatterTime(t); err != nil {
			return nil, err
		}
		// A store that fails a restore read fails the topology: a server
		// is never served without its stored state, and the topology
		// before stays served.
		if err := n.persistBindings(ctx, t); err != nil {
			return nil, err
		}
		if err := n.persistUserLabels(ctx, t); err != nil {
			return nil, err
		}
		n.persistNonVolatile(ctx, t)
		// What the servers restored for a fabric the table no longer
		// holds goes before the topology is served (fabric_state.go).
		n.reconcileFabricState(ctx, t)
		n.failSafe.attachTopology(ctx, n.root.GeneralCommissioning, t)
		n.attachTLS(ctx, t)
		n.attachNodeServices(t)
		n.bindSync.mu.Lock()
		n.bindSync.topo = t
		n.bindSync.mu.Unlock()
		// Once more, now that a removal's fan-out walks t: a fabric
		// removed after the reconcile above read the table had its
		// fan-out walk the topology before t, and only this second read
		// of the table finds it gone. A removal whose row goes after this read
		// fans out over t.
		n.reconcileFabricState(ctx, t)
		n.syncNewestBindings()
		topologyAssembled(ctx)
		return t, nil
	}
}

// startBindings attaches the current topology's Binding servers; from
// here on every reassembly does.
func (n *Node) startBindings() {
	n.bindSync.mu.Lock()
	n.bindSync.running = true
	n.bindSync.mu.Unlock()
	if n.bindSync.testBeforeStartSync != nil {
		n.bindSync.testBeforeStartSync()
	}
	n.syncNewestBindings()
}

// syncNewestBindings syncs the newest topology to the binding manager once
// the sync runs (startBindings). The syncs run one at a time, each on the
// topology read under syncMu: of a reassembly's sync and Start's, the one
// that runs last syncs the newest topology, never an older one read
// before the other's.
func (n *Node) syncNewestBindings() {
	n.bindSync.syncMu.Lock()
	defer n.bindSync.syncMu.Unlock()
	n.bindSync.mu.Lock()
	t, running := n.bindSync.topo, n.bindSync.running
	n.bindSync.mu.Unlock()
	if !running {
		return
	}
	if t == nil {
		t = n.br.Topology()
	}
	if t != nil {
		n.syncBindings(t)
	}
}

// persistBindings restores each Binding server of the topology the node
// has not met before from the store and saves its later changes, under its
// endpoint's key (bindingKey) — before the bridge serves the topology and
// before startBindings registers its entries, so the binding manager sees
// the stored entries at start (BindingServer.ts:120-126). A server met
// again in a reassembly is not restored again: its list is the newer (and
// the stored one, since every change is saved). One that left the topology
// is forgotten. A restore that fails fails the topology, so the server is
// never served without its Save hook (a write answering SUCCESS that is
// not stored) and never restored over a list it served; the servers
// restored before it are kept with the ones the node met already.
func (n *Node) persistBindings(ctx context.Context, t *endpoint.Topology) error {
	n.bindSync.persistMu.Lock()
	defer n.bindSync.persistMu.Unlock()
	current := map[*mattercore.Binding]bool{}
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			b, ok := srv.(*mattercore.Binding)
			if !ok || current[b] {
				continue
			}
			if !n.bindSync.persisted[b] {
				key := bindingKey(ep)
				if err := b.Persist(ctx, n.persisted.bindingConfig(context.WithoutCancel(ctx), n.version, key)); err != nil {
					n.logger.WarnContext(ctx, "binding.restore", slog.String("key", key), slog.Any("err", err))
					if n.bindSync.persisted == nil {
						n.bindSync.persisted = map[*mattercore.Binding]bool{}
					}
					maps.Copy(n.bindSync.persisted, current)
					return err
				}
			}
			current[b] = true
		}
	}
	n.bindSync.persisted = current
	return nil
}

// bindingServers are the Binding servers of a topology by endpoint.
func bindingServers(t *endpoint.Topology) map[datatype.EndpointNumber]*mattercore.Binding {
	out := map[datatype.EndpointNumber]*mattercore.Binding{}
	if t == nil {
		return out
	}
	for _, ep := range t.Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			if b, ok := srv.(*mattercore.Binding); ok {
				out[ep.ID] = b
			}
		}
	}
	return out
}

// syncBindings attaches the topology's Binding servers and detaches those
// it no longer has.
func (n *Node) syncBindings(t *endpoint.Topology) {
	want := bindingServers(t)
	for _, ep := range n.bindings.Attached() {
		if _, ok := want[ep]; !ok {
			n.bindings.Detach(ep)
		}
	}
	for ep, b := range want {
		n.bindings.Attach(ep, b)
	}
}

// nodeTopology is the node as the binding manager reads it.
type nodeTopology struct{ n *Node }

func (t nodeTopology) topology() *endpoint.Topology {
	t.n.bindSync.mu.Lock()
	topo := t.n.bindSync.topo
	t.n.bindSync.mu.Unlock()
	if topo == nil {
		topo = t.n.br.Topology()
	}
	return topo
}

func (t nodeTopology) endpoint(id datatype.EndpointNumber) *endpoint.Endpoint {
	topo := t.topology()
	if topo == nil {
		return nil
	}
	return topo.FindByID(id)
}

// NodeID implements [binding.Topology]: our node id on the fabric, from
// its CASE identity.
func (t nodeTopology) NodeID(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool) {
	f, ok := t.n.caseIDs.forFabric(fabricIndex)
	if !ok {
		return 0, false
	}
	return f.identity.NodeID, true
}

// HasEndpoint implements [binding.Topology].
func (t nodeTopology) HasEndpoint(id datatype.EndpointNumber) bool { return t.endpoint(id) != nil }

// HasServer implements [binding.Topology].
func (t nodeTopology) HasServer(id datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	ep := t.endpoint(id)
	if ep == nil {
		return false
	}
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv != nil && srv.MatterDescribe().ID == cluster {
			return true
		}
	}
	return false
}

// ClientClusters implements [binding.Topology].
func (t nodeTopology) ClientClusters(id datatype.EndpointNumber) []datatype.ClusterID {
	ep := t.endpoint(id)
	if ep == nil {
		return nil
	}
	return slices.Clone(ep.ClientClusters)
}

// HasGroupKey implements [binding.Topology]: the fabric's GroupKeyMap maps
// the group to a key set it holds (groups.Manager.HasUsableKey).
func (t nodeTopology) HasGroupKey(fabricIndex datatype.FabricIndex, groupID datatype.GroupID) bool {
	// Under the node's lifetime: a lookup Stop cancels is no key, and
	// not logged.
	ok, err := t.n.groups.HasUsableKey(t.n.life, fabricIndex, groupID)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.n.logger.Debug("binding.group_key.lookup_failed", slog.Any("err", err))
	}
	return err == nil && ok
}

// groupTarget adapts a [groups.Sender] to [binding.GroupTarget].
type groupTarget struct{ s *groups.Sender }

func (g groupTarget) Invoke(ctx context.Context, req spec.RequestPayload) error {
	return g.s.Invoke(ctx, req, groups.RequestOptions{})
}
