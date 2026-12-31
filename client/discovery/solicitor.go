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
// 20 %, at most one hour. Mirrors matter.js 2fc8945be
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

// discovery is the one schedule a name is asked for on, shared by its callers.
type discovery struct {
	s         *Solicitor
	ask       *solicitation
	intervals *fabricclock.RetryIntervals
	// callers is how many want it; each leaves once ([discovery.leave]).
	callers int
	timer   *timer
	// finished is closed when it ends: the schedule ran out, the last
	// caller left or the cache closed.
	finished chan struct{}
}

// Solicitor sends the queries of a [Names] cache, matter.js
// QueryMulticaster (packages/general/src/net/dns-sd/DnssdSolicitor.ts):
// solicitations made in one turn ([Names.turn]) go out as one packet, and repeated
// discovery of one name runs one schedule however many callers want it.
type Solicitor struct {
	names *Names

	toSolicit   *omap[*Name, *pendingSolicitation]
	discovering map[*Name]*discovery
}

func newSolicitor(n *Names) *Solicitor {
	return &Solicitor{
		names:       n,
		toSolicit:   newOmap[*Name, *pendingSolicitation](),
		discovering: make(map[*Name]*discovery),
	}
}

// Solicitor returns the cache's shared solicitor.
func (n *Names) Solicitor() *Solicitor { return n.solicitor }

// Solicit sends one query for the solicitation, coalesced with the other
// solicitations of the same turn; none on a closed cache. Mirrors matter.js
// 2fc8945be DnssdSolicitor.ts:132-153.
func (s *Solicitor) Solicit(sol Solicitation) {
	so := solicitationOf(sol)
	s.names.turn(func() { s.solicit(so) })
}

// Discover queries for the discovery's name now and again on its retry
// schedule until ctx ends or the schedule runs out. While one discovery of
// a name runs, a second one for the same name joins it rather than
// querying twice, and the first caller's fields drive both. It returns nil
// when ctx ends or the schedule runs out, [ErrClosed] when the cache
// closes. Mirrors matter.js 2fc8945be DnssdSolicitor.ts:155-206.
func (s *Solicitor) Discover(ctx context.Context, d Discovery) error {
	var running *discovery
	so := solicitationOf(d.Solicitation)
	if !s.names.turn(func() { running = s.discover(so, d.Retries) }) {
		return ErrClosed
	}
	select {
	case <-ctx.Done():
	case <-running.finished:
	case <-s.names.done:
		return ErrClosed
	}
	if !s.names.turn(running.leave) {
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
}

// discover takes part in the discovery of so's name, beginning it when none
// runs; the caller leaves it once. Mirrors matter.js 2fc8945be
// DnssdSolicitor.ts:155-180.
//
// The first query goes out at once — RFC 6762 §5.2's 20–120 ms initial delay
// is skipped, as matter.js skips it (DnssdSolicitor.ts:190-193) — and the rest
// on the schedule (:182-206).
func (s *Solicitor) discover(so *solicitation, retries fabricclock.RetrySchedule) *discovery {
	d, runs := s.discovering[so.name]
	if !runs {
		d = &discovery{
			s: s, ask: so, finished: make(chan struct{}),
			intervals: retries.WithDefaults(DefaultRetries).Intervals(s.names.jitter),
		}
		s.discovering[so.name] = d
		d.query()
	}
	d.callers++
	return d
}

// query asks now and arms the timer for the next time, or finishes the
// discovery with its schedule.
func (d *discovery) query() {
	d.s.solicit(d.ask)
	interval, ok := d.intervals.Next()
	if !ok {
		d.finish()
		return
	}
	d.timer = d.s.names.after(interval, d.query)
}

// leave ends one caller's part in the discovery, and the discovery with the
// last one's.
func (d *discovery) leave() {
	d.callers--
	if d.callers > 0 {
		return
	}
	d.finish()
	delete(d.s.discovering, d.ask.name)
}

// finish ends the queries; the discovery stays its name's until its callers
// left.
func (d *discovery) finish() {
	select {
	case <-d.finished:
		return
	default:
	}
	if d.timer != nil {
		d.timer.stop()
	}
	close(d.finished)
}

// emit puts the pending solicitations in the outbox as one query, none
// when nothing is asked for. A turn ends with it. Mirrors
// matter.js 2fc8945be DnssdSolicitor.ts:213-268.
func (s *Solicitor) emit() {
	if s.toSolicit.len() == 0 {
		return
	}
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
	// MdnsSocket.send splits it (mdns.PackDNSQueries; MdnsSocket.ts:149-173
	// at 2fc8945be), and every message is sent, also after one failed
	// (MessageReach.add, :381-394): the first failure is the Warn, a later one
	// is logged at Debug (MessageReach.result, :400-414). A question that does
	// not encode is a failure too, and the messages ask the others.
	msgs, err := mdns.PackDNSQueries(questions, answers)
	if s.names.conn != nil {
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
		s.names.logPerPacket(s.names.logger.Warn, "matter.discovery.solicit", slog.Any("err", err))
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

// knownAnswersOf spares the responder answers we have (RFC 6762 §7.1). Only
// records in the first half of their TTL are named; for the others an answer
// is wanted. A TTL of 0 would say goodbye, so what remains is rounded up to
// whole seconds. The cache-flush bit is a responder's (RFC 6762 §18.12) and
// goes.
// Mirrors matter.js packages/general/src/net/dns-sd/DnssdSolicitor.ts:271-292
// at 2fc8945be (knownAnswersOf).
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

// close aborts every discovery. Mirrors matter.js 2fc8945be
// DnssdSolicitor.ts:208-211.
func (s *Solicitor) close() {
	for _, d := range s.discovering {
		d.finish()
	}
	clear(s.discovering)
	s.toSolicit.clear()
}
