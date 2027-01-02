// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package esphome

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/ble"
)

// The central's defaults.
const (
	// DefaultConnectTimeout bounds NewCentral's first connection to each
	// proxy.
	DefaultConnectTimeout = 30 * time.Second
	// DefaultSilenceTimeout is how long a subscribed proxy may forward no
	// advertisement before the central presumes another client took it.
	DefaultSilenceTimeout = 30 * time.Second
	// DefaultClientInfo is the client name the proxy logs.
	DefaultClientInfo = "go-fabric"
	// sightingFreshness is how far back a proxy's report of a peripheral
	// counts when Connect picks the proxy with the strongest signal.
	sightingFreshness = 30 * time.Second
	// maxSightings bounds the peripherals the central remembers, as
	// controller/ble's scanner bounds its records (maxScannerRecords): a
	// peripheral in a proxy's range advertises from as many addresses as
	// it likes, and a proxy reports what it wants. At the bound the reports
	// older than sightingFreshness go, then the oldest down to three
	// quarters of it.
	maxSightings = 8192
)

// Options configure [NewCentral]; the zero value is the system clock, no
// log and net.Dialer.
type Options struct {
	// Logger receives the central's diagnostics.
	Logger *slog.Logger
	// Clock paces the timeouts, the keep-alive and the reconnects.
	Clock clock.Clock
	// Dial opens the TCP connection to a proxy.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// ClientInfo is the name the central gives itself in HelloRequest.
	ClientInfo string
	// ConnectTimeout bounds the first connection to each proxy.
	ConnectTimeout time.Duration
	// SilenceTimeout is how long a subscribed proxy may stay silent
	// before the central presumes its subscription taken.
	SilenceTimeout time.Duration
	// AwaitRadio opens the central although no proxy answers yet, as when a
	// host and its proxies start together; each proxy is taken up when it
	// answers or is discovered. Until then a scan hears nothing, and
	// Central.RadioErr says what is missing. Without
	// AwaitRadio, NewCentral fails then. A proxy that refuses fails it either
	// way: waiting does not change a key.
	AwaitRadio bool
	// Discover, when set, finds the proxies over DNS-SD as well: the
	// central starts with the proxies NewCentral is given and the ones
	// discovered, and keeps the discovered set current ([DiscoverOptions]).
	Discover *DiscoverOptions
}

// normalize fills the defaults.
func (o *Options) normalize() {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	if o.Dial == nil {
		var d net.Dialer
		o.Dial = d.DialContext
	}
	if o.ClientInfo == "" {
		o.ClientInfo = DefaultClientInfo
	}
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = DefaultConnectTimeout
	}
	if o.SilenceTimeout <= 0 {
		o.SilenceTimeout = DefaultSilenceTimeout
	}
}

// sighting is one proxy's last report of a peripheral.
type sighting struct {
	rssi     int32
	addrType uint32
	at       time.Time
}

// Central is a [ble.Central] over ESPHome Bluetooth proxies. Scanning runs
// on every proxy; a peripheral two proxies see is reported by both, and
// Connect goes through the proxy that last saw it with the strongest
// signal. A proxy that drops is reconnected with backoff; it does not fail
// the central. Close releases the proxies.
type Central struct {
	opts    Options
	log     *slog.Logger
	clk     clock.Clock
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	disc    *DiscoverOptions
	rescans chan struct{}

	// setMu guards proxies, skipped, aliases and capped. Lock order:
	// setMu before a proxy's mu, never after.
	setMu   sync.Mutex
	proxies []*proxy
	// skipped are the discovered devices refused, by instance name.
	skipped map[string]refusal
	// aliases are the discovered names whose connection stated the MAC of
	// a device the set holds, by instance name: not dialled again, and
	// taking no room, while that device stays in the set at an unchanged
	// config_hash.
	aliases map[string]alias
	// capped are the names left out at the bound, logged once each.
	capped map[string]bool

	// mu guards callback, scanning, sightings and holds.
	mu        sync.Mutex
	callback  func(ble.Peripheral, []byte)
	scanning  bool
	sightings map[uint64]map[*proxy]sighting
	// holds are the addresses a Connect reserved, through whichever
	// proxy: reserved before the proxy is chosen, so a second Connect
	// for the address through another proxy is refused while the first
	// is in progress or up.
	holds map[uint64]*addrHold
}

