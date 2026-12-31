// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/mdns/InterfaceResponder.ts (matter.js) — pin lifts are followed function by function.

package mdns

import (
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/clock"
)

// The answer engine: one inbound query against the record sets of the
// published services on the interface it arrived on. It mirrors matter.js
// packages/protocol/src/mdns/InterfaceResponder.ts answer and #sendAnswer
// (:247-396 at 2fc8945be) and MdnsServer.ts #handleMessage and
// #prepareMessage (:108-128, :516-558):
//
//   - a query for no name the responder owns is dropped before anything
//     else, and an interface without records is not answered on;
//   - each service's record set is matched on its own (queryRecords: the
//     name case-insensitively, ANY or the exact type) and answered in its
//     own packet, 20–120 ms after the previous one, its content decided
//     when it is sent;
//   - the rest of the set except its PTRs goes along as additionals,
//     unless every question asks for A or AAAA (additionalRecordsFor,
//     InterfaceResponder.ts:910-916);
//   - a record the querier lists as a known answer with more than half its
//     TTL left is not sent;
//   - a query whose every question carries the unicast-response bit is
//     answered by unicast, unless an answer has not gone out by multicast
//     on the interface within a quarter of its TTL while peers cache it;
//   - where the answer goes by multicast instead, the questions with that
//     bit are answered to the query's source as well, in a packet of their
//     own that no rule of the multicast holds back. This is not matter.js's
//     (BD-Matter-MdnsQUAnsweredToSender);
//   - a source gets one unicast answer and one such copy per service a
//     second (unicastBudget);
//   - a multicast answer obeys the one-second rule with its deferral
//     (hold.go);
//   - a truncated query waits 400–500 ms for its continuation packets and
//     is answered as one;
//   - the cache-flush bit is cleared where it would claim more than the
//     response carries (sendable, :934-962);
//   - a response that outgrows 1232 bytes is split, answers first and the
//     additionals spilled after them (packages/general/src/net/dns-sd/
//     MdnsSocket.ts:175-248, MAX_MDNS_MESSAGE_SIZE DnsCodec.ts:26).

const (
	// maxMessageSize is the largest message the responder sends,
	// matter.js MAX_MDNS_MESSAGE_SIZE (packages/general/src/codec/
	// DnsCodec.ts:26 at 2fc8945be): the IPv6 minimum MTU less the IPv6 and
	// UDP headers.
	maxMessageSize = 1232
	// dnsHeaderSize is the fixed DNS header.
	dnsHeaderSize = 12
	// recordCacheLifetime ends two things kept per interface: the addresses,
	// which are then read anew, and, on an interface without use, its whole
	// state — matter.js INTERFACE_LIFETIME (InterfaceResponder.ts:37-41 at
	// 2fc8945be, Minutes(15)).
	recordCacheLifetime = 15 * time.Minute

	// truncatedWait and truncatedWaitJitter are the wait for the next
	// continuation packet of a truncated query: 400–500 ms, RFC 6762 §7.2,
	// armed again by each part that keeps the TC bit set.
	truncatedWait       = 400 * time.Millisecond
	truncatedWaitJitter = 100
	// truncatedMaxWait bounds the wait for the parts of a truncated query,
	// from the first one, so that a peer that keeps sending parts gets its
	// answer too.
	// Mirrors matter.js packages/protocol/src/mdns/MdnsServer.ts:36-37
	// (TRUNCATED_QUERY_MAX_WAIT = Seconds(2), at 2fc8945be).
	truncatedMaxWait = 2 * time.Second
	// maxTruncatedPackets is how many packets of one truncated query are
	// gathered before it is answered, the wait cut short — the module's own
	// choice: a querier fills a packet of the usual 1500-byte MTU with about
	// 29 PTR known answers of a Matter instance name (48 bytes each
	// compressed), so 32 packets carry some 900 — more than the instances of
	// one service type a single link holds.
	maxTruncatedPackets = 32
	// maxTruncatedQuestions is how many distinct questions a held
	// truncated query keeps; the packet that brings more completes it — the
	// module's own choice. RFC 6762 §7.2 has the continuation packets carry
	// no questions, so the questions of the first packet are what a querier
	// needs, and a querier asks a few per packet.
	maxTruncatedQuestions = 64
	// maxTruncatedQueries is how many truncated queries wait at once,
	// across every source, interface and transaction id; a truncated query
	// beyond it is answered at once with its first packet — the module's
	// own choice: each waits at most [truncatedMaxWait], and a link has a few queriers
	// with a known-answer list too long for one packet.
	maxTruncatedQueries = 64
)

