// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/controller/ThreadDiagnosticsService.ts (matterjs-server) — pin lifts are followed function by function.

package netdiag

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

// The times of a collection. Mirrors matterjs-server
// packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:162-167
// at 9df552b.
const (
	// Lifetime is how long a batch is served from the cache.
	Lifetime = time.Hour
	// firstBatch is how long a caller waits for a slow collection before it
	// gets what there is.
	firstBatch = 5 * time.Second
	// debounce is how long the nodes have to pause for the next partial
	// batch.
	debounce = 5 * time.Second
)

const (
	// collectionLimit bounds one collection, its border routers' probes
	// included, and one probe: a source is expected to bound itself below
	// that.
	collectionLimit = 4 * time.Minute
	// maxNetworks bounds the cache, whose keys callers choose.
	maxNetworks = 256
)

// ErrExtPanID is an extended PAN id that is not 16 hex digits.
var ErrExtPanID = errors.New("netdiag: not an extended PAN id")

// Config configures a [Service].
type Config struct {
	// Registry lists the border routers. The service must be closed before
	// it.
	Registry *brdiscovery.Registry
	// Transports are the ways to ask a border router, the preferred one
	// first.
	Transports []Transport
	// Clock is the system clock when nil.
	Clock clock.Clock
	// Logger is slog.Default when nil.
	Logger *slog.Logger
}

// Service collects and keeps the diagnostics of the networks whose border
// routers its registry lists. Its methods are safe for concurrent use, and on
// nil, where they do nothing.
type Service struct {
	registry    *brdiscovery.Registry
	transports  []Transport
	clock       clock.Clock
	log         *slog.Logger
	ctx         context.Context // ends with Close
	cancel      context.CancelFunc
	work        sync.WaitGroup
	unsubscribe func()
	observers   observe.Listeners[Batch]
	outbox      outbox.Queue

	mu      sync.Mutex
	closed  bool
	routers map[string]*router     // by the border router's extended address
	running map[string]*collection // by network
	batches ordered.Map[string, Batch]
}

// router is what asking a border router for a source came to.
type router struct {
	network   string
	addresses []netip.Addr
	done      chan struct{} // closed once source is final
	source    Source        // nil when no transport reaches it
}

// collection is one running collection of a network.
type collection struct {
	// first is closed with the first batch, done at the end; latest is set
	// before, under the service's lock, and nil when the service closed.
	first, done chan struct{}
	latest      *Batch
}

// New returns the service, nil without a registry or a transport. It asks
// every border router the registry reports from then on for a source, once.
func New(cfg Config) *Service {
	if cfg.Registry == nil || len(cfg.Transports) == 0 {
		return nil
	}
	s := &Service{
		registry: cfg.Registry, transports: slices.Clone(cfg.Transports), clock: clock.Or(cfg.Clock), log: cfg.Logger,
		routers: map[string]*router{}, running: map[string]*collection{},
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.unsubscribe = s.registry.OnChange(s.routerChanged)
	return s
}

// Close ends the running collections and waits for them; no observer is
// called afterwards, and a Fetch finds nothing. It must not be called by an
// observer.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.unsubscribe()
	s.work.Wait()
}

// OnBatch calls fn with every batch, those of a running collection included,
// until the returned function is called. fn runs one call at a time; it must
// neither block nor call Fetch or Close.
func (s *Service) OnBatch(fn func(Batch)) (unsubscribe func()) {
	if s == nil {
		return func() {}
	}
	return s.observers.Add(fn)
}