// addrHold is one Connect's reservation of an address: k is nil while
// the connect is in progress and the connection once it is up.
type addrHold struct{ k *connection }

var (
	errAlreadyConnected  = errors.New("esphome: the peripheral is already connected")
	errConnectInProgress = errors.New("esphome: a connection to the peripheral is already in progress")
)

var (
	_ ble.Central      = (*Central)(nil)
	_ ble.Reachability = (*Central)(nil)
)

// NewCentral connects to the proxies and returns the central over them.
// Each proxy's first connection is made here: a proxy that refuses — a
// wrong or missing key, no active connections — fails NewCentral naming
// it, and so does every proxy being unreachable; a proxy that is only
// unreachable while another answers is retried in the background. With
// Options.AwaitRadio no proxy has to answer: the unreachable ones are retried
// in the background.
//
// With Options.Discover the proxies are found over DNS-SD as well
// ([Discover]); proxies may then be empty. A discovered device that is no
// usable proxy is skipped with a log line; NewCentral fails only when no
// proxy, given or discovered, answers, and not then with Options.AwaitRadio:
// the discovery goes on.
//
// ctx bounds the construction — the first dials, each bounded by
// Options.ConnectTimeout as well, and the first browse — not the central,
// which lives until its Close: a ctx that ends first fails NewCentral
// with ctx's error, every connection made so far closed.
func NewCentral(ctx context.Context, proxies []Proxy, opts Options) (*Central, error) {
	if len(proxies) == 0 && opts.Discover == nil {
		return nil, ErrNoProxies
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts.normalize()
	c := &Central{opts: opts, log: opts.Logger, clk: opts.Clock, sightings: map[uint64]map[*proxy]sighting{}, holds: map[uint64]*addrHold{}, skipped: map[string]refusal{}, aliases: map[string]alias{}, capped: map[string]bool{}}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	if opts.Discover != nil {
		d, err := opts.Discover.normalized()
		if err != nil {
			c.cancel()
			return nil, err
		}
		c.disc, c.rescans = &d, make(chan struct{}, 1)
	}
	var static []*proxy
	for _, cfg := range proxies {
		p, err := newProxy(c, cfg)
		if err != nil {
			c.cancel()
			return nil, err
		}
		p.static = true
		static = append(static, p)
	}
	first, errs := c.dialStatic(ctx, static)
	var failed []error
	refused := false
	for i, err := range errs {
		if err != nil {
			failed = append(failed, fmt.Errorf("proxy %s: %w", static[i].name, err))
			refused = refused || permanent(err)
		}
	}
	abort := func(err error) (*Central, error) {
		for _, a := range first {
			if a != nil {
				a.close(context.Canceled)
			}
		}
		c.cancel()
		c.wg.Wait()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return abort(err)
	}
	if refused {
		return abort(errors.Join(failed...))
	}
	for i, err := range errs {
		if err != nil {
			static[i].unreachable(err)
		}
	}
	c.proxies = static
	for i, p := range static {
		c.start(p, first[i])
	}
	if c.disc != nil {
		// The first browse runs under the caller's ctx: a proxy it joins
		// lives on c.ctx (start), so ending ctx afterwards ends nothing.
		c.rescan(ctx)
	}
	if err := ctx.Err(); err != nil {
		return abort(err)
	}
	if c.answering() == 0 && !opts.AwaitRadio {
		if len(failed) > 0 {
			return abort(errors.Join(failed...))
		}
		return abort(fmt.Errorf("%w: none answered and none was discovered over DNS-SD", ErrNoProxies))
	}
	if c.disc != nil {
		c.wg.Add(1)
		go c.discoverLoop()
	}
	return c, nil
}

// dialStatic makes each static proxy's first connection, concurrently,
// each bounded by ctx and Options.ConnectTimeout; first[i] is nil where
// errs[i] says why.
func (c *Central) dialStatic(ctx context.Context, static []*proxy) (first []*apiConn, errs []error) {
	first = make([]*apiConn, len(static))
	errs = make([]error, len(static))
	var wg sync.WaitGroup
	dctx, cancel := clock.WithTimeout(ctx, c.clk, c.opts.ConnectTimeout)
	defer cancel()
	for i, p := range static {
		wg.Go(func() { first[i], errs[i] = p.dial(dctx) })
	}
	wg.Wait()
	return first, errs
}

// start runs a proxy of the set; first is its first connection, nil when
// that failed.
func (c *Central) start(p *proxy, first *apiConn) {
	if first != nil {
		// Counted as connected before the run loop attaches it, so
		// NewCentral sees the proxy answering.
		p.mu.Lock()
		p.api, p.flags = first, first.flags
		p.mu.Unlock()
	}
	c.wg.Add(1)
	go p.run(first)
}

// answering is the number of proxies with an API connection.
func (c *Central) answering() int {
	n := 0
	for _, p := range c.proxyList() {
		p.mu.Lock()
		if p.api != nil {
			n++
		}
		p.mu.Unlock()
	}
	return n
}

// RadioErr is nil while at least one proxy is connected, and what keeps every one
// of them away while none is: [ErrProxyUnavailable] with each proxy's last error,
// or [ErrNoProxies] while none is known, as discovery has found none yet. The
// central goes on trying ([Options].AwaitRadio, or after a loss), so the error is
// for a status page and ends nothing. It asks nobody and returns at once. A
// closed central has an error too.
func (c *Central) RadioErr() error {
	if c.ctx.Err() != nil {
		return fmt.Errorf("%w: the central is closed", ErrProxyUnavailable)
	}
	ps := c.proxyList()
	if len(ps) == 0 {
		return fmt.Errorf("%w: none was discovered over DNS-SD", ErrNoProxies)
	}
	errs := make([]error, 0, len(ps))
	for _, p := range ps {
		p.mu.Lock()
		up, down := p.api != nil, p.down
		p.mu.Unlock()
		if up {
			return nil
		}
		if down == nil { // about to be dialled
			errs = append(errs, fmt.Errorf("%w: proxy %s", ErrProxyUnavailable, p.name))
			continue
		}
		errs = append(errs, fmt.Errorf("%w: proxy %s: %w", ErrProxyUnavailable, p.name, down))
	}
	return errors.Join(errs...)
}

// proxyList is a snapshot of the proxy set.
func (c *Central) proxyList() []*proxy {
	c.setMu.Lock()
	defer c.setMu.Unlock()
	return slices.Clone(c.proxies)
}

// Close disconnects from every proxy; the connections through them are
// gone. It returns once no discovery callback and no C2 handler runs, and
// none starts after it — so neither may call Close: it would wait for
// itself.
func (c *Central) Close() error {
	c.cancel()
	c.wg.Wait()
	return nil
}

func (c *Central) isScanning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scanning
}

