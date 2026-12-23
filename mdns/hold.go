// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/mdns/InterfaceResponder.ts (matter.js) — pin lifts are followed function by function.

package mdns

import (
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/internal/ordered"
)

// RFC 6762 §6 lets a record go out by multicast once a second on an interface.
// This file keeps to it, as matter.js does
// (packages/protocol/src/mdns/InterfaceResponder.ts at effbe2151, the class
// description :49-84).
//
// Answers and goodbyes count; announcements neither count nor wait, and
// additional records do not count. What comes too early is put off
// (deferLocked) and sent in one message with everything else due by then,
// which has to pass the same check. Two things can make it unnecessary: an
// answer sent since the query, which the querier has heard as well, and the
// end of its service. The A and AAAA records of a name go together or not at
// all (§6.2).

// multicastInterval is that second (MULTICAST_INTERVAL,
// InterfaceResponder.ts:34-35 at effbe2151).
const multicastInterval = time.Second

// deferral is one record the rule held back (InterfaceResponder.ts
// Deferral): the section it was meant for, when its second has passed,
// the earliest time a querier asked for it, and, for an answer, the
// additional records its packet would have carried.
type deferral struct {
	answer     bool
	dueAt      time.Time
	since      time.Time
	additional []string
}

// heldUntil is the time from which rr may go out again (#heldUntil,
// InterfaceResponder.ts:629-632). Caller holds r.mu.
func (st *linkState) heldUntil(rr dns.RR) time.Time {
	p, ok := st.peers.Get(recordIdentity(rr))
	if !ok || p.lastMulticast.IsZero() {
		return time.Time{}
	}
	return p.lastMulticast.Add(multicastInterval)
}

// deliveredSince tells whether an answer with rr has gone out in the meantime;
// a goodbye is no answer (#isDeliveredSince, InterfaceResponder.ts:634-638).
func (st *linkState) deliveredSince(rr dns.RR, since time.Time) bool {
	p, ok := st.peers.Get(recordIdentity(rr))
	return ok && !p.lastIsGoodbye && !p.lastMulticast.IsZero() && !p.lastMulticast.Before(since)
}

// sinceCachedMulticast is the age of rr in the peers' caches, by the last
// answer it was in; the longest duration if it has expired there
// (#sinceCachedMulticast, InterfaceResponder.ts:640-652).
func (st *linkState) sinceCachedMulticast(rr dns.RR, now time.Time) time.Duration {
	p, ok := st.peers.Get(recordIdentity(rr))
	if !ok || p.lastMulticast.IsZero() || p.lastIsGoodbye || !p.until.After(now) {
		return time.Duration(1<<63 - 1)
	}
	return now.Sub(p.lastMulticast)
}

// addressSetsOf splits the A and AAAA records of rrs into sets by name, for
// heldUntil to judge as one (addressSetsOf, InterfaceResponder.ts:898-908).
func addressSetsOf(rrs []dns.RR) [][]dns.RR {
	var sets ordered.Map[string, []dns.RR]
	for _, rr := range rrs {
		if t := rr.Header().Rrtype; t != dns.TypeA && t != dns.TypeAAAA {
			continue
		}
		name := strings.ToLower(rr.Header().Name)
		set, _ := sets.Get(name)
		sets.Set(name, append(set, rr))
	}
	return slices.Collect(sets.Values())
}

// holdBackLocked returns the part of rrs that may go out now and defers the
// rest (#holdBack, InterfaceResponder.ts:400-443). A name's A and AAAA records
// are judged together over the whole packet. A record is dropped, not
// deferred, if the querier has got it by another answer since sinceOf. Caller
// holds r.mu.
func (r *Responder) holdBackLocked(ifIndex int, st *linkState, rrs []dns.RR, now time.Time, sinceOf func(dns.RR) time.Time,
	answer bool, additionalOf func(dns.RR) []dns.RR, packet []dns.RR,
) []dns.RR {
	held := map[dns.RR]time.Time{}
	for _, rr := range rrs {
		if until := st.heldUntil(rr); now.Before(until) {
			held[rr] = until
		}
	}
	for _, set := range addressSetsOf(packet) {
		var until time.Time
		for _, rr := range set {
			if u := st.heldUntil(rr); u.After(until) {
				until = u
			}
		}
		if !now.Before(until) {
			continue
		}
		for _, rr := range set {
			for _, x := range rrs {
				if x == rr {
					held[rr] = until
				}
			}
		}
	}
	out := make([]dns.RR, 0, len(rrs))
	for _, rr := range rrs {
		until, ok := held[rr]
		if !ok {
			out = append(out, rr)
			continue
		}
		since := sinceOf(rr)
		if !st.deliveredSince(rr, since) {
			r.deferLocked(ifIndex, st, rr, answer, since, additionalOf(rr), until)
		}
	}
	return out
}