// Fetch returns the diagnostics of the network extPanID, 16 hex digits of
// either case: a complete batch younger than [Lifetime], else what a
// collection yields, which concurrent calls share. A collection that takes
// longer than 5 s answers with a batch that is [ReasonInProgress] or
// [ReasonNoResponsesYet]; the following ones go to [Service.OnBatch].
//
// With force the cache is not used, a collection already running is waited
// for and followed by a new one, and border routers without a source are asked
// for one again. ctx bounds the waiting, not the collection. ok is false on a
// nil or closed service.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:295-381
// (getOrFetch) at 9df552b.
func (s *Service) Fetch(ctx context.Context, extPanID string, force bool) (b Batch, ok bool, err error) {
	if s == nil {
		return Batch{}, false, nil
	}
	if id, err := hex.DecodeString(extPanID); err != nil || len(id) != 8 {
		return Batch{}, false, fmt.Errorf("%w: %q", ErrExtPanID, extPanID)
	}
	network := strings.ToUpper(extPanID)
	s.mu.Lock()
	if prior := s.running[network]; force && prior != nil {
		// Two collections would race on the border router's results. One that
		// another forced call started meanwhile is new enough for this one.
		s.mu.Unlock()
		select {
		case <-prior.done:
		case <-ctx.Done():
			return Batch{}, false, ctx.Err()
		}
		s.mu.Lock()
	}
	if s.closed {
		s.mu.Unlock()
		return Batch{}, false, nil
	}
	if b, ok := s.batches.Get(network); ok && !force && b.Partial == "" && s.fresh(b) {
		s.mu.Unlock()
		return b, true, nil
	}
	c := s.running[network]
	if c == nil {
		c = &collection{first: make(chan struct{}), done: make(chan struct{})}
		s.running[network] = c
		s.work.Go(func() { s.collect(network, force, c) }) //nolint:contextcheck // the collection outlives the caller, it ends with Close
	}
	s.mu.Unlock()
	select {
	case <-c.first:
	case <-ctx.Done():
		return Batch{}, false, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || c.latest == nil {
		return Batch{}, false, nil
	}
	return *c.latest, true, nil
}

// RefreshAll fetches every network the registry lists, without waiting for
// the result (refreshAllKnown, ThreadDiagnosticsService.ts:257-270,
// matterjs-server at 9df552b).
func (s *Service) RefreshAll(force bool) {
	if s == nil {
		return
	}
	networks := map[string]bool{}
	entries := s.registry.List()
	for i := range entries {
		networks[entries[i].ExtPanID] = true
	}
	delete(networks, "")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for network := range networks {
		s.work.Go(func() {
			if _, _, err := s.Fetch(s.ctx, network, force); err != nil {
				s.log.Debug("thread.netdiag.refresh_failed", slog.String("network", network), slog.Any("err", err))
			}
		})
	}
}

// Cached returns the last batch of every network that is younger than
// [Lifetime], and those a failure ended at any age (listCached,
// ThreadDiagnosticsService.ts:231-249,
// matterjs-server at 9df552b).
func (s *Service) Cached() []Batch {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Batch
	for b := range s.batches.Values() {
		if b.Partial.Terminal() || s.fresh(b) {
			out = append(out, b)
		}
	}
	return out
}

// Remaining is how long b is served from the cache yet; expires is false for
// a batch a failure ended, which never is.
func (s *Service) Remaining(b Batch) (d time.Duration, expires bool) {
	if s == nil || b.Partial.Terminal() {
		return 0, false
	}
	return max(0, Lifetime-clock.Since(s.clock, b.CollectedAt)), true
}

func (s *Service) fresh(b Batch) bool {
	return clock.Since(s.clock, b.CollectedAt) < Lifetime
}

// routerChanged asks a border router for a source when it appears, and
// forgets one that is gone. A change asks nothing: the next Fetch looks at the
// addresses (ThreadDiagnosticsService.ts:205-214,
// matterjs-server at 9df552b).
func (s *Service) routerChanged(e brdiscovery.Event) {
	switch e.Kind {
	case brdiscovery.EventAdded:
		if e.Entry.ExtPanID != "" && len(e.Entry.Addresses) > 0 {
			s.ask(e.Entry, false)
		}
	case brdiscovery.EventRemoved:
		s.mu.Lock()
		delete(s.routers, e.Entry.ExtAddress)
		s.mu.Unlock()
	case brdiscovery.EventUpdated:
	}
}

// ask has the transports asked for a source at br, unless they were: an answer
// stands while br is in its network, one without a source only while br has
// the same addresses and again is false. Nil once the service closed.
func (s *Service) ask(br brdiscovery.Entry, again bool) *router {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if r := s.routers[br.ExtAddress]; r != nil && r.network == br.ExtPanID {
		select {
		case <-r.done:
			if r.source != nil || !again && slices.Equal(r.addresses, br.Addresses) {
				return r
			}
		default:
			return r
		}
	}
	r := &router{network: br.ExtPanID, addresses: br.Addresses, done: make(chan struct{})}
	s.routers[br.ExtAddress] = r
	s.work.Go(func() {
		defer close(r.done)
		ctx, cancel := clock.WithTimeout(s.ctx, s.clock, collectionLimit)
		defer cancel()
		r.source = s.open(ctx, br)
	})
	return r
}

// open is the first transport's source that is in br's network, nil without
// one.
func (s *Service) open(ctx context.Context, br brdiscovery.Entry) Source {
	for _, t := range s.transports {
		src, ok, err := t.Open(ctx, br)
		if err != nil {
			s.log.Debug("thread.netdiag.open_failed", slog.String("border_router", br.ExtAddress), slog.Any("err", err))
			continue
		}
		if !ok {
			continue
		}
		if network := strings.ToUpper(hex.EncodeToString(src.ExtPANID())); network != br.ExtPanID {
			s.log.Debug("thread.netdiag.other_network", slog.String("border_router", br.ExtAddress), slog.String("announced", br.ExtPanID), slog.String("answered", network))
			continue
		}
		return src
	}
	return nil
}

// chosen is the border router a collection asks.
type chosen struct {
	*router
	entry brdiscovery.Entry
}

// choose picks the network's best border router with a source, waiting for
// those still being asked: in the order of [brdiscovery.Rank], those with
// link-local addresses alone after them.
func (s *Service) choose(network string, again bool) (picked chosen, networkName string, reason Reason) {
	entries := slices.DeleteFunc(s.registry.List(), func(e brdiscovery.Entry) bool { return e.ExtPanID != network || len(e.Addresses) == 0 })
	ranked := append(brdiscovery.Rank(entries), slices.DeleteFunc(entries, func(e brdiscovery.Entry) bool { return e.Dialable() })...)
	if len(ranked) == 0 {
		return chosen{}, "", ReasonBorderRouterUnreachable
	}
	asked := make([]*router, 0, len(ranked))
	for i := range ranked {
		if r := s.ask(ranked[i], again); r != nil {
			asked = append(asked, r)
		}
	}
	for i, r := range asked {
		<-r.done
		if r.source != nil {
			return chosen{router: r, entry: ranked[i]}, ranked[i].NetworkName, ""
		}
	}
	return chosen{}, ranked[0].NetworkName, ReasonNoSource
}

// collect runs one collection of network from the choice of a border router to
// the last batch.
func (s *Service) collect(network string, again bool, c *collection) {
	ctx, cancel := clock.WithTimeout(s.ctx, s.clock, collectionLimit)
	defer cancel()
	b := Batch{ExtPanID: network}
	picked, name, reason := s.choose(network, again)
	if b.NetworkName = name; name == "" {
		s.mu.Lock()
		last, _ := s.batches.Get(network)
		b.NetworkName = last.NetworkName
		s.mu.Unlock()
	}
	if reason == "" {
		b.Source = picked.source.Kind()
		reason = s.stream(ctx, picked, c, &b)
	}
	b.Partial = reason
	s.publish(c, b, true)
}

// stream asks the source and publishes what arrived after 5 s, then whenever
// the nodes pause; it returns with every node in b. Mirrors matterjs-server
// packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:720-817 at
// 9df552b.
func (s *Service) stream(ctx context.Context, from chosen, c *collection, b *Batch) Reason {
	arrived := make(chan thread.DiagnosticResponse)
	ended := make(chan error, 1)
	go func() {
		ended <- from.source.Query(ctx, func(n thread.DiagnosticResponse) {
			select {
			case arrived <- n:
			case <-ctx.Done():
			}
		})
	}()
	var nodes ordered.Map[string, thread.DiagnosticResponse]
	timer := s.clock.NewTimer(firstBatch)
	defer timer.Stop()
	for answered := false; ; {
		select {
		case n := <-arrived:
			nodes.Set(nodeKey(n, nodes.Len()), n)
			if answered {
				timer.Reset(debounce)
			}
		case <-timer.C():
			answered = true
			b.Nodes, b.Partial = slices.Collect(nodes.Values()), ReasonInProgress
			if len(b.Nodes) == 0 {
				b.Partial = ReasonNoResponsesYet
			}
			s.publish(c, *b, false)
		case err := <-ended:
			b.Nodes = slices.Collect(nodes.Values())
			if err == nil {
				return ""
			}
			s.log.Debug("thread.netdiag.query_failed", slog.String("border_router", from.entry.ExtAddress), slog.Int("nodes", len(b.Nodes)), slog.Any("err", err))
			s.forget(from)
			if len(b.Nodes) > 0 {
				return ""
			}
			if ctx.Err() != nil {
				return ReasonTimeout
			}
			return reasonOf(err)
		}
	}
}

// nodeKey tells the nodes of a collection apart: by extended address, else by
// RLOC16, else each is its own (ThreadDiagnosticsService.ts:754-761,
// matterjs-server at 9df552b).
func nodeKey(n thread.DiagnosticResponse, i int) string {
	switch {
	case len(n.ExtMACAddress) > 0:
		return hex.EncodeToString(n.ExtMACAddress)
	case n.Rloc16 != nil:
		return "rloc16:" + strconv.Itoa(int(*n.Rloc16))
	}
	return "#" + strconv.Itoa(i)
}

// reasonOf is the reason of a source's failure
// (ThreadDiagnosticsService.ts:945-953,
// matterjs-server at 9df552b).
func reasonOf(err error) Reason {
	switch {
	case errors.Is(err, ErrUnreachable):
		return ReasonUnreachable
	case errors.Is(err, ErrProtocol):
		return ReasonProtocol
	}
	return ReasonTimeout
}

// forget drops a source that failed, so the next collection asks its border
// router anew: it may have another address by then.
func (s *Service) forget(from chosen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.routers[from.entry.ExtAddress] == from.router {
		delete(s.routers, from.entry.ExtAddress)
	}
}

// publish keeps b, answers the callers waiting for the first batch and tells
// the observers; last ends the collection.
func (s *Service) publish(c *collection, b Batch, last bool) {
	b.CollectedAt = s.clock.Now()
	s.mu.Lock()
	if !s.closed {
		s.batches.Set(b.ExtPanID, b)
		if s.batches.Len() > maxNetworks {
			oldest, _, _ := s.batches.First()
			s.batches.Delete(oldest)
		}
		c.latest = &b
		s.outbox.Add(func() { s.tell(b) })
	}
	select {
	case <-c.first:
	default:
		close(c.first)
	}
	if last {
		delete(s.running, b.ExtPanID)
		close(c.done)
	}
	s.mu.Unlock()
	s.outbox.Deliver(false)
}

func (s *Service) tell(b Batch) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		s.observers.Emit(s.log, "thread.netdiag.observer_panic", "batch", b)
	}
}
