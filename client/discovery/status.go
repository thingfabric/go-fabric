// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/IpServiceStatus.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"context"
	"log/slog"
	"strconv"
	"time"
)

// statusState is the state of a service's [Status].
type statusState struct {
	connecting            map[*attempt]struct{}
	connectionInitiatedAt time.Time
	lastReceiptAt         time.Time
	resolveCancel         context.CancelFunc
	resolving             chan struct{}
	// resolveStopped is set when stopResolving cancelled the running
	// resolution; its cleanup reads and clears it (issue #623).
	resolveStopped bool
}

// attempt identifies one connection attempt. It is not zero-sized:
// pointers to zero-sized values may compare equal.
type attempt struct{ _ byte }

// Status tracks the reachability of a [Service] and drives its discovery:
// while the service is not reachable and a connection attempt is
// outstanding, it resolves the service actively ([Service.Resolve]) until
// the service is reachable again with no attempt outstanding. It is
// matter.js IpServiceStatus
// (packages/general/src/net/dns-sd/IpServiceStatus.ts:23-205 at effbe2151);
// [Service.Reachable] is its isReachable flag.
type Status struct {
	s *Service
}

// Status returns the service's status.
func (s *Service) Status() *Status { return &Status{s: s} }

// Reachable is [Service.Reachable].
func (st *Status) Reachable() bool { return st.s.Reachable() }

// SetReachable sets the reachability, on an open cache: clearing it while a connection
// attempt is outstanding starts resolving, setting it with none
// outstanding stops a resolution. Mirrors IpServiceStatus.ts:78-90.
func (st *Status) SetReachable(reachable bool) {
	st.s.names.turn(func() { st.s.setReachable(reachable) })
}

// IsConnecting reports whether a connection attempt registered with
// [Status.Connecting] is outstanding (IpServiceStatus.ts:48-50); false on a
// closed cache.
func (st *Status) IsConnecting() bool {
	if !st.s.names.open() {
		return false
	}
	defer st.s.names.mu.Unlock()
	return len(st.s.status.connecting) > 0
}

// IsResolving reports whether the status is resolving the service
// (IpServiceStatus.ts:74-76); false on a closed cache.
func (st *Status) IsResolving() bool {
	if !st.s.names.open() {
		return false
	}
	defer st.s.names.mu.Unlock()
	return st.s.status.resolving != nil
}

// ConnectionInitiatedAt is when the latest connection attempt was
// registered, zero once none is outstanding and on a closed cache
// (IpServiceStatus.ts:100-102,
// :119-123, :146).
func (st *Status) ConnectionInitiatedAt() time.Time {
	if !st.s.names.open() {
		return time.Time{}
	}
	defer st.s.names.mu.Unlock()
	return st.s.status.connectionInitiatedAt
}

// LastReceiptAt is the last receipt from the service's node a connection
// recorded, zero when none and on a closed cache (IpServiceStatus.ts:92-98).
func (st *Status) LastReceiptAt() time.Time {
	if !st.s.names.open() {
		return time.Time{}
	}
	defer st.s.names.mu.Unlock()
	return st.s.status.lastReceiptAt
}

// SetLastReceiptAt records a receipt from the service's node, on an open
// cache.
func (st *Status) SetLastReceiptAt(at time.Time) {
	if st.s.names.open() {
		st.s.status.lastReceiptAt = at
		st.s.names.mu.Unlock()
	}
}

// Connecting registers a connection attempt and returns the function that
// settles it: connected marks the service reachable; no session, or an
// error, which is matter.js's rejected promise and is logged, marks it
// unreachable. The first call of settle counts, a further one does
// nothing. While any attempt is outstanding [Status.IsConnecting] is true;
// the status starts resolving if the service is not reachable. On a closed
// cache neither does anything. Mirrors IpServiceStatus.ts:104-150.
func (st *Status) Connecting() (settle func(connected bool, err error)) {
	s, a := st.s, &attempt{}
	s.names.turn(func() {
		if s.status.connecting == nil {
			s.status.connecting = make(map[*attempt]struct{})
		}
		s.names.logger.Debug("matter.discovery.status.connecting", slog.String("service", s.name.qname))
		s.status.connectionInitiatedAt = s.names.clock.Now()
		s.status.connecting[a] = struct{}{}
		s.maybeStartResolving()
	})
	return func(connected bool, err error) {
		s.names.turn(func() { s.settle(a, connected, err) })
	}
}

