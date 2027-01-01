// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/metrics"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/udp"
)

// DefaultStart is the instant a site's [clocktest.Fake] starts at when the
// test supplies no clock.
var DefaultStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// DefaultSettle is the quiet period of [Site.Settle], and of [Site.Run]
// before it moves a fake clock to its next deadline, on a site whose work the
// site cannot count whole: on loopback sockets, or on another clock than a
// [clocktest.Fake].
const DefaultSettle = 10 * time.Millisecond

// countedSettle is the default quiet period of an in-memory site on a fake
// clock. Its datagrams, its hosts' work in hand and its timers are counted, and
// a goroutine of the process that works is seen; the period covers the instants
// between two of these.
const countedSettle = 3 * time.Millisecond

// holdBudget is how long, on the wall clock, a host's counted work holds
// a fake site clock while nothing on the site moves — no datagram sent,
// no counter changed. Past it the work no longer holds the clock (the
// site logs it): work that waits on the clock while counted would
// otherwise stall the site. matter.js MockTime abandons a host operation
// after MAX_HOST_ASYNC_MS (packages/testing/src/mocks/time.ts:63-70 and
// :169-180 at 2fc8945be), measured on the host's clock for the same
// reason: counted in turns it would shrink when the machine is loaded.
// Work of [pinning] has no budget.
const holdBudget = time.Second

// idleBudget is the budget of counted work in a process that has been idle all
// that time — no goroutine runnable, running or in a system call: such work
// waits for the clock or the peer (a report for its answer, a stop for that
// report), and nothing but a step moves it. It holds on an in-memory site
// alone; work that waits for a lock or the disk is [pinning]'s.
const idleBudget = 100 * time.Millisecond

// pinning is the work that holds the clock without a budget: a node.build and
// a store call wait on no clock, so they cannot stall the site, and on a
// loaded machine they can take longer.
var pinning = []string{inflight.NodeBuild, inflight.StoreCalls}

// busyGrace bounds the process-wide goroutine check on an in-memory site
// with a fake clock: a runnable goroutine delays a step by at most this
// long after the site's last change. The check stands in for the work no
// counter names (the goroutine a fired channel timer woke, a handshake's
// first message being computed); bounding it keeps the goroutines of the
// tests running beside this one from starving the site's clock.
const busyGrace = 50 * time.Millisecond

// busyRate is how much faster than the wall clock the site's clock may run
// while a goroutine of the process works: a step to a deadline d away waits
// up to d/busyRate for an idle process, at least busyGrace, at most busyMost. The goroutine
// may be the site's own, woken by the step before and not scheduled yet; a
// far deadline reached without it ends what it was about to finish — a
// search cancelled at 3 min returned at the next deadline, 15 s later. An
// idle process steps at once, however far.
const busyRate = 5

// busyMost is the longest such wait. The goroutine it is for has long been
// scheduled by then; without a bound a step of a quarter of an hour waited for
// three minutes where a parallel test kept the process at work.
const busyMost = 5 * time.Second

// DefaultWait is how long [Site.Eventually] and [Site.Settle] wait, on the
// site's wall clock ([Options].Wall), when their context has no deadline
// of its own: a condition that never holds ends the test with an error
// instead of hanging it until go test's timeout.
const DefaultWait = 30 * time.Second

// ErrWaited is the error of a wait without a context deadline that ran
// out of the site's own ([Options].Wait).
var ErrWaited = errors.New("fabrictest: the site's wait ran out (Options.Wait; the context had no deadline)")

// closeTimeout bounds the site's teardown of one host.
const closeTimeout = 10 * time.Second