// answerState is the engine's memory between queries: the truncated
// queries waiting for their continuation, by transaction id, interface and
// source, at most [maxTruncatedQueries]; and the sources lately answered by
// unicast, those of matter.js's rule and those of the direct copy beside a
// multicast apart, so that neither uses up the other's. The Responder's mutex
// guards it.
type answerState struct {
	truncated map[string]*truncatedQuery
	unicast   unicastBudget
	direct    unicastBudget
}

// unicastInterval is the least time between two unicast answers of one kind
// with one service's records to one source: RFC 6762 §6's one second between
// multicasts of a record, applied to the destination of a unicast answer,
// so QU queries whose source is spoofed are not each reflected to it.
// matter.js answers every QU query by unicast while the quarter-TTL rule
// allows (InterfaceResponder.ts:352-354 at 2fc8945be); within the interval
// this responder answers by multicast instead, which the one-second rule
// paces. The direct copy beside a multicast answer has an interval of its
// own, so a source gets at most two unicast answers per service a second.
const unicastInterval = time.Second

// maxUnicastSources bounds the sources a [unicastBudget] remembers, those
// answered within unicastInterval; one more gets no unicast answer of that
// kind. It follows maxTruncatedQueries, this file's bound on another
// per-source table.
const maxUnicastSources = maxTruncatedQueries

// unicastBudget is when each source, by interface and address, last got a
// unicast answer with the records of a service, for the last unicastInterval
// and at most [maxUnicastSources] sources.
type unicastBudget map[string]map[string]time.Time

// allow reports whether src may get a unicast answer with the records of
// service on ifIndex now, and if so counts it. Entries older than
// unicastInterval are dropped first.
func (b unicastBudget) allow(ifIndex int, src *net.UDPAddr, service string, now time.Time) bool {
	for source, services := range b {
		maps.DeleteFunc(services, func(_ string, at time.Time) bool { return now.Sub(at) >= unicastInterval })
		if len(services) == 0 {
			delete(b, source)
		}
	}
	source := strconv.Itoa(ifIndex) + "|" + src.IP.String()
	services, known := b[source]
	if !known {
		if len(b) >= maxUnicastSources {
			return false
		}
		services = map[string]time.Time{}
		b[source] = services
	}
	if _, ok := services[service]; ok {
		return false
	}
	services[service] = now
	return true
}

// truncatedQuery is a truncated query gathered so far: its transaction id,
// its distinct questions and the known answers that suppress a record of
// the interface — no more than the interface publishes, whatever the
// querier lists. Its timer runs out 400–500 ms after the latest part, at
// the latest [truncatedMaxWait] after the first (firstAt); gen names the
// timer armed last, so one stopped too late answers nothing.
type truncatedQuery struct {
	msg       *dns.Msg
	questions map[string]bool
	packets   int
	firstAt   time.Time
	gen       uint64
	timer     clock.Timer
}

// absorb adds one packet of the query: its questions not held yet, and each
// known answer that suppresses a record of records (the interface's, each
// once) no held known answer suppresses yet. It reports whether the query
// is complete by its bounds: [maxTruncatedPackets] packets, or more than
// [maxTruncatedQuestions] questions.
func (t *truncatedQuery) absorb(msg *dns.Msg, records []dns.RR) bool {
	t.packets++
	for _, q := range msg.Question {
		k := strings.ToLower(q.Name) + "-" + strconv.Itoa(int(q.Qtype)) + "-" + strconv.Itoa(int(q.Qclass))
		if !t.questions[k] {
			t.questions[k] = true
			t.msg.Question = append(t.msg.Question, q)
		}
	}
	if len(msg.Answer) > 0 {
		open := slices.DeleteFunc(slices.Clone(records), func(rr dns.RR) bool { return knownTo(t.msg.Answer, rr) })
		for _, k := range msg.Answer {
			suppressed := func(rr dns.RR) bool { return knownTo([]dns.RR{k}, rr) }
			if slices.ContainsFunc(open, suppressed) {
				t.msg.Answer = append(t.msg.Answer, k)
				open = slices.DeleteFunc(open, suppressed)
			}
		}
	}
	return t.packets >= maxTruncatedPackets || len(t.msg.Question) > maxTruncatedQuestions
}

