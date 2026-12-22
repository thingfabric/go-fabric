// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// reportStateOf names each place the bridge still keeps something of
// subscription subID in.
func reportStateOf(b *Bridge, subID uint32) []string {
	var kept []string
	note := func(what string, has bool) {
		if has {
			kept = append(kept, what)
		}
	}
	has := func(m *sync.Map, key any) bool { _, ok := m.Load(key); return ok }
	holds := func(m *sync.Map, match func(v any) bool) (found bool) {
		m.Range(func(_, v any) bool { found = match(v); return !found })
		return found
	}
	note("target", has(b.reports.targetMap(), subID))
	note("access", has(b.reports.accessMap(), subID))
	note("failed updates", has(b.reports.sendErrorCountMap(), subID))
	note("report exchange", has(b.reports.subExchangeMap(), subID))
	note("exchange owner", holds(b.reports.exchangeOwnerMap(), func(v any) bool { return v == subID }))
	note("report counter", holds(b.reports.counterOwnerMap(), func(v any) bool { o, ok := v.(*owedReport); return ok && o.subID == subID }))
	note("abort", has(&b.routing.primingAborts, subID))
	note("quiet end", b.reports.terminatingQuietly(subID))
	return kept
}

// reportStateSession is the session of [plantReportState]'s subscription, and
// reportStateExchange the exchange its report rides.
const (
	reportStateSession  datatype.SessionID  = 9
	reportStateExchange datatype.ExchangeID = 21
	reportStatePeer     datatype.NodeID     = datatype.NodeID(readsNothingSubject)
)

// reportStateBridge is a bridge with a subscription manager holding at most
// quota subscriptions of a fabric, whose root serves one attribute the
// subscriber may not read, and the signals it sends.
func reportStateBridge(t *testing.T, quota int) (*Bridge, *subscription.Manager, func() []pairsignal.Event) {
	t.Helper()
	acl := &switchableACL{}
	acl.set(otherAdminEntry(0xA0AD))
	b := readsNothingBridge(t, acl, &countingOnOff{})
	m := subscription.NewManager(subscription.Config{MaxSubscriptionsPerFabric: quota}, nil)
	if err := b.AttachSubscriptionManager(m); err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		events []pairsignal.Event
	)
	b.gate.setPairingSink(func(e pairsignal.Event) {
		if e.Kind == pairsignal.SubscriptionEnding || e.Kind == pairsignal.SubscriptionClosed {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, e)
		}
	})
	return b, m, func() []pairsignal.Event { mu.Lock(); defer mu.Unlock(); return slices.Clone(events) }
}

// plantReportState admits a subscription on session with everything a report
// under way after a failed one leaves, and returns the report's abort channel.
func plantReportState(t *testing.T, b *Bridge, m *subscription.Manager, session datatype.SessionID) (sub *subscription.Subscription, abort <-chan struct{}) {
	t.Helper()
	sub, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: reportStatePeer, SessionID: session, MaxIntervalCeiling: 60, EvictAtQuota: true,
		AttributePaths: []im.ConcreteAttributePath{rootOnOffPath()},
	})
	if err != nil {
		t.Fatal(err)
	}
	sub.EndPriming(time.Now())
	b.reports.storeTarget(sub.ID, subTarget{
		src: loopbackSrc(), sessionID: session,
		subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: reportStatePeer},
	})
	b.reports.accessMap().Store(sub.ID, &subjectAccess{})
	b.noteSubscriptionSendError(sub.ID, "report", errChunkUnanswered)
	b.rememberReportExchange(sub.ID, session, reportStateExchange)
	b.reports.counterOwnerMap().Store(reportCounterKey(session, 4242), &owedReport{subID: sub.ID, exchangeID: reportStateExchange})
	abort = b.primingAbort(sub.ID)
	if kept := reportStateOf(b, sub.ID); len(kept) != 7 {
		t.Fatalf("planted %v, want every place but the quiet end", kept)
	}
	return sub, abort
}

