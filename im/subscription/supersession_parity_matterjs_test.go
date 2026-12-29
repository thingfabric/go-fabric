// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

// Ports by meaning of matter.js
// packages/node/test/node/ServerSubscriptionTest.ts at 2fc8945be, the
// subscription-side rows of the session supersession cases (:1490-1917):
// the move onto a superseding session ([Manager.MoveSession]) and the
// resend at once of a report that failed on the session the subscription
// left. The failure count a move resets is the bridge's
// (bridge/supersession_parity_matterjs_test.go); the supersession itself
// is secure/operational's.

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/im"
)

var (
	supersessionT0   = time.Unix(1_700_000_000, 0)
	supersessionPath = im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x28, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}
)

// sentReport is one report a test sender saw: the session the
// subscription reported on when it was handed over, and what it carried.
type sentReport struct {
	session uint16
	report  Report
	at      time.Time
}

// recordingSender records every report and lets onRep decide, per report,
// how its sending ends: it may move the subscription and owe the data
// again, as the bridge's sender does for a failed report.
type recordingSender struct {
	mu    sync.Mutex
	clk   *clocktest.Fake
	sent  []sentReport
	onRep func(sub *Subscription, r Report, index int)
}

func (s *recordingSender) send(_ context.Context, sub *Subscription, r Report) {
	s.mu.Lock()
	index := len(s.sent)
	s.sent = append(s.sent, sentReport{session: uint16(sub.CurrentSessionID()), report: r, at: s.clk.Now()})
	on := s.onRep
	s.mu.Unlock()
	if on != nil {
		on(sub, r, index)
	}
}

func (s *recordingSender) reports() []sentReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func newSupersessionManager(t *testing.T) (*Manager, *recordingSender, *clocktest.Fake) {
	t.Helper()
	clk := clocktest.New(supersessionT0)
	m := NewManager(Config{Version: versiontest.Profile(), Clock: clk}, nil)
	rs := &recordingSender{clk: clk}
	m.SetReportSender(rs.send)
	return m, rs, clk
}

func subscribeOn(t *testing.T, m *Manager, sessionID datatype.SessionID, priming bool) *Subscription {
	t.Helper()
	sub, err := m.Subscribe(SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0x1234, SessionID: sessionID, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{{}}, Priming: priming,
	})
	if err != nil {
		t.Fatal(err)
	}
	sub.TouchLastReport(supersessionT0)
	return sub
}

// owedAgainUncounted plays the bridge's sender for a report whose session was
// replaced under it.
func owedAgainUncounted(sub *Subscription, r Report) {
	if len(r.Events) > 0 {
		sub.RequeueAbortedEvents(r.Events[0].Number)
	}
	sub.RequeueAbortedAttributes(r.Paths)
}

