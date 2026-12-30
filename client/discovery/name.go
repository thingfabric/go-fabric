// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/DnssdName.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"bytes"
	"encoding/hex"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/mdns"
)

// DefaultTTLGraceFactor keeps a record past its TTL for a while: a refresh
// that comes a little late finds the record still there. Mirrors matter.js
// 2fc8945be packages/general/src/net/dns-sd/DnssdName.ts:25
// DEFAULT_TTL_GRACE_FACTOR.
const DefaultTTLGraceFactor = 1.05

// Record is one cached DNS record: matter.js DnssdName.Record, the decoded
// record plus the time it was installed and the time it expires. A Record
// handed out by this package is a copy; its TXT slices must not be
// modified.
type Record struct {
	// Name is the owner name, without the trailing dot.
	Name string
	Type mdns.DNSType
	// TTL is the record's lifetime as installed: the advertised TTL, raised
	// to the cache's minimum, or the eviction delay once superseded.
	TTL        time.Duration
	CacheFlush bool
	// IP is the address of an A or AAAA record.
	IP netip.Addr
	// PTR is the target of a PTR record.
	PTR string
	// SRV is the value of an SRV record.
	SRV mdns.DNSSRV
	// TXT is the entries of a TXT record.
	TXT [][]byte
	// InstalledAt is when the record entered the cache (the packet's
	// receive time).
	InstalledAt time.Time
	// ExpiresAt is InstalledAt + TTL × the grace factor.
	ExpiresAt time.Time
	// SourceIntf is the name of the interface an AAAA record arrived on,
	// "" for every other record (matter.js keeps it for AAAA only, to zone
	// an fe80:: address).
	SourceIntf string
}

func recordOf(r mdns.DNSRecord) *Record {
	return &Record{
		Name:       r.Name,
		Type:       r.Type,
		TTL:        time.Duration(r.TTL) * time.Second,
		CacheFlush: r.CacheFlush,
		IP:         r.IP,
		PTR:        r.PTR,
		SRV:        r.SRV,
		TXT:        r.TXT,
	}
}

// dnsRecord converts back to the wire shape, for a query's known answers.
func (r *Record) dnsRecord() mdns.DNSRecord {
	return mdns.DNSRecord{
		Name:       r.Name,
		Type:       r.Type,
		TTL:        uint32(min(r.TTL/time.Second, math.MaxUint32)), //nolint:gosec // clamped to the uint32 range
		CacheFlush: r.CacheFlush,
		IP:         r.IP,
		PTR:        r.PTR,
		SRV:        r.SRV,
		TXT:        r.TXT,
	}
}

// ipString is the value matter.js keys and compares an A/AAAA record by.
func (r *Record) ipString() string { return r.IP.String() }

// isUnique reports whether records of type t form a unique set that a
// cache-flush record replaces. Mirrors matter.js 2fc8945be
// packages/general/src/codec/DnsCodec.ts:198-207 (SRV, TXT, A, AAAA).
func isUnique(t mdns.DNSType) bool {
	switch t {
	case mdns.DNSTypeSRV, mdns.DNSTypeTXT, mdns.DNSTypeA, mdns.DNSTypeAAAA:
		return true
	case mdns.DNSTypePTR:
		return false
	}
	return false
}

// recordKey is the identity of a record within its name: A, AAAA and PTR
// by type and value, SRV by type and target:port, TXT by type and its
// entries (hex, sorted). A record of another type has no key and is not
// cached. Mirrors matter.js 2fc8945be
// packages/general/src/net/dns-sd/DnssdName.ts:348-373 (keyOf).
func recordKey(r *Record) string {
	t := strconv.Itoa(int(r.Type))
	switch r.Type {
	case mdns.DNSTypeA, mdns.DNSTypeAAAA:
		if !r.IP.IsValid() {
			return ""
		}
		return t + " " + r.ipString()
	case mdns.DNSTypePTR:
		return t + " " + r.PTR
	case mdns.DNSTypeSRV:
		return t + " " + r.SRV.Target + ":" + strconv.Itoa(int(r.SRV.Port))
	case mdns.DNSTypeTXT:
		keys := make([]string, 0, len(r.TXT))
		for _, e := range r.TXT {
			keys = append(keys, hex.EncodeToString(e))
		}
		sort.Strings(keys)
		return t + " " + strings.Join(keys, " ")
	}
	return ""
}