// bridgeSideEnds are the ends of a subscription the bridge decides, with the
// cause each one signals.
var bridgeSideEnds = []struct {
	name, cause string
	count       int
	end         func(b *Bridge, sub *subscription.Subscription)
}{
	{"the subject reads nothing", "subject-reads-nothing", 0, func(b *Bridge, sub *subscription.Subscription) {
		target, _ := b.subscriptionTargetOf(sub)
		for range 2 { // two observations of one ACL
			b.endIfSubjectReadsNothing(context.Background(), b.Dispatcher(), target, sub)
		}
	}},
	{"the third failed update", "report-unacknowledged", 3, func(b *Bridge, sub *subscription.Subscription) {
		b.noteSubscriptionSendError(sub.ID, "report", errChunkUnanswered)
		b.noteSubscriptionSendError(sub.ID, "report", errChunkUnanswered)
	}},
	{"the third failed update, out of retransmissions", "report-unacknowledged", 3, func(b *Bridge, sub *subscription.Subscription) {
		b.noteSubscriptionSendError(sub.ID, "report", errChunkUnanswered)
		b.noteReportUndelivered(reportStateSession, 4242)
	}},
	{"a refused report", "peer-refused", 0, func(b *Bridge, sub *subscription.Subscription) {
		b.closeRefusedSubscription(sub.ID, reportStateExchange, errChunkRejected)
	}},
	{"a refusal nobody waits for", "peer-refused", 0, func(b *Bridge, _ *subscription.Subscription) {
		b.closeSubscriptionByExchange(reportStateSession, reportStateExchange, contract.StatusFailure)
	}},
	{"a refused flush", "peer-refused", 0, func(b *Bridge, sub *subscription.Subscription) {
		b.closeRefusedFlush(sub.ID, reportStateExchange, errChunkRejected)
	}},
}

// TestEveryEndOfASubscriptionLeavesNoReportState: whoever ends a subscription —
// the manager by any of its closes, the bridge for any of its reasons — nothing
// of it is left on the bridge, and a report waiting on its peer is told.
func TestEveryEndOfASubscriptionLeavesNoReportState(t *testing.T) {
	t.Parallel()
	type end struct {
		name string
		end  func(t *testing.T, b *Bridge, m *subscription.Manager, sub *subscription.Subscription)
	}
	managerEnds := []end{
		{"Close", func(_ *testing.T, _ *Bridge, m *subscription.Manager, sub *subscription.Subscription) {
			_ = m.Close(sub.ID)
		}},
		{"Release", func(_ *testing.T, _ *Bridge, m *subscription.Manager, sub *subscription.Subscription) {
			_ = m.Release(sub.ID)
		}},
		{"CloseSession", func(_ *testing.T, _ *Bridge, m *subscription.Manager, _ *subscription.Subscription) {
			m.CloseSession(reportStateSession)
		}},
		{"ClosePeer", func(_ *testing.T, _ *Bridge, m *subscription.Manager, _ *subscription.Subscription) {
			m.ClosePeer(1, reportStatePeer)
		}},
		{"CloseFabric", func(_ *testing.T, _ *Bridge, m *subscription.Manager, _ *subscription.Subscription) { m.CloseFabric(1) }},
		{"CloseFabricExcept", func(_ *testing.T, _ *Bridge, m *subscription.Manager, _ *subscription.Subscription) {
			m.CloseFabricExcept(1, 0)
		}},
		{"eviction at the quota", func(t *testing.T, b *Bridge, m *subscription.Manager, _ *subscription.Subscription) {
			t.Helper()
			plantReportState(t, b, m, reportStateSession+1)
		}},
		{"a re-subscribe on the session", func(t *testing.T, _ *Bridge, m *subscription.Manager, _ *subscription.Subscription) {
			t.Helper()
			if _, err := m.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: reportStatePeer, SessionID: reportStateSession, MaxIntervalCeiling: 60, ReplaceSessionDuplicate: true}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	ends := make([]end, 0, len(managerEnds)+len(bridgeSideEnds))
	ends = append(ends, managerEnds...)
	for _, e := range bridgeSideEnds {
		ends = append(ends, end{e.name, func(_ *testing.T, b *Bridge, _ *subscription.Manager, sub *subscription.Subscription) { e.end(b, sub) }})
	}
	for _, e := range ends {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, m, _ := reportStateBridge(t, 1)
				sub, abort := plantReportState(t, b, m, reportStateSession)
				e.end(t, b, m, sub)
				if !sub.IsClosed() {
					t.Fatal("the subscription lives on")
				}
				if kept := reportStateOf(b, sub.ID); len(kept) != 0 {
					t.Errorf("the bridge keeps %v", kept)
				}
				select {
				case <-abort:
				default:
					t.Error("a report waiting on its peer is not told")
				}
			})
		})
	}
}

