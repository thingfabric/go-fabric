// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netdiag

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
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

// The times of a collection. Those of matterjs-server's service.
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
	// collectionLimit bounds one collection, the wait for its border
	// routers included: a source is expected to bound itself below that.
	collectionLimit = 4 * time.Minute
	// maxOpening is how many border routers are asked for a source at once,
	// openLimit how long one may take, counted from its turn.
	maxOpening = 4
	openLimit  = time.Minute
	// maxWaiting is how many border routers wait for their turn. One past it
	// is not asked: a later Fetch of its network does.
	maxWaiting = 64
	// maxNetworks bounds the cache, whose keys callers choose.
	maxNetworks = 256
	// maxNodes bounds the nodes of one collection, whose number is the
	// source's to say; it is what the REST source reads of one answer.
	maxNodes = 1024
)

// ErrExtPANID is an extended PAN id that is not 16 hex digits.
var ErrExtPANID = errors.New("netdiag: not an extended PAN id")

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
	waiting []*router              // for their turn, those a collection waits for first
	opening int                    // how many have it
	running map[string]*collection // by network
	batches ordered.Map[string, Batch]
}

// router is what asking a border router for a source came to.
type router struct {
	entry  brdiscovery.Entry // as it was asked
	wanted bool              // by a collection, under the service's lock
	done   chan struct{}     // closed once the two below are final
	source Source            // nil when no transport reaches it
	// unanswered is set when nobody found out whether one does. The service
	// forgets such a router, so it is asked again.
	unanswered bool
}

// collection is one running collection of a network.
type collection struct {
	forced bool
	// first is closed with the first batch, done at the end; latest is set
	// before, under the service's lock, and nil when the service closed.
	first, done chan struct{}
	latest      *Batch
	// again is set when a forced RefreshAll came meanwhile: one forced
	// collection follows.
	again bool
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
// observer. When ctx ends first it returns ctx's error; the work ends all the
// same, and a later Close waits for it again.
func (s *Service) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.unsubscribe()
	ended := make(chan struct{})
	go func() {
		s.work.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
// longer than 5 s once a border router is chosen answers with a batch that is
// [ReasonInProgress] or [ReasonNoResponsesYet]; the following ones go to
// [Service.OnBatch].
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
	if !validExtPANID(extPanID) {
		return Batch{}, false, fmt.Errorf("%w: %q", ErrExtPANID, extPanID)
	}
	network := strings.ToUpper(extPanID)
	s.mu.Lock()
	// Two collections would race on the border router's results. One that
	// another forced call started since this one waits is new enough for it.
	for waited := false; force; waited = true {
		prior := s.running[network]
		if prior == nil || waited && prior.forced {
			break
		}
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
	if b, ok := s.completeLocked(network); ok && !force {
		s.mu.Unlock()
		return b, true, nil
	}
	c := s.running[network]
	if c == nil {
		c = s.startLocked(network, force) //nolint:contextcheck // the collection outlives the caller, it ends with Close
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

// validExtPANID reports whether id is an extended PAN id, 16 hex digits.
func validExtPANID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 8
}

// completeLocked is the network's batch that a Fetch answers from.
func (s *Service) completeLocked(network string) (Batch, bool) {
	b, ok := s.batches.Get(network)
	return b, ok && b.Partial == "" && s.fresh(b)
}

// startLocked starts a collection of network, which has none running.
func (s *Service) startLocked(network string, forced bool) *collection {
	c := &collection{forced: forced, first: make(chan struct{}), done: make(chan struct{})}
	s.running[network] = c
	s.work.Go(func() { s.collect(network, forced, c) })
	return c
}

// RefreshAll has every network the registry lists collected as a [Service.Fetch]
// would, and waits for none of them. With force one collection follows a
// running one, however many calls came meanwhile. Mirrors matterjs-server
// packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:257-270 at
// 9df552b (refreshAllKnown), where each call waits on its own.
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
		if !validExtPANID(network) {
			s.log.Debug("thread.netdiag.refresh_failed", slog.String("network", network), slog.Any("err", ErrExtPANID))
			continue
		}
		_, complete := s.completeLocked(network)
		switch c := s.running[network]; {
		case c != nil:
			c.again = c.again || force
		case force || !complete:
			s.startLocked(network, force)
		}
	}
}

// Cached returns the last batch of every network that is younger than
// [Lifetime], and those a failure ended without a node at any age (listCached,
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
		if lasting(b) || s.fresh(b) {
			out = append(out, b)
		}
	}
	return out
}

