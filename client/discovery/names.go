// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/DnssdNames.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/mdns"
)

// Cache defaults. Mirrors matter.js 2fc8945be
// packages/general/src/net/dns-sd/DnssdNames.ts:549-552
// (DnssdNames.defaults).
const (
	// DefaultEvictionDelay is how long a record survives once a goodbye
	// or a cache-flush record supersedes it (RFC 6762 §10.1).
	DefaultEvictionDelay = time.Second
	// DefaultMinTTL is the lowest TTL a record is cached with; a shorter one is
	// raised to it. matter.js's default, "the value that Apple uses" by its own
	// comment (packages/general/src/net/dns-sd/DnssdNames.ts:551 at 2fc8945be).
	DefaultMinTTL = 15 * time.Second
)

// Staged-address bounds and pruning. Mirrors matter.js 2fc8945be
// DnssdNames.ts:21-22 (STAGED_IP_RECORDS_MAX_HOSTS / _MIN_HOSTS) and
// :113-116 (the one-minute prune timer).
const (
	stagedIPMaxHosts      = 250
	stagedIPMinHosts      = 200
	stagedIPPruneInterval = time.Minute
	// maxStagedAddressesPerHost is how many addresses one host not yet in
	// the cache stages; past it [crowdedOut] says which one goes. It is this
	// module's own bound: four for each of the four kinds of
	// [SelectionPreference], so that a host with containers, whose every
	// bridge has a link-local and an IPv4 address, keeps the few that reach
	// it. matter.js bounds only the staged hosts.
	maxStagedAddressesPerHost = 16
	// maxCachedAddressesPerHost is how many A/AAAA records one host in the
	// cache holds, by the same rule. Every cached address becomes a peer's
	// connection target, so a sender that announces many for a host it can
	// see named in an SRV would otherwise set the number of a peer's
	// attempts. This module's own bound, at the staging's number.
	maxCachedAddressesPerHost = maxStagedAddressesPerHost
	// maxServiceTargets is how many SRV targets one Service tracks; past
	// it the target discovered or refreshed longest ago goes, as a host's
	// cached addresses drop their oldest. Each target's addresses join
	// the service's, and each becomes a peer's connection target, so a
	// sender that answers an instance with many SRV targets would
	// otherwise set the number of a peer's attempts. This module's own
	// bound: twice the host discoveries one resolution runs at once
	// (maxHostDiscoveries), so targets beyond those still wait their turn;
	// a service holds at most maxServiceTargets × maxCachedAddressesPerHost
	// addresses.
	maxServiceTargets = 2 * maxHostDiscoveries
)

// Bounds on what unauthenticated senders on the link make the cache hold
// (the controller takes the device side's policy against unauthenticated
// input). matter.js bounds only the staged addresses
// (packages/general/src/net/dns-sd/DnssdNames.ts:21 at 2fc8945be,
// STAGED_IP_RECORDS_MAX_HOSTS); these are this module's own.
const (
	// maxRecordTTL is the longest a record is cached, whatever TTL its
	// sender states: RFC 6762 §10's recommended TTL for records other than
	// a host's addresses (75 minutes), the longest a reference stack
	// announces as this tree records it (chip's TXT TTL of 4500 s,
	// mdns/records.go:19). A legitimate responder re-announces well inside
	// it; a record a sender states for 136 years is gone after it.
	maxRecordTTL = 4500 * time.Second
	// maxCachedRecords is how many records the cache holds. Past it the
	// record installed or refreshed longest ago is deleted — of a name no
	// resolution observes first ([Names.evictOverflow]) — as an expiry
	// would delete it, and its name goes once nothing keeps it. A
	// legitimate responder refreshes its records whenever it answers, so a
	// flood evicts them only if it brings more records than this between
	// two of its answers; the browser asks again for a name it still
	// needs.
	maxCachedRecords = 8192
	// maxCachedBytes is what the texts of the cached records may take in
	// memory ([heldBytes]), 1 KiB for each of maxCachedRecords: more than
	// an A, AAAA, PTR or SRV record can bring with two names of 255 bytes,
	// and several times a Matter node's TXT record. So the number decides
	// for ordinary records, and the bytes for a flood of large TXT records.
	// The records go in the same order at either.
	maxCachedBytes = maxCachedRecords << 10
	// maxTXTBytes and maxTXTEntries are the largest TXT record the cache
	// takes, on the wire and in entries. RFC 6763 §6.2 does not recommend
	// one past 1300 bytes. The entries are this module's judgement: four
	// times the 16 a commissionable node may need, connectedhomeip knowing
	// 15 keys (src/lib/dnssd/TxtFields.h:98-113, txtFieldInfo at 043d5633). An entry costs
	// a slice of its own here, however short it is on the wire.
	maxTXTBytes   = 1300
	maxTXTEntries = 64
	// maxCachedSRVPerName is how many SRV records one name holds: a
	// [Service] tracks no more targets.
	maxCachedSRVPerName = maxServiceTargets
	// maxCachedTXTPerName is how many TXT records one name holds. A name has
	// one, and for a moment the one it replaces beside it; as many as SRV
	// records are room for every responder that answers for the name.
	maxCachedTXTPerName = maxCachedSRVPerName
	// maxCachedPTRPerName is how many PTR records one name holds: every
	// instance of a service type on the link is one. It is half the cache, so
	// that a sender who wants to displace the pointers to instances that have
	// records needs as many records as the whole cache holds, one pointer and
	// one record at its target each ([Name.boundPointers]).
	maxCachedPTRPerName = maxCachedRecords / 2
)