// isAvailableService is false for an SRV record nobody can connect to, by its
// target, "" or "." (RFC 2782), or by its port, 0 (RFC 6763 §8). Mirrors
// matter.js 2fc8945be packages/general/src/net/dns-sd/DnssdName.ts:340-346;
// the port is 16-bit on the wire, so its "> 65535" arm cannot occur here.
func isAvailableService(srv mdns.DNSSRV) bool {
	if srv.Target == "" || srv.Target == "." {
		return false
	}
	return srv.Port > 0
}

// Parameters are the key/value pairs of a service's TXT records, matter.js
// DnssdParameters (packages/general/src/net/dns-sd/DnssdParameters.ts): the
// raw bytes per key; [Parameters.Get] decodes them as UTF-8.
type Parameters map[string][]byte

// Get returns the value of key decoded as UTF-8 (an invalid byte becomes
// U+FFFD) and whether the key is present. The key matches regardless of
// case, an exact match first. Mirrors matter.js
// packages/general/src/net/dns-sd/DnssdParameters.ts:36-46 (get/raw fold
// the key to lower case).
func (p Parameters) Get(key string) (string, bool) {
	v, ok := p.Raw(key)
	if !ok {
		return "", false
	}
	return decodeUTF8(v), true
}

// Raw returns the raw bytes of key and whether the key is present, the
// key matched as [Parameters.Get] matches it. The bytes are the cache's:
// do not modify them. Mirrors matter.js
// packages/general/src/net/dns-sd/DnssdParameters.ts:36-46 (raw).
func (p Parameters) Raw(key string) ([]byte, bool) {
	if v, ok := p[key]; ok {
		return v, true
	}
	for k, kv := range p {
		if strings.EqualFold(k, key) {
			return kv, true
		}
	}
	return nil, false
}

// signature is the canonical form matter.js compares parameter sets by:
// the sorted keys with their hex values, NUL-separated. Mirrors matter.js
// 2fc8945be packages/general/src/net/dns-sd/IpService.ts:381-386.
func (p Parameters) signature() string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+hex.EncodeToString(p[k]))
	}
	return strings.Join(parts, "\x00")
}

func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			sb.WriteRune(utf8.RuneError)
		} else {
			sb.Write(b[:n])
		}
		b = b[n:]
	}
	return sb.String()
}

// Changes is one coalesced notification of a [Name]'s record changes,
// matter.js DnssdName.Changes.
type Changes struct {
	Name    *Name
	Updated []*Record
	Deleted []*Record
}

// nameHold keeps a name in the cache until it is released, and with a callback
// hears its changes until then. Every hold counts on its own: two of one holder
// are two, and what one releases takes nothing from another.
type nameHold struct {
	name *Name
	stop func()
	// resolves marks the hold of a resolution a caller runs — an operational
	// [Service] ([NewService]) — whose name's records the cache evicts last
	// ([Names.evictOverflow]).
	resolves bool
	released bool
}

type pendingChange struct {
	deleted bool
	record  *Record
}

// Name holds the records of one DNS-SD name, matter.js DnssdName
// (packages/general/src/net/dns-sd/DnssdName.ts). A Name exists while it
// has an unexpired record or a hold; [Names.Get] creates one.
type Name struct {
	qname string
	names *Names

	records *omap[string, *Record]
	// held is how many records of each type there are.
	held          map[mdns.DNSType]int
	changes       *omap[string, pendingChange]
	notified      bool
	maybeDeleting bool
	params        Parameters
	// dependencies hold the target host of each SRV record, by the record's
	// key.
	dependencies map[string]*nameHold
	// listeners hear the changes; holds counts what keeps the name, resolved
	// the resolutions among it.
	listeners                  observe.Listeners[Changes]
	holds, resolved            int
	unavailableServiceReported bool
}

func newName(qname string, names *Names) *Name {
	return &Name{
		qname:   qname,
		names:   names,
		records: newOmap[string, *Record](),
		held:    make(map[mdns.DNSType]int),
		changes: newOmap[string, pendingChange](),
	}
}

// QName returns the name as first seen, without the trailing dot.
func (n *Name) QName() string { return n.qname }

// Records returns a snapshot of the name's records in installation order,
// none on a closed cache.
func (n *Name) Records() []Record {
	if !n.names.open() {
		return nil
	}
	defer n.names.mu.Unlock()
	return n.snapshot()
}

// Parameters returns the TXT parameters of the name, nil on a closed
// cache.
func (n *Name) Parameters() Parameters {
	if !n.names.open() {
		return nil
	}
	defer n.names.mu.Unlock()
	return n.parameters()
}

// IsDiscovered reports whether the name holds at least one record; false
// on a closed cache.
func (n *Name) IsDiscovered() bool {
	if !n.names.open() {
		return false
	}
	defer n.names.mu.Unlock()
	return n.isDiscovered()
}