// Options configures a [Site].
type Options struct {
	// Version is the Matter version of the hosts the site configures: the
	// devices of [Site.AddDevice] and the controllers, unless their own
	// options name another; "" is [surface.Matter16]. A device's own
	// policies name the version too, or the node refuses it.
	Version surface.Version
	// Clock is the time source of every device and controller of the site;
	// nil is a new [clocktest.Fake] at [DefaultStart]. A test that drives
	// parts of its own on the system clock against a device of the site
	// passes clock.System{}.
	Clock clock.Clock
	// Net shapes the in-memory network's delivery; [Network.Set] changes
	// it later. Ignored with Loopback.
	Net NetOptions
	// Loopback runs the site's hosts on real UDP sockets on the loopback
	// address ([::1], an ephemeral port each) instead of the in-memory
	// network, for a test that needs sockets. The site still answers its
	// controllers' DNS-SD queries from what the devices publish. On a fake
	// clock a loopback site runs alone among the process's loopback sites:
	// [NewSite] waits while a test outside its own tree (the test, its
	// parents and subtests) holds an open one, as the site's quiet check
	// cannot tell another loopback site's work from its own.
	Loopback bool
	// Settle is the quiet period of [Site.Settle]; 0 is [DefaultSettle], or 3 ms
	// on an in-memory site with a fake clock, whose work is counted.
	Settle time.Duration
	// Wait bounds [Site.Eventually] and [Site.Settle] on the Wall clock
	// when their context has no deadline; 0 is [DefaultWait]. A context
	// with a deadline is waited on as it is.
	Wait time.Duration
	// Wall is the clock the quiet period is measured on and the quiet
	// check paces itself by — the machine's time, whatever Clock the hosts
	// run on, since "nothing ran for 10 ms" is a statement about the
	// process; nil is [clock.System].
	Wall clock.Clock
	// StoreOnDisk keeps each device's state in a SQLite file in the test's
	// temporary directory, as a deployment does, instead of in memory
	// (store/memstore and endpoint/memstore, the default). Either way the
	// state survives [Device.Restart], which starts the new node on the
	// same store; a test sets it to exercise the SQLite encoding across a
	// restart.
	StoreOnDisk bool
	// Logger receives the logs of the hosts the site builds — the nodes,
	// the controllers and their components; nil discards those. A
	// component that logs to slog.Default() rather than to the logger it
	// is given (OperationalCredentials' matter.opcreds.cmd lines) still
	// reaches the process's default logger.
	Logger *slog.Logger
}

// Site is a set of in-process Matter hosts — devices ([Site.AddDevice])
// and controllers ([Site.AddController]) — on one network and one clock.
// It mirrors matter.js's MockSite (packages/node/src/testing/mock-site.ts):
// every host closes with the site, and the site closes when the test
// ends. It is safe for concurrent use.
type Site struct {
	tb   TB
	opts Options
	// dir holds the devices' SQLite files (Options.StoreOnDisk). It is created before Close is
	// registered, so the test's cleanup removes it only after Close has
	// stopped every node (cleanups run last-registered first).
	dir  string
	clk  clock.Clock
	wall clock.Clock // Options.Wall
	fake *clocktest.Fake
	net  *Network
	log  *slog.Logger

	// groups are the in-flight counters of the site's hosts, one per
	// device and controller (internal/inflight); guarded by mu.
	groups []*inflight.Group
	// abandoned is, per group, the work that held the clock past
	// holdBudget and no longer holds it: a counter holds the site only
	// above its abandoned level, and the level follows the counter down
	// (matter.js marks the operation abandoned, time.ts:169-180). Guarded
	// by mu.
	abandoned map[*inflight.Group]map[string]int64
	// staleUnread is the same for the timers whose time nobody received.
	staleUnread int

	// inSyscall is the number of the process's standing goroutines in a
	// system call (os/signal's loop, once a test of the binary called
	// signal.Notify), which never leave it and are no work of the site:
	// the fewest seen since the site was built. A count taken once would
	// include another parallel test's passing system calls and hide this
	// site's work once those end; the minimum only ever errs towards
	// waiting longer.
	inSyscall atomic.Uint64

	// mu guards closers and nextIndex.
	mu          sync.Mutex
	nextIndex   int
	devices     []*Device
	controllers []*Controller
	// advertisers are the records of the controllers built on
	// ControllerConfig (controller_advertiser.go), under advMu.
	advMu       sync.Mutex
	advertisers []*controllerAdvertiser
	closers     []func()
	closeOnce   sync.Once
}