// deferLocked is #defer (InterfaceResponder.ts:654-681). Caller holds r.mu.
func (r *Responder) deferLocked(ifIndex int, st *linkState, rr dns.RR, answer bool, since time.Time, additional []dns.RR, dueAt time.Time) {
	key := recordIdentity(rr)
	d, ok := st.deferred.Get(key)
	if !ok {
		d = &deferral{answer: answer, dueAt: dueAt, since: since}
		st.deferred.Set(key, d)
	} else {
		d.answer = d.answer || answer
		if dueAt.After(d.dueAt) {
			d.dueAt = dueAt
		}
		if since.Before(d.since) {
			d.since = since
		}
	}
	for _, a := range additional {
		if k := recordIdentity(a); !slices.Contains(d.additional, k) {
			d.additional = append(d.additional, k)
		}
	}
	r.scheduleDeferredLocked(ifIndex, st)
}

// scheduleDeferredLocked is #scheduleDeferred (InterfaceResponder.ts:683-692): the timer of the
// earliest due deferral. Caller holds r.mu.
func (r *Responder) scheduleDeferredLocked(ifIndex int, st *linkState) {
	if st.deferredTimer != nil {
		st.deferredTimer.Stop()
		st.deferredTimer = nil
	}
	st.deferredGen++
	if st.deferred.Len() == 0 {
		return
	}
	var due time.Time
	for d := range st.deferred.Values() {
		if due.IsZero() || d.dueAt.Before(due) {
			due = d.dueAt
		}
	}
	gen := st.deferredGen
	wait := max(due.Sub(r.clock.Load().Now()), 0)
	st.deferredTimer = r.clock.Load().AfterFunc(wait, func() {
		r.mu.Lock()
		defer r.unlock()
		if r.closed || r.wire == nil || r.linkStates[ifIndex] != st || st.deferredGen != gen {
			return
		}
		st.deferredTimer = nil
		r.sendDeferredLocked(ifIndex, st)
	})
}

// stopDeferred drops the interface's deferred records (close).
func (st *linkState) stopDeferred() {
	if st.deferredTimer != nil {
		st.deferredTimer.Stop()
		st.deferredTimer = nil
	}
	st.deferredGen++
	st.deferred.Clear()
}

// sendDeferredLocked is the deferral timer's function. Time has passed, so
// everything is asked again: whether the record is published, answered or held
// ([Responder.holdBackLocked]). What is left goes out in one message
// (#sendDeferred, InterfaceResponder.ts:549-627). Caller holds r.mu.
func (r *Responder) sendDeferredLocked(ifIndex int, st *linkState) {
	now := r.clock.Load().Now()
	lr := r.recordsForLocked(ifIndex, r.addrsOf(ifIndex))
	l := r.linkLocked(ifIndex)
	deferrals := st.deferred.Clone()
	st.deferred.Clear()

	var answers, additional []dns.RR
	sinceOf := map[dns.RR]time.Time{}
	additionalOf := map[dns.RR][]dns.RR{}
	for key, d := range deferrals.All() {
		rr, ok := lr.byKey[key]
		if !ok {
			continue
		}
		sinceOf[rr] = d.since
		if !d.answer {
			additional = append(additional, rr)
			continue
		}
		answers = append(answers, rr)
		var add []dns.RR
		for _, k := range d.additional {
			if a, ok := lr.byKey[k]; ok {
				add = append(add, a)
			}
		}
		additionalOf[rr] = add
	}
	timeOf := func(rr dns.RR) time.Time {
		if s, ok := sinceOf[rr]; ok {
			return s
		}
		return now
	}
	var packet []dns.RR
	packet = append(packet, answers...)
	packet = append(packet, additional...)
	for _, rr := range answers {
		packet = append(packet, additionalOf[rr]...)
	}
	packet = uniqueRecords(packet)
	sentAnswers := r.holdBackLocked(ifIndex, st, answers, now, timeOf, true, func(rr dns.RR) []dns.RR { return additionalOf[rr] }, packet)
	answerKeys := map[string]bool{}
	for _, rr := range sentAnswers {
		answerKeys[recordIdentity(rr)] = true
	}
	for _, rr := range sentAnswers {
		for _, a := range additionalOf[rr] {
			if _, ok := sinceOf[a]; !ok {
				sinceOf[a] = timeOf(rr)
			}
			additional = append(additional, a)
		}
	}
	var candidates []dns.RR
	for _, rr := range uniqueRecords(additional) {
		if !answerKeys[recordIdentity(rr)] {
			candidates = append(candidates, rr)
		}
	}
	sentAdditional := r.holdBackLocked(ifIndex, st, candidates, now, timeOf, false, func(dns.RR) []dns.RR { return nil },
		uniqueRecords(append(append([]dns.RR{}, sentAnswers...), additional...)))
	r.scheduleDeferredLocked(ifIndex, st)
	if len(sentAnswers) == 0 && len(sentAdditional) == 0 {
		return
	}
	complete := lr.complete
	section := sentAnswers
	var extra []dns.RR
	if len(sentAnswers) > 0 {
		extra = sendable(sentAdditional, complete, false)
	} else {
		section = sentAdditional
	}
	r.sendLocked(splitResponse(0, sendable(section, complete, false), extra), l, nil, section)
}