// admittedServiceSuffixes are the DNS-SD service types whose records enter
// the cache: Matter's three — matter.js 2fc8945be
// packages/protocol/src/mdns/MdnsService.ts:25-27 (MATTER_SERVICE_SUFFIXES)
// and its ingress filter :107-112 — and the Thread border routers' two,
// which matter.js's border-router registry adds to the same cache when it
// starts (matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:34-37
// and :121-126 at 2fc8945be), admitted here from the start so a registry
// (thread/brdiscovery) and [Names.Browse] find them cached.
var admittedServiceSuffixes = []string{
	"._matter._tcp.local", "._matterc._udp.local", "._matterd._udp.local",
	"._meshcop._udp.local", "._trel._udp.local",
}

func isAdmittedServiceRecord(r *Record) bool {
	lower := strings.ToLower(r.Name)
	for _, s := range admittedServiceSuffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}

type ingressFilter struct {
	accept func(*Record) bool
}

type stagedIP struct {
	record     *Record
	receivedAt time.Time
	// expiresAt is receivedAt plus the record's graced TTL, the moment a
	// cached record received with it would expire.
	expiresAt  time.Time
	sourceIntf string
}

// Names is the record cache of DNS-SD names collected by multicast DNS,
// matter.js DnssdNames (packages/general/src/net/dns-sd/DnssdNames.ts).
// It receives every response on its [mdns.QueryConn], keeps the records of
// the names it cares about with their TTLs, and serves the [Service] views,
// the [Solicitor] and the [Scanner] built on it.
//
// What gets in: the names under `._matter._tcp.local`, `._matterc._udp.local`
// and `._matterd._udp.local`, as by the ingress filter of matter.js
// MdnsService; those of a Thread border router, `._meshcop._udp.local` and
// `._trel._udp.local`, as by the filter its BorderRouterRegistry adds; what a
// scanner's filter accepts; and any name the cache has already, an SRV target
// or one that is observed. An A or AAAA record can arrive before the SRV that
// makes its host interesting. Such a record waits for that SRV, but only if
// its packet had a relevant record too: otherwise any announcement on the LAN
// could give a later Matter host its address.
//
// The methods of a Names, and of the views built on it, may be called from
// any goroutine. Query packets and callbacks ([Names.Watch]'s fn, a
// [Solicitation]'s AssociatedNames) leave after the cache's lock is
// released, one at a time and in the order the cache decided them, on the
// goroutine whose call, packet or timer caused them or on the one that is
// delivering already. A callback may call every method of the cache, the
// function that stops it included, except [Names.Close], which waits for
// the callback in progress. What such a call sends or tells follows once
// the callback returned; one that waits for an answer from the network
// belongs in a goroutine of its own.
type Names struct {
	conn   mdns.QueryConn
	logger *slog.Logger

	clock          clock
	random         func() uint32
	interfaceName  func(index int) string
	evictionDelay  time.Duration
	minTTL         time.Duration
	ttlGraceFactor float64

	closeOnce sync.Once
	solicitor *Solicitor

	// ctx is the base of the work the cache starts on its own (a
	// service status's resolution); Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc

	// workers counts the reader, the AddressChanges goroutines of every
	// service, the resolutions of their statuses and a delivery taken over
	// from a callback that panicked; Close waits for them. Added to with mu
	// held and the cache open, the reader before the cache is shared.
	workers sync.WaitGroup

	// done is closed when the cache has closed; what waits on the cache
	// selects on it.
	done chan struct{}

	// mu guards everything the cache knows: the fields below, and every
	// [Name], [Service] with its [Status], [Solicitor], [Scanner], watch,
	// browse and resolution built on it, which change together in one turn
	// ([Names.turn]). It is held for no send, no callback and no wait. Only
	// the outbox, the listeners and a search's delivery queue have a
	// lock taken inside it.
	mu     sync.Mutex
	closed bool
	// newly, the names that got their first record, reactions and changed, the
	// services that have yet to tell their observers, are what the turn in
	// progress has still to do ([Names.settle]); between turns they are empty.
	newly     []*Name
	reactions []recordReaction
	changed   []*Service
	// outbox is what the turns have to hand to the outside — query packets
	// and watch callbacks — in the order they decided it.
	outbox outbox.Queue
	// timers are the armed ones, armed how many there have been, and now
	// the clock's elapsed reading at the start of the turn in progress.
	timers map[*timer]struct{}
	armed  uint64
	now    time.Duration

	names     *omap[string, *Name]
	stagedIPs *omap[string, []stagedIP]
	// stagedCount is the number of addresses in stagedIPs; they count
	// against [maxCachedRecords] with the cached records.
	stagedCount int
	filters     []*ingressFilter
	// discovered are told every name that got its first record, in the turn.
	discovered observe.Listeners[*Name]
	// ages are the cached records, by when they expire and by how long ago
	// they were installed or refreshed.
	ages recordAges
	// expiryTimer is armed for expiryAt, when the first of the cached records
	// and the staged addresses expires.
	expiryTimer *timer
	expiryAt    time.Time
	// logLimit bounds the lines about what packets bring.
	logLimit logLimiter
}