func newAnswerState() answerState {
	return answerState{truncated: map[string]*truncatedQuery{}, unicast: unicastBudget{}, direct: unicastBudget{}}
}

// linkRecords are the record sets of every published service on one
// interface, by service key, and the names they own.
type linkRecords struct {
	byService map[string][]dns.RR
	owned     map[string]bool
	// typed has the name, in lower case, and the type of every record.
	typed map[nameAndType]bool
	// byKey holds every record by its identity (recordIdentity), setKeys
	// the set (setKeyOf) of every record — matter.js's View.byKey and
	// View.setKeys (InterfaceResponder.ts:880-892 at 2fc8945be); complete
	// is every record once, in order.
	byKey    map[string]dns.RR
	setKeys  map[string]bool
	complete []dns.RR
	at       time.Time
	// link is the interface as read at the first query the record sets
	// answer (linkRead) — its prefixes for the on-link check, and what
	// every answer packet is sent with — so it goes with them when the
	// interface's addresses change, and a query does not read the
	// interface again (two syscalls under r.mu) for each packet it is
	// answered with.
	link     link
	linkRead bool
}

// nameAndType is a record's name, in lower case, and its type.
type nameAndType struct {
	name  string
	qtype uint16
}

// relevant are the questions that decide how a query is answered, each once:
// those a record of the interface matches ([queryRecords]), and of the others
// one of each kind the answer depends on — with or without the
// unicast-response bit ([Responder.answerNextLocked]), for an address or for
// something else ([answerSections]). A packet of 9000 bytes has room for some
// 1500 questions, and each of those left is held against every record of every
// service. None that has an answer is left out, however many a query asks.
//
// matter.js goes through all of them (InterfaceResponder.ts:343-354, #sendAnswer at
// 2fc8945be); the answer is the same.
func (lr *linkRecords) relevant(questions []dns.Question) []dns.Question {
	type kind struct {
		nameAndType
		unicast bool
	}
	seen := map[kind]bool{}
	var out []dns.Question
	for _, q := range questions {
		k := kind{nameAndType{strings.ToLower(q.Name), q.Qtype}, q.Qclass&classCacheFlush != 0}
		if !lr.typed[k.nameAndType] && (q.Qtype != dns.TypeANY || !lr.owned[k.name]) {
			k.name = ""
			if q.Qtype != dns.TypeA && q.Qtype != dns.TypeAAAA {
				k.qtype = dns.TypeNone
			} else {
				k.qtype = dns.TypeA
			}
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, q)
		}
	}
	return out
}

// linkLocked is the interface ifIndex as the record sets on it read it
// (linkRecords.link), read once per record cache; an interface without
// cached record sets is read afresh. Caller holds r.mu.
func (r *Responder) linkLocked(ifIndex int) link {
	lr, ok := r.links[ifIndex]
	if !ok {
		return r.wire.link(ifIndex)
	}
	if !lr.linkRead {
		lr.link, lr.linkRead = r.wire.link(ifIndex), true
	}
	return lr.link
}

// recordsForLocked returns the record sets on ifIndex, from the cache while
// it is fresh, else built from the addresses addrs reads — the listing a
// publication round took, or the one interface a query arrived on. Caller
// holds r.mu.
func (r *Responder) recordsForLocked(ifIndex int, addrs func() []net.IP) *linkRecords {
	now := r.clock.Load().Now()
	if lr, ok := r.links[ifIndex]; ok && now.Sub(lr.at) < recordCacheLifetime {
		return lr
	}
	lr := &linkRecords{
		byService: map[string][]dns.RR{}, owned: map[string]bool{}, typed: map[nameAndType]bool{},
		byKey: map[string]dns.RR{}, setKeys: map[string]bool{}, at: now,
	}
	// An interface without advertised addresses carries no service records,
	// listed or not. matter.js's generator yields PTR, SRV and TXT for
	// details with no addresses (MdnsAdvertisement.ts:155-178 at 2fc8945be),
	// but its details are every address of the interface, so that case is
	// an interface that has none; here the advertise policy can leave a
	// carrier-less container bridge with addresses it does not publish, and
	// a multicast sent there loops back to the host. A controller on the
	// host — chip's resolver keyed by interface — then holds an SRV without
	// an A or AAAA and times out (connectedhomeip
	// src/lib/address_resolve/AddressResolve_DefaultImpl.cpp:115-125 at
	// 043d5633, CHIP_ERROR_TIMEOUT once no address arrived). A goodbye for
	// an interface left without addresses therefore names the service
	// records too (BD-Matter-MdnsFollowsAdvertisedAddresses).
	if addrs := addrs(); len(addrs) > 0 {
		for key, e := range r.services.All() {
			var hostAddrs []net.IP
			if e.ownsHost {
				hostAddrs = addrs
			}
			var rrs []dns.RR
			if e.gen != nil {
				rrs = e.gen()
			} else {
				rrs = recordSet(e.svc, e.names, e.txt, hostAddrs)
			}
			lr.byService[key] = rrs
			for _, rr := range rrs {
				name := strings.ToLower(rr.Header().Name)
				lr.owned[name] = true
				lr.typed[nameAndType{name, rr.Header().Rrtype}] = true
				if key := recordIdentity(rr); lr.byKey[key] == nil {
					lr.byKey[key] = rr
					lr.complete = append(lr.complete, rr)
				}
				lr.setKeys[setKeyOf(rr)] = true
			}
		}
	}
	r.links[ifIndex] = lr
	return lr
}