// NewSite returns an empty site, closed when tb ends: a test's cleanup or
// [Program.Close].
func NewSite(tb TB, opts Options) *Site {
	tb.Helper()
	opts.Version = cmp.Or(opts.Version, surface.Matter16)
	s := &Site{tb: tb, opts: opts, clk: opts.Clock, wall: clock.Or(opts.Wall), log: opts.Logger, nextIndex: 1}
	if s.clk == nil {
		s.fake = clocktest.New(DefaultStart)
		s.clk = s.fake
	} else if f, ok := s.clk.(*clocktest.Fake); ok {
		s.fake = f
	}
	if s.log == nil {
		// A test site is quiet by design: its hosts log only to a logger
		// the test hands it (Options.Logger), never to slog.Default() as a
		// library component's nil logger does (docs/guides/observability.md).
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.opts.Wait <= 0 {
		s.opts.Wait = DefaultWait
	}
	if s.opts.Settle <= 0 {
		s.opts.Settle = countedSettle
		if s.strictBusy() {
			s.opts.Settle = DefaultSettle
		}
	}
	if !opts.Loopback {
		s.net = newNetwork(s.clk, opts.Net)
	} else if s.fake != nil {
		holdLoopbackSlot(tb)
	}
	s.dir = tb.TempDir()
	s.inSyscall.Store(goroutinesInSyscall())
	tb.Cleanup(s.Close)
	return s
}

// goroutinesInSyscall is the process's count of goroutines in a system
// call.
func goroutinesInSyscall() uint64 {
	sample := []metrics.Sample{{Name: "/sched/goroutines/not-in-go:goroutines"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return sample[0].Value.Uint64()
}

// Clock is the site's clock.
func (s *Site) Clock() clock.Clock { return s.clk }

// Fake is the site's clock as a [clocktest.Fake]; nil when the test gave
// the site another clock.
func (s *Site) Fake() *clocktest.Fake { return s.fake }

// Net is the in-memory network; nil with [Options].Loopback.
func (s *Site) Net() *Network { return s.net }

// Loopback reports whether the site runs on real UDP sockets.
func (s *Site) Loopback() bool { return s.opts.Loopback }

// Logger is the logger the site hands its hosts.
func (s *Site) Logger() *slog.Logger { return s.log }

// Devices are the site's devices in the order they were added.
func (s *Site) Devices() []*Device { return s.devicesSnapshot() }

// Controllers are the site's controllers in the order they were added.
func (s *Site) Controllers() []*Controller {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Controller(nil), s.controllers...)
}

func (s *Site) devicesSnapshot() []*Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Device(nil), s.devices...)
}

// index hands out the next host index: a host's address on the in-memory
// network and its DNS-SD host name.
func (s *Site) index() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.nextIndex
	s.nextIndex++
	return i
}

// logTeardown reports err of what the site closes — a node's stop, a
// store's or a socket's close — through the test's log, so a host that
// fails to stop is seen in the test's output; it does not fail the
// test.
func (s *Site) logTeardown(what string, err error) {
	if err != nil {
		s.tb.Logf("fabrictest: %s: %v", what, err)
	}
}

// onClose runs fn when the site closes, the last registered first.
func (s *Site) onClose(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closers = append(s.closers, fn)
}

// Close closes every host of the site, the last added first: controllers
// and devices stop, their sockets close. It is idempotent and runs when
// the test ends — the matter.js site's close (mock-site.ts:182).
func (s *Site) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		closers := s.closers
		s.closers = nil
		s.mu.Unlock()
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	})
}

// listen opens a host's UDP listener: on the in-memory network at the
// host's address, or on a loopback socket.
func (s *Site) listen(index int, g *inflight.Group) (*udp.Listener, error) {
	if s.net != nil {
		return s.net.listen(hostAddr(index), g)
	}
	return udp.New(udp.Config{LocalAddr: loopbackListen, Logger: s.log})
}