// TestAnEndIsSignalledOnceWithItsCause: each end the bridge decides is announced
// once, with its cause, before the close. The close itself is signalled twice,
// by the manager's two hooks: as closed, then as terminated.
func TestAnEndIsSignalledOnceWithItsCause(t *testing.T) {
	t.Parallel()
	for _, e := range bridgeSideEnds {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, m, signals := reportStateBridge(t, 1)
				sub, _ := plantReportState(t, b, m, reportStateSession)
				e.end(b, sub)
				want := []string{
					fmt.Sprintf("%s %q %d", pairsignal.SubscriptionEnding, e.cause, e.count),
					fmt.Sprintf("%s %q 0", pairsignal.SubscriptionClosed, ""),
					fmt.Sprintf("%s %q 0", pairsignal.SubscriptionClosed, "terminated"),
				}
				seen := signals()
				got := make([]string, 0, len(seen))
				for _, s := range seen {
					if s.SubscriptionID != sub.ID {
						t.Errorf("a signal of subscription %d", s.SubscriptionID)
					}
					got = append(got, fmt.Sprintf("%s %q %d", s.Kind, s.Cause, s.Count))
				}
				if !slices.Equal(got, want) {
					t.Errorf("signals %q, want %q", got, want)
				}
			})
		})
	}
}

// TestARefusedFlushStartsNoReconnect: a subscription a refused report ends has
// its fabric announce itself again; one a refused flush ends does not.
func TestARefusedFlushStartsNoReconnect(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		end   func(b *Bridge, subID uint32)
		again bool
	}{
		{"report", func(b *Bridge, subID uint32) { b.closeRefusedSubscription(subID, 5, errChunkRejected) }, true},
		{"flush", func(b *Bridge, subID uint32) { b.closeRefusedFlush(subID, 5, errChunkRejected) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, adv, _, _ := startedEventBridge(t, newTestNet())
				m := subscription.NewManager(subscription.Config{}, nil)
				b.AttachSubscriptionManager(m)
				sub := subscribeOn(t, m, 2, 0xC2, 0x20)
				c.end(b, sub.ID)
				b.reannounces.Wait()
				if d, _ := adv.events(); (len(d) > 0) != c.again || !sub.IsClosed() {
					t.Errorf("closed %v, reconnect events %v; want closed and events %v", sub.IsClosed(), d, c.again)
				}
			})
		})
	}
}

// failingReportRig is a subscription to an attribute and an urgent event whose
// reports fail before a datagram leaves: its session is unknown.
type failingReportRig struct {
	b       *Bridge
	m       *subscription.Manager
	sub     *subscription.Subscription
	reports []subscription.Report
}

var failingReportPath = im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 1, Cluster: 0x0006, Attribute: 0x0000}

