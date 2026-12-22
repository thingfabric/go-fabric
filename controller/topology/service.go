// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package topology

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	generaldiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	threaddiagdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

// The defaults of [Config] — matterjs-server's at 0bd06f22
// (NetworkTopologyService.ts:133-136).
const (
	DefaultDebounce           = 2 * time.Second
	DefaultPeriodic           = 60 * time.Second
	DefaultRefreshTimeout     = 30 * time.Second
	DefaultRefreshConcurrency = 4
)

// Config configures a [Service]; the zero value is matterjs-server's
// defaults on the system clock.
type Config struct {
	// Debounce is the trailing debounce of a change-driven rebuild: every
	// change restarts it, but a burst of changes waits at most
	// maxDebounceBursts debounces from its first change; 0 is
	// [DefaultDebounce].
	Debounce time.Duration
	// Periodic is the interval of the periodic rebuild, which catches what
	// arrives without a node event; 0 is [DefaultPeriodic].
	Periodic time.Duration
	// RefreshTimeout bounds a [Service.Refresh]: no read starts after it;
	// 0 is [DefaultRefreshTimeout].
	RefreshTimeout time.Duration
	// RefreshConcurrency caps the reads of a refresh in flight at once; 0
	// is [DefaultRefreshConcurrency].
	RefreshConcurrency int
	// Clock paces the debounce, the periodic rebuild and the refresh
	// deadline and stamps CollectedAt; nil is the system clock. The
	// controller's own (controller.Config.Clock) is the natural choice.
	Clock clock.Clock
	// BorderRouters is the border-router registry the service builds
	// with and rebuilds on; nil is the controller's own
	// (controller.Controller.BorderRouters) for [New], none otherwise.
	BorderRouters BorderRouters
	// Logger receives the service's diagnostics: once per claim, an
	// extended address or an RLOC16 within one Thread network two nodes
	// claim, which the graph resolves to neither
	// (matter.controller.topology.claim_collision); nil logs nothing.
	Logger *slog.Logger
	// Context carries the values the service's observers ([Service.OnChanged])
	// get as their ctx and its refresh reads run under; only its values
	// count — the service ends its own derivation at [Service.Close], so a
	// cancellation or deadline it carries ends nothing. A host hands it
	// the values of its controller's handler hook
	// (controller.Config.HandlerContext); nil is context.Background().
	// A rebuild collapses a burst of changes from many causes, so its
	// observers get these values rather than any one cause's.
	Context context.Context
}

// BorderRouters is what the service reads of a border-router registry —
// matterjs-server's Pick<BorderRouterRegistry, "list" | "events"> at
// 0bd06f22 (NetworkTopologyService.ts:88-89): *brdiscovery.Registry.
type BorderRouters interface {
	List() []brdiscovery.Entry
	OnChange(fn func(brdiscovery.Event)) (unsubscribe func())
}

// The refresh paths, endpoint 0 — matterjs-server's THREAD_REFRESH_PATHS
// and WIFI_REFRESH_PATHS at 0bd06f22 (NetworkTopologyService.ts:55, :61):
// a Thread node's neighbour and route tables, interfaces, RLOC16, role,
// network name and extended PAN id; a Wi-Fi node's BSSID, channel, RSSI
// and network list. The route table is read as there, for the supplement
// this port leaves out.
var (
	threadRefreshPaths = []client.AttributePath{
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrNeighborTable),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrRouteTable),
		client.AttributeAt(0, generaldiagdef.ClusterID, generaldiagdef.AttrNetworkInterfaces),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrRloc16),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrRoutingRole),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrNetworkName),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrExtendedPanId),
	}
	wifiRefreshPaths = []client.AttributePath{
		client.AttributeAt(0, wifidiagdef.ClusterID, wifidiagdef.AttrBssid),
		client.AttributeAt(0, wifidiagdef.ClusterID, wifidiagdef.AttrChannelNumber),
		client.AttributeAt(0, wifidiagdef.ClusterID, wifidiagdef.AttrRssi),
		client.AttributeAt(0, netcommdef.ClusterID, netcommdef.AttrNetworks),
	}
)