// loopbackListen is a loopback host's listen address: [::1], an
// ephemeral port.
const loopbackListen = "[::1]:0"

// Settle waits until the site is quiet for the settle period
// ([Options].Settle): no datagram sent and none queued unread on the
// in-memory network, no work in hand on any host — a datagram being
// handled, a message an exchange took and its reader has not finished
// with, a report being sent, a host callback queued, a node's start or
// stop (internal/inflight) — and no goroutine of the test process
// runnable, running (but the one waiting) or in a system call. On an
// in-memory site with a fake clock the last check delays it by at most a
// short grace after the site's last change, so the goroutines of other
// tests in the binary do not starve the site; on loopback sockets and on
// any other clock it holds as long as a goroutine works. It moves no
// clock. A ctx without a deadline is bounded by [Options].Wait
// ([ErrWaited]).
func (s *Site) Settle(ctx context.Context) error { return s.quiet(ctx, nil, s.waitUntil(ctx), nil) }

// Step moves a fake site clock by d under the quiet protocol: it waits
// until the site is quiet ([Site.Settle]), advances the clock by d —
// firing every timer due in it, in deadline order, each callback awaited
// ([clocktest.Fake.Advance]) — and waits until the site is quiet again. A
// test that drives the clock by hand steps it with Step, never with
// [Site.Fake]().Advance while the stack may be working: the clock would
// move under a host still handling a message. It is matter.js's mock
// clock `advance(ms)`, awaited (packages/testing/src/mocks/time.ts:638-663
// at 2fc8945be), between two waits for the task queue to drain. Without a
// fake clock it fails.
func (s *Site) Step(ctx context.Context, d time.Duration) error {
	if s.fake == nil {
		return errors.New("fabrictest: Step needs a fake site clock (Options.Clock is not a clocktest.Fake)")
	}
	if err := s.quiet(ctx, nil, s.waitUntil(ctx), func() time.Duration { return d }); err != nil {
		return fmt.Errorf("fabrictest: step: %w", err)
	}
	s.fake.Advance(d)
	if err := s.quiet(ctx, nil, s.waitUntil(ctx), nil); err != nil {
		return fmt.Errorf("fabrictest: step: %w", err)
	}
	return nil
}

// advanceSteps bounds the steps of one [Site.Advance].
const advanceSteps = 60

// Advance moves a fake site clock by d from deadline to deadline, the site
// quiet before each step and at the end, so what a timer starts runs before the
// next one fires. A d with many deadlines is walked in at most about sixty
// steps, each firing the timers in it in order as [Site.Step] does. Without a
// fake clock it fails.
func (s *Site) Advance(ctx context.Context, d time.Duration) error {
	if s.fake == nil {
		return errors.New("fabrictest: Advance needs a fake site clock (Options.Clock is not a clocktest.Fake)")
	}
	end, least, until := s.fake.Monotonic()+d, d/advanceSteps, s.waitUntil(ctx)
	next := func() time.Duration {
		left := end - s.fake.Monotonic()
		if at, ok := s.fake.Next(); ok {
			return min(left, max(at.Sub(s.fake.Now()), least))
		}
		return left
	}
	for next() > 0 {
		if err := s.quiet(ctx, nil, until, next); err != nil {
			return fmt.Errorf("fabrictest: advance: %w", err)
		}
		s.fake.Advance(next())
	}
	if err := s.quiet(ctx, nil, until, nil); err != nil {
		return fmt.Errorf("fabrictest: advance: %w", err)
	}
	return nil
}