func newFailingReportRig(t *testing.T) *failingReportRig {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	_, _, peer := chunkTestPeer(t, b, nw, 75)
	r := &failingReportRig{b: b, m: subscription.NewManager(subscription.Config{}, nil)}
	b.AttachSubscriptionManager(r.m)
	r.m.SetReportSender(func(ctx context.Context, sub *subscription.Subscription, rep subscription.Report) subscription.ReportOutcome {
		r.reports = append(r.reports, rep)
		return b.sendSubscriptionReport(ctx, sub, rep)
	})
	var err error
	r.sub, err = r.m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0xBBBB4444, SessionID: 75, MinIntervalFloor: 1, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{failingReportPath},
		EventPaths:     []im.ConcreteEventPath{{HasEndpoint: true, HasCluster: true, HasEvent: true, Endpoint: 1, Cluster: 0x003B, Event: 0x01, IsUrgent: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.sub.EndPriming(time.Now())
	b.reports.storeTarget(r.sub.ID, subTarget{src: peer, sessionID: 175, peerInitiator: true, subject: contract.Subject{AuthMode: datatype.AuthModePASE}})
	return r
}

// change makes the attribute and the event due.
func (r *failingReportRig) change() {
	r.m.OnAttributeChanged(failingReportPath)
	r.b.EmitEvent(context.Background(), 1, 0x003B, 0x01, uint8(1), contract.EventPriority(im.EventPriorityInfo))
}

// tick runs one engine tick at at and returns the reports it sent.
func (r *failingReportRig) tick(at time.Time) []subscription.Report {
	r.reports = nil
	subscriptionseam.Of(r.m).Tick(context.Background(), at)
	return r.reports
}

// carriesBoth reports whether reps is one report with the attribute and the
// event.
func carriesBoth(reps []subscription.Report) bool {
	return len(reps) == 1 && slices.Equal(reps[0].Paths, []im.ConcreteAttributePath{failingReportPath}) && len(reps[0].Events) == 1
}

// TestAFailedReportWithEventsIsOneFailedUpdate: a failed report that carried an
// attribute and an event counts once and owes both again, together.
func TestAFailedReportWithEventsIsOneFailedUpdate(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newFailingReportRig(t)
		at := time.Now()
		for failed := 1; failed <= 2; failed++ {
			r.change()
			at = at.Add(2 * time.Second)
			if reps := r.tick(at); len(reps) != 1 || len(reps[0].Paths) != 1 || len(reps[0].Events) != failed {
				t.Fatalf("report %d: %+v, want one with the attribute and every event so far", failed, reps)
			}
			if n, _ := r.b.reports.sendErrorCountMap().Load(r.sub.ID); n != failed {
				t.Fatalf("%v failed updates counted after %d", n, failed)
			}
		}
	})
}

// TestAFailedReportIsRetriedAtTheNextSendIntervalOrChange: what a failed report
// owes asks for no report of its own. It leaves with the next change once the
// floor is over, else when the send interval, counted from the failed report,
// has elapsed.
func TestAFailedReportIsRetriedAtTheNextSendIntervalOrChange(t *testing.T) {
	t.Parallel()
	failOnce := func(t *testing.T) (*failingReportRig, time.Time) {
		t.Helper()
		r := newFailingReportRig(t)
		r.change()
		at := time.Now().Add(2 * time.Second)
		if !carriesBoth(r.tick(at)) {
			t.Fatalf("first report %+v", r.reports)
		}
		return r, at
	}
	t.Run("send interval", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, failed := failOnce(t)
			if reps := r.tick(failed.Add(r.sub.SendInterval() - time.Millisecond)); len(reps) != 0 {
				t.Fatalf("before the send interval: %+v", reps)
			}
			if reps := r.tick(failed.Add(r.sub.SendInterval())); !carriesBoth(reps) || !reps[0].KeepAlive {
				t.Fatalf("at the send interval: %+v, want both again", reps)
			}
		})
	})
	t.Run("change", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, failed := failOnce(t)
			r.m.OnAttributeChanged(failingReportPath)
			if reps := r.tick(failed.Add(time.Second - time.Millisecond)); len(reps) != 0 {
				t.Fatalf("inside the floor: %+v", reps)
			}
			if reps := r.tick(failed.Add(time.Second)); !carriesBoth(reps) || reps[0].KeepAlive {
				t.Fatalf("at the floor after a change: %+v, want both again", reps)
			}
		})
	})
}

// TestAStatusResponseOnAnOlderReportExchangeEndsNothing: an error status ends a
// subscription on the exchange of its last report only, and only on that
// report's session.
func TestAStatusResponseOnAnOlderReportExchangeEndsNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, m, _ := reportStateBridge(t, 1)
		sub, _ := plantReportState(t, b, m, reportStateSession)
		b.rememberReportExchange(sub.ID, reportStateSession, reportStateExchange+1)
		b.closeSubscriptionByExchange(reportStateSession, reportStateExchange, contract.StatusFailure)
		b.closeSubscriptionByExchange(reportStateSession+1, reportStateExchange+1, contract.StatusFailure)
		if sub.IsClosed() {
			t.Fatal("a status on another exchange ended the subscription")
		}
		b.closeSubscriptionByExchange(reportStateSession, reportStateExchange+1, contract.StatusFailure)
		if !sub.IsClosed() {
			t.Error("a refusal of the last report did not end the subscription")
		}
	})
}

