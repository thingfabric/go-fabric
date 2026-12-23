// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/mdns/InterfaceResponder.ts (matter.js) — pin lifts are followed function by function.

package mdns

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// The publication path: what peers on an interface may cache, and the one
// message that announces services and says goodbye to the records that
// left. It mirrors matter.js packages/protocol/src/mdns/
// InterfaceResponder.ts at effbe2151:
//
//   - every record sent on an interface is noted with the time its TTL ends,
//     as far as the message reached (#transmit,
//     InterfaceResponder.ts:723-789);
//   - a goodbye (TTL 0) goes only to a noted record that no published service
//     holds any more, so a host address or a shared pointer another service
//     still publishes is never withdrawn (#goodbyesFor,
//     InterfaceResponder.ts:492-510); its cache-flush bit is set only for a
//     unique type whose set the current records leave empty (RFC 6762 §10.2);
//   - goodbyes and announcements share one message, goodbyes first. It also
//     announces, asked or not, each service with a new unique record in the
//     place of a withdrawn one, or the flush would leave peers without it
//     (#sendPublication, InterfaceResponder.ts:445-490; publish,
//     InterfaceResponder.ts:271-302);
//   - goodbyes some address family did not get are repeated after 1 s, 2 s, 4
//     s … up to a minute between them, as long as a peer may have the record
//     (#retryGoodbyes and #settleGoodbyes, InterfaceResponder.ts:512-547;
//     GOODBYE_RETRY_MAXIMUM_INTERVAL, InterfaceResponder.ts:46-47).

const (
	// goodbyeRetryFirst is the first wait before a goodbye that did not
	// leave is sent again: matter.js doubles MULTICAST_INTERVAL / 2
	// (InterfaceResponder.ts:34-35, :523-526 at effbe2151).
	goodbyeRetryFirst = time.Second
	// goodbyeRetryMax is the longest wait between two attempts,
	// GOODBYE_RETRY_MAXIMUM_INTERVAL (InterfaceResponder.ts:46-47 at
	// effbe2151).
	goodbyeRetryMax = time.Minute
)

// Reach is how far a send reached — the combined result of matter.js's
// MdnsSocket.send (packages/general/src/net/dns-sd/MdnsSocket.ts:121-147 at
// effbe2151).
type Reach string

// The reaches.
const (
	// ReachNone — no address family was usable — the interface has no
	// address of a family a socket is bound for; nothing was tried.
	ReachNone Reach = "none"
	// ReachFailed — every family it was tried on refused it, or it could
	// not be encoded (matter.js's rejected send).
	ReachFailed Reach = "failed"
	// ReachSome — it left on some of the interface's address families.
	ReachSome Reach = "some"
	// ReachAll — it left on every address family it was sent on.
	ReachAll Reach = "all"
)

// reachOf is the reach of a send tried on tried families, ok of which
// took it.
func reachOf(tried, ok int) Reach {
	switch {
	case tried == 0:
		return ReachNone
	case ok == 0:
		return ReachFailed
	case ok < tried:
		return ReachSome
	default:
		return ReachAll
	}
}

// combine sums the datagrams of a message up in one reach. If only some
// arrived somewhere, or only on some families, the message reached some, and
// each of its records is taken to have arrived (InterfaceResponder.ts:734-737
// at effbe2151); failed and none together are failed, a message no peer got.
func (a Reach) combine(b Reach) Reach {
	switch {
	case a == b:
		return a
	case a.left() || b.left():
		return ReachSome
	default:
		return ReachFailed
	}
}

// left reports whether the message left on an address family.
func (a Reach) left() bool { return a == ReachSome || a == ReachAll }

// peerEntry is one record peers on an interface may cache.
type peerEntry struct {
	rr dns.RR
	// until is when the record's TTL ends in the peers' caches.
	until time.Time
	// lastMulticast is when a multicast last carried the record as an
	// answer to a query or as its goodbye, zero when none did;
	// lastIsGoodbye says it was the goodbye (InterfaceResponder.ts
	// PeerCacheEntry lastMulticastAt, lastMulticastIsGoodbye at effbe2151).
	lastMulticast time.Time
	lastIsGoodbye bool
}

