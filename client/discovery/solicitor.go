// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/DnssdSolicitor.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

// DefaultRetries is the solicitor's schedule: 1 s, doubling, jitter up to
// 20 %, at most one hour. Mirrors matter.js effbe2151
// packages/general/src/net/dns-sd/DnssdSolicitor.ts:95-100
// (DnssdSolicitor.DefaultRetries).
var DefaultRetries = fabricclock.RetrySchedule{
	InitialInterval: time.Second,
	JitterFactor:    0.2,
	BackoffFactor:   2,
	MaximumInterval: time.Hour,
}

// Solicitation asks for record types of one name, matter.js
// DnssdSolicitor.Solicitation.
type Solicitation struct {
	// Name is the name to query.
	Name *Name
	// RecordTypes are the record types to ask for.
	RecordTypes []mdns.DNSType
	// AssociatedNames, when set, returns further names whose records go
	// into the query as known answers. It is read when the query is built,
	// so it may change between retries. It runs without the cache's lock
	// under the rule for callbacks ([Names]).
	AssociatedNames func() []*Name
}

// Discovery is a [Solicitation] repeated on a retry schedule, matter.js
// DnssdSolicitor.Discovery.
type Discovery struct {
	Solicitation
	// Retries overrides fields of [DefaultRetries] for this discovery; a
	// zero field keeps the default's.
	Retries fabricclock.RetrySchedule
}

// associated is a solicitation's further names: the caller's function,
// which runs without the cache's lock, or the package's own, which runs
// with it.
type associated struct {
	caller func() []*Name
	own    func() []*Name
}

type solicitation struct {
	name       *Name
	types      []mdns.DNSType
	associated *associated
}

type pendingSolicitation struct {
	name       *Name
	types      []mdns.DNSType
	associated []*associated
}

type activeDiscovery struct {
	waiting  map[*discoveryHandle]struct{}
	timer    *timer
	finished chan struct{}
}

// discoveryHandle identifies one caller of a discovery. It is not
// zero-sized: pointers to zero-sized values may compare equal.
type discoveryHandle struct{ _ byte }

// Solicitor sends the queries of a [Names] cache, matter.js
// QueryMulticaster (packages/general/src/net/dns-sd/DnssdSolicitor.ts):
// solicitations made in one turn ([Names.turn]) go out as one packet, and repeated
// discovery of one name runs one schedule however many callers want it.
type Solicitor struct {
	names *Names

	toSolicit   *omap[*Name, *pendingSolicitation]
	discovering map[*Name]*activeDiscovery
	// scheduled is set while the query for toSolicit is due.
	scheduled bool
}

func newSolicitor(n *Names) *Solicitor {
	return &Solicitor{
		names:       n,
		toSolicit:   newOmap[*Name, *pendingSolicitation](),
		discovering: make(map[*Name]*activeDiscovery),
	}
}

// Solicitor returns the cache's shared solicitor.
func (n *Names) Solicitor() *Solicitor { return n.solicitor }

// Solicit sends one query for the solicitation, coalesced with the other
// solicitations of the same turn; none on a closed cache. Mirrors matter.js
// effbe2151 DnssdSolicitor.ts:132-153.
func (s *Solicitor) Solicit(sol Solicitation) {
	so := solicitationOf(sol)
	s.names.turn(func() { s.solicit(so) })
}

// Discover queries for the discovery's name now and again on its retry
// schedule until ctx ends or the schedule runs out. While one discovery of
// a name runs, a second one for the same name joins it rather than
// querying twice, and the first caller's fields drive both. It returns nil
// when ctx ends or the schedule runs out, [ErrClosed] when the cache
// closes. Mirrors matter.js effbe2151 DnssdSolicitor.ts:155-206.
func (s *Solicitor) Discover(ctx context.Context, d Discovery) error {
	var cancel func()
	var finished chan struct{}
	so := solicitationOf(d.Solicitation)
	if !s.names.turn(func() { cancel, finished = s.discover(so, d.Retries) }) {
		return ErrClosed
	}
	select {
	case <-ctx.Done():
	case <-finished:
	case <-s.names.done:
		return ErrClosed
	}
	if !s.names.turn(cancel) {
		return ErrClosed
	}
	return nil
}

func solicitationOf(sol Solicitation) *solicitation {
	so := &solicitation{name: sol.Name, types: slices.Clone(sol.RecordTypes)}
	if sol.AssociatedNames != nil {
		so.associated = &associated{caller: sol.AssociatedNames}
	}
	return so
}

// The functions below run in a turn: the caller holds [Names]'s mu.

func (s *Solicitor) solicit(so *solicitation) {
	p, ok := s.toSolicit.get(so.name)
	if !ok {
		p = &pendingSolicitation{name: so.name}
		s.toSolicit.set(so.name, p)
	}
	for _, t := range so.types {
		if !slices.Contains(p.types, t) {
			p.types = append(p.types, t)
		}
	}
	if so.associated != nil && !slices.Contains(p.associated, so.associated) {
		p.associated = append(p.associated, so.associated)
	}
	if !s.scheduled {
		s.scheduled = true
		s.names.followUps = append(s.names.followUps, followUp{})
	}
}