// receiveLocked handles one inbound packet. Caller holds r.mu.
func (r *Responder) receiveLocked(msg *dns.Msg, ifIndex int, src *net.UDPAddr) {
	if r.closed || r.services.Len() == 0 || r.wire == nil {
		return
	}
	// Ignore an interface without records.
	lr := r.recordsForLocked(ifIndex, r.addrsOf(ifIndex))
	if len(lr.byService) == 0 {
		return
	}
	// The sockets hand no packet without a source; a nil one is the
	// engine's own call.
	if src != nil && !onLink(src.IP, r.linkLocked(ifIndex).nets) {
		return
	}
	query := r.prepareLocked(msg, ifIndex, src)
	if query == nil {
		return
	}
	r.answerLocked(query, ifIndex, src)
}

// onLink reports whether a query's source is on the link of the interface
// it arrived on, whose prefixes are nets: an IPv6 link-local address, or an
// address inside one of the prefixes (RFC 6762 §11, the source address
// check). An IPv4 link-local source (169.254/16) is one of the prefixes'
// like any other: refused unless the interface holds a 169.254 address, as
// matter.js finds it no interface (below). The sockets bind the wildcard address, so a datagram sent by unicast to the host's port
// 5353 from anywhere reaches the engine; a query from off the link is not answered, by multicast or unicast, and not held as a
// truncated query.
//
// matter.js gets the same filter from how it finds a packet's interface
// when its socket has none configured (packages/nodejs/src/net/
// NodeJsUdpSocket.ts:227 at 2fc8945be): the source's zone, else the
// interface whose address and netmask contain the source
// (NodeJsNetwork.ts:144-166, onSameNetwork packages/general/src/util/
// Ip.ts:108-130), else "" for an IPv6 ULA source and undefined otherwise.
// A packet without an
// interface is dropped (packages/general/src/net/udp/UdpMulticastServer.ts:
// 142-155), and the "" interface has no details (NodeJsNetwork.ts:207-209
// getIpMac; InterfaceResponder.ts:206-213 #setDetails), so its query is not
// answered (InterfaceResponder.ts:254-259 answer, :796-800 #currentView).
// matter.js matches the source against every interface of the host and
// answers on the one that contains it; this engine answers on the
// interface the query arrived on (the control message's, socket.go), so
// it checks that interface's prefixes.
func onLink(ip net.IP, nets []*net.IPNet) bool {
	if ip.To4() == nil && ip.IsLinkLocalUnicast() {
		return true
	}
	return slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n.Contains(ip) })
}

// truncatedKey is matter.js's `${transactionId}-${sourceIntf}-${sourceIp}`
// (MdnsServer.ts:524 at 2fc8945be).
func truncatedKey(msg *dns.Msg, ifIndex int, src *net.UDPAddr) string {
	s := ""
	if src != nil {
		s = src.IP.String()
	}
	return strconv.Itoa(int(msg.Id)) + "-" + strconv.Itoa(ifIndex) + "-" + s
}