// member is one node the service builds from and refreshes: a
// client.Node, or a test's fake.
type member interface {
	image() (Image, bool)
	read(ctx context.Context, paths []client.AttributePath) error
}

// clientMember is a commissioned client.Node.
type clientMember struct{ n *client.Node }

func (m clientMember) image() (Image, bool) { return ImageOf(m.n) }

// read re-reads paths fabric-filtered, every value whatever the cached
// versions (IncludeKnownVersions): the report lands in the node's image.
func (m clientMember) read(ctx context.Context, paths []client.AttributePath) error {
	_, err := m.n.Read(ctx, client.ReadRequest{Attributes: paths, IncludeKnownVersions: true})
	return err
}

// Service keeps the graph of a controller's commissioned nodes current
// and tells its observers when it moved — matterjs-server's
// NetworkTopologyService at 0bd06f22 (NetworkTopologyService.ts:132-303).
// It is safe for concurrent use; [Service.Close] stops it.
//
// A rebuild runs after a node's change (a report or read applied, a
// connection-state change, a commission, a decommission) once
// [Config].Debounce passed without another, every [Config].Periodic, and
// after a [Service.Refresh]. matterjs-server at 0bd06f22 schedules a
// rebuild for an attribute change of NetworkCommissioning,
// GeneralDiagnostics, ThreadNetworkDiagnostics and WiFiNetworkDiagnostics
// only (NetworkTopologyService.ts:46, :161-166); a node's changed event carries no
// path, so here every applied report schedules one — the debounce
// collapses a burst, and the hash keeps an unchanged graph from reaching
// the observers.
type Service struct {
	members func() []member
	cfg     Config
	clk     clock.Clock

	// emitMu serialises build, hash comparison and observer calls: every
	// snapshot that reaches the gate is built under it (emitBuilt), so a
	// build older than the last one told never moves the gate back
	// (go-fabric#676, adpt-43).
	emitMu   sync.Mutex
	lastHash string

	mu        sync.Mutex
	closed    bool
	debounce  clock.Timer
	burst     time.Time // the first change the pending debounce collects
	periodic  clock.Timer
	inflight  *flight
	observers map[int]func(context.Context, Topology)
	nextObs   int
	sources   []Source
	unwatchBR func()
	// unwatchNodes stops observing the members' changes; nil without.
	unwatchNodes func()
	// logged are the claim collisions logged, by kind and value (logMu).
	logMu  sync.Mutex
	logged map[string]bool
	// values is [Config].Context without its cancellation, the ctx of
	// every observer call.
	values context.Context //nolint:containedctx // the observers' context, Config.Context's values
	life   context.Context //nolint:containedctx // the service's lifetime, cancelled by Close: a refresh's reads outlive their caller
	cancel context.CancelFunc
	// work counts the refreshes, the timer rebuilds and a refresh's read
	// workers running; Close waits for them. Added to under mu while not
	// closed only (enter), or by a refresh it counts already
	// (runWithDeadline).
	work sync.WaitGroup
}

// flight is one refresh, shared by the callers that arrive while it runs.
type flight struct {
	done chan struct{}
	topo Topology
}

// New starts a service over ctrl's commissioned nodes (controller.Nodes).
// It observes the nodes' changes on ctrl's registry from the moment it is
// built, whenever that is — a node's applied report or read, its
// connection-state change, its commission and its decommission schedule a
// rebuild — matterjs-server's attributeChanged, nodeAvailabilityChanged,
// nodeAdded and nodeDecommissioned at 0bd06f22
// (NetworkTopologyService.ts:161-169) — and so does its leaving the
// registry (a Forget, an Erase, a cull), which no decommission announces
// (review II, rework of R2-P2-fabric-08). The controller's border-router
// registry, unless cfg.BorderRouters names another, classifies the Thread
// neighbours; the periodic rebuild starts at once. Over a controller
// whose Close has begun it observes nothing and rebuilds on its timer.
func New(ctrl *controller.Controller, cfg Config) *Service {
	if cfg.BorderRouters == nil {
		if r := ctrl.BorderRouters(); r != nil {
			cfg.BorderRouters = r
		}
	}
	return newService(func() []member {
		nodes := ctrl.Nodes()
		out := make([]member, len(nodes))
		for i, n := range nodes {
			out[i] = clientMember{n}
		}
		return out
	}, func(changed func()) (stop func()) {
		return observeNodes(ctrl.Registry(), changed)
	}, cfg)
}