// drain waits until the network and every host's counted work are quiet
// for the settle period, holding the clock meanwhile: it counts a
// node.stop in own, which an outer [Site.Run] or [Site.Eventually] sees
// as work, and does not count it itself. It reads no goroutine states
// but on loopback sockets, whose kernel work no counter sees. Counted work
// that stands for holdBudget with nothing moving ends the wait, as it ends
// a quiet period's hold.
func (s *Site) drain(ctx context.Context, own *inflight.Group) error {
	own.Enter(inflight.NodeStop)
	defer own.Leave(inflight.NodeStop)
	pollers.Add(1)
	defer pollers.Add(-1)
	until := s.waitUntil(ctx)
	wall := s.wall
	samples := make([]metrics.Sample, len(busyMetrics))
	for i, name := range busyMetrics {
		samples[i].Name = name
	}
	busyWork := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, g := range s.groups {
			for c, v := range g.Snapshot() {
				if g == own && c == inflight.NodeStop {
					v--
				}
				if v > 0 {
					return true
				}
			}
		}
		return false
	}
	last, _, _ := s.state()
	since := wall.Now()
	moved, starved := since, false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		now := wall.Now()
		if !until.IsZero() && !now.Before(until) {
			return ErrWaited
		}
		cur, _, pinned := s.state()
		switch {
		case cur != last || s.pending() > 0:
			last, since, moved = cur, now, now
		case s.opts.Loopback && s.busyHolds(samples, now.Sub(moved), holdBudget, &starved):
			since = now
		default:
			stable := now.Sub(since)
			if stable >= s.opts.Settle && (!busyWork() || (stable >= holdBudget && !pinned)) {
				return nil
			}
		}
		pollSleep(wall, time.Millisecond, nil)
	}
}

// newGroup registers the in-flight counters of a new host named name.
func (s *Site) newGroup(name string) *inflight.Group {
	g := inflight.New(name)
	s.mu.Lock()
	s.groups = append(s.groups, g)
	s.mu.Unlock()
	return g
}

// hostClock is the clock a host of the site is built with: on a fake
// site clock the fake carrying the host's counters, so every component
// the host builds on it counts its work there (internal/inflight); the
// site's clock as it is otherwise.
func (s *Site) hostClock(g *inflight.Group) clock.Clock {
	if s.fake == nil {
		return s.clk
	}
	return inflight.WithGroup(s.clk, g)
}

// siteState is what the quiet check compares between two looks: a
// change of any field is the site moving.
type siteState struct {
	sent    uint64
	changes uint64
	unread  int
}

// state is the site's look for the quiet check: held reports counted
// work beyond its abandoned level or a timer's time nobody received yet
// ([clocktest.Fake.Unread]), pinned work without a budget ([pinning]).
func (s *Site) state() (st siteState, held, pinned bool) {
	st.sent = s.sent()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fake != nil {
		st.unread = s.fake.Unread()
		held = st.unread > s.staleUnread
		s.staleUnread = min(s.staleUnread, st.unread)
	}
	for _, g := range s.groups {
		st.changes += g.Changes()
		snap := g.Snapshot()
		ab := s.abandoned[g]
		for c, v := range snap {
			if v > ab[c] {
				held = true
			}
		}
		pinned = pinned || slices.ContainsFunc(pinning, func(c string) bool { return snap[c] > 0 })
		for c, a := range ab {
			if v := snap[c]; v < a {
				if v <= 0 {
					delete(ab, c)
				} else {
					ab[c] = v
				}
			}
		}
	}
	return st, held, pinned
}

// abandon stops the work the site's hosts hold now from holding the
// clock; work counted later holds it again.
func (s *Site) abandon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fake != nil {
		s.staleUnread = s.fake.Unread()
	}
	if s.abandoned == nil {
		s.abandoned = map[*inflight.Group]map[string]int64{}
	}
	for _, g := range s.groups {
		snap := g.Snapshot()
		if len(snap) == 0 {
			continue
		}
		if s.abandoned[g] == nil {
			s.abandoned[g] = map[string]int64{}
		}
		for c, v := range snap {
			if slices.Contains(pinning, c) {
				continue
			}
			s.abandoned[g][c] = max(s.abandoned[g][c], v)
		}
	}
}