// namesConfig carries the knobs tests turn; production uses the defaults.
type namesConfig struct {
	clock         clock
	random        func() uint32
	interfaceName func(int) string
}

// Open joins the mDNS groups on every multicast interface
// ([mdns.OpenQueryConnOn]) and returns a cache receiving on them. Close it to leave the groups.
func Open(logger *slog.Logger) (*Names, error) {
	return OpenOn(nil, logger)
}

// OpenOn is Open held to the host's interfaces of the given names
// ([mdns.OpenQueryConnOn]): it asks on each of them and hears nothing of
// another. An empty list is Open.
func OpenOn(interfaces []string, logger *slog.Logger) (*Names, error) {
	conn, err := mdns.OpenQueryConnOn(interfaces, logger)
	if err != nil {
		return nil, fmt.Errorf("discovery: open: %w", err)
	}
	return NewNames(conn, logger), nil
}

// NewNames returns a cache receiving on conn. The cache owns conn from
// here on: [Names.Close] closes it.
func NewNames(conn mdns.QueryConn, logger *slog.Logger) *Names {
	return newNames(conn, logger, namesConfig{})
}

func newNames(conn mdns.QueryConn, logger *slog.Logger, cfg namesConfig) *Names {
	if logger == nil {
		logger = slog.Default()
	}
	n := &Names{
		conn:           conn,
		logger:         logger,
		clock:          cfg.clock,
		random:         cfg.random,
		interfaceName:  cfg.interfaceName,
		evictionDelay:  DefaultEvictionDelay,
		minTTL:         DefaultMinTTL,
		ttlGraceFactor: DefaultTTLGraceFactor,
		done:           make(chan struct{}),
		timers:         make(map[*timer]struct{}),
		names:          newOmap[string, *Name](),
		stagedIPs:      newOmap[string, []stagedIP](),
	}
	if n.clock == nil {
		n.clock = fabricclock.System{}
	}
	if n.random == nil {
		n.random = rand.Uint32 //nolint:gosec // retry jitter, not a secret
	}
	if n.interfaceName == nil {
		n.interfaceName = interfaceNameOf
	}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	n.filters = append(n.filters, &ingressFilter{accept: isAdmittedServiceRecord})
	n.solicitor = newSolicitor(n)
	n.now = n.clock.Monotonic()
	n.armPrune()
	if conn != nil {
		n.workers.Go(n.receive)
	}
	return n
}