// The functions below run in a turn: the caller holds [Names]'s mu.

func (n *Name) snapshot() []Record {
	records := n.records.values()
	out := make([]Record, len(records))
	for i, r := range records {
		out[i] = *r
	}
	return out
}

func (n *Name) isDiscovered() bool { return n.records.len() > 0 }

func (n *Name) isHeld() bool { return n.holds > 0 }

// isResolved reports whether a resolution holds the name.
func (n *Name) isResolved() bool { return n.resolved > 0 }

// keep holds the name.
func (n *Name) keep() *nameHold { return n.follow(nil, false) }

// observe holds the name and calls fn with its changes.
func (n *Name) observe(fn func(Changes)) *nameHold { return n.follow(fn, false) }

// follow is observe, for a resolution when resolves is set.
func (n *Name) follow(fn func(Changes), resolves bool) *nameHold {
	h := &nameHold{name: n, stop: n.listeners.Add(fn), resolves: resolves}
	n.holds++
	if resolves {
		n.resolved++
		if n.resolved == 1 {
			n.names.reclassify(n)
		}
	}
	return h
}

// release ends the hold, once, and deletes the name if nothing keeps it.
// Mirrors matter.js 2fc8945be DnssdName.ts:58-61.
func (h *nameHold) release() {
	if h.released {
		return
	}
	h.released = true
	h.stop()
	n := h.name
	n.holds--
	if h.resolves {
		n.resolved--
		if n.resolved == 0 {
			n.names.reclassify(n)
		}
	}
	n.deleteIfUnused()
}

// parameters builds the TXT parameters: newest TXT record first, entries in
// wire order, an empty entry or an entry with an empty key skipped, split
// at the first "=", a key without "=" having an empty value, and the first
// occurrence of a key winning whatever its case. Mirrors matter.js
// packages/general/src/net/dns-sd/DnssdName.ts:76-107 (the entries) and
// DnssdParameters.ts:27-34 (first wins, the key folded) at 2fc8945be.
func (n *Name) parameters() Parameters {
	if n.params != nil {
		return n.params
	}
	var txts []*Record
	for _, r := range n.records.values() {
		if r.Type == mdns.DNSTypeTXT {
			txts = append(txts, r)
		}
	}
	slices.SortStableFunc(txts, func(a, b *Record) int { return b.InstalledAt.Compare(a.InstalledAt) })
	raw := make(Parameters)
	// The first occurrence of a key wins regardless of its case. Mirrors
	// matter.js packages/general/src/net/dns-sd/DnssdParameters.ts:27-34.
	seen := make(map[string]struct{})
	for _, r := range txts {
		for _, entry := range r.TXT {
			if len(entry) == 0 {
				continue
			}
			eq := bytes.IndexByte(entry, '=')
			if eq == 0 {
				continue
			}
			var key string
			var value []byte
			if eq < 0 {
				key, value = string(entry), []byte{}
			} else {
				key, value = string(entry[:eq]), entry[eq+1:]
			}
			folded := strings.ToLower(key)
			if _, dup := seen[folded]; dup {
				continue
			}
			seen[folded] = struct{}{}
			raw[key] = value
		}
	}
	n.params = raw
	return raw
}

// installRecord caches rec and reports whether it was kept. Mirrors
// matter.js 2fc8945be packages/general/src/net/dns-sd/DnssdName.ts:114-178.
func (n *Name) installRecord(rec *Record, sourceIntf string, at time.Time) bool {
	key := recordKey(rec)
	if key == "" {
		n.deleteIfUnused()
		return false
	}
	if rec.Type == mdns.DNSTypeSRV && !isAvailableService(rec.SRV) {
		if !n.unavailableServiceReported {
			n.unavailableServiceReported = true
			n.names.logPerPacket(n.names.logger.Info, "matter.discovery.srv_unavailable",
				slog.String("name", n.qname),
				slog.String("target", rec.SRV.Target),
				slog.Int("port", int(rec.SRV.Port)))
		}
		n.deleteIfUnused()
		return false
	}

	if old, ok := n.records.get(key); ok {
		n.names.ages.remove(old)
	} else if !n.makeRoom(rec, at) {
		return false
	} else {
		n.held[rec.Type]++
	}

	// Now, and not sooner: a record that was not installed must not take the
	// others with it (DnssdName.ts:142-146).
	if rec.CacheFlush && isUnique(rec.Type) {
		n.expireOthersSupersededBy(rec, at, key)
	}

	installed := *rec
	installed.InstalledAt = at
	installed.ExpiresAt = at.Add(time.Duration(math.Round(float64(rec.TTL.Milliseconds())*n.names.ttlGraceFactor)) * time.Millisecond)
	installed.SourceIntf = ""
	if rec.Type == mdns.DNSTypeAAAA {
		installed.SourceIntf = sourceIntf
	}
	n.records.set(key, &installed)

	if rec.Type == mdns.DNSTypeTXT {
		n.params = nil
	}

	n.names.registerForExpiration(&installed)

	// Keep the target host alive as long as an SRV references it.
	if rec.Type == mdns.DNSTypeSRV {
		if _, ok := n.dependencies[key]; !ok {
			if n.dependencies == nil {
				n.dependencies = make(map[string]*nameHold)
			}
			n.dependencies[key] = n.names.get(rec.SRV.Target).keep()
		}
	}

	n.notify(false, key, &installed)
	return true
}

