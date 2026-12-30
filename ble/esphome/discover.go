// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package esphome

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"

	"thingfabric.dev/go-fabric/ble/esphome/internal/wire"
)

// ServiceType is the DNS-SD service type of an ESPHome device's native API:
// the firmware's mdns component registers `_esphomelib._tcp` on the API port
// (esphome/components/mdns/mdns_component.cpp:140 and
// mdns_component.cpp:146-150), and aioesphomeapi browses
// `_esphomelib._tcp.local.` (host_resolver.py:29, discover.py:92-94).
const ServiceType = "_esphomelib._tcp.local"

// The discovery defaults.
const (
	// DefaultRescan is how often a central with [DiscoverOptions] browses
	// for proxies again.
	DefaultRescan = 5 * time.Minute
	// DefaultBrowseTimeout is how long one browse collects answers.
	DefaultBrowseTimeout = 3 * time.Second
)

// The TXT keys discovery reads (mdns_component.cpp:133-144 and
// mdns_component.cpp:238-242). The record does not say whether a device is a
// Bluetooth proxy: that is the feature flags of DeviceInfoResponse /
// DeviceCapabilitiesResponse, read by connecting.
const (
	txtMAC           = "mac"
	txtConfigHash    = "config_hash"
	txtAPIEncryption = "api_encryption"
)

// maxConcurrentDials bounds the connections one browse opens at once: the
// number of instances is the LAN's to choose.
const maxConcurrentDials = 8

// eachBounded runs f for every item, at most maxConcurrentDials at once,
// and returns when all have.
func eachBounded[T any](items []T, f func(int, T)) {
	sem := make(chan struct{}, maxConcurrentDials)
	var wg sync.WaitGroup
	for i, it := range items {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			f(i, it)
		})
	}
	wg.Wait()
}

// ErrNoBrowser is DiscoverOptions or Discover without a Browser.
var ErrNoBrowser = errors.New("esphome: discovery needs a DNS-SD browser")

// Browser browses one DNS-SD service type until ctx ends and returns the
// instances resolved by then; *discovery.Names is one
// ([discovery.Names.Browse]).
type Browser interface {
	Browse(ctx context.Context, serviceType string) ([]discovery.Instance, error)
}

var _ Browser = (*discovery.Names)(nil)

// Keys are the API encryption keys of discovered devices, keyed by the
// device's name — its DNS-SD instance name, the ESPHome node name
// ("kitchen-proxy") — or by its MAC address in any common spelling
// ("AA:BB:CC:DD:EE:FF", "aabbccddeeff"), which the TXT record's `mac`
// carries. A name matches before a MAC; both match without regard to
// case. A device without a key is not dialled unless
// [DiscoverOptions.AllowPlaintext] admits it, and then used only when it
// answers plaintext.
type Keys map[string]string

// ParseKey parses name=key — the reference controller's
// --bluetooth-proxy-key — and checks that key is base64 of 32 bytes. No
// error repeats spec: a setting written the wrong way round, or without its
// name, holds the key where the name belongs.
func ParseKey(spec string) (name, key string, err error) {
	name, key, ok := strings.Cut(spec, "=")
	name, key = strings.TrimSpace(name), strings.TrimSpace(key)
	if !ok || name == "" || key == "" {
		return "", "", errors.New("esphome: a proxy key setting is not name=key")
	}
	if _, err := wire.DecodeKey(key); err != nil {
		if _, kerr := wire.DecodeKey(name + "="); kerr == nil {
			return "", "", errors.New("esphome: a proxy key setting is not name=key: the key stands before the name")
		}
		return "", "", fmt.Errorf("esphome: key of %s: %w", name, err)
	}
	return name, key, nil
}

// lookup is the key of the device named name with the TXT mac.
func (k Keys) lookup(name, mac string) string {
	for n, v := range k {
		if strings.EqualFold(n, name) {
			return v
		}
	}
	if m := normalMAC(mac); m != "" {
		for n, v := range k {
			if normalMAC(n) == m {
				return v
			}
		}
	}
	return ""
}

// normalMAC is s as twelve lower-case hex digits, "" when s is no MAC.
func normalMAC(s string) string {
	s = strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(s)))
	if len(s) != 12 {
		return ""
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return s
}