// inflightString names the work the site's hosts hold, for a wait's
// error; empty when they hold none.
func (s *Site) inflightString() string {
	s.mu.Lock()
	groups := s.groups
	s.mu.Unlock()
	var out string
	if s.fake != nil {
		if n := s.fake.Unread(); n > 0 {
			out = fmt.Sprintf("clock %d fired, not received", n)
		}
	}
	for _, g := range groups {
		snap := g.Snapshot()
		if len(snap) == 0 {
			continue
		}
		if out != "" {
			out += "; "
		}
		out += fmt.Sprintf("%s %v", g.Name(), snap)
	}
	return out
}

// strictBusy reports whether the process-wide goroutine check holds the
// site as long as a goroutine works: on loopback sockets, whose kernel
// work no counter sees, and on a clock that is not a fake, which nothing
// starves.
func (s *Site) strictBusy() bool { return s.opts.Loopback || s.fake == nil }

// waitUntil is the wall-clock instant a wait on ctx gives up at: the zero
// time for a ctx with a deadline (ctx bounds it), now plus [Options].Wait
// otherwise.
func (s *Site) waitUntil(ctx context.Context) time.Time {
	if _, ok := ctx.Deadline(); ok {
		return time.Time{}
	}
	return s.wall.Now().Add(s.opts.Wait)
}

// quiet is Settle that also returns, with nil, once done is closed, and
// with [ErrWaited] once the wall clock passes until (none when zero).
//
// The site is quiet once, for the settle period on the wall clock, nothing
// moved — no datagram sent, no in-flight counter changed — and no datagram
// waits unread, no host holds counted work (or the work held the clock
// past holdBudget with nothing moving), and the process-wide goroutine
// check passed (strictBusy) or its grace ran out.
//
// step is how far the clock moves next, asked at each look since the site's
// work arms and disarms deadlines; it lengthens the grace ([busyRate]). Nil
// is a wait no step follows.
func (s *Site) quiet(ctx context.Context, done <-chan struct{}, until time.Time, step func() time.Duration) error {
	grace := func() time.Duration {
		if step == nil {
			return busyGrace
		}
		return min(max(step()/busyRate, busyGrace), busyMost)
	}
	pollers.Add(1)
	defer pollers.Add(-1)
	wall := s.wall
	since := wall.Now()
	moved, starved := since, false
	idle := since // since when the process has been idle
	last, _, _ := s.state()
	samples := make([]metrics.Sample, len(busyMetrics))
	for i, name := range busyMetrics {
		samples[i].Name = name
	}
	for {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		now := wall.Now()
		if !until.IsZero() && !now.Before(until) {
			if held := s.inflightString(); held != "" {
				return fmt.Errorf("%w (in flight: %s)", ErrWaited, held)
			}
			return ErrWaited
		}
		cur, held, pinned := s.state()
		strict := s.strictBusy()
		switch {
		case cur != last || s.pending() > 0:
			last, since, moved, idle = cur, now, now, now
		case strict && s.busyHolds(samples, now.Sub(moved), max(grace(), holdBudget), &starved):
			since = now
		default:
			stable := now.Sub(since)
			if stable < s.opts.Settle {
				break
			}
			working := !strict && busy(samples, &s.inSyscall, false)
			if strict || working {
				idle = now
			}
			if held && (pinned || (stable < holdBudget && now.Sub(idle) < idleBudget)) {
				break
			}
			if working && stable < grace() {
				break
			}
			if held {
				s.tb.Logf("fabrictest: counted work held the clock %v with nothing moving; the site moves on without it (in flight: %s)", stable.Round(100*time.Millisecond), s.inflightString())
				s.abandon()
			}
			return nil
		}
		pollSleep(wall, time.Millisecond, done)
	}
}

// toNext is how far the fake clock's next deadline is, 0 without one.
func (s *Site) toNext() time.Duration {
	if s.fake == nil {
		return 0
	}
	at, ok := s.fake.Next()
	if !ok {
		return 0
	}
	return at.Sub(s.fake.Now())
}