// Remaining is how long b is listed by [Service.Cached] yet; expires is false
// for a batch a failure ended without a node, which stays.
func (s *Service) Remaining(b Batch) (d time.Duration, expires bool) {
	if s == nil || lasting(b) {
		return 0, false
	}
	return max(0, Lifetime-clock.Since(s.clock, b.CollectedAt)), true
}

// lasting reports whether b says only that a collection failed, which stays
// true at any age; nodes grow old.
func lasting(b Batch) bool { return b.Partial.Terminal() && len(b.Nodes) == 0 }

func (s *Service) fresh(b Batch) bool {
	return clock.Since(s.clock, b.CollectedAt) < Lifetime
}

// routerChanged asks a border router for a source when it appears, and
// forgets one that is gone. A change asks nothing: the next Fetch looks at the
// addresses.
func (s *Service) routerChanged(e brdiscovery.Event) {
	switch e.Kind {
	case brdiscovery.EventAdded:
		if e.Entry.ExtPanID != "" && len(e.Entry.Addresses) > 0 {
			s.ask(e.Entry, false, false)
		}
	case brdiscovery.EventRemoved:
		s.mu.Lock()
		s.dropLocked(s.routers[e.Entry.ExtAddress])
		s.mu.Unlock()
	case brdiscovery.EventUpdated:
	}
}

// ask has the transports asked for a source at br, unless they were: an answer
// stands while br is in its network, one without a source only while br has
// the same addresses and again is false. wanted is that of a collection, which
// goes before the border routers that merely appeared. Nil once the service
// closed.
func (s *Service) ask(br brdiscovery.Entry, wanted, again bool) *router {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if r := s.routers[br.ExtAddress]; r != nil && r.entry.ExtPanID == br.ExtPanID {
		select {
		case <-r.done:
			if r.source != nil || !again && slices.Equal(r.entry.Addresses, br.Addresses) {
				return r
			}
		default:
			if i := slices.Index(s.waiting, r); i >= 0 && wanted && !r.wanted {
				s.waiting = slices.Delete(s.waiting, i, i+1)
				r.wanted = true
				s.enqueueLocked(r)
			}
			return r
		}
	}
	s.dropLocked(s.routers[br.ExtAddress])
	r := &router{entry: br, wanted: wanted, done: make(chan struct{})}
	s.routers[br.ExtAddress] = r
	s.enqueueLocked(r)
	s.openNextLocked()
	return r
}

// enqueueLocked has r wait for its turn: a wanted one behind the other wanted
// ones, any other last. Past the bound the last one is not asked.
func (s *Service) enqueueLocked(r *router) {
	at := len(s.waiting)
	if first := slices.IndexFunc(s.waiting, func(r *router) bool { return !r.wanted }); r.wanted && first >= 0 {
		at = first
	}
	s.waiting = slices.Insert(s.waiting, at, r)
	if n := len(s.waiting); n > maxWaiting {
		last := s.waiting[n-1]
		s.log.Debug("thread.netdiag.not_asked", slog.String("border_router", last.entry.ExtAddress), slog.Int("max", maxWaiting))
		s.dropLocked(last)
	}
}

// openNextLocked gives the free places to the border routers that wait. One
// that waits costs no goroutine, and its time has not begun.
func (s *Service) openNextLocked() {
	for !s.closed && s.opening < maxOpening && len(s.waiting) > 0 {
		r := s.waiting[0]
		s.waiting = slices.Delete(s.waiting, 0, 1)
		s.opening++
		s.work.Go(func() {
			ctx, cancel := clock.WithTimeout(s.ctx, s.clock, openLimit)
			src := s.open(ctx, r.entry)
			ended := ctx.Err() != nil
			cancel()
			s.mu.Lock()
			defer s.mu.Unlock()
			r.source, r.unanswered = src, src == nil && ended
			if r.unanswered {
				s.dropLocked(r)
			}
			close(r.done)
			s.opening--
			s.openNextLocked()
		})
	}
}