// DiscoverOptions turn on discovery in [NewCentral].
type DiscoverOptions struct {
	// Browser browses DNS-SD; a client/discovery cache
	// (discovery.Open) is one.
	Browser Browser
	// Keys are the discovered devices' API keys.
	Keys Keys
	// AllowPlaintext admits a discovered device without a key in Keys,
	// over the plaintext API. Off — the default — such a device is not
	// dialled and is logged as ble.esphome.proxy_skipped: the plaintext
	// API authenticates neither side, so whoever announces
	// _esphomelib._tcp on the LAN would become a proxy that carries this
	// central's connections. On, each plaintext proxy found is logged as
	// the warning ble.esphome.proxy_plaintext. A proxy given to
	// NewCentral is used as given.
	AllowPlaintext bool
	// Rescan is how often the central browses again; 0 is DefaultRescan.
	// It browses again on every proxy loss as well.
	Rescan time.Duration
	// Timeout is how long one browse collects answers; 0 is
	// DefaultBrowseTimeout.
	Timeout time.Duration
}

func (d DiscoverOptions) normalized() (DiscoverOptions, error) {
	if d.Browser == nil {
		return d, ErrNoBrowser
	}
	if d.Rescan <= 0 {
		d.Rescan = DefaultRescan
	}
	if d.Timeout <= 0 {
		d.Timeout = DefaultBrowseTimeout
	}
	return d, nil
}

// candidate is one discovered device worth connecting to.
type candidate struct {
	key   string
	name  string
	hash  string
	addrs []string
	psk   string
}

// maxDiscoveredProxies bounds the discovered proxy set: what a browse
// returns is a LAN party's to say.
const maxDiscoveredProxies = 32

// errNoAddress is an instance without a usable address. discovery.Names
// returns none such (it returns resolved instances only); another Browser
// may.
var errNoAddress = errors.New("esphome: the instance has no address")