// pollers is the number of the process's goroutines awake in a site's
// quiet or drain loop — every site's, the caller's own included. The
// strict busy check discounts them: a poller is a site waiting, not a host
// working.
// A package's parallel fabrictest tests run many sites in one binary, and
// their pollers wake every millisecond; counted as work, those wake-ups
// alone kept a loopback site's strict check from ever reading the process
// idle for a settle period, so a Device.Stop's drain on a loopback site
// waited out its context while nothing on the site moved
// (TestControllerServesTheCameraRequestor in the controller package's
// full run).
var pollers atomic.Int64

// pollSleep is clock.Sleep for a poll loop: the goroutine is no poller
// while it sleeps.
func pollSleep(wall clock.Clock, d time.Duration, done <-chan struct{}) {
	pollers.Add(-1)
	defer pollers.Add(1)
	clock.Sleep(wall, d, done)
}

// busyHolds is the strict goroutine check of a loopback or wall-clock
// site: whether a working goroutine of the process holds the site, still
// is how long nothing on the site moved. It holds for at most budget of
// stillness (holdBudget, or a far step's grace): past it, the work is taken to be the tests'
// beside this one, and holding longer let a busy package starve a
// loopback site's steps until its context ended
// (TestControllerServesTheCameraRequestor's Restart and Close in the
// controller package's full run). It does not tell whose goroutine works: uncounted work of
// the site's own, starved past holdBudget, can be overtaken by the next step, and the site
// logs it, as it logs abandoned counted work (which this check does not touch). matter.js
// MockTime abandons a host operation the same way (MAX_HOST_ASYNC_MS,
// packages/testing/src/mocks/time.ts:63-70 at 2fc8945be). The site logs the first time it
// moves on in one wait.
func (s *Site) busyHolds(samples []metrics.Sample, still, budget time.Duration, starved *bool) bool {
	if !busy(samples, &s.inSyscall, true) {
		return false
	}
	if still < budget {
		return true
	}
	if !*starved {
		*starved = true
		s.tb.Logf("fabrictest: the process stayed busy %v with nothing on the site moving; the site moves on (the work is beside the site's)", budget)
	}
	return false
}

// busyMetrics are the goroutine states of work in progress.
var busyMetrics = []string{
	"/sched/goroutines/runnable:goroutines",
	"/sched/goroutines/running:goroutines",
	"/sched/goroutines/not-in-go:goroutines",
}

// busy reports whether a goroutine other than the caller is runnable,
// running or in a system call: a host still working on a message, a
// handshake's cryptography, a store write. It is the Go reading of
// MockTime's "the task queue is empty" — the process-wide count, so the
// work of a parallel test in the same binary reads as busy too, which is
// why an in-memory site with a fake clock bounds it (busyGrace) and
// relies on its hosts' counters (internal/inflight) for the work they
// name. The standing goroutines in a system call (standing, the fewest
// seen) are not work; a reading below it lowers it. With discount, the
// strict check of a loopback or wall-clock site, the awake pollers
// (pollers, the caller among them) are not work either; the lower of the
// counts read before and after the sample is discounted. A poller that
// went to sleep, or parked on a lock, around the sample can hide one
// goroutine from that one sample; a quiet period needs every sample of
// its settle period idle, which work lasting that long is not hidden
// from. The in-memory site's graced check counts them as before: it waits
// at most busyGrace for them.
func busy(samples []metrics.Sample, standing *atomic.Uint64, discount bool) bool {
	before := pollers.Load()
	metrics.Read(samples)
	awake := uint64(1)
	if discount {
		awake = uint64(max(min(before, pollers.Load()), 1)) //nolint:gosec // G115: at least 1
	}
	var n, inSyscall uint64
	for i := range samples {
		if samples[i].Value.Kind() == metrics.KindUint64 {
			n += samples[i].Value.Uint64()
			if samples[i].Name == "/sched/goroutines/not-in-go:goroutines" {
				inSyscall = samples[i].Value.Uint64()
			}
		}
	}
	for {
		was := standing.Load()
		if inSyscall >= was || standing.CompareAndSwap(was, inSyscall) {
			break
		}
	}
	return n > awake+standing.Load()
}