// linkState is the responder's memory of one interface — matter.js's
// InterfaceResponder state that outlives a record rebuild: what peers may
// cache there, and the goodbye retry.
type linkState struct {
	// peers is by recordIdentity, in the order the records were first noted.
	peers ordered.Map[string, peerEntry]
	// retry is the pending goodbye retry, nil while none is needed.
	retry *goodbyeRetry
	// deferred are the records the one-second rule held back, by
	// recordIdentity, in the order they were first deferred (hold.go);
	// deferredTimer sends them when the earliest is due, deferredGen tells
	// a fired timer from the current one.
	deferred      ordered.Map[string, *deferral]
	deferredTimer clock.Timer
	deferredGen   uint64
	// usedAt is when the interface last answered or published: its state
	// goes only after recordCacheLifetime unused (InterfaceResponder.ts
	// #usedAt, :100, :142-160 at effbe2151).
	usedAt time.Time
	// outage is multicastMissedLocked's: true between the first multicast that
	// did not get everywhere and the next that did (#isMulticastOutage,
	// InterfaceResponder.ts:105-106).
	outage bool
	// published are the addresses the interface's last publication went
	// out with, kept while an observer listens: an interface change is
	// told to the observers as a gain or a loss against them.
	published []string
}

// goodbyeRetry is one interface's retry schedule (InterfaceResponder.ts
// #goodbyeRetry, :99 at effbe2151).
type goodbyeRetry struct {
	timer    clock.Timer
	interval time.Duration
	// waiting is true from arming until the timer fired.
	waiting bool
}

// linkStateLocked returns ifIndex's state, creating it. Caller holds r.mu.
func (r *Responder) linkStateLocked(ifIndex int) *linkState {
	st, ok := r.linkStates[ifIndex]
	if !ok {
		st = &linkState{usedAt: r.clock.Load().Now()}
		r.linkStates[ifIndex] = st
	}
	return st
}

// noteSentLocked updates what the peers have in their caches after a message,
// by how far it got (rc). A record is then cached for its TTL. A goodbye
// deletes it only if all families had it; after a partial one it is still
// there and has to be withdrawn again. A message that got nowhere changes
// nothing. answered are the records sent in answer to a query: these and
// goodbyes start the one-second rule's clock (hold.go), other records do not
// (#transmit, InterfaceResponder.ts:700-789 at effbe2151). Caller holds r.mu.
func (r *Responder) noteSentLocked(ifIndex int, msgs []*dns.Msg, rc Reach, now time.Time, multicast bool, answered []dns.RR) {
	if !rc.left() {
		return
	}
	answeredKeys := make(map[string]bool, len(answered))
	for _, rr := range answered {
		answeredKeys[recordIdentity(rr)] = true
	}
	st := r.linkStateLocked(ifIndex)
	for _, m := range msgs {
		for _, section := range [][]dns.RR{m.Answer, m.Extra} {
			for _, rr := range section {
				key := recordIdentity(rr)
				ttl := rr.Header().Ttl
				p, ok := st.peers.Get(key)
				if ttl == 0 && rc == ReachSome {
					if ok {
						p.lastMulticast, p.lastIsGoodbye = now, true
						st.peers.Set(key, p)
					}
					continue
				}
				p.rr, p.until = rr, now.Add(time.Duration(ttl)*time.Second)
				if multicast && (ttl == 0 || answeredKeys[key]) {
					p.lastMulticast, p.lastIsGoodbye = now, ttl == 0
				}
				st.peers.Set(key, p)
			}
		}
	}
}

// goodbyesLocked compares the peers' caches on the interface with lr and makes
// a goodbye of every record too many. One with the cache-flush bit would drop
// the whole set, so it has the bit only if lr has nothing of a unique type
// (#goodbyesFor, InterfaceResponder.ts:497-510 at effbe2151). Caller holds
// r.mu.
func (r *Responder) goodbyesLocked(st *linkState, lr *linkRecords, now time.Time) []dns.RR {
	var out []dns.RR
	for key, p := range st.peers.All() {
		if !p.until.After(now) || lr.byKey[key] != nil {
			continue
		}
		g := dns.Copy(p.rr)
		g.Header().Ttl = 0
		g.Header().Class &^= classCacheFlush
		if isUniqueType(g.Header().Rrtype) && !lr.setKeys[setKeyOf(g)] {
			g.Header().Class |= classCacheFlush
		}
		out = append(out, g)
	}
	return out
}