// candidates browses for timeout and sorts the instances into devices to
// connect to and devices skipped for a reason the record already gives: no
// address, or a device that requires encryption without a key in keys.
func candidates(ctx context.Context, b Browser, keys Keys, timeout time.Duration, clk clock.Clock, log *slog.Logger) ([]candidate, error) {
	bctx, cancel := clock.WithTimeout(ctx, clk, timeout)
	instances, err := b.Browse(bctx, ServiceType)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("esphome: browse %s: %w", ServiceType, err)
	}
	out := make([]candidate, 0, len(instances))
	for _, in := range instances {
		mac, _ := in.Parameters.Get(txtMAC)
		hash, _ := in.Parameters.Get(txtConfigHash)
		c := candidate{key: strings.ToLower(in.Name), name: in.Name, hash: hash, psk: keys.lookup(in.Name, mac)}
		for _, a := range in.Addresses {
			if a.IP.IsValid() {
				c.addrs = append(c.addrs, a.String())
			}
		}
		if len(c.addrs) == 0 {
			skip(log, c, errNoAddress)
			continue
		}
		if _, encrypted := in.Parameters.Get(txtAPIEncryption); encrypted && c.psk == "" {
			skip(log, c, ErrRequiresEncryption)
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// errPlaintextNotAllowed is a discovered device without a key while
// DiscoverOptions.AllowPlaintext is off.
var errPlaintextNotAllowed = errors.New("esphome: no key in Keys for the discovered device, and DiscoverOptions.AllowPlaintext is off")

// admit refuses a keyless candidate unless plaintext is allowed.
func admit(c candidate, allowPlaintext bool) error {
	if c.psk == "" && !allowPlaintext {
		return errPlaintextNotAllowed
	}
	return nil
}

// warnPlaintext logs a discovered proxy used over the plaintext API.
func warnPlaintext(log *slog.Logger, name string, addrs []string) {
	log.Warn("ble.esphome.proxy_plaintext", slog.String("proxy", name), slog.Any("addresses", addrs),
		slog.String("hint", "the plaintext API authenticates neither side; give the device an API key and add it to DiscoverOptions.Keys"))
}

// skip logs a discovered device that is not used.
func skip(log *slog.Logger, c candidate, reason error) {
	log.Info("ble.esphome.proxy_skipped", slog.String("proxy", c.name), slog.Any("addresses", c.addrs), slog.String("reason", reason.Error()))
}

// Discover browses DNS-SD for timeout for ESPHome devices
// ([ServiceType]), connects to each once and returns the Bluetooth proxies
// a central can commission through: those with ACTIVE_CONNECTIONS and
// REMOTE_CACHING. A device's key comes from keys (by name or by the TXT
// mac); a device without one is not dialled unless o.Discover's
// AllowPlaintext admits it, and then used only when it answers plaintext.
// o.Discover names the browser, the keys and the browse Timeout (0 is
// DefaultBrowseTimeout; Rescan is unused); o.Clock paces the browse and
// the connections, o.Dial opens them. Every device left out is logged on
// o.Logger — slog.Default when nil, unlike a central's — as
// ble.esphome.proxy_skipped with the reason. A device is one proxy
// however many instance names announce it — identified by the MAC its
// DeviceInfoResponse states on the connection, a keyed connection's taking
// precedence over a plaintext one's — and at most 32 are
// dialled, the rest logged as ble.esphome.proxy_cap. NewCentral with
// Options.Discover runs the same discovery and keeps it current, under
// the same bound.
func Discover(ctx context.Context, o Options) ([]Proxy, error) {
	if o.Discover == nil {
		return nil, ErrNoBrowser
	}
	disc, err := o.Discover.normalized()
	if err != nil {
		return nil, err
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	o.normalize()
	cs, err := candidates(ctx, disc.Browser, disc.Keys, disc.Timeout, o.Clock, o.Logger)
	if err != nil {
		return nil, err
	}
	admitted := make([]candidate, 0, len(cs))
	for _, c := range cs {
		if err := admit(c, disc.AllowPlaintext); err != nil {
			skip(o.Logger, c, err)
			continue
		}
		admitted = append(admitted, c)
	}
	if len(admitted) > maxDiscoveredProxies {
		for _, c := range admitted[maxDiscoveredProxies:] {
			o.Logger.Warn("ble.esphome.proxy_cap", slog.String("proxy", c.name), slog.Any("addresses", c.addrs),
				slog.Int("max", maxDiscoveredProxies))
		}
		admitted = admitted[:maxDiscoveredProxies]
	}
	found := make([]*Proxy, len(admitted))
	macs := make([]string, len(admitted))
	eachBounded(admitted, func(i int, c candidate) {
		var psk []byte
		if c.psk != "" {
			k, err := wire.DecodeKey(c.psk)
			if err != nil {
				skip(o.Logger, c, err)
				return
			}
			psk = k
		}
		dctx, cancel := clock.WithTimeout(ctx, o.Clock, o.ConnectTimeout)
		defer cancel()
		a, addr, err := dialFirst(dctx, c.addrs, psk, &o)
		if err != nil {
			skip(o.Logger, c, err)
			return
		}
		a.close(context.Canceled)
		if psk == nil {
			warnPlaintext(o.Logger, c.name, c.addrs)
		}
		found[i], macs[i] = &Proxy{Addr: addr, Key: c.psk, Name: c.name}, a.mac
	})
	// One proxy per device, by the MAC its connection stated. The keyed
	// connections are taken first: a MAC stated over the plaintext API
	// identifies nothing, so a plaintext device that states a keyed
	// device's MAC is the one left out, never the keyed one.
	keep := make([]bool, len(found))
	seen := map[string]bool{}
	for _, keyed := range []bool{true, false} {
		for i, p := range found {
			if p == nil || (p.Key != "") != keyed {
				continue
			}
			if m := macs[i]; m != "" {
				if seen[m] {
					skip(o.Logger, admitted[i], errSameDevice)
					continue
				}
				seen[m] = true
			}
			keep[i] = true
		}
	}
	out := make([]Proxy, 0, len(found))
	for i, p := range found {
		if keep[i] {
			out = append(out, *p)
		}
	}
	return out, ctx.Err()
}

// triggerRescan asks the discovery loop to browse again; a no-op without
// discovery.
func (c *Central) triggerRescan() {
	if c.rescans == nil {
		return
	}
	select {
	case c.rescans <- struct{}{}:
	default:
	}
}

// discoverLoop browses again every Rescan and on every proxy loss.
func (c *Central) discoverLoop() {
	defer c.wg.Done()
	tk := c.clk.NewTicker(c.disc.Rescan)
	defer tk.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-tk.C():
		case <-c.rescans:
		}
		c.rescan(c.ctx)
	}
}

// rescan browses once and brings the discovered set up to date: a new
// proxy is connected and joins, a known one follows its address, one no
// longer advertised and idle leaves. A proxy given to NewCentral stays,
// and a device advertised at its address is that proxy, not a second one.
func (c *Central) rescan(ctx context.Context) {
	cs, err := candidates(ctx, c.disc.Browser, c.disc.Keys, c.disc.Timeout, c.clk, c.log)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Warn("ble.esphome.discover_failed", slog.Any("err", err))
		}
		return
	}
	advertised := map[string]bool{}
	var fresh, again []candidate
	for _, cd := range cs {
		advertised[cd.key] = true
		if p := c.discoveredProxy(cd.key); p != nil {
			if p.setAddrs(cd.addrs) {
				c.log.Info("ble.esphome.proxy_moved", slog.String("proxy", p.name), slog.Any("addresses", cd.addrs))
			}
			continue
		}
		if c.staticAt(cd.addrs) {
			continue
		}
		c.setMu.Lock()
		r, refused := c.skipped[cd.key]
		al, aliased := c.aliases[cd.key]
		aliased = aliased && al.hash == cd.hash && c.holdsDeviceLocked(al.mac, al.keyed)
		c.setMu.Unlock()
		if refused && r.holds(cd) || aliased {
			continue
		}
		if err := admit(cd, c.disc.AllowPlaintext); err != nil {
			c.refuse(cd, err, false)
			continue
		}
		if refused {
			again = append(again, cd)
			continue
		}
		fresh = append(fresh, cd)
	}
	// A name that was refused takes no room from one that was not.
	fresh = append(fresh, again...)
	if room := maxDiscoveredProxies - c.discoveredCount(); len(fresh) > room {
		room = max(room, 0)
		c.setMu.Lock()
		var logCap []candidate
		for _, cd := range fresh[room:] {
			if !c.capped[cd.key] {
				c.capped[cd.key] = true
				logCap = append(logCap, cd)
			}
		}
		c.setMu.Unlock()
		for _, cd := range logCap {
			c.log.Warn("ble.esphome.proxy_cap", slog.String("proxy", cd.name), slog.Any("addresses", cd.addrs),
				slog.Int("max", maxDiscoveredProxies))
		}
		fresh = fresh[:room]
	}
	c.setMu.Lock()
	for _, cd := range fresh {
		delete(c.capped, cd.key)
	}
	c.setMu.Unlock()
	c.join(ctx, fresh)
	c.leave(advertised)
}