// observeNodes calls changed for every node event that schedules a
// rebuild; nothing over a nil registry. It only restarts a timer, so it
// is safe on a node's job queue.
func observeNodes(r *client.Registry, changed func()) (stop func()) {
	if r == nil {
		return func() {}
	}
	stops := []func(){
		r.OnNodeChanged(func(context.Context, *client.Node) { changed() }),
		r.OnNodeConnectionStateChanged(func(context.Context, *client.Node, client.ConnectionState) { changed() }),
		r.OnNodeCommissioned(func(context.Context, *client.Node) { changed() }),
		r.OnNodeDecommissioned(func(context.Context, *client.Node) { changed() }),
		r.OnNodeDeleted(func(context.Context, *client.Node) { changed() }),
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}
}

// newService starts a service over members; watch, when not nil, tells it
// of the members' changes until the service closes.
func newService(members func() []member, watch func(changed func()) (stop func()), cfg Config) *Service {
	if cfg.Debounce <= 0 {
		cfg.Debounce = DefaultDebounce
	}
	if cfg.Periodic <= 0 {
		cfg.Periodic = DefaultPeriodic
	}
	if cfg.RefreshTimeout <= 0 {
		cfg.RefreshTimeout = DefaultRefreshTimeout
	}
	if cfg.RefreshConcurrency <= 0 {
		cfg.RefreshConcurrency = DefaultRefreshConcurrency
	}
	s := &Service{members: members, cfg: cfg, clk: clock.Or(cfg.Clock), observers: map[int]func(context.Context, Topology){}}
	s.values = context.Background()
	if cfg.Context != nil {
		s.values = context.WithoutCancel(cfg.Context)
	}
	s.life, s.cancel = context.WithCancel(s.values)
	s.mu.Lock()
	s.armPeriodicLocked()
	s.mu.Unlock()
	if watch != nil {
		s.unwatchNodes = watch(s.changed)
	}
	if cfg.BorderRouters != nil {
		// A border router added, updated or removed schedules a rebuild
		// (NetworkTopologyService.ts:170-172, matterjs-server at 0bd06f22).
		s.unwatchBR = cfg.BorderRouters.OnChange(func(brdiscovery.Event) { s.changed() })
	}
	return s
}

// armPeriodicLocked arms the next periodic rebuild
// (NetworkTopologyService.ts:174, matterjs-server at 0bd06f22).
func (s *Service) armPeriodicLocked() {
	s.periodic = s.clk.AfterFunc(s.cfg.Periodic, func() {
		if !s.enter() {
			return
		}
		defer s.work.Done()
		s.rebuild()
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.closed {
			s.armPeriodicLocked()
		}
	})
}

// Topology builds a snapshot from the nodes' images as they stand, without
// telling the observers — matterjs-server's getTopology at 0bd06f22
// (NetworkTopologyService.ts:179-182). What it returns never enters the
// change gate: a host that hands a snapshot to a client and then relies on
// [Service.OnChanged] reads through [Service.Snapshot] instead.
func (s *Service) Topology() Topology {
	var brs []brdiscovery.Entry
	if s.cfg.BorderRouters != nil {
		brs = s.cfg.BorderRouters.List()
	}
	t, collisions := build(s.images(), brs, s.clk.Now())
	s.logCollisions(collisions)
	return t
}

