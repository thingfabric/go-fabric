// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// The Go-only [softwareupdate.UpdateTransferProgress] (issue #714):
// matter.js reports a transfer's progress only through queuedUpdates, so
// the manager follows the BDX sessions of the "ota" scope itself and turns
// their progress into a throttled event.

// transferProgressInterval is the least time between two
// [softwareupdate.UpdateTransferProgress] events of one update on the
// manager's clock. The final value of a transfer is reported inside it.
const transferProgressInterval = time.Second

// otaScope is the BDX scope the provider serves its images under
// (cluster/core otaScope).
const otaScope = "ota"

// progressFollower holds the manager's listener on the BDX responder's
// session starts. Its lock is its own and is never taken under the
// manager's.
type progressFollower struct {
	mu     sync.Mutex
	off    func()
	closed bool
}

// follow replaces the responder followed by r, nil for none, and runs set,
// when given, in the same step, so the responder the manager reads and the
// one it follows are never two.
func (f *progressFollower) follow(r *bdx.Responder, fn func(context.Context, *bdx.ServerSession, string), set func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if set != nil {
		set()
	}
	if f.off != nil {
		f.off()
		f.off = nil
	}
	if r != nil && !f.closed {
		f.off = r.OnSessionStarted(fn)
	}
}

// stop ends the following for good (Close).
func (f *progressFollower) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if f.off != nil {
		f.off()
		f.off = nil
	}
}

// bdxSessionStarted follows a session of the "ota" scope: each progress
// report, and the transfer's end as its final value, reaches
// transferProgress. It runs on the session's goroutine before the session
// negotiates; the provider's own listener reports Downloading there too,
// so the update's [softwareupdate.UpdateTransferStarted] is queued before
// any progress of the session.
func (m *Manager) bdxSessionStarted(_ context.Context, s *bdx.ServerSession, scope string) {
	if scope != otaScope {
		return
	}
	sp := s.Peer()
	p := exchange.PeerAddress{FabricIndex: sp.FabricIndex, NodeID: sp.NodeID}
	// Both run on the session's goroutine or on the exchange's receive
	// goroutine (bdx ServerSession.OnProgress) and must not block.
	s.OnProgress(func(_ context.Context, transferred uint64, _ *uint64) { m.transferProgress(p, s, transferred, false) })
	s.OnFinished(func(_ context.Context, total uint64) { m.transferProgress(p, s, total, true) })
}

// transferProgress reports the transfer t of p at transferred bytes as
// [softwareupdate.UpdateTransferProgress]: at most once per
// [transferProgressInterval] for the update, the final value (the
// transfer finished) always, unless the session's final progress report,
// which carries the same value, was reported already. Without an observer
// it does nothing.
//
// Only the peer's running transfer reports — the one QueuedUpdates reads
// (bdxSessionForLocked), so Transferred is the value it reports — and the
// final value of a transfer while no other runs: the responder ends a
// finished session before it reports the end (bdx ServerSession.finished).
// A late report of a session a retry replaced is dropped, so the counters
// of two sessions never mix.
//
// The decision and the queueing of the event are one step under m.mu,
// where the entry's state is known: a change that reports the update
// applying or failed — or dequeues it — either comes first, and then the
// progress is dropped, or comes after, and then its own event, emitted
// once that change ends, is queued after the progress. Under m.mu nothing
// runs but the entry lookup, the running transfer's lookup (the
// responder's lock, which m.mu precedes wherever the manager reads it),
// the throttle check and emit's append to the observers' queue, which
// takes their own lock and never blocks; the session's length is read
// before.
func (m *Manager) transferProgress(p exchange.PeerAddress, t bdxTransfer, transferred uint64, final bool) {
	if m.obs.count.Load() == 0 {
		return
	}
	var length *uint64
	if res, ok := t.Negotiated(); ok && res.Length != nil {
		l := *res.Length
		length = &l
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entryOfLocked(p)
	if e == nil || !e.transferStarted || e.progressEnded || e.phase.state != phaseProgress || e.phase.applying() {
		return
	}
	if cur := m.bdxSessionForLocked(p); cur != t && (!final || cur != nil) {
		return // not the peer's running transfer
	}
	now := m.clock.Now()
	sent := !e.progressAt.IsZero()
	switch {
	case final && sent && e.progressLast == transferred:
		return // the final progress report passed the throttle already
	case !final && sent && now.Sub(e.progressAt) < transferProgressInterval:
		return
	}
	e.progressAt, e.progressLast = now, transferred
	m.emit(softwareupdate.UpdateEvent{
		Kind: softwareupdate.UpdateTransferProgress, Peer: p, Target: e.Target,
		Transferred: transferred, Length: length,
	})
}