// makeRoom has the name hold no more records of rec's type than it may with
// rec, one it does not have yet, received at at; false when rec has to stay
// out. One name's records are gone through for every change of it, so their
// number is what a sender makes each further packet cost.
func (n *Name) makeRoom(rec *Record, at time.Time) bool {
	switch rec.Type {
	case mdns.DNSTypeA, mdns.DNSTypeAAAA:
		return n.held[mdns.DNSTypeA]+n.held[mdns.DNSTypeAAAA] < maxCachedAddressesPerHost || n.boundAddresses(rec, at)
	case mdns.DNSTypeTXT:
		return n.held[rec.Type] < maxCachedTXTPerName || n.replaceOldest(rec.Type, at)
	case mdns.DNSTypeSRV:
		return n.held[rec.Type] < maxCachedSRVPerName || n.replaceOldest(rec.Type, at)
	case mdns.DNSTypePTR:
		if n.held[rec.Type] >= maxCachedPTRPerName {
			n.boundPointers()
		}
	}
	return true
}

// replaceOldest deletes the record of type t installed or refreshed longest ago
// for one received at at; false when they all came with it, so that one packet
// with many of them keeps the first.
func (n *Name) replaceOldest(t mdns.DNSType, at time.Time) bool {
	var oldest *Record
	for _, r := range n.records.values() {
		if r.Type == t && r.InstalledAt.Before(at) && (oldest == nil || r.InstalledAt.Before(oldest.InstalledAt)) {
			oldest = r
		}
	}
	if oldest == nil {
		return false
	}
	n.deleteRecord(oldest)
	return true
}

// boundPointers deletes an eighth of the name's PTR records, so that a flood
// pays for one pass over them with many records: first those whose target has no
// record in the cache, then those installed or refreshed longest ago.
func (n *Name) boundPointers() {
	type pointer struct {
		rec    *Record
		served bool
	}
	var pointers []pointer
	for _, r := range n.records.values() {
		if r.Type == mdns.DNSTypePTR {
			target := n.names.maybeGet(r.PTR)
			pointers = append(pointers, pointer{rec: r, served: target != nil && target.isDiscovered()})
		}
	}
	slices.SortStableFunc(pointers, func(a, b pointer) int {
		if a.served != b.served {
			if b.served {
				return -1
			}
			return 1
		}
		return a.rec.InstalledAt.Compare(b.rec.InstalledAt)
	})
	for _, p := range pointers[:maxCachedPTRPerName/8] {
		n.deleteRecord(p.rec)
	}
}

// boundAddresses makes room for rec, one more address of the name's A/AAAA
// records, received at at: while the name holds [maxCachedAddressesPerHost] of
// them, the one [crowdedOut] names is deleted, as the staging drops one
// ([Names.stageAddresses]); false when rec has to stay out. An address that is
// expiring, or that rec supersedes, goes before any other. Called only for an
// address not yet installed, so the record being refreshed is never the one
// that goes.
func (n *Name) boundAddresses(rec *Record, at time.Time) bool {
	superseded, gone := at.Add(-n.names.evictionDelay), n.names.clock.Now().Add(n.names.evictionDelay)
	for {
		var records []*Record
		var held []heldAddress
		for _, r := range n.records.values() {
			if r.Type == mdns.DNSTypeA || r.Type == mdns.DNSTypeAAAA {
				records = append(records, r)
				held = append(held, heldAddress{
					ip: r.IP, at: r.InstalledAt,
					retiring: !r.ExpiresAt.After(gone) || rec.CacheFlush && r.Type == rec.Type && r.InstalledAt.Before(superseded),
				})
			}
		}
		if len(records) < maxCachedAddressesPerHost {
			return true
		}
		i := crowdedOut(held, heldAddress{ip: rec.IP, at: at})
		if i < 0 {
			return false
		}
		before := n.records.len()
		n.deleteRecord(records[i])
		if n.records.len() == before {
			return true
		}
	}
}