// prepareLocked is matter.js #prepareMessage (MdnsServer.ts:516-558 at
// 2fc8945be): only queries are handled; a truncated query is held and
// merged with its continuation packets, each part that keeps the TC bit
// set waiting 400–500 ms more (RFC 6762 §7.2) but no longer than
// [truncatedMaxWait] after the first part (:548-550); nil when there is
// nothing to answer yet. Caller holds r.mu.
//
// matter.js bounds the time a query is held; every other dimension of the
// merge an unauthenticated sender controls is bounded here and not there —
// its #prepareMessage spreads the held queries, answers and additionals
// with the new ones, and its #truncatedQueryCache has no size limit
// (MdnsServer.ts:65-68, :529-537 at 2fc8945be); a sender that kept the TC
// bit set grew one query, copied whole on each packet:
//
//   - a held query keeps its distinct questions and only the known answers
//     that suppress a record of the interface, each record once; the
//     additionals, which the answer does not read, are not kept;
//   - [maxTruncatedPackets] packets, or a packet that takes the questions
//     past [maxTruncatedQuestions], complete the query;
//   - past [maxTruncatedQueries] held queries a new truncated query is not
//     held.
//
// At every bound the query is answered at once with what has arrived; no
// question that arrived is dropped, and a known answer that came too late
// only costs a record the querier already had.
func (r *Responder) prepareLocked(msg *dns.Msg, ifIndex int, src *net.UDPAddr) *dns.Msg {
	if msg.Response {
		return nil
	}
	key := truncatedKey(msg, ifIndex, src)
	held, ok := r.answers.truncated[key]
	if !ok && (!msg.Truncated || len(r.answers.truncated) >= maxTruncatedQueries) {
		if len(msg.Question) == 0 {
			return nil
		}
		return msg
	}
	clk := r.clock.Load()
	if !ok {
		held = &truncatedQuery{msg: &dns.Msg{MsgHdr: dns.MsgHdr{Id: msg.Id}}, questions: map[string]bool{}, firstAt: clk.Now()}
		r.answers.truncated[key] = held
	}
	full := held.absorb(msg, r.recordsForLocked(ifIndex, r.addrsOf(ifIndex)).complete)
	if msg.Truncated && !full {
		// Mirrors matter.js MdnsServer.ts:#prepareMessage (:548-557 at
		// 2fc8945be): each part arms the wait again, 400–500 ms, cut to
		// what is left of truncatedMaxWait since the first part.
		wait := truncatedWait + time.Duration(rand.IntN(truncatedWaitJitter))*time.Millisecond //nolint:gosec // G404: a timing jitter, not a secret
		wait = max(0, min(wait, truncatedMaxWait-clock.Since(clk, held.firstAt)))
		if held.timer != nil {
			held.timer.Stop()
		}
		held.gen++
		gen, query := held.gen, held
		held.timer = clk.AfterFunc(wait, func() { r.processTruncated(key, query, gen, ifIndex, src) })
		return nil
	}
	delete(r.answers.truncated, key)
	if held.timer != nil {
		held.timer.Stop()
	}
	if len(held.msg.Question) == 0 {
		return nil
	}
	return held.msg
}

// processTruncated answers a truncated query whose wait ran out
// (#processTruncatedQuery, MdnsServer.ts:496-508 at 2fc8945be); query and
// gen are the held query and the wait the timer was armed for. A timer
// another part re-armed since answers nothing, and neither does one whose
// query completed: a new query of the same querier takes the same key
// (multicast queries carry Id 0) and starts its generations again, so the
// key and the generation alone would let the old timer answer the new
// query from its first part.
func (r *Responder) processTruncated(key string, query *truncatedQuery, gen uint64, ifIndex int, src *net.UDPAddr) {
	r.mu.Lock()
	defer r.unlock()
	t, ok := r.answers.truncated[key]
	if !ok || t != query || t.gen != gen {
		return
	}
	delete(r.answers.truncated, key)
	if len(t.msg.Question) == 0 || r.closed || r.wire == nil || r.services.Len() == 0 {
		return
	}
	t.msg.Truncated = false
	if len(r.recordsForLocked(ifIndex, r.addrsOf(ifIndex)).byService) == 0 {
		return
	}
	r.answerLocked(t.msg, ifIndex, src)
}

// addrsOf reads the addresses of the one interface ifIndex.
func (r *Responder) addrsOf(ifIndex int) func() []net.IP {
	return func() []net.IP { return r.wire.link(ifIndex).addrs }
}