// publishLocked is behind every announcement and every goodbye. all or
// services says what the caller wants announced; a service whose record set a
// goodbye clears is added, or it would be missing until the next query. An
// interface no longer listed gets goodbyes alone. What did not arrive
// everywhere is left to the goodbye retry (InterfaceResponder.publish and
// #sendPublication, InterfaceResponder.ts:271-302, :445-490 at effbe2151).
// Caller holds r.mu.
func (r *Responder) publishLocked(l link, services map[string]bool, all bool) {
	if r.wire == nil {
		return
	}
	now := r.clock.Load().Now()
	lr := r.recordsForLocked(l.index, l.addrsFunc())
	st := r.linkStateLocked(l.index)
	st.usedAt = now
	goodbye := r.goodbyesLocked(st, lr, now)

	replaced := map[string]bool{}
	if l.listed {
		for _, g := range goodbye {
			if isUniqueType(g.Header().Rrtype) && lr.setKeys[setKeyOf(g)] {
				replaced[setKeyOf(g)] = true
			}
		}
	}
	var complete []dns.RR
	if !r.closed {
		for key := range r.services.Keys() {
			rrs := lr.byService[key]
			if all || services[key] || anyReplaces(rrs, replaced) {
				complete = append(complete, rrs...)
			}
		}
	}
	announced := uniqueRecords(complete)
	if len(goodbye) == 0 && len(announced) == 0 {
		r.stopGoodbyeRetryLocked(st)
		return
	}
	// RFC 6762 §8.3: every record in the answer section. Goodbyes first,
	// so a resolver that applies the TXT records of a packet in order ends
	// on the new one (InterfaceResponder.ts:478-483 at effbe2151).
	answers := make([]dns.RR, 0, len(goodbye)+len(announced))
	answers = append(answers, goodbye...)
	answers = append(answers, sendable(announced, complete, false)...)
	rc := r.sendLocked(splitResponse(0, answers, nil), l, nil, nil)
	if r.observing() {
		st.published = ipStrings(l.addrs)
		r.observePublishLocked(l, services, all, len(goodbye) > 0, len(announced) > 0, rc)
	}
	r.settleGoodbyesLocked(l, st)
}

// settleGoodbyesLocked retries the goodbyes peers may still need on the
// interface, or ends the retry when none remain (InterfaceResponder.ts
// #settleGoodbyes, :534-542 at effbe2151). Caller holds r.mu.
func (r *Responder) settleGoodbyesLocked(l link, st *linkState) {
	if len(r.goodbyesLocked(st, r.recordsForLocked(l.index, l.addrsFunc()), r.clock.Load().Now())) > 0 {
		r.retryGoodbyesLocked(l.index, st)
		return
	}
	r.stopGoodbyeRetryLocked(st)
}

// retryGoodbyesLocked arms the next goodbye retry unless one waits: first
// a second, then twice the last interval up to a minute; a retry sends
// only the goodbyes and the services that replace them
// (InterfaceResponder.ts #retryGoodbyes, :512-532 at effbe2151). Caller
// holds r.mu.
func (r *Responder) retryGoodbyesLocked(ifIndex int, st *linkState) {
	if r.closed || (st.retry != nil && st.retry.waiting) {
		return
	}
	interval := goodbyeRetryFirst
	if st.retry != nil {
		interval = min(st.retry.interval*2, goodbyeRetryMax)
	}
	retry := &goodbyeRetry{interval: interval, waiting: true}
	st.retry = retry
	retry.timer = r.clock.Load().AfterFunc(interval, func() {
		r.mu.Lock()
		defer r.unlock()
		if r.closed || st.retry != retry {
			return
		}
		retry.waiting = false
		r.publishLocked(r.wire.link(ifIndex), nil, false)
	})
}

// stopGoodbyeRetryLocked ends the interface's retry and its doubling. Caller
// holds r.mu.
func (r *Responder) stopGoodbyeRetryLocked(st *linkState) {
	if st.retry != nil && st.retry.timer != nil {
		st.retry.timer.Stop()
	}
	st.retry = nil
}

// publishEverywhereLocked publishes on every listed interface and on every
// interface peers may still cache records on — matter.js's withdrawal,
// which publishes nothing but the goodbyes on each responder
// (MdnsServer.ts #withdraw, :172-185 at effbe2151). Caller holds r.mu.
func (r *Responder) publishEverywhereLocked(services map[string]bool, all bool) {
	if r.wire == nil {
		return
	}
	for _, l := range r.knownLinksLocked(r.listLocked()) {
		r.publishLocked(l, services, all)
	}
	r.pruneLinkStatesLocked()
}

// listLocked lists the interfaces once and prunes the interface states,
// as matter.js prunes its responders on every interface listing
// (MdnsServer.ts #listInterfaces and #currentResponders, :412-428 at
// effbe2151), so a record whose TTL ended without a goodbye leaves the
// cache on a long-running node. Caller holds r.mu.
func (r *Responder) listLocked() []link {
	ls := r.wire.links()
	for i := range ls {
		ls[i].listed = true
	}
	r.pruneLinkStatesLocked()
	return ls
}