// TestRetransmissionsRunOutWhileTheAnswerArrivesSettlesOnce: the ACK pump's
// give-up and the peer's StatusResponse meet on one report; the first settles
// it and the other changes nothing.
func TestRetransmissionsRunOutWhileTheAnswerArrivesSettlesOnce(t *testing.T) {
	t.Parallel()
	failedUpdates := func(r *undeliveredReportRig) int {
		n, _ := r.dev.br.reports.sendErrorCountMap().Load(r.sub.ID)
		count, _ := n.(int)
		return count
	}
	start := func(t *testing.T) (r *undeliveredReportRig, done <-chan struct{}, key mrp.ExchangeKey, giveUp func()) {
		t.Helper()
		r = newUndeliveredReportRig(t, 0x1901)
		done = r.reportPaths(t, []im.ConcreteAttributePath{undeliveredReportPath})
		counter := r.pending(t)
		raw, ok := r.dev.br.reports.subExchangeMap().Load(r.sub.ID)
		if !ok {
			t.Fatal("the report has no exchange")
		}
		return r, done, raw.(mrp.ExchangeKey), func() {
			r.dev.br.noteReportUndelivered(r.reportSID, datatype.MessageCounter(counter))
		}
	}
	t.Run("given up first", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, done, key, giveUp := start(t)
			giveUp()
			if r.dev.br.signalStatusResponseRX(key.SessionID, key.ExchangeID, true, contract.StatusSuccess) {
				t.Error("the answer found a wait after the give-up")
			}
			<-done
			giveUp()
			if n := failedUpdates(r); n != 1 {
				t.Errorf("%d failed updates, want 1", n)
			}
		})
	})
	t.Run("answered first", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, done, _, giveUp := start(t)
			r.answer(t, contract.StatusSuccess)
			<-done
			giveUp()
			if n := failedUpdates(r); n != 0 || r.sub.IsClosed() {
				t.Errorf("%d failed updates, closed %v; want none and open", n, r.sub.IsClosed())
			}
		})
	})
	t.Run("at once", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, done, key, giveUp := start(t)
			var wg sync.WaitGroup
			wg.Go(giveUp)
			wg.Go(func() {
				r.dev.br.signalStatusResponseRX(key.SessionID, key.ExchangeID, true, contract.StatusSuccess)
			})
			wg.Wait()
			<-done
			if n := failedUpdates(r); n > 1 || r.sub.IsClosed() {
				t.Errorf("%d failed updates, closed %v; want at most one and open", n, r.sub.IsClosed())
			}
		})
	})
}

// TestReportOnExchangeZero: the exchange counter wraps to 0, and a report on
// that exchange is answered and refused as any other. Its give-up counts, but
// does not end the reporter's wait: 0 also stands for no exchange there.
func TestReportOnExchangeZero(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*undeliveredReportRig, <-chan struct{}, uint32) {
		t.Helper()
		r := newUndeliveredReportRig(t, 0x1A01)
		r.dev.br.outboundExchangeID.Store(0xFFFF)
		done := r.reportPaths(t, []im.ConcreteAttributePath{undeliveredReportPath})
		counter := r.pending(t)
		if raw, _ := r.dev.br.reports.subExchangeMap().Load(r.sub.ID); raw != (mrp.ExchangeKey{SessionID: r.reportSID, Initiator: true}) {
			t.Fatalf("the report rides %+v, want exchange 0", raw)
		}
		return r, done, counter
	}
	for _, status := range []contract.Status{contract.StatusSuccess, contract.StatusFailure} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r, done, _ := start(t)
				r.answer(t, status)
				<-done
				if r.sub.IsClosed() == status.IsSuccess() {
					t.Errorf("closed %v after %s", r.sub.IsClosed(), status)
				}
			})
		})
	}
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r, done, counter := start(t)
			from := time.Now()
			r.dev.br.noteReportUndelivered(r.reportSID, datatype.MessageCounter(counter))
			if n, _ := r.dev.br.reports.sendErrorCountMap().Load(r.sub.ID); n != 1 {
				t.Errorf("%v failed updates, want 1", n)
			}
			<-done
			if waited := time.Since(from); waited == 0 {
				t.Error("the give-up ended the wait; it does so on every exchange but 0")
			}
			if n, _ := r.dev.br.reports.sendErrorCountMap().Load(r.sub.ID); n != 1 {
				t.Errorf("%v failed updates after the wait ran out, want still 1", n)
			}
		})
	})
}