func interfaceNameOf(index int) string {
	if index <= 0 {
		return ""
	}
	ifi, err := net.InterfaceByIndex(index)
	if err != nil {
		return ""
	}
	return ifi.Name
}

// receive takes in the connection's responses, each in a turn of its own,
// until the connection delivers no more or the cache closes. It takes the
// next one only when all that is due after the last is handed out: whoever
// floods the link does not fill the outbox while a callback or a send takes
// its time.
func (n *Names) receive() {
	responses := n.conn.Responses()
	for {
		select {
		case r, ok := <-responses:
			if !ok {
				return
			}
			n.turn(func() { n.handleMessage(r) })
			n.outbox.Deliver(true)
		case <-n.done:
			return
		}
	}
}

// Close stops the cache: every discovery ends, every waiter returns, every
// [Service.AddressChanges] stream has closed its channel when Close
// returns, the connection closes. Idempotent.
func (n *Names) Close() error {
	n.closeOnce.Do(func() {
		<-n.shutdown()
		n.workers.Wait()
		if n.conn != nil {
			_ = n.conn.Close()
		}
	})
	return nil
}

// Get returns the [Name] for qname (case-insensitive, without the trailing
// dot), creating it when it does not exist. A name created here and never
// observed stays in the cache until a record of it is deleted. On a closed
// cache it is a name without records.
func (n *Names) Get(qname string) *Name {
	var out *Name
	if !n.turn(func() { out = n.get(qname) }) {
		return newName(strings.TrimSuffix(qname, "."), n)
	}
	return out
}

// Has reports whether qname is in the cache; false on a closed one.
func (n *Names) Has(qname string) bool {
	if !n.open() {
		return false
	}
	defer n.mu.Unlock()
	return n.has(qname)
}

// DiscoveredNames returns the names that currently hold records, in the
// order they entered the cache; none on a closed one.
func (n *Names) DiscoveredNames() []*Name {
	if !n.open() {
		return nil
	}
	defer n.mu.Unlock()
	return n.discoveredNames()
}

// The functions below run in a turn: the caller holds [Names]'s mu.

func (n *Names) has(qname string) bool {
	return n.names.has(strings.ToLower(strings.TrimSuffix(qname, ".")))
}

func (n *Names) maybeGet(qname string) *Name {
	nm, _ := n.names.get(strings.ToLower(strings.TrimSuffix(qname, ".")))
	return nm
}

// get returns the name, creating it and replaying any staged A/AAAA for
// it. Mirrors matter.js 2fc8945be DnssdNames.ts:329-358.
func (n *Names) get(qname string) *Name {
	qname = strings.TrimSuffix(qname, ".")
	if nm := n.maybeGet(qname); nm != nil {
		return nm
	}
	nm := newName(qname, n)
	key := strings.ToLower(qname)
	n.names.set(key, nm)

	if staged, ok := n.stagedIPs.get(key); ok {
		n.delStaged(key)
		now := n.clock.Now()
		for _, s := range staged {
			// Keep the original receive time so expiry counts from the
			// real discovery, not the replay.
			if now.Sub(s.receivedAt) < n.graced(s.record.TTL) {
				nm.installRecord(s.record, s.sourceIntf, s.receivedAt)
			}
		}
		if nm.isDiscovered() {
			n.newly = append(n.newly, nm)
		}
	}
	return nm
}

func (n *Names) graced(ttl time.Duration) time.Duration {
	return time.Duration(float64(ttl) * n.ttlGraceFactor)
}

func (n *Names) discoveredNames() []*Name {
	var out []*Name
	for _, nm := range n.names.values() {
		if nm.isDiscovered() {
			out = append(out, nm)
		}
	}
	return out
}

func (n *Names) deleteName(nm *Name) {
	key := strings.ToLower(nm.qname)
	if known, ok := n.names.get(key); ok && known == nm {
		n.names.del(key)
	}
}