// knownLinksLocked is the listed interfaces ls and those with state the
// listing misses, in index order. Caller holds r.mu.
func (r *Responder) knownLinksLocked(ls []link) []link {
	seen := map[int]bool{}
	out := make([]link, 0, len(ls)+len(r.linkStates))
	for _, l := range ls {
		if !seen[l.index] {
			seen[l.index] = true
			out = append(out, l)
		}
	}
	for i := range r.linkStates {
		if !seen[i] {
			seen[i] = true
			l := r.wire.link(i)
			l.listed = false
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b link) int { return cmp.Compare(a.index, b.index) })
	return out
}

// pruneLinkStatesLocked bounds the memory for interfaces that come and go. A
// record is needed while a peer may have it or the one-second rule asks for
// it, an interface while it has a record or work left, and for
// recordCacheLifetime after its last use (InterfaceResponder.prune,
// InterfaceResponder.ts:142-160 at effbe2151). Caller holds r.mu.
func (r *Responder) pruneLinkStatesLocked() {
	now := r.clock.Load().Now()
	for i, st := range r.linkStates {
		for key, p := range st.peers.All() {
			if !p.until.After(now) && (p.lastMulticast.IsZero() || now.Sub(p.lastMulticast) >= multicastInterval) {
				st.peers.Delete(key)
			}
		}
		if st.peers.Len() == 0 && st.deferred.Len() == 0 && (st.retry == nil || !st.retry.waiting) &&
			now.Sub(st.usedAt) > recordCacheLifetime {
			r.stopGoodbyeRetryLocked(st)
			delete(r.linkStates, i)
		}
	}
}

// stopAllGoodbyeRetriesLocked ends every interface's retry (close).
// Caller holds r.mu.
func (r *Responder) stopAllGoodbyeRetriesLocked() {
	for _, st := range r.linkStates {
		r.stopGoodbyeRetryLocked(st)
		st.stopDeferred()
	}
}

// isUniqueType reports a record type whose set the cache-flush bit may
// claim: SRV, TXT, A and AAAA (matter.js DnsRecordType.isUnique, used at
// InterfaceResponder.ts:456, :506 at effbe2151).
func isUniqueType(t uint16) bool {
	switch t {
	case dns.TypeSRV, dns.TypeTXT, dns.TypeA, dns.TypeAAAA:
		return true
	}
	return false
}

// setKeyOf identifies the record set rr belongs to: name, type and class,
// the scope of the cache-flush bit (InterfaceResponder.ts setKeyOf,
// :964-967 at effbe2151).
func setKeyOf(rr dns.RR) string {
	hdr := rr.Header()
	return strconv.Itoa(int(hdr.Rrtype)) + "-" + strconv.Itoa(int(hdr.Class&^classCacheFlush)) + "-" + strings.ToLower(hdr.Name)
}

// recordIdentity is the key under which a record is remembered, so that its
// goodbye or a known answer is matched to it (RFC 6762 §10.1). TTL and
// cache-flush bit are not in it, and letter case makes no difference in names
// (recordKeyOf, InterfaceResponder.ts:991-1027 at effbe2151).
func recordIdentity(rr dns.RR) string {
	c := dns.Copy(rr)
	hdr := c.Header()
	hdr.Ttl = 0
	hdr.Class &^= classCacheFlush
	hdr.Name = strings.ToLower(hdr.Name)
	switch v := c.(type) {
	case *dns.PTR:
		v.Ptr = strings.ToLower(v.Ptr)
	case *dns.SRV:
		v.Target = strings.ToLower(v.Target)
	}
	return c.String()
}

// uniqueRecords drops repetitions and keeps the order
// (InterfaceResponder.ts:979-989 at effbe2151).
func uniqueRecords(rrs []dns.RR) []dns.RR {
	seen := map[string]bool{}
	out := make([]dns.RR, 0, len(rrs))
	for _, rr := range rrs {
		key := recordIdentity(rr)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, rr)
	}
	return out
}

// anyReplaces reports whether one of rrs belongs to a replaced set.
func anyReplaces(rrs []dns.RR, replaced map[string]bool) bool {
	if len(replaced) == 0 {
		return false
	}
	for _, rr := range rrs {
		if replaced[setKeyOf(rr)] {
			return true
		}
	}
	return false
}