// SetDiscoveryCallback implements ble.Central.
func (c *Central) SetDiscoveryCallback(f func(ble.Peripheral, []byte)) {
	c.mu.Lock()
	c.callback = f
	c.mu.Unlock()
}

// StartScanning implements ble.Central: every connected proxy is
// subscribed to its advertisements; the proxies scan continuously on their
// own. A scan that starts afresh clears the busy marks, so a new pairing
// may take a proxy again; asked again while a scan runs, it fails with
// ErrProxyBusy when every proxy is busy.
func (c *Central) StartScanning(context.Context) error {
	c.mu.Lock()
	fresh := !c.scanning
	c.scanning = true
	c.mu.Unlock()
	ps := c.proxyList()
	if len(ps) == 0 {
		// Only a discovered set can be empty; a proxy found while the
		// scan runs subscribes when it attaches.
		c.triggerRescan()
		return nil
	}
	busy := 0
	for _, p := range ps {
		if fresh {
			p.reset()
		}
		p.mu.Lock()
		if p.busy {
			busy++
		}
		p.mu.Unlock()
		p.subscribe()
	}
	if busy == len(ps) {
		return ErrProxyBusy
	}
	return nil
}

// StopScanning implements ble.Central: the reports stop, and a proxy
// without a connection through it is unsubscribed.
func (c *Central) StopScanning(context.Context) error {
	c.mu.Lock()
	c.scanning = false
	c.mu.Unlock()
	for _, p := range c.proxyList() {
		p.unsubscribeIfIdle()
	}
	return nil
}