func (n *Names) addFilter(accept func(*Record) bool) *ingressFilter {
	f := &ingressFilter{accept: accept}
	n.filters = append(n.filters, f)
	return f
}

func (n *Names) deleteFilter(f *ingressFilter) {
	n.filters = slices.DeleteFunc(n.filters, func(x *ingressFilter) bool { return x == f })
}

func (n *Names) accepted(r *Record) bool {
	if len(n.filters) == 0 {
		return true
	}
	for _, f := range n.filters {
		if f.accept(r) {
			return true
		}
	}
	return false
}

// handleMessage folds one received packet into the cache. The names it
// discovered are announced once the whole packet is in, at the end of the turn
// ([Names.settle]). Mirrors matter.js 2fc8945be DnssdNames.ts:151-165.
func (n *Names) handleMessage(in mdns.QueryResponse) {
	msg, err := mdns.ParseDNSMessage(in.Msg)
	if err != nil {
		return
	}
	n.processMessage(msg, n.interfaceName(in.IfIndex))
}

// processMessage. Mirrors matter.js 2fc8945be DnssdNames.ts:167-314.
func (n *Names) processMessage(msg mdns.DNSMessage, sourceIntf string) {
	// What a query names as known is not ours to keep: it is second-hand, and
	// a link-local address in it need not be of this link
	// (DnssdNames.ts:168-172).
	if !msg.Response {
		return
	}
	records := make([]*Record, 0, len(msg.Answers)+len(msg.Additional))
	for _, section := range [][]mdns.DNSRecord{msg.Answers, msg.Additional} {
		for _, r := range section {
			if cacheable(r) {
				records = append(records, recordOf(r))
			}
		}
	}
	records = n.heldFirst(records)
	consumed := make([]bool, len(records))
	packetAt := n.clock.Now()
	packetRelevant := false

	handle := func(i int) {
		consumed[i] = true
		rec := records[i]
		nm := n.get(rec.Name)
		if rec.TTL != 0 {
			rec = n.boundedTTL(rec)
			was := nm.isDiscovered()
			if nm.installRecord(rec, sourceIntf, packetAt) {
				packetRelevant = true
			}
			if !was && nm.isDiscovered() {
				n.newly = append(n.newly, nm)
			}
		} else {
			packetRelevant = true
			// Delayed, for a host that is only restarting: its new
			// announcement arrives in time to keep the records
			// (DnssdNames.ts:208-210).
			nm.expireRecord(rec)
		}
	}

	// Records the filters accept (DnssdNames.ts:214-230).
	for i, r := range records {
		if n.accepted(r) {
			handle(i)
		}
	}

	// Records of names already in the cache, e.g. an SRV target; repeat
	// until a pass handles nothing new (DnssdNames.ts:232-244).
	for {
		before := countFalse(consumed)
		for i, r := range records {
			if consumed[i] || !n.has(r.Name) {
				continue
			}
			handle(i)
		}
		if countFalse(consumed) >= before {
			break
		}
	}

	n.unstageGoodbyes(records, consumed)
	if packetRelevant {
		n.stageAddresses(records, consumed, packetAt, sourceIntf)
	}
	n.evictOverflow()
}

// cacheable reports whether a received record is one the cache works with at
// all; any other is as if it had not been in the packet. It is not for a TXT
// record past [maxTXTBytes] or [maxTXTEntries], nor for an A or AAAA record
// whose address is no destination of a datagram to one host
// ([netiface.Unicast]): the addresses of the cache are where handshakes, probes
// and Check-Ins go, and any host on the link can send the record that names one.
func cacheable(r mdns.DNSRecord) bool {
	switch r.Type {
	case mdns.DNSTypeA, mdns.DNSTypeAAAA:
		return netiface.Unicast(r.IP)
	case mdns.DNSTypeTXT:
		size := 0
		for _, e := range r.TXT {
			size += 1 + len(e)
		}
		return size <= maxTXTBytes && len(r.TXT) <= maxTXTEntries
	case mdns.DNSTypePTR, mdns.DNSTypeSRV:
	}
	return true
}

// boundedTTL is rec with its TTL raised to the cache's minimum or lowered
// to [maxRecordTTL], rec itself when it is within both.
func (n *Names) boundedTTL(rec *Record) *Record {
	ttl := min(max(rec.TTL, n.minTTL), maxRecordTTL)
	if ttl == rec.TTL {
		return rec
	}
	bounded := *rec
	bounded.TTL = ttl
	return &bounded
}

