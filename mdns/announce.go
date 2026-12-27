// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/mdns/MdnsServer.ts (matter.js) — pin lifts are followed function by function.

package mdns

import (
	"math/rand/v2"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// Announcements, the broadcast schedule and goodbyes. matter.js claims the
// names without probing first (MdnsAdvertisement.ts:180-181 at 2fc8945be),
// and chip does not probe either; the responder announces at once.

// BroadcastEvent is what started a broadcast run, matter.js
// Advertiser.BroadcastEvent (packages/protocol/src/advertisement/
// Advertiser.ts:93 at 2fc8945be).
type BroadcastEvent int

const (
	// EventStartup is a service that became available: the full schedule.
	EventStartup BroadcastEvent = iota
	// EventReconnect follows the loss of the last session of a peer
	// (MdnsAdvertisement.ts:134-136 at 2fc8945be, serviceDisconnected):
	// the full schedule again.
	EventReconnect
	// EventRetransmit follows an MRP retransmission, and a publish while a
	// client is subscribed to the service's node: one broadcast
	// (MdnsAdvertiser.ts:237-242 RetransmissionBroadcastSchedule).
	EventRetransmit
)

// defaultBroadcastSchedule is matter.js MdnsAdvertiser.DefaultBroadcastSchedule
// (packages/protocol/src/advertisement/mdns/MdnsAdvertiser.ts:213-232 at
// 2fc8945be): 1 s, doubling, at most 90 s apart, 25 % jitter, for the
// maximum commissioning timeout of two days
// (packages/types/src/commissioning/CommissioningConstants.ts:11). Its
// broadcastAfterConnection is Instant: an operational connection ends the
// run ([Responder.ServiceConnected]).
var defaultBroadcastSchedule = clock.RetrySchedule{
	InitialInterval: time.Second,
	Timeout:         48 * time.Hour,
	BackoffFactor:   2,
	MaximumInterval: 90 * time.Second,
	JitterFactor:    0.25,
}

// scheduleFor is matter.js MdnsAdvertiser #scheduleFor (MdnsAdvertiser.ts:129-149
// at 2fc8945be) over its built-in list: the retransmit schedule for a
// retransmission — the default merged with maximumCount 1 (:109-119,
// RetrySchedule.Configuration) — and the default for every other event.
func scheduleFor(event BroadcastEvent) clock.RetrySchedule {
	s := defaultBroadcastSchedule
	if event == EventRetransmit {
		s.MaximumCount = 1
	}
	return s
}

// broadcastRun is one running schedule of a service — matter.js
// MdnsAdvertisement.run (MdnsAdvertisement.ts:66-82 at 2fc8945be) over its
// activity.
type broadcastRun struct {
	sched *clock.RetryIntervals
	timer clock.Timer
	// stopAt ends the run at the first step at or past it; zero is none
	// (#stopAt, MdnsAdvertisement.ts:46, :67, :70-72).
	stopAt time.Time
}

// startLocked begins a broadcast run of e for event, unless one runs:
// matter.js Advertisement.start (packages/protocol/src/advertisement/
// Advertisement.ts:78-91 at 2fc8945be) does not reset a running schedule.
// The first broadcast goes out now. Caller holds r.mu.
func (r *Responder) startLocked(e *entry, event BroadcastEvent) {
	if r.closed || e.run != nil {
		return
	}
	random := r.random
	if random == nil {
		random = rand.Float64 // a timing jitter
	}
	run := &broadcastRun{sched: scheduleFor(event).Intervals(random)}
	e.run = run
	r.stepLocked(e, run)
}

// stepLocked is one turn of the run loop (MdnsAdvertisement.ts:69-81):
// the next interval, the stop check, the broadcast, the sleep. A run whose
// schedule is exhausted ends after its last sleep, as matter.js keeps the
// run's broadcasting flag set through it (Advertisement.ts:278-290). Caller
// holds r.mu.
func (r *Responder) stepLocked(e *entry, run *broadcastRun) {
	if r.closed || e.run != run {
		return
	}
	interval, ok := run.sched.Next()
	now := r.clock.Load().Now()
	if !ok || (!run.stopAt.IsZero() && !now.Before(run.stopAt)) {
		e.run = nil
		return
	}
	r.broadcastLocked(e)
	run.timer = r.clock.Load().AfterFunc(interval, func() {
		r.mu.Lock()
		defer r.unlock()
		r.stepLocked(e, run)
	})
}

// stopLocked ends e's run (Advertisement.stop, Advertisement.ts:96-99).
// Caller holds r.mu.
func (r *Responder) stopLocked(e *entry) {
	if e.run == nil {
		return
	}
	if e.run.timer != nil {
		e.run.timer.Stop()
	}
	e.run = nil
}

// broadcastLocked announces e's service on every listed interface
// (MdnsServer.broadcast, MdnsServer.ts:217-230 at 2fc8945be), with the
// other announcements of the same turn. Caller holds r.mu.
func (r *Responder) broadcastLocked(e *entry) { r.announceLocked([]string{e.key}, false) }

// broadcastAllLocked announces every published service on every listed
// interface. Caller holds r.mu.
func (r *Responder) broadcastAllLocked() { r.announceLocked(nil, true) }

// pendingAnnouncement collects the announcements requested before it goes
// out (MdnsServer.ts PendingAnnouncement, #announce and
// #startAnnouncement, :232-259 at 2fc8945be).
type pendingAnnouncement struct {
	services map[string]bool
	all      bool
}

// announceLocked waits for the current turn of the program to end, by a timer
// of no delay on the responder's clock (matter.js: the next macrotask). A
// starting node registers two records that share most of their contents, and
// peers get both in one message per interface. The one-second rule is not
// asked (MdnsServer.ts:217-221 at 2fc8945be). Caller holds r.mu.
func (r *Responder) announceLocked(keys []string, all bool) {
	p := r.pending
	if p == nil {
		p = &pendingAnnouncement{services: map[string]bool{}}
		r.pending = p
		r.clock.Load().AfterFunc(0, func() {
			r.mu.Lock()
			defer r.unlock()
			r.sendAnnouncementLocked(p)
		})
	}
	p.all = p.all || all
	for _, k := range keys {
		p.services[k] = true
	}
}

// sendAnnouncementLocked publishes the pending announcement on every
// listed interface (#sendAnnouncement and #publishOnListedInterfaces,
// MdnsServer.ts:254-291 at 2fc8945be); nothing after Close. Caller holds r.mu.
func (r *Responder) sendAnnouncementLocked(p *pendingAnnouncement) {
	if r.pending == p {
		r.pending = nil
	}
	if r.closed || r.wire == nil {
		return
	}
	for _, l := range r.listLocked() {
		r.publishLocked(l, p.services, p.all)
	}
}