// discovered is a Matter advertisement one proxy forwarded.
func (c *Central) discovered(p *proxy, addr uint64, addrType uint32, rssi int32, data []byte) {
	c.mu.Lock()
	s := c.sightings[addr]
	if s == nil {
		if len(c.sightings) >= maxSightings {
			c.shedSightingsLocked()
		}
		s = map[*proxy]sighting{}
		c.sightings[addr] = s
	}
	s[p] = sighting{rssi: rssi, addrType: addrType, at: c.clk.Now()}
	cb, scanning := c.callback, c.scanning
	c.mu.Unlock()
	if cb != nil && scanning {
		cb(ble.Peripheral{Address: macString(addr)}, data)
	}
}

// shedSightingsLocked makes room at maxSightings: the peripherals whose
// latest report is older than sightingFreshness go, then, oldest first,
// as many as keep the map at three quarters of the bound — so the next
// shed is a quarter of the bound's inserts away.
func (c *Central) shedSightingsLocked() {
	now := c.clk.Now()
	type seen struct {
		addr uint64
		at   time.Time
	}
	all := make([]seen, 0, len(c.sightings))
	for addr, s := range c.sightings {
		var latest time.Time
		for _, x := range s {
			if x.at.After(latest) {
				latest = x.at
			}
		}
		if now.Sub(latest) > sightingFreshness {
			delete(c.sightings, addr)
			continue
		}
		all = append(all, seen{addr, latest})
	}
	keep := maxSightings * 3 / 4
	if len(all) <= keep {
		return
	}
	slices.SortFunc(all, func(a, b seen) int { return a.at.Compare(b.at) })
	for _, x := range all[:len(all)-keep] {
		delete(c.sightings, x.addr)
	}
	c.log.Debug("ble.esphome.sightings_shed", slog.Int("count", len(all)-keep), slog.Int("max", maxSightings))
}

// forgetProxy drops a proxy's reports when its connection ends: a
// peripheral it alone saw is not reachable until a proxy reports it again.
func (c *Central) forgetProxy(p *proxy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for addr, s := range c.sightings {
		delete(s, p)
		if len(s) == 0 {
			delete(c.sightings, addr)
		}
	}
}

// IsPeripheralReachable implements ble.Reachability — matter.js's
// isPeripheralReachable, which is there for transports that go through proxies
// (packages/protocol/src/common/BleScanner.ts:46-52): a connected proxy that
// is not busy reported the peripheral and has a connection slot for it
// (BluetoothConnectionsFreeResponse, api.proto:2089-2100).
func (c *Central) IsPeripheralReachable(address string) bool {
	addr, err := parseMAC(address)
	if err != nil {
		return false
	}
	c.mu.Lock()
	ps := make([]*proxy, 0, len(c.sightings[addr]))
	for p := range c.sightings[addr] {
		ps = append(ps, p)
	}
	c.mu.Unlock()
	for _, p := range ps {
		if p.usable() && p.hasSlotFor(addr) {
			return true
		}
	}
	return false
}