// logCollisions logs each claim collision once for the service's life
// (review II, R2-P6-bound-2362, owner decision 222).
func (s *Service) logCollisions(collisions []collision) {
	if s.cfg.Logger == nil || len(collisions) == 0 {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logged == nil {
		s.logged = map[string]bool{}
	}
	for _, c := range collisions {
		key := c.kind + "/" + c.value
		if s.logged[key] {
			continue
		}
		s.logged[key] = true
		s.cfg.Logger.Warn("matter.controller.topology.claim_collision", slog.String("kind", c.kind), slog.String("value", c.value),
			slog.Any("nodes", c.nodes),
			slog.String("reason", "two commissioned nodes claim it; the graph resolves it to neither, and a neighbour naming it shows as unknown"))
	}
}

// images lists the members' images, then every source's in registration
// order — matterjs-server's #build at 0bd06f22
// (NetworkTopologyService.ts:307).
func (s *Service) images() []Image {
	var out []Image
	for _, m := range s.members() {
		if img, ok := m.image(); ok {
			out = append(out, img)
		}
	}
	s.mu.Lock()
	sources := slices.Clone(s.sources)
	s.mu.Unlock()
	for _, src := range sources {
		out = append(out, src.Images()...)
	}
	return out
}

// Source is an additional provider of graph nodes — matterjs-server's
// TopologyNodeSource at 0bd06f22 (NetworkTopologyService.ts:72-81): its
// images are derivation inputs only, [Service.Refresh] never reads them.
// go-fabric-server's imported test nodes are one.
type Source interface {
	// Images lists the source's nodes as they stand.
	Images() []Image
}

// AddSource registers src; it returns the function that removes it
// again. Registering schedules a rebuild; a source already registered
// is not added twice — the second registration's remove does nothing
// (NetworkTopologyService.ts:188-194, matterjs-server at 0bd06f22).
// Registrations are compared with ==, so src is a comparable value, a
// pointer as a rule. The host calls [Service.Changed] when its source's
// node set changes — the rebuild is debounced like any other
// (nodeAdded/nodeRemoved → #scheduleRebuild). Removing schedules a
// rebuild too. A closed service, or a nil src, registers nothing.
func (s *Service) AddSource(src Source) (remove func()) {
	s.mu.Lock()
	if s.closed || src == nil || slices.Contains(s.sources, src) {
		s.mu.Unlock()
		return func() {}
	}
	s.sources = append(s.sources, src)
	s.mu.Unlock()
	s.changed()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.sources = slices.DeleteFunc(s.sources, func(x Source) bool { return x == src })
			s.mu.Unlock()
			s.changed()
		})
	}
}

// Changed schedules a debounced rebuild — what a [Source]'s host calls
// when a node of its source was added or removed. A closed service
// ignores it.
func (s *Service) Changed() { s.changed() }

// Snapshot builds a snapshot from the nodes' images as they stand, tells
// the observers when the graph moved since the last snapshot they were
// told of, and returns it — [Service.Refresh] without the network reads.
// A host answers a client's "get topology" through it, so that what the
// client was handed is what the change gate compares the next rebuild
// with: a node commissioned and removed before the debounced rebuild of
// its commissioning ran is then told as removed, where after
// [Service.Topology] the rebuild finds the graph equal to the last one
// told and tells no one (go-fabric#676). The observers run on the caller's
// goroutine before Snapshot returns, one call at a time with every other
// emit; an observer must not call it. After [Service.Close] it returns a
// snapshot without telling anyone. matterjs-server's getTopology is a
// pure read (NetworkTopologyService.ts:179-182 at 0bd06f22); this goes
// ahead of it.
func (s *Service) Snapshot() Topology { return s.emitBuilt() }

// OnChanged calls fn with every snapshot that differs from the one before
// it — the first included — until the returned function is called. fn
// runs on the service's goroutine, one call at a time — or on the
// goroutine of a [Service.Snapshot] call; it must not call
// [Service.Refresh], which waits for that goroutine, nor
// [Service.Snapshot], nor [Service.Close], which waits for the observers.
// ctx is [Config].Context without its cancellation, whatever caused the
// rebuild.
func (s *Service) OnChanged(fn func(ctx context.Context, t Topology)) (unsubscribe func()) {
	s.mu.Lock()
	id := s.nextObs
	s.nextObs++
	s.observers[id] = fn
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.observers, id)
			s.mu.Unlock()
		})
	}
}