// dropLocked forgets r, so a later ask starts anew; one still waiting for its
// turn ends without an answer.
func (s *Service) dropLocked(r *router) {
	if r == nil {
		return
	}
	if s.routers[r.entry.ExtAddress] == r {
		delete(s.routers, r.entry.ExtAddress)
	}
	if i := slices.Index(s.waiting, r); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
		r.unanswered = true
		close(r.done)
	}
}

// askListed is ask for a collection; nil too when br has left the registry
// since it was listed, whose event may have come before the ask.
func (s *Service) askListed(br brdiscovery.Entry, again bool) *router {
	r := s.ask(br, true, again)
	if r == nil {
		return nil
	}
	// Get delivers the registry's events, so it is called without the lock.
	if _, listed := s.registry.Get(br.ExtAddress); listed {
		return r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLocked(r)
	return nil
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
			s.log.Debug("thread.netdiag.other_network", slog.String("border_router", br.ExtAddress), slog.String("expected", br.ExtPanID), slog.String("reported", network))
			continue
		}
		return src
	}
	return nil
}

// choose picks the network's best border router with a source, waiting for
// those still being asked: in the order of [brdiscovery.Rank], those with
// link-local addresses alone after them. Without one it is [ReasonTimeout]
// when a border router's answer is still unknown.
func (s *Service) choose(ctx context.Context, network string, again bool) (picked *router, networkName string, reason Reason) {
	type asking struct {
		*router
		networkName string // as the border router announces it now
	}
	entries := slices.DeleteFunc(s.registry.List(), func(e brdiscovery.Entry) bool { return e.ExtPanID != network || len(e.Addresses) == 0 })
	ranked := append(brdiscovery.Rank(entries), slices.DeleteFunc(entries, func(e brdiscovery.Entry) bool { return e.Dialable() })...)
	asked := make([]asking, 0, len(ranked))
	for i := range ranked {
		if r := s.askListed(ranked[i], again); r != nil { //nolint:contextcheck // the opening outlives the collection, it ends with Close
			asked = append(asked, asking{router: r, networkName: ranked[i].NetworkName})
		}
	}
	if len(asked) == 0 {
		return nil, "", ReasonBorderRouterUnreachable
	}
	networkName, reason = ranked[0].NetworkName, ReasonNoSource
	for _, r := range asked {
		select {
		case <-r.done:
		case <-ctx.Done():
			return nil, networkName, ReasonTimeout
		}
		if r.source != nil {
			return r.router, r.networkName, ""
		}
		if r.unanswered {
			reason = ReasonTimeout
		}
	}
	return nil, networkName, reason
}

// collect runs one collection of network from the choice of a border router to
// the last batch.
func (s *Service) collect(network string, again bool, c *collection) {
	ctx, cancel := clock.WithTimeout(s.ctx, s.clock, collectionLimit)
	defer cancel()
	b := Batch{ExtPANID: network}
	picked, name, reason := s.choose(ctx, network, again)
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
// the nodes pause; it returns with every node in b, but for those past
// [maxNodes]. Mirrors matterjs-server
// packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:720-817 at
// 9df552b.
func (s *Service) stream(ctx context.Context, from *router, c *collection, b *Batch) Reason {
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
	leftOut := false
	for answered := false; ; {
		select {
		case n := <-arrived:
			key := nodeKey(n, nodes.Len())
			if nodes.Len() == maxNodes && !nodes.Has(key) {
				if !leftOut {
					leftOut = true
					s.log.Warn("thread.netdiag.nodes_left_out", slog.String("border_router", from.entry.ExtAddress), slog.Int("max", maxNodes))
				}
				continue
			}
			nodes.Set(key, n)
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
			// Its border router is asked anew by the next collection: it may
			// have another address by then.
			s.mu.Lock()
			s.dropLocked(from)
			s.mu.Unlock()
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

// publish keeps b, answers the callers waiting for the first batch and tells
// the observers; last ends the collection, and starts the one that is to follow
// in the same step, so that a forced Fetch waiting for the end finds it.
func (s *Service) publish(c *collection, b Batch, last bool) {
	b.CollectedAt = s.clock.Now()
	s.mu.Lock()
	if !s.closed {
		s.batches.Delete(b.ExtPANID) // to the end: the one updated longest ago goes
		s.batches.Set(b.ExtPANID, b)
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
		delete(s.running, b.ExtPANID)
		close(c.done)
		if c.again && !s.closed {
			s.startLocked(b.ExtPANID, true)
		}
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