// evictOverflow keeps the cached records and the staged addresses
// together within [maxCachedRecords], and the records' texts within
// [maxCachedBytes]: past it the staged addresses go
// first, those of the host touched longest ago, then the records installed
// or refreshed longest ago — those of names no resolution observes before
// those of names one does, so the records a peer being connected uses go
// last. A staged address is unconfirmed — no SRV has named its host — so
// it never displaces a cached record.
func (n *Names) evictOverflow() {
	unstaged := 0
	for n.stagedCount > 0 && n.ages.len()+n.stagedCount > maxCachedRecords {
		n.dropOldestStaged()
		unstaged++
	}
	if unstaged > 0 {
		n.logPerPacket(n.logger.Warn, "matter.discovery.staged_addresses_evicted", slog.Int("dropped", unstaged),
			slog.String("reason", "the cache holds at most "+strconv.Itoa(maxCachedRecords)+" records and staged addresses"))
	}
	evicted := 0
	for n.ages.len() > maxCachedRecords || n.ages.bytes > maxCachedBytes {
		rec := n.ages.oldest()
		n.ages.remove(rec)
		if nm := n.maybeGet(rec.Name); nm != nil {
			nm.deleteRecord(rec)
		}
		evicted++
	}
	if evicted > 0 {
		n.logPerPacket(n.logger.Warn, "matter.discovery.cache_records_evicted", slog.Int("dropped", evicted),
			slog.String("reason", "the cache holds at most "+strconv.Itoa(maxCachedRecords)+" records and "+strconv.Itoa(maxCachedBytes)+" bytes of names and values"))
	}
}

// unstageGoodbyes takes staged addresses away on their goodbye, whatever else
// the packet has in it. Mirrors matter.js 2fc8945be DnssdNames.ts:246-271.
func (n *Names) unstageGoodbyes(records []*Record, consumed []bool) {
	for i, r := range records {
		if consumed[i] || (r.Type != mdns.DNSTypeA && r.Type != mdns.DNSTypeAAAA) || r.TTL != 0 {
			continue
		}
		key := strings.ToLower(r.Name)
		if n.names.has(key) {
			continue
		}
		staged, ok := n.stagedIPs.get(key)
		if !ok {
			continue
		}
		remaining := slices.DeleteFunc(slices.Clone(staged), func(s stagedIP) bool {
			return s.record.Type == r.Type && s.record.ipString() == r.ipString()
		})
		if len(remaining) == 0 {
			n.delStaged(key)
		} else {
			n.setStaged(key, remaining)
		}
	}
}

// stageAddresses stages A/AAAA for hosts not yet in the cache, replayed
// when a later SRV names the host; only called for a relevant packet.
// Mirrors matter.js 2fc8945be DnssdNames.ts:273-311.
func (n *Names) stageAddresses(records []*Record, consumed []bool, packetAt time.Time, sourceIntf string) {
	for i, r := range records {
		if consumed[i] || (r.Type != mdns.DNSTypeA && r.Type != mdns.DNSTypeAAAA) || r.TTL == 0 {
			continue
		}
		key := strings.ToLower(r.Name)
		if n.names.has(key) {
			continue
		}
		rec := n.boundedTTL(r)
		staged, _ := n.stagedIPs.get(key)
		if rec.CacheFlush {
			supersededBefore := packetAt.Add(-n.evictionDelay)
			staged = slices.DeleteFunc(slices.Clone(staged), func(s stagedIP) bool {
				return s.record.Type == rec.Type && s.receivedAt.Before(supersededBefore)
			})
		}
		entry := stagedIP{record: rec, receivedAt: packetAt, expiresAt: packetAt.Add(n.graced(rec.TTL)), sourceIntf: sourceIntf}
		if idx := slices.IndexFunc(staged, func(s stagedIP) bool {
			return s.record.Type == rec.Type && s.record.ipString() == rec.ipString()
		}); idx >= 0 {
			staged[idx] = entry
		} else {
			if len(staged) >= maxStagedAddressesPerHost {
				held := make([]heldAddress, len(staged))
				for i, s := range staged {
					held[i] = heldAddress{ip: s.record.IP, at: s.receivedAt}
				}
				i := crowdedOut(held, heldAddress{ip: rec.IP, at: packetAt})
				if i < 0 {
					continue
				}
				staged = slices.Delete(slices.Clone(staged), i, i+1)
			}
			staged = append(staged, entry)
		}
		// Delete and set moves the host to the tail, so pruning and
		// evictOverflow evict the least recently touched first.
		n.delStaged(key)
		n.setStaged(key, staged)
		if n.expiryTimer == nil || entry.expiresAt.Before(n.expiryAt) {
			n.armExpiry(entry.expiresAt)
		}
	}
}