func (s *Site) sent() uint64 {
	if s.net == nil {
		return 0
	}
	return s.net.Sent()
}

func (s *Site) pending() int {
	if s.net == nil {
		return 0
	}
	return s.net.pending()
}

// Run runs fn and, while it has not returned, moves a fake site clock
// forward: each time the site has been quiet for the settle period
// ([Site.Settle]) it advances the clock to its next deadline, so a timer
// fn waits on — a standalone acknowledgement, a retransmission, a
// report's interval — fires. It returns fn's error, or ctx's when ctx ends
// first — or, for a ctx without a deadline, [ErrWaited] once [Options].Wait
// has passed on the wall clock, as [Site.Eventually]. fn's context ends
// when Run returns, so an fn Run gave up on sees its context end. With a
// clock that is not a [clocktest.Fake] it only runs fn.
//
// This is MockTime.resolve (packages/testing/src/mocks/time.ts:537-622 at
// 2fc8945be), under which the matter.js site commissions (mock-site.ts:156):
// time moves only while nothing else can — no host operation pending
// (mocks/time.ts:603, withholdVirtualTime) — read in Go as "no datagram in the
// network, no counted work on a host, no goroutine working" ([Site.Settle]).
func (s *Site) Run(ctx context.Context, fn func(ctx context.Context) error) error {
	_, err := s.run(ctx, fn)
	return err
}

// run is [Site.Run], reporting as well whether fn finished: false when Run
// gave up on it. runValue decides on that, not on what fn left behind — fn
// sees its context end as Run returns and may finish right after.
func (s *Site) run(ctx context.Context, fn func(ctx context.Context) error) (finished bool, err error) {
	if s.fake == nil {
		return true, fn(ctx)
	}
	until := s.waitUntil(ctx)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	var result error
	go func() {
		defer close(done)
		result = fn(ctx)
	}()
	for {
		if err := s.quiet(ctx, done, until, s.toNext); err != nil {
			return false, err
		}
		select {
		case <-done:
			return true, result
		default:
		}
		if at, ok := s.fake.Next(); ok {
			s.fake.Advance(max(at.Sub(s.fake.Now()), 0))
		}
	}
}

// runValue is [Site.Run] for an fn with a result. The result comes back
// over a channel once fn has finished, never through a variable the
// caller reads: a Run that gives up leaves fn running (ADR 0028 decision
// 3), and an abandoned fn that wrote a captured variable would race with
// the caller reading it. When Run gives up before fn finished, the
// result is T's zero value with Run's error.
func runValue[T any](ctx context.Context, s *Site, fn func(ctx context.Context) (T, error)) (T, error) {
	out := make(chan T, 1)
	finished, err := s.run(ctx, func(ctx context.Context) error {
		v, err := fn(ctx)
		out <- v
		return err
	})
	if !finished {
		// An abandoned fn may still send: out is buffered, nobody reads it.
		var zero T
		return zero, err
	}
	return <-out, err
}

// Eventually runs [Site.Run] until cond holds and returns an error naming
// what when ctx ends first — or, for a ctx without a deadline, once
// [Options].Wait has passed on the wall clock ([ErrWaited]). A test waits
// for the effect of a change — a report that reached the controller, a
// session that closed — with it.
func (s *Site) Eventually(ctx context.Context, what string, cond func() bool) error {
	until := s.waitUntil(ctx)
	for !cond() {
		if err := s.quiet(ctx, nil, until, s.toNext); err != nil {
			return fmt.Errorf("fabrictest: waiting for %s: %w", what, err)
		}
		if cond() {
			return nil
		}
		if s.fake == nil {
			continue // the wall clock moves by itself; quiet paced the loop
		}
		if at, ok := s.fake.Next(); ok {
			s.fake.Advance(max(at.Sub(s.fake.Now()), 0))
		}
	}
	return nil
}