// choose picks the proxy for a connect to addr: of the usable proxies that
// reported it within sightingFreshness of its latest report, the one with
// the strongest signal.
func (c *Central) choose(addr uint64) (*proxy, sighting, error) {
	c.mu.Lock()
	type cand struct {
		p *proxy
		s sighting
	}
	cs := make([]cand, 0, len(c.sightings[addr]))
	var latest time.Time
	for p, s := range c.sightings[addr] {
		cs = append(cs, cand{p, s})
		if s.at.After(latest) {
			latest = s.at
		}
	}
	c.mu.Unlock()
	if len(cs) == 0 {
		return nil, sighting{}, ErrUnknownPeripheral
	}
	var best *cand
	lastErr := ErrProxyUnavailable
	for i := range cs {
		x := &cs[i]
		if latest.Sub(x.s.at) > sightingFreshness {
			continue
		}
		x.p.mu.Lock()
		busy, up := x.p.busy, x.p.api != nil
		x.p.mu.Unlock()
		if busy {
			lastErr = ErrProxyBusy
			continue
		}
		if !up {
			continue
		}
		if best == nil || x.s.rssi > best.s.rssi || (x.s.rssi == best.s.rssi && x.p.name < best.p.name) {
			best = x
		}
	}
	if best == nil {
		return nil, sighting{}, lastErr
	}
	return best.p, best.s, nil
}

// Connect implements ble.Central: through the proxy chosen for the
// peripheral, the connect, the MTU and the Matter service's handles.
func (c *Central) Connect(ctx context.Context, p ble.Peripheral) (ble.Connection, error) {
	addr, err := parseMAC(p.Address)
	if err != nil {
		return nil, ble.NotRetried(err)
	}
	h, err := c.reserve(addr)
	if err != nil {
		return nil, ble.NotRetried(fmt.Errorf("esphome: connect %s: %w", p.Address, err))
	}
	px, s, err := c.choose(addr)
	if err != nil {
		c.release(addr, h)
		return nil, ble.NotRetried(fmt.Errorf("esphome: connect %s: %w", p.Address, err))
	}
	c.log.Debug("ble.esphome.connect", slog.String("address", p.Address), slog.String("proxy", px.name), slog.Int("rssi", int(s.rssi)))
	k, err := px.connect(ctx, addr, s.addrType)
	if err != nil {
		c.release(addr, h)
		if errors.Is(err, ErrTimeout) || errors.Is(err, ErrNoMatterService) {
			return nil, ble.NotRetried(err)
		}
		return nil, err
	}
	c.mu.Lock()
	if c.holds[addr] == h {
		h.k = k
	}
	c.mu.Unlock()
	// A connection that ended before it was bound to the reservation was
	// not released by its end (connectionGone); release it here.
	if k.isGone() {
		c.release(addr, h)
	}
	return k, nil
}

// reserve reserves addr for one Connect, through whichever proxy: refused
// while another Connect holds it, up or still connecting.
// Mirrors matter.js packages/nodejs-ble/src/NobleBleChannel.ts:166-179 at
// 2fc8945be: #openChannels → "already connected", #connectionsInProgress
// → "already in progress", the slot reserved before the connect.
func (c *Central) reserve(addr uint64) (*addrHold, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.holds[addr]; h != nil {
		if h.k != nil {
			return nil, errAlreadyConnected
		}
		return nil, errConnectInProgress
	}
	h := &addrHold{}
	c.holds[addr] = h
	return h, nil
}

// release frees addr if h still holds it: a later Connect that owns the
// address keeps it.
func (c *Central) release(addr uint64, h *addrHold) {
	c.mu.Lock()
	if c.holds[addr] == h {
		delete(c.holds, addr)
	}
	c.mu.Unlock()
}

// connectionGone frees the address of a connection that ended, if its
// Connect's reservation is bound to it.
func (c *Central) connectionGone(k *connection) {
	c.mu.Lock()
	if h := c.holds[k.addr]; h != nil && h.k == k {
		delete(c.holds, k.addr)
	}
	c.mu.Unlock()
}