// Refresh re-reads the network diagnostics of every available Thread and
// Wi-Fi node, at most [Config].RefreshConcurrency at once, then rebuilds,
// tells the observers when the graph moved and returns the snapshot —
// matterjs-server's refresh at 0bd06f22 (NetworkTopologyService.ts:207-244).
// Callers that arrive while a refresh runs share it. A failed read is
// skipped. Once [Config].RefreshTimeout passed no further read starts and
// the refresh builds from what it has; the reads in flight run on (until
// [Service.Close]) and their reports reach the next rebuild
// (:196-203, :287-303). A [Source]'s nodes are never read, only built
// from (:196-198). ctx bounds the caller's wait only. After Close it
// returns a snapshot without reading or telling anyone.
func (s *Service) Refresh(ctx context.Context) (Topology, error) {
	f := s.joinRefresh()
	if f == nil {
		return s.Topology(), nil
	}
	select {
	case <-f.done:
		return f.topo, nil
	case <-ctx.Done():
		return Topology{}, ctx.Err()
	}
}

// joinRefresh returns the refresh in flight, or starts one when none
// runs — the join of [Service.Refresh], a call of its own so a test can
// hold two callers on one flight without leaning on the scheduler
// (#476). After Close it returns nil.
func (s *Service) joinRefresh() *flight {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	f := s.inflight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		s.inflight = f
		s.work.Add(1)
		go s.runRefresh(f)
	}
	return f
}

// enter counts a timer's rebuild into work, unless the service is closed:
// false tells the timer to do nothing.
func (s *Service) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.work.Add(1)
	return true
}

func (s *Service) runRefresh(f *flight) {
	defer s.work.Done()
	defer func() {
		s.mu.Lock()
		if s.inflight == f {
			s.inflight = nil
		}
		s.mu.Unlock()
		close(f.done)
	}()
	var tasks []func()
	for _, m := range s.members() {
		img, ok := m.image()
		if !ok || !img.Available {
			continue
		}
		var paths []client.AttributePath
		switch networkType(img.NetworkFeatures) {
		case NetworkThread:
			paths = threadRefreshPaths
		case NetworkWiFi:
			paths = wifiRefreshPaths
		default:
			continue
		}
		tasks = append(tasks, func() { _ = m.read(s.life, paths) })
	}
	s.runWithDeadline(tasks)
	f.topo = s.emitBuilt()
}

// runWithDeadline runs tasks on RefreshConcurrency workers until all
// returned or the deadline passed; after it no worker starts a task —
// matterjs-server's runWithConcurrency at 0bd06f22
// (NetworkTopologyService.ts:550-564). A task still running at the
// deadline is not waited for here, but the workers count in work: Close,
// which cancels the reads (life), waits for them, so no read outlives the
// service. It runs on a refresh work counts.
func (s *Service) runWithDeadline(tasks []func()) {
	if len(tasks) == 0 {
		return
	}
	var expired atomic.Bool
	var next atomic.Int64
	all := make(chan struct{})
	var wg sync.WaitGroup
	workers := min(s.cfg.RefreshConcurrency, len(tasks))
	s.work.Add(workers + 1) // the workers and the goroutine that waits for them
	for range workers {
		wg.Go(func() {
			defer s.work.Done()
			for !expired.Load() {
				i := int(next.Add(1)) - 1
				if i >= len(tasks) {
					return
				}
				tasks[i]()
			}
		})
	}
	go func() {
		defer s.work.Done()
		wg.Wait()
		close(all)
	}()
	deadline := s.clk.NewTimer(s.cfg.RefreshTimeout)
	defer deadline.Stop()
	select {
	case <-all:
	case <-deadline.C():
		expired.Store(true)
	case <-s.life.Done():
		expired.Store(true)
	}
}