// answerLocked answers a complete query — InterfaceResponder.answer
// (InterfaceResponder.ts:247-269 at 2fc8945be): one packet per service with answers, in
// registration order, 20–120 ms apart. Caller holds r.mu.
func (r *Responder) answerLocked(query *dns.Msg, ifIndex int, src *net.UDPAddr) {
	now := r.clock.Load().Now()
	st := r.linkStateLocked(ifIndex)
	st.usedAt = now
	link := r.recordsForLocked(ifIndex, r.addrsOf(ifIndex))
	// Skip unrelated LAN traffic.
	if !slices.ContainsFunc(query.Question, func(q dns.Question) bool { return link.owned[strings.ToLower(q.Name)] }) {
		return
	}
	if r.observing() {
		r.observeQueryLocked(query, ifIndex, src, link.owned)
	}
	reduced := *query
	reduced.Question = link.relevant(query.Question)
	r.answerNextLocked(&reduced, ifIndex, src, map[string]bool{}, now)
}

// answerNextLocked sends one packet, for the next service with something to
// answer, and plans the one after it 20–120 ms later. Its content is decided
// only now, so it is up to date (#sendAnswer, InterfaceResponder.ts:325-396 at
// 2fc8945be). Caller holds r.mu.
func (r *Responder) answerNextLocked(query *dns.Msg, ifIndex int, src *net.UDPAddr, visited map[string]bool, receivedAt time.Time) {
	if r.closed || r.wire == nil {
		return
	}
	link := r.recordsForLocked(ifIndex, r.addrsOf(ifIndex))
	st := r.linkStateLocked(ifIndex)
	var unicastQuestions []dns.Question
	for _, q := range query.Question {
		if q.Qclass&classCacheFlush != 0 {
			unicastQuestions = append(unicastQuestions, q)
		}
	}
	allUnicast := len(unicastQuestions) == len(query.Question)
	for key := range r.services.Keys() {
		if visited[key] {
			continue
		}
		visited[key] = true
		all := link.byService[key]
		answers, additional := answerSections(query.Question, query.Answer, all)
		if len(answers) == 0 {
			continue
		}

		now := r.clock.Load().Now()
		l := r.linkLocked(ifIndex)
		unicast := allUnicast && src != nil && !slices.ContainsFunc(answers, func(rr dns.RR) bool {
			return st.sinceCachedMulticast(rr, now) > time.Duration(rr.Header().Ttl)*time.Second/4
		}) && r.answers.unicast.allow(ifIndex, src, key, now)
		if !unicast && src != nil && len(unicastQuestions) > 0 {
			// The questions with the bit are answered to their sender as
			// well, whatever becomes of the multicast. matter.js answers by
			// multicast alone here (isUnicast, InterfaceResponder.ts:352-354
			// at 2fc8945be; BD-Matter-MdnsQUAnsweredToSender). One copy a
			// second is enough for a querier that asks for the PTR and then
			// for what it names: the additionals of the first copy are the
			// service's SRV, TXT and addresses.
			direct, directAdditional := answers, additional
			if !allUnicast {
				direct, directAdditional = answerSections(unicastQuestions, query.Answer, all)
			}
			if len(direct) > 0 && r.answers.direct.allow(ifIndex, src, key, now) {
				r.sendLocked(splitResponse(query.Id, sendable(direct, all, true), sendable(directAdditional, all, true)), l, src, nil)
			}
		}
		sentAnswers, sentAdditional := answers, additional
		if !unicast {
			packet := append(slices.Clone(answers), additional...)
			since := func(dns.RR) time.Time { return receivedAt }
			sentAnswers = r.holdBackLocked(ifIndex, st, answers, now, since, true, func(dns.RR) []dns.RR { return additional }, packet)
			sentAdditional = r.holdBackLocked(ifIndex, st, additional, now, since, false, func(dns.RR) []dns.RR { return nil }, packet)
			if len(sentAnswers) == 0 {
				continue
			}
		}
		var dst *net.UDPAddr
		if unicast {
			dst = src
		}
		r.sendLocked(splitResponse(query.Id, sendable(sentAnswers, all, unicast), sendable(sentAdditional, all, unicast)), l, dst, sentAnswers)
		more := false
		for key := range r.services.Keys() {
			more = more || !visited[key]
		}
		if !more {
			return
		}
		// RFC 6762 §6: 20–120 ms between the packets of one answer
		// (packetDelay, InterfaceResponder.ts:920-922).
		delay := 20*time.Millisecond + time.Duration(rand.IntN(100))*time.Millisecond //nolint:gosec // G404: a timing jitter
		r.clock.Load().AfterFunc(delay, func() {
			r.mu.Lock()
			defer r.unlock()
			r.answerNextLocked(query, ifIndex, src, visited, receivedAt)
		})
		return
	}
}