func TestServerSubscriptionSupersession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("moves to the newer session and reports there after the former session closes", func(t *testing.T) {
		t.Parallel()
		m, rs, _ := newSupersessionManager(t)
		var changed []uint16
		m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { changed = append(changed, uint16(id)) })
		sub := subscribeOn(t, m, 1, false)
		changed = nil

		if moved := m.MoveSession(1, 2); !slices.Equal(moved, []uint32{sub.ID}) {
			t.Fatalf("MoveSession moved %v; want [%d]", moved, sub.ID)
		}
		if got := sub.CurrentSessionID(); got != 2 {
			t.Fatalf("CurrentSessionID = %d; want 2", got)
		}
		if want := []uint16{1, 2}; !slices.Equal(changed, want) {
			t.Fatalf("change hook saw %v; want %v (the former and the newer session)", changed, want)
		}
		if counts := m.CountBySession(); counts[1] != 0 || counts[2] != 1 {
			t.Fatalf("CountBySession = %v; want the subscription on session 2 only", counts)
		}

		m.CloseSession(1)
		if sub.IsClosed() {
			t.Fatal("the former session's close closed the moved subscription")
		}
		m.OnAttributeChanged(supersessionPath)
		m.tick(ctx, supersessionT0.Add(time.Second)).Wait()
		m.tick(ctx, supersessionT0.Add(time.Second+sub.SendInterval())).Wait()
		got := rs.reports()
		if len(got) != 2 || got[0].session != 2 || got[1].session != 2 {
			t.Fatalf("reports = %+v; want two, both on the newer session", got)
		}
	})

	t.Run("follows a newer session set up while its initial report is sent", func(t *testing.T) {
		t.Parallel()
		m, _, _ := newSupersessionManager(t)
		sub := subscribeOn(t, m, 1, true)
		m.MoveSession(1, 2)
		if got := sub.CurrentSessionID(); got != 2 {
			t.Fatalf("CurrentSessionID of the priming subscription = %d; want 2", got)
		}
		m.CloseSession(1)
		if sub.IsClosed() {
			t.Fatal("the former session's close closed the priming subscription that moved")
		}
		sub.EndPriming(supersessionT0)
		if counts := m.CountBySession(); counts[2] != 1 {
			t.Fatalf("CountBySession = %v; want the established subscription on session 2", counts)
		}
	})

	t.Run("stays on a session that was superseded before the subscription was set up", func(t *testing.T) {
		t.Parallel()
		m, _, _ := newSupersessionManager(t)
		m.MoveSession(1, 2)
		sub := subscribeOn(t, m, 1, false)
		if got := sub.CurrentSessionID(); got != 1 {
			t.Fatalf("CurrentSessionID = %d; want 1", got)
		}
	})

	t.Run("ignores a newer session once closed", func(t *testing.T) {
		t.Parallel()
		m, _, _ := newSupersessionManager(t)
		var changed []uint16
		m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { changed = append(changed, uint16(id)) })
		sub := subscribeOn(t, m, 1, false)
		if err := m.Close(sub.ID); err != nil {
			t.Fatal(err)
		}
		changed = nil
		if moved := m.MoveSession(1, 2); len(moved) != 0 {
			t.Fatalf("MoveSession moved %v; want nothing", moved)
		}
		if sub.CurrentSessionID() != 1 || len(changed) != 0 {
			t.Fatalf("closed subscription on %d, hook %v; want it left on 1, no hook", sub.CurrentSessionID(), changed)
		}
	})

	t.Run("resends at once on its new session when a send on the session it left fails", func(t *testing.T) {
		t.Parallel()
		m, rs, clk := newSupersessionManager(t)
		sub := subscribeOn(t, m, 1, false)
		// Three sends in a row lose their session to a new one, and fail.
		rs.onRep = func(sub *Subscription, r Report, index int) {
			if index >= 3 {
				return
			}
			m.MoveSession(datatype.SessionID(index+1), datatype.SessionID(index+2))
			clk.Advance(10 * time.Millisecond)
			owedAgainUncounted(sub, r)
		}
		m.OnAttributeChanged(supersessionPath)
		m.tick(ctx, supersessionT0.Add(200*time.Millisecond)).Wait()

		got := rs.reports()
		if len(got) != 4 {
			t.Fatalf("%d reports in one pass; want 4 (the failed one and three resends at once)", len(got))
		}
		for i, r := range got {
			if r.session != uint16(i+1) {
				t.Fatalf("report %d on session %d; want %d", i, r.session, i+1)
			}
			if !slices.Equal(r.report.Paths, []im.ConcreteAttributePath{supersessionPath}) {
				t.Fatalf("report %d carried %v; want the changed path", i, r.report.Paths)
			}
			if i > 0 && !r.at.Equal(got[i-1].at.Add(10*time.Millisecond)) {
				t.Fatalf("report %d sent at %v; want at the failure of the one before (%v)", i, r.at, got[i-1].at.Add(10*time.Millisecond))
			}
		}
		if sub.CurrentSessionID() != 4 || sub.IsClosed() {
			t.Fatalf("subscription on %d, closed %v; want on session 4, open", sub.CurrentSessionID(), sub.IsClosed())
		}
		if n := sub.failedRequeueCount(); n != 0 {
			t.Fatalf("%d failed updates counted; want none", n)
		}
	})

	t.Run("resends a keep-alive at once on its new session when it failed on the session it left", func(t *testing.T) {
		t.Parallel()
		// Not a matter.js row: the keep-alive half of
		// ServerSubscription.ts:569-577 (#keepAliveOwed ||= !onlyWithData) — a
		// keep-alive that failed on the session the subscription left goes out
		// again, empty.
		m, rs, _ := newSupersessionManager(t)
		sub := subscribeOn(t, m, 1, false)
		rs.onRep = func(sub *Subscription, r Report, index int) {
			if index == 0 {
				m.MoveSession(1, 2)
				owedAgainUncounted(sub, r)
			}
		}
		m.tick(ctx, supersessionT0.Add(sub.SendInterval())).Wait()
		got := rs.reports()
		if len(got) != 2 || !got[0].report.KeepAlive || !got[1].report.KeepAlive || got[1].session != 2 {
			t.Fatalf("reports = %+v; want the keep-alive and its resend on session 2", got)
		}
	})

	t.Run("sends a keep-alive that failed on the session it left at once although a deferral holds the data", func(t *testing.T) {
		t.Parallel()
		// Not a matter.js row, and not its behaviour: it holds the two together
		// (BD-Matter-DelayReportData-OwedKeepAlive).
		for name, tc := range map[string]struct {
			changed bool
			delay   time.Duration
			held    func(sendInterval time.Duration) time.Duration
		}{
			"with data":                   {true, 5 * time.Second, func(time.Duration) time.Duration { return 5 * time.Second }},
			"empty":                       {false, 5 * time.Second, nil},
			"longer than the interval":    {true, time.Hour, func(d time.Duration) time.Duration { return d - deferSendSlack }},
			"empty, longer than interval": {false, time.Hour, nil},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m, rs, clk := newSupersessionManager(t)
				sub := subscribeOn(t, m, 1, false)
				heard := []time.Time{clk.Now()} // when the peer got a report
				rs.onRep = func(sub *Subscription, r Report, index int) {
					if index > 0 {
						heard = append(heard, clk.Now())
						return
					}
					sub.DeferReports(clk.Now(), tc.delay)
					m.MoveSession(1, 2)
					owedAgainUncounted(sub, r)
				}
				clk.Advance(sub.SendInterval())
				if tc.changed {
					m.OnAttributeChanged(supersessionPath)
				}
				m.tick(ctx, clk.Now()).Wait()
				got := rs.reports()
				if len(got) != 2 || got[1].session != 2 || !got[1].report.KeepAlive || len(got[1].report.Paths) != 0 {
					t.Fatalf("reports = %+v; want the failed one and at once an empty keep-alive on session 2", got)
				}
				if tc.changed {
					held := tc.held(sub.SendInterval())
					clk.Advance(held - time.Millisecond)
					m.tick(ctx, clk.Now()).Wait()
					if got := rs.reports(); len(got) != 2 {
						t.Fatalf("%d reports before the deferral ended, want 2", len(got))
					}
					clk.Advance(time.Millisecond)
					m.tick(ctx, clk.Now()).Wait()
					if got := rs.reports(); len(got) != 3 || !slices.Equal(got[2].report.Paths, []im.ConcreteAttributePath{supersessionPath}) {
						t.Fatalf("reports = %+v; want the data once the deferral ended", got)
					}
				}
				clk.Advance(sub.SendInterval())
				m.tick(ctx, clk.Now()).Wait()
				// The peer ends the subscription after MaxInterval, 60 s here,
				// and one round trip.
				limit := time.Duration(sub.MaxIntervalCeiling) * time.Second
				for i := 1; i < len(heard); i++ {
					if gap := heard[i].Sub(heard[i-1]); gap > limit {
						t.Errorf("the peer heard nothing for %v, its limit is %v", gap, limit)
					}
				}
				if len(heard) < 3 {
					t.Errorf("the peer got %d reports, want the keep-alive and the next", len(heard)-1)
				}
			})
		}
	})

	t.Run("does not resend at once when a report aborted on its own session", func(t *testing.T) {
		t.Parallel()
		// Not a matter.js row: an abort that is not the left session's —
		// the engine's stop — owes the data again for the next report only.
		m, rs, _ := newSupersessionManager(t)
		subscribeOn(t, m, 1, false)
		rs.onRep = func(sub *Subscription, r Report, index int) {
			if index == 0 {
				owedAgainUncounted(sub, r)
			}
		}
		m.OnAttributeChanged(supersessionPath)
		m.tick(ctx, supersessionT0.Add(time.Second)).Wait()
		if got := rs.reports(); len(got) != 1 {
			t.Fatalf("%d reports; want 1", len(got))
		}
	})

	t.Run("resends attribute and event data of an update that failed on the session it left (characterization)", func(t *testing.T) {
		t.Parallel()
		m, rs, _ := newSupersessionManager(t)
		log := im.NewEventLog(versiontest.Profile())
		m.SetEventSource(log)
		sub, err := m.Subscribe(SubscribeArgs{
			FabricIndex: 1, PeerNodeID: 0x1234, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{}},
			EventPaths:     []im.ConcreteEventPath{{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sub.TouchLastReport(supersessionT0)
		rs.onRep = func(sub *Subscription, r Report, index int) {
			if index == 0 {
				m.MoveSession(1, 2)
				owedAgainUncounted(sub, r)
			}
		}
		number := appended(log, im.EventRecord{Priority: im.EventPriorityInfo, Endpoint: 0, Cluster: 0x28, EventID: 0, Payload: uint8(1)}).Number
		m.OnEventFired(EventFiring{Path: im.ConcreteEventPath{Cluster: 0x28, HasEndpoint: true, HasCluster: true, HasEvent: true}, Number: number, Priority: im.EventPriorityInfo})
		m.OnAttributeChanged(supersessionPath)
		m.tick(ctx, supersessionT0.Add(time.Second)).Wait()

		got := rs.reports()
		if len(got) != 2 {
			t.Fatalf("%d reports; want the failed one and its resend", len(got))
		}
		failed, resent := got[0], got[1]
		if failed.session != 1 || resent.session != 2 {
			t.Fatalf("sessions %d, %d; want 1 then 2", failed.session, resent.session)
		}
		if len(failed.report.Events) != 1 || len(failed.report.Paths) != 1 {
			t.Fatalf("failed report = %+v; want one path and one event", failed.report)
		}
		if !slices.Equal(resent.report.Paths, failed.report.Paths) || len(resent.report.Events) != 1 || resent.report.Events[0].Number != failed.report.Events[0].Number {
			t.Fatalf("resent report = %+v; want the failed report's data", resent.report)
		}
	})

	t.Run("resends attribute and event data of an update that failed on its own session (characterization)", func(t *testing.T) {
		t.Parallel()
		m, rs, _ := newSupersessionManager(t)
		log := im.NewEventLog(versiontest.Profile())
		m.SetEventSource(log)
		sub, err := m.Subscribe(SubscribeArgs{
			FabricIndex: 1, PeerNodeID: 0x1234, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{}},
			EventPaths:     []im.ConcreteEventPath{{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sub.TouchLastReport(supersessionT0)
		rs.onRep = func(sub *Subscription, r Report, index int) {
			if index == 0 {
				sub.RequeueEvents(r.Events[0].Number)
				sub.RequeueAttributes(r.Paths)
			}
		}
		number := appended(log, im.EventRecord{Priority: im.EventPriorityInfo, Endpoint: 0, Cluster: 0x28, EventID: 0, Payload: uint8(1)}).Number
		m.OnEventFired(EventFiring{Path: im.ConcreteEventPath{Cluster: 0x28, HasEndpoint: true, HasCluster: true, HasEvent: true}, Number: number, Priority: im.EventPriorityInfo})
		m.OnAttributeChanged(supersessionPath)
		m.tick(ctx, supersessionT0.Add(time.Second)).Wait()
		if got := rs.reports(); len(got) != 1 {
			t.Fatalf("%d reports in the failing pass; want 1 (no resend at once on its own session)", len(got))
		}
		m.tick(ctx, supersessionT0.Add(sub.SendInterval()+time.Second)).Wait()
		got := rs.reports()
		if len(got) != 2 {
			t.Fatalf("%d reports; want the failed one and the next", len(got))
		}
		failed, resent := got[0], got[1]
		if resent.session != 1 || !slices.Equal(resent.report.Paths, failed.report.Paths) || len(resent.report.Events) != 1 || resent.report.Events[0].Number != failed.report.Events[0].Number {
			t.Fatalf("next report = %+v; want the failed report's data on session 1", resent)
		}
	})
}