// heldAddress is one address of a host that is at its bound: when it was
// received or last refreshed, and whether it goes shortly anyway.
type heldAddress struct {
	ip       netip.Addr
	at       time.Time
	retiring bool
}

// crowdedOut is the index of the address in held that makes room for incoming,
// -1 when incoming has to stay out. One that goes anyway makes room first.
// Else it is, of the kind ([SelectionPreference]) with the most addresses,
// incoming counted, the one received longest ago; of two kinds with as many,
// the less preferred gives way. So the kinds share a host's places whatever
// order its addresses arrive in, none of them is lost to the others, and
// within a kind a fresh address replaces a stale one but none that came with
// it: a host that announces more than its places keeps the same ones at every
// announcement ([Names.heldFirst]). held is not empty.
func crowdedOut(held []heldAddress, incoming heldAddress) int {
	oldest := map[int]int{} // by kind, the index in held
	own := SelectionPreference(incoming.ip)
	count := map[int]int{own: 1}
	for i, h := range held {
		if h.retiring {
			return i
		}
		kind := SelectionPreference(h.ip)
		count[kind]++
		if o, ok := oldest[kind]; !ok || h.at.Before(held[o].at) {
			oldest[kind] = i
		}
	}
	victim := own
	for kind := range oldest {
		if count[kind] > count[victim] || count[kind] == count[victim] && kind > victim {
			victim = kind
		}
	}
	i, ok := oldest[victim]
	if !ok || victim == own && !held[i].at.Before(incoming.at) {
		return -1
	}
	return i
}

// heldFirst is records with the addresses the cache or the staging has already
// before the others, when they are more than one host's places: what is held is
// refreshed before a new address asks for a place.
func (n *Names) heldFirst(records []*Record) []*Record {
	if len(records) <= maxCachedAddressesPerHost {
		return records
	}
	held := func(r *Record) bool {
		if r.Type != mdns.DNSTypeA && r.Type != mdns.DNSTypeAAAA {
			return false
		}
		if nm := n.maybeGet(r.Name); nm != nil {
			_, ok := nm.records.get(recordKey(r))
			return ok
		}
		staged, _ := n.stagedIPs.get(strings.ToLower(r.Name))
		return slices.ContainsFunc(staged, func(s stagedIP) bool {
			return s.record.Type == r.Type && s.record.ipString() == r.ipString()
		})
	}
	out := make([]*Record, 0, len(records))
	for _, first := range []bool{true, false} {
		for _, r := range records {
			if held(r) == first {
				out = append(out, r)
			}
		}
	}
	return out
}

// oldestStaged is the index of the address in staged received longest ago.
func oldestStaged(staged []stagedIP) int {
	oldest := 0
	for i, s := range staged {
		if s.receivedAt.Before(staged[oldest].receivedAt) {
			oldest = i
		}
	}
	return oldest
}

// setStaged and delStaged change stagedIPs and keep stagedCount in step.
func (n *Names) setStaged(key string, staged []stagedIP) {
	if old, ok := n.stagedIPs.get(key); ok {
		n.stagedCount -= len(old)
	}
	n.stagedCount += len(staged)
	n.stagedIPs.set(key, staged)
}

func (n *Names) delStaged(key string) {
	if old, ok := n.stagedIPs.get(key); ok {
		n.stagedCount -= len(old)
		n.stagedIPs.del(key)
	}
}

// dropOldestStaged drops the address received longest ago of the host
// touched longest ago, and the host with its last address.
func (n *Names) dropOldestStaged() {
	key, ok := n.stagedIPs.first()
	if !ok {
		return
	}
	staged, _ := n.stagedIPs.get(key)
	if len(staged) <= 1 {
		n.delStaged(key)
		return
	}
	i := oldestStaged(staged)
	n.setStaged(key, slices.Delete(slices.Clone(staged), i, i+1))
}