// answerSections are the answers and the additional records one service's
// records all make for questions, without what the querier knows: the records
// that match a question, and the rest of the set except its PTRs, none when
// every question asks for A or AAAA (#sendAnswer, InterfaceResponder.ts:343-349,
// and additionalRecordsFor, :910-916, at 2fc8945be).
func answerSections(questions []dns.Question, known, all []dns.RR) (answers, additional []dns.RR) {
	for _, q := range questions {
		answers = append(answers, queryRecords(q, all)...)
	}
	answers = slices.DeleteFunc(uniqueRecords(answers), func(rr dns.RR) bool { return knownTo(known, rr) })
	if !slices.ContainsFunc(questions, func(q dns.Question) bool { return q.Qtype != dns.TypeA && q.Qtype != dns.TypeAAAA }) {
		return answers, nil
	}
	for _, rr := range all {
		if rr.Header().Rrtype != dns.TypePTR && !slices.Contains(answers, rr) && !knownTo(known, rr) {
			additional = append(additional, rr)
		}
	}
	return answers, additional
}

// queryRecords is matter.js queryRecords (InterfaceResponder.ts:924-932 at
// 2fc8945be): the records whose name matches the question's
// case-insensitively (RFC 6762 §16) and whose type is the question's, or
// any type for ANY.
func queryRecords(q dns.Question, all []dns.RR) []dns.RR {
	var out []dns.RR
	for _, rr := range all {
		hdr := rr.Header()
		if strings.EqualFold(hdr.Name, q.Name) && (q.Qtype == dns.TypeANY || q.Qtype == hdr.Rrtype) {
			out = append(out, rr)
		}
	}
	return out
}

// knownTo reports whether a known answer of the query carries rr (RFC 6762
// §7.1, matter.js InterfaceResponder.ts:334-337, recordKeyOf :1001-1016 at
// 2fc8945be): same type, class (the cache-flush bit is framing), name and
// value, with more than half of rr's TTL left.
func knownTo(known []dns.RR, rr dns.RR) bool {
	hdr := rr.Header()
	for _, k := range known {
		kh := k.Header()
		if kh.Rrtype != hdr.Rrtype || kh.Class&^classCacheFlush != hdr.Class&^classCacheFlush ||
			uint64(kh.Ttl)*2 <= uint64(hdr.Ttl) || !strings.EqualFold(kh.Name, hdr.Name) {
			continue
		}
		a, b := dns.Copy(rr), dns.Copy(k)
		a.Header().Class &^= classCacheFlush
		b.Header().Class &^= classCacheFlush
		if dns.IsDuplicate(a, b) {
			return true
		}
	}
	return false
}

// sendable clears the cache-flush bit wherever it would claim more than the
// response carries (RFC 6762 §10.2 and §6.7): on every record of a unicast
// response, and on a record whose set (name, type, class) is sent
// incompletely, the complete set counted with each record once (matter.js
// InterfaceResponder.ts `sendable`, :934-962 at 2fc8945be).
func sendable(sent, complete []dns.RR, unicast bool) []dns.RR {
	if len(sent) == 0 {
		return nil
	}
	setKey := func(rr dns.RR) string {
		hdr := rr.Header()
		return strconv.Itoa(int(hdr.Rrtype)) + "-" + strconv.Itoa(int(hdr.Class&^classCacheFlush)) + "-" + strings.ToLower(hdr.Name)
	}
	sizes := func(rrs []dns.RR) map[string]int {
		m := map[string]int{}
		for _, rr := range rrs {
			m[setKey(rr)]++
		}
		return m
	}
	sentSizes, completeSizes := sizes(sent), sizes(uniqueRecords(complete))
	out := make([]dns.RR, 0, len(sent))
	for _, rr := range sent {
		if rr.Header().Class&classCacheFlush != 0 && (unicast || sentSizes[setKey(rr)] < completeSizes[setKey(rr)]) {
			rr = dns.Copy(rr)
			rr.Header().Class &^= classCacheFlush
		}
		out = append(out, rr)
	}
	return out
}

// newResponse is an mDNS response header: QR and AA set, no question
// (RFC 6762 §6), the query's transaction id (0 from a conforming querier,
// §18.1, and in an announcement). Names are not compressed, as matter.js
// encodes them.
func newResponse(id uint16) *dns.Msg {
	m := new(dns.Msg)
	m.Id = id
	m.Response = true
	m.Authoritative = true
	return m
}