// installedFor returns the record installed under rec's key.
func (n *Name) installedFor(rec *Record) (string, *Record) {
	if key := recordKey(rec); key != "" {
		if installed, ok := n.records.get(key); ok {
			return key, installed
		}
	}
	n.deleteIfUnused()
	return "", nil
}

// expireRecord leaves a record the eviction delay to live, or less where less
// was left. Mirrors matter.js 2fc8945be DnssdName.ts:198-205.
func (n *Name) expireRecord(rec *Record) {
	key, installed := n.installedFor(rec)
	if installed == nil {
		return
	}
	n.retire(key, installed)
}

// expireOthersSupersededBy retires the records of rec's type that arrived
// before the eviction-delay window rec's set arrived in. Mirrors matter.js
// 2fc8945be DnssdName.ts:212-219.
func (n *Name) expireOthersSupersededBy(rec *Record, at time.Time, exceptKey string) {
	if n.held[rec.Type] == 0 {
		return
	}
	before := at.Add(-n.names.evictionDelay)
	for _, installed := range n.records.values() {
		if installed.Type != rec.Type || !installed.InstalledAt.Before(before) {
			continue
		}
		if key := recordKey(installed); key != exceptKey {
			n.retire(key, installed)
		}
	}
}

// retire. Mirrors matter.js 2fc8945be DnssdName.ts:221-232.
func (n *Name) retire(key string, current *Record) {
	delay := n.names.evictionDelay
	expiresAt := n.names.clock.Now().Add(delay)
	if !current.ExpiresAt.After(expiresAt) {
		return
	}
	expiring := *current
	expiring.TTL = delay
	expiring.ExpiresAt = expiresAt
	n.names.registerForExpiration(&expiring)
	n.names.ages.remove(current)
	n.records.set(key, &expiring)
}

// deleteRecord. Mirrors matter.js 2fc8945be DnssdName.ts:234-262.
func (n *Name) deleteRecord(rec *Record) {
	key, installed := n.installedFor(rec)
	if installed == nil {
		return
	}
	n.records.del(key)
	n.held[installed.Type]--
	if rec.Type == mdns.DNSTypeTXT {
		n.params = nil
	}
	if dep, ok := n.dependencies[key]; ok {
		delete(n.dependencies, key)
		dep.release()
	}
	n.names.ages.remove(installed)
	if n.deleteIfUnused() {
		return
	}
	n.notify(true, key, installed)
}

// deleteIfUnused schedules the name's removal once it has neither records
// nor observers, checked again at the end of the turn's changes: a name
// that a later record or observer of the turn needs stays. matter.js
// (packages/general/src/net/dns-sd/DnssdName.ts:264-291 at 2fc8945be) means
// to assess it after a batch too, but its deletion runs at once
// (notes/parity/by_design.md BD-Matter-DnssdNameTurn).
func (n *Name) deleteIfUnused() bool {
	if n.isHeld() || n.isDiscovered() {
		return false
	}
	if n.maybeDeleting {
		return true
	}
	n.maybeDeleting = true
	n.names.reactions = append(n.names.reactions, recordReaction{name: n, unused: true})
	return true
}

func (n *Name) deleteStillUnused() {
	n.maybeDeleting = false
	if !n.isHeld() && !n.isDiscovered() {
		n.names.deleteName(n)
	}
}

// notify records a change; the name's observers hear all of the turn's
// changes in one notification, the last one per record. matter.js
// (packages/general/src/net/dns-sd/DnssdName.ts:294-327 at 2fc8945be) tells
// the first change of a tick at once and alone and coalesces the later ones
// (notes/parity/by_design.md BD-Matter-DnssdNameTurn).
func (n *Name) notify(deleted bool, key string, rec *Record) {
	n.changes.set(key, pendingChange{deleted: deleted, record: rec})
	if n.notified {
		return
	}
	n.notified = true
	n.names.reactions = append(n.names.reactions, recordReaction{name: n})
}

// emitChanges tells the observers what changed, again while they change
// more.
func (n *Name) emitChanges() {
	for n.changes.len() > 0 {
		ch := Changes{Name: n}
		for _, c := range n.changes.values() {
			if c.deleted {
				ch.Deleted = append(ch.Deleted, c.record)
			} else {
				ch.Updated = append(ch.Updated, c.record)
			}
		}
		n.changes.clear()
		n.listeners.Emit(n.names.logger, "matter.discovery.listener_panic", "changed", ch)
	}
	n.notified = false
}