// maxDebounceBursts bounds a burst: its rebuild runs at the latest this
// many debounces after its first change. Every applied report of every
// node is a change here (observeNodes), where matterjs-server
// schedules only on a diagnostics attribute it reads; without the bound
// one node that reports more often than every debounce — a power meter —
// would hold off every change-driven rebuild until the periodic one
// (review II, R2-P6-fsm-2314).
const maxDebounceBursts = 5

// changed schedules a rebuild after the debounce, restarting a pending
// one — matterjs-server's #scheduleRebuild at 0bd06f22
// (NetworkTopologyService.ts:260-268) — but no later than
// maxDebounceBursts debounces after the burst's first change.
func (s *Service) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	now := s.clk.Now()
	if s.debounce != nil {
		s.debounce.Stop()
	} else {
		s.burst = now
	}
	wait := min(s.cfg.Debounce, max(s.burst.Add(maxDebounceBursts*s.cfg.Debounce).Sub(now), 0))
	var t clock.Timer
	t = s.clk.AfterFunc(wait, func() {
		s.mu.Lock()
		if s.debounce == t {
			s.debounce = nil
		}
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.work.Add(1)
		s.mu.Unlock()
		defer s.work.Done()
		s.rebuild()
	})
	s.debounce = t
}

// rebuild builds and tells the observers when the graph moved.
func (s *Service) rebuild() { s.emitBuilt() }

// emitBuilt builds a snapshot under emitMu, tells the observers when its
// hash differs from the last one told and returns it — matterjs-server's
// #emitIfChanged at 0bd06f22 (NetworkTopologyService.ts:279-285), with the
// build inside the lock: built before it, a rebuild that waited on a newer
// one would announce the older graph last and set the gate to it
// (go-fabric#676, adpt-43). A closed service tells no one (:240-242).
func (s *Service) emitBuilt() Topology {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	t := s.Topology()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return t
	}
	obs := make([]func(context.Context, Topology), 0, len(s.observers))
	for _, id := range sortedKeys(s.observers) {
		obs = append(obs, s.observers[id])
	}
	s.mu.Unlock()
	h := hashTopology(t)
	if h == s.lastHash {
		return t
	}
	s.lastHash = h
	for _, fn := range obs {
		fn(s.values, t)
	}
	return t
}

func sortedKeys(m map[int]func(context.Context, Topology)) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Close stops the timers, cancels the reads of a refresh in flight, drops
// the sources and stops observing the nodes; nothing is told afterwards
// (NetworkTopologyService.ts:247-258, matterjs-server at 0bd06f22). It
// returns once no observer is being called and every refresh and timer
// rebuild has returned (review #154), so an observer must not call it. It
// is idempotent.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.sources = nil
	if s.debounce != nil {
		s.debounce.Stop()
	}
	if s.periodic != nil {
		s.periodic.Stop()
	}
	s.mu.Unlock()
	s.cancel()
	if s.unwatchNodes != nil {
		s.unwatchNodes()
	}
	if s.unwatchBR != nil {
		s.unwatchBR()
	}
	// An emit that passed its closed check finishes telling under emitMu;
	// every later one finds the service closed.
	s.emitMu.Lock()
	s.emitMu.Unlock() //nolint:staticcheck,gocritic // an empty critical section: waits for the emit under way
	s.work.Wait()
}

// hashTopology is the graph's identity without CollectedAt: the nodes
// sorted by id, the connections by source, target and network —
// matterjs-server's hashTopology at 0bd06f22
// (NetworkTopologyService.ts:530-539). Reordering is not a change.
func hashTopology(t Topology) string {
	nodes := slices.Clone(t.Nodes)
	slices.SortStableFunc(nodes, func(a, b Node) int { return strings.Compare(a.ID, b.ID) })
	conns := slices.Clone(t.Connections)
	slices.SortStableFunc(conns, func(a, b Connection) int {
		if c := strings.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		if c := strings.Compare(a.Target, b.Target); c != 0 {
			return c
		}
		return strings.Compare(string(a.Network), string(b.Network))
	})
	b, _ := json.Marshal(struct {
		Nodes       []Node
		Connections []Connection
	}{nodes, conns})
	return string(b)
}