// discoveredCount is the number of discovered proxies in the set.
func (c *Central) discoveredCount() int {
	n := 0
	for _, p := range c.proxyList() {
		if !p.static {
			n++
		}
	}
	return n
}

// errSameDevice is a discovered candidate whose connection states the MAC
// of a device the set already holds: another name for the same device.
var errSameDevice = errors.New("esphome: the device is in the proxy set already (same MAC in its DeviceInfoResponse)")

// alias is a discovered name found to be a device of the set: the
// config_hash it was found at, the MAC its connection stated, and whether
// that connection was keyed.
type alias struct {
	hash, mac string
	keyed     bool
}

// holdsDeviceLocked reports whether a proxy of the set has stated mac on a
// connection that identifies it to a newcomer: a MAC stated over the
// plaintext API identifies nothing to a keyed newcomer, so a keyed
// connection is the same device only as a keyed proxy of the set, a
// plaintext one as any. c.setMu is held (before p.mu, the lock order).
func (c *Central) holdsDeviceLocked(mac string, keyed bool) bool {
	if mac == "" {
		return false
	}
	for _, p := range c.proxies {
		p.mu.Lock()
		same := p.mac == mac && (p.psk != nil || !keyed)
		p.mu.Unlock()
		if same {
			return true
		}
	}
	return false
}

// discoveredProxy is the discovered proxy of an instance name.
func (c *Central) discoveredProxy(key string) *proxy {
	for _, p := range c.proxyList() {
		if !p.static && p.key == key {
			return p
		}
	}
	return nil
}

// staticAt reports whether a given proxy is dialled at one of addrs.
func (c *Central) staticAt(addrs []string) bool {
	for _, p := range c.proxyList() {
		if p.static && p.at(addrs) {
			return true
		}
	}
	return false
}