// splitResponse packs answers and additionals into responses of at most
// [maxMessageSize] bytes, as the answer splitting of matter.js
// MdnsSocket.send does
// (packages/general/src/net/dns-sd/MdnsSocket.ts:175-248 at 2fc8945be):
// answers fill a packet and spill into the next with no additionals; the
// additionals follow the last answers and spill into packets of their own.
// The size is counted uncompressed, as matter.js encodes records one by one.
func splitResponse(id uint16, answers, additional []dns.RR) []*dns.Msg {
	var out []*dns.Msg
	chunk := newResponse(id)
	size := dnsHeaderSize
	flush := func() {
		if len(chunk.Answer) > 0 || len(chunk.Extra) > 0 {
			out = append(out, chunk)
		}
		chunk = newResponse(id)
	}
	for _, rr := range answers {
		n := dns.Len(rr)
		if size+n > maxMessageSize {
			flush()
			size = dnsHeaderSize
		}
		size += n
		chunk.Answer = append(chunk.Answer, rr)
	}
	for _, rr := range additional {
		n := dns.Len(rr)
		if size+n > maxMessageSize {
			flush()
			size = dnsHeaderSize
		}
		size += n
		chunk.Extra = append(chunk.Extra, rr)
	}
	flush()
	return out
}

// sendLocked packs and sends msgs on the interface l: to dst by unicast
// when set, to the mDNS groups otherwise. It notes what the peers may now
// cache (noteSentLocked; answered are the answers to a query, which count
// as the records' last multicast), logs a miss, and reports how far the
// message reached (InterfaceResponder.ts #transmit, #sendFailed and
// #multicastMissed, :695-789 at 2fc8945be). Caller holds r.mu.
func (r *Responder) sendLocked(msgs []*dns.Msg, l link, dst *net.UDPAddr, answered []dns.RR) Reach {
	if len(msgs) == 0 {
		return ReachAll
	}
	now := r.clock.Load().Now()
	rc, first := ReachNone, true
	var errs []error
	for _, m := range msgs {
		pkt, err := m.Pack()
		var one Reach
		switch {
		case err != nil:
			one = ReachFailed
		case dst != nil:
			one, err = r.wire.unicast(pkt, l.index, dst)
		default:
			one, err = r.wire.multicast(pkt, l)
		}
		if err != nil {
			errs = append(errs, err)
		}
		if first {
			rc, first = one, false
		} else {
			rc = rc.combine(one)
		}
	}
	r.noteSentLocked(l.index, msgs, rc, now, dst == nil, answered)
	err := errors.Join(errs...)
	if dst != nil {
		switch rc {
		case ReachFailed:
			r.logger().Debug("mdns.responder.response_not_sent", slog.String("to", dst.String()), slog.Any("err", err))
		case ReachSome:
			r.logger().Debug("mdns.responder.response_part_not_sent", slog.String("to", dst.String()), slog.Any("err", err))
		case ReachNone, ReachAll:
		}
		return rc
	}
	st := r.linkStateLocked(l.index)
	switch rc {
	case ReachAll:
		st.outage = false
	case ReachSome:
		r.multicastMissedLocked(st, l, "mdns.responder.multicast_some_families", err)
	case ReachFailed:
		r.multicastMissedLocked(st, l, "mdns.responder.multicast_not_sent", err)
	case ReachNone:
		// No usable family: nothing was tried, no outage (#transmit, InterfaceResponder.ts:752-754).
	}
	return rc
}

// multicastMissedLocked keeps an interface that does not work from filling the
// log: one Info line per outage, the rest at Debug. st.outage is reset only by
// a multicast on every address family; were a partial one enough, a peer could
// start outage after outage. While closing, and for an interface that is gone,
// a miss is expected and at Debug at once (#multicastMissed,
// InterfaceResponder.ts:714-721 at 2fc8945be). Caller holds r.mu.
func (r *Responder) multicastMissedLocked(st *linkState, l link, msg string, err error) {
	attrs := []any{slog.String("iface", l.name), slog.Any("err", err)}
	if st.outage || r.closing || r.closed || !l.listed {
		r.logger().Debug(msg, attrs...)
		return
	}
	st.outage = true
	r.logger().Info(msg, attrs...)
}