// settle ends one connection attempt (IpServiceStatus.ts:117-144).
func (s *Service) settle(a *attempt, connected bool, err error) {
	if _, outstanding := s.status.connecting[a]; !outstanding {
		return
	}
	delete(s.status.connecting, a)
	if len(s.status.connecting) == 0 {
		s.status.connectionInitiatedAt = time.Time{}
	}
	switch {
	case err != nil:
		s.names.logger.Warn("matter.discovery.status.connection_error", slog.String("service", s.name.qname), slog.Any("err", err))
		s.setReachable(false)
	case connected:
		s.setReachable(true)
		s.names.logger.Info("matter.discovery.status.connected", slog.String("service", s.name.qname))
	default:
		s.setReachable(false)
		s.names.logger.Debug("matter.discovery.status.connect_ended_without_session", slog.String("service", s.name.qname))
	}
}

// setReachable is the isReachable setter (IpServiceStatus.ts:78-90).
func (s *Service) setReachable(reachable bool) {
	if s.reachable == reachable {
		return
	}
	s.reachable = reachable
	if reachable {
		s.maybeStopResolving()
	} else {
		s.maybeStartResolving()
	}
}

// maybeStartResolving runs IpServiceResolution while the service is not
// reachable and an attempt is outstanding (IpServiceStatus.ts:152-186). The
// resolution begins in the turn that asks for it, so an address the next
// packet brings is new to it.
func (s *Service) maybeStartResolving() {
	if s.reachable || len(s.status.connecting) == 0 || s.status.resolveCancel != nil || s.closed {
		return
	}
	var why string
	switch n := s.addresses.len(); n {
	case 0:
		why = "no address known"
	case 1:
		why = "address is unreachable"
	default:
		why = "not every one of the " + strconv.Itoa(n) + " known addresses can be reached"
	}
	s.names.logger.Info("matter.discovery.status.resolving", slog.String("service", s.name.qname), slog.String("reason", why), slog.String("targets", s.targets()))
	ctx, cancel := context.WithCancel(s.names.ctx)
	r, ended := s.startResolution(), make(chan struct{})
	s.status.resolveCancel = cancel
	s.status.resolving = ended
	s.names.workers.Go(func() {
		defer close(ended)
		_, _, err := r.wait(ctx)
		cancel()
		s.names.turn(func() { s.resolved(err) }) //nolint:contextcheck // a restarted resolution runs on the cache's context (s.names.ctx), never the ended one's
	})
}

// resolved is the clean-up of a resolution that ended, with err when it was
// stopped.
//
// A resolution stopped (stopResolving) keeps its handle until this clean-up
// runs; an attempt on a service unreachable again meanwhile found it set
// and started none. It is started now when the status still asks for one
// (review II, R4-conc-4552; BD-Matter-IpServiceStatus-RestartInCleanup).
// A resolution that ended on its own (an address appeared) starts nothing
// here: the next one starts from Connecting or the
// reachable-to-unreachable change (issue #623). Mirrors matter.js
// IpServiceStatus.ts:177-185 at effbe2151 (the resolution's .finally clears
// #resolveAbort and #resolving and starts nothing; starts come from
// connecting() :149 and the isReachable setter :88).
func (s *Service) resolved(err error) {
	if err == nil {
		s.names.logger.Debug("matter.discovery.status.resolved", slog.String("service", s.name.qname), slog.Int("addresses", s.addresses.len()), slog.String("targets", s.targets()))
	}
	stopped := s.status.resolveStopped
	s.status.resolveCancel = nil
	s.status.resolving = nil
	s.status.resolveStopped = false
	if stopped {
		s.maybeStartResolving()
	}
}

// maybeStopResolving stops the resolution once the service is reachable
// and no attempt is outstanding (IpServiceStatus.ts:188-194).
func (s *Service) maybeStopResolving() {
	if !s.reachable || len(s.status.connecting) > 0 || s.status.resolveCancel == nil {
		return
	}
	s.stopResolving()
}

// stopResolving cancels the resolution (IpServiceStatus.ts:196-204).
func (s *Service) stopResolving() {
	if s.status.resolveCancel == nil {
		return
	}
	s.status.resolveCancel()
	s.status.resolveStopped = true
	s.names.logger.Debug("matter.discovery.status.stopped_resolving", slog.String("service", s.name.qname))
}

// Changes signals every change of the service — its addresses or its TXT
// parameters — coalesced: one pending signal stands for any number of
// changes. The channel closes when ctx ends or the cache closes. It is
// matter.js IpService.changed (IpService.ts:122-124, emitted at :342-355),
// which a peer observes for its discovery data (Peer.ts:126-139).
func (s *Service) Changes(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	var obs *changeObserver
	if !s.names.turn(func() {
		obs = s.onChanged(func() {
			select {
			case out <- struct{}{}:
			default:
			}
		})
	}) {
		close(out)
		return out
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-s.names.done:
		}
		// The observer sends with the lock held only, and never again once
		// it is forgotten or the cache is closed.
		s.forget(obs)
		close(out)
	}()
	return out
}