// discover registers one caller of a discovery and returns the function
// that ends its participation, and the channel closed when the shared
// discovery finishes. Mirrors matter.js effbe2151 DnssdSolicitor.ts:155-180.
func (s *Solicitor) discover(so *solicitation, retries fabricclock.RetrySchedule) (cancel func(), finished chan struct{}) {
	h := &discoveryHandle{}
	active, ok := s.discovering[so.name]
	if ok {
		active.waiting[h] = struct{}{}
	} else {
		active = &activeDiscovery{waiting: map[*discoveryHandle]struct{}{h: {}}, finished: make(chan struct{})}
		s.discovering[so.name] = active
		s.run(so, retries, active)
	}
	return func() {
		delete(active.waiting, h)
		if len(active.waiting) == 0 {
			s.abort(active)
			if s.discovering[so.name] == active {
				delete(s.discovering, so.name)
			}
		}
	}, active.finished
}

// run sends the first query at once — RFC 6762 §5.2's 20–120 ms initial
// delay is skipped, as matter.js skips it (:189-193) — and the rest on the
// schedule. Mirrors matter.js effbe2151 DnssdSolicitor.ts:182-206.
func (s *Solicitor) run(so *solicitation, retries fabricclock.RetrySchedule, active *activeDiscovery) {
	schedule := retries.WithDefaults(DefaultRetries).Intervals(s.names.jitter)
	s.solicit(so)
	var step func()
	step = func() {
		interval, ok := schedule.Next()
		if !ok {
			s.finish(active)
			return
		}
		active.timer = s.names.after(interval, func() {
			s.solicit(so)
			step()
		})
	}
	step()
}

// abort ends a discovery; one that has ended stays so.
func (s *Solicitor) abort(active *activeDiscovery) {
	if active.timer != nil {
		active.timer.stop()
	}
	s.finish(active)
}

func (s *Solicitor) finish(active *activeDiscovery) {
	select {
	case <-active.finished:
	default:
		close(active.finished)
	}
}

// emit puts the pending solicitations in the outbox as one query. Mirrors
// matter.js effbe2151 DnssdSolicitor.ts:213-268.
func (s *Solicitor) emit() {
	s.scheduled = false
	entries := s.toSolicit.values()
	s.toSolicit.clear()
	if slices.ContainsFunc(entries, func(e *pendingSolicitation) bool { return len(e.types) > 0 }) {
		s.names.outbox.Add(func() { s.query(entries) })
	}
}

// query sends one query for entries, whose known answers are the solicited
// and associated names' records. It runs without the lock.
func (s *Solicitor) query(entries []*pendingSolicitation) {
	var questions []mdns.DNSQuestion
	further := make(map[*associated][]*Name)
	for _, e := range entries {
		for _, t := range e.types {
			questions = append(questions, mdns.DNSQuestion{Name: e.name.qname, Type: t})
		}
		for _, a := range e.associated {
			if a.caller != nil {
				further[a] = a.caller()
			}
		}
	}
	answers, open := s.knownAnswers(entries, further)
	if !open {
		return
	}
	// A query too large for one message is split as matter.js's
	// MdnsSocket.send splits it (mdns.PackDNSQueries), and every message
	// is sent, also after one failed: the first failure is the Warn, a
	// later one is logged at Debug (MdnsSocket.ts:125, :400-413 at
	// effbe2151).
	msgs, err := mdns.PackDNSQueries(questions, answers)
	if err == nil && s.names.conn != nil {
		for _, msg := range msgs {
			sendErr := s.names.conn.Send(msg)
			switch {
			case sendErr == nil:
			case err == nil:
				err = sendErr
			default:
				s.names.logger.Debug("matter.discovery.solicit", slog.Any("err", sendErr))
			}
		}
	}
	if err != nil {
		s.names.logger.Warn("matter.discovery.solicit", slog.Any("err", err))
	}
}

// knownAnswers are the known answers of entries, further the names the
// callers' functions gave; false on a closed cache.
func (s *Solicitor) knownAnswers(entries []*pendingSolicitation, further map[*associated][]*Name) ([]mdns.DNSRecord, bool) {
	if !s.names.open() {
		return nil, false
	}
	defer s.names.mu.Unlock()
	var answers []mdns.DNSRecord
	now := s.names.clock.Now()
	for _, e := range entries {
		answers = append(answers, knownAnswersOf(e.name, now)...)
		for _, a := range e.associated {
			names := further[a]
			if a.own != nil {
				names = a.own()
			}
			for _, nm := range names {
				answers = append(answers, knownAnswersOf(nm, now)...)
			}
		}
	}
	return answers, true
}

// knownAnswersOf gives a name's records as known answers: each with its
// remaining TTL, rounded up to a whole second so a remaining TTL under one
// second is not sent as zero (a goodbye), and a record past half its TTL
// left out so the responder refreshes it before it expires (RFC 6762
// §7.1); without the cache-flush bit, which means nothing outside a
// response (RFC 6762 §18.12). Mirrors matter.js
// packages/general/src/net/dns-sd/DnssdSolicitor.ts:271-292 at effbe2151
// (knownAnswersOf).
func knownAnswersOf(nm *Name, now time.Time) []mdns.DNSRecord {
	out := make([]mdns.DNSRecord, 0, nm.records.len())
	for _, r := range nm.records.values() {
		remaining := r.InstalledAt.Add(r.TTL).Sub(now)
		if remaining*2 < r.TTL {
			continue
		}
		d := r.dnsRecord()
		d.TTL = uint32(min((remaining+time.Second-1)/time.Second, math.MaxUint32)) //nolint:gosec // clamped to the uint32 range
		d.CacheFlush = false
		out = append(out, d)
	}
	return out
}

// close aborts every discovery. Mirrors matter.js effbe2151
// DnssdSolicitor.ts:208-211.
func (s *Solicitor) close() {
	for name, active := range s.discovering {
		s.abort(active)
		delete(s.discovering, name)
	}
	s.toSolicit.clear()
}