// join connects to the new candidates, maxConcurrentDials at once, and
// adds those that are usable proxies.
func (c *Central) join(ctx context.Context, cs []candidate) {
	eachBounded(cs, func(_ int, cd candidate) {
		p, err := newProxy(c, Proxy{Addr: cd.addrs[0], Key: cd.psk, Name: cd.name}, cd.addrs[1:]...)
		if err != nil {
			c.refuse(cd, err, false)
			return
		}
		p.key = cd.key
		dctx, cancel := clock.WithTimeout(ctx, c.clk, c.opts.ConnectTimeout)
		a, err := p.dial(dctx)
		cancel()
		if err != nil {
			p.stop()
			if permanent(err) {
				c.refuse(cd, err, !unproven(err))
			} else if ctx.Err() == nil {
				skip(c.log, cd, err)
			}
			return
		}
		c.setMu.Lock()
		if ctx.Err() != nil || c.ctx.Err() != nil {
			c.setMu.Unlock()
			a.close(context.Canceled)
			p.stop()
			return
		}
		// A device is identified by what it states on the keyed
		// connection, not by the name a browse returned: a second name
		// for a device in the set is not a second proxy. Not refused for
		// good — the name may be the device's new one once the old leaves —
		// but remembered, so it is not dialled again while the device
		// stays.
		keyed := p.psk != nil
		if c.holdsDeviceLocked(a.mac, keyed) {
			c.aliases[cd.key] = alias{hash: cd.hash, mac: a.mac, keyed: keyed}
			c.setMu.Unlock()
			a.close(context.Canceled)
			p.stop()
			skip(c.log, cd, errSameDevice)
			return
		}
		c.proxies = append(c.proxies, p)
		delete(c.skipped, cd.key)
		delete(c.aliases, cd.key)
		c.setMu.Unlock()
		c.log.Info("ble.esphome.proxy_discovered", slog.String("proxy", p.name), slog.Any("addresses", cd.addrs), slog.Bool("encrypted", p.psk != nil))
		if p.psk == nil {
			warnPlaintext(c.log, p.name, cd.addrs)
		}
		c.start(p, a)
	})
}

// refusal is a discovered name refused at a config_hash: logged once, not at
// every browse.
type refusal struct {
	hash, reason string
	// lasting is a refusal for what the device stated, keyed that it did so
	// on a connection with its API key. Any other is decided anew at every
	// browse: any host of the link can announce the name, and what
	// answered may not have been the device.
	lasting, keyed bool
}

// holds reports whether cd is not to be dialled: the device's configuration is
// the one refused, and the statement was not a peer's without the key.
func (r refusal) holds(cd candidate) bool {
	return r.lasting && r.hash == cd.hash && (r.keyed || cd.psk == "")
}

// refuse remembers a refused device.
func (c *Central) refuse(cd candidate, err error, lasting bool) {
	r := refusal{hash: cd.hash, reason: err.Error(), lasting: lasting, keyed: cd.psk != ""}
	c.setMu.Lock()
	known := c.skipped[cd.key] == r
	c.skipped[cd.key] = r
	c.setMu.Unlock()
	if !known {
		skip(c.log, cd, err)
	}
}

// leave drops the discovered proxies no longer advertised that carry no
// connection; one still connected stays until a browse misses it while
// it is down. A refused name no longer advertised is forgotten: it is
// refused again, at its config_hash, should it come back. An alias is
// forgotten when its name is no longer advertised or the device it named
// left the set; one still advertised whose device left is dialled at once:
// leave asks for the next browse rather than leaving it to the Rescan.
func (c *Central) leave(advertised map[string]bool) {
	c.setMu.Lock()
	for name := range c.skipped {
		if !advertised[name] {
			delete(c.skipped, name)
		}
	}
	for name := range c.capped {
		if !advertised[name] {
			delete(c.capped, name)
		}
	}
	var gone []*proxy
	keep := c.proxies[:0:0]
	for _, p := range c.proxies {
		if !p.static && !advertised[p.key] && p.idle() {
			gone = append(gone, p)
			continue
		}
		keep = append(keep, p)
	}
	c.proxies = keep
	redial := false
	for name, al := range c.aliases {
		switch {
		case !advertised[name]:
			delete(c.aliases, name)
		case !c.holdsDeviceLocked(al.mac, al.keyed):
			delete(c.aliases, name)
			redial = true
		}
	}
	c.setMu.Unlock()
	if redial {
		c.triggerRescan()
	}
	for _, p := range gone {
		p.stop()
		c.forgetProxy(p)
		c.log.Info("ble.esphome.proxy_removed", slog.String("proxy", p.name))
	}
}