// expireStaged drops every staged address whose graced TTL has passed at
// now, as expireDue deletes a cached record, and returns the earliest
// expiry of those left (zero when none is).
func (n *Names) expireStaged(now time.Time) time.Time {
	var next time.Time
	for _, key := range n.stagedIPs.snapshotKeys() {
		staged, _ := n.stagedIPs.get(key)
		live := slices.DeleteFunc(slices.Clone(staged), func(s stagedIP) bool {
			return !s.expiresAt.After(now)
		})
		switch {
		case len(live) == 0:
			n.delStaged(key)
		case len(live) != len(staged):
			n.setStaged(key, live)
		}
		for _, s := range live {
			if next.IsZero() || s.expiresAt.Before(next) {
				next = s.expiresAt
			}
		}
	}
	return next
}

func countFalse(b []bool) int {
	c := 0
	for _, v := range b {
		if !v {
			c++
		}
	}
	return c
}

// pruneStagedIPs drops staged addresses past their graced TTL and, past
// the high-water mark, the least recently touched hosts down to the low
// one. Mirrors matter.js 2fc8945be DnssdNames.ts:125-149.
func (n *Names) pruneStagedIPs() {
	if n.stagedIPs.len() == 0 {
		return
	}
	n.expireStaged(n.clock.Now())
	if n.stagedIPs.len() > stagedIPMaxHosts {
		for _, key := range n.stagedIPs.snapshotKeys() {
			if n.stagedIPs.len() <= stagedIPMinHosts {
				break
			}
			n.delStaged(key)
		}
	}
}

func (n *Names) armPrune() {
	n.after(stagedIPPruneInterval, func() {
		n.pruneStagedIPs()
		n.armPrune()
	})
}

// registerForExpiration schedules rec's deletion at its ExpiresAt
// (matter.js's expiration Scheduler, DnssdNames.ts:85-95).
func (n *Names) registerForExpiration(rec *Record) {
	nm := n.maybeGet(rec.Name)
	n.ages.add(rec, nm != nil && nm.isResolved())
	if n.expiryTimer == nil || rec.ExpiresAt.Before(n.expiryAt) {
		n.armExpiry(rec.ExpiresAt)
	}
}

// reclassify has nm's cached records evicted with the others of names a
// resolution observes, or of names none does, when a resolution starts or stops
// observing it.
func (n *Names) reclassify(nm *Name) {
	resolved := nm.isResolved()
	for _, rec := range nm.records.values() {
		n.ages.reclassify(rec, resolved)
	}
}

func (n *Names) armExpiry(at time.Time) {
	if n.expiryTimer != nil {
		n.expiryTimer.stop()
	}
	n.expiryAt = at
	n.expiryTimer = n.after(max(at.Sub(n.clock.Now()), 0), n.expireDue)
}

// expireDue deletes every record whose time has come and re-arms the timer
// for the next.
func (n *Names) expireDue() {
	n.expiryTimer = nil
	now := n.clock.Now()
	for rec := n.ages.takeDue(now); rec != nil; rec = n.ages.takeDue(now) {
		if nm := n.maybeGet(rec.Name); nm != nil {
			nm.deleteRecord(rec)
		}
	}
	next := n.expireStaged(now)
	if at := n.ages.next(); next.IsZero() || (!at.IsZero() && at.Before(next)) {
		next = at
	}
	if !next.IsZero() {
		n.armExpiry(next)
	}
}

// jitter draws a number in [0, 1).
func (n *Names) jitter() float64 { return float64(n.random()) / (1 << 32) }

// shutdown ends the cache: every discovery, every timer and the work the
// cache started itself, and what has not been handed out is dropped. The
// channel it returns is closed once the output being handed out has
// returned.
func (n *Names) shutdown() (idle <-chan struct{}) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	close(n.done)
	n.cancel()
	n.solicitor.close()
	for t := range n.timers {
		t.stop()
	}
	n.stagedIPs.clear()
	n.stagedCount = 0
	n.ages = recordAges{}
	n.names.clear()
	return n.outbox.Close()
}
