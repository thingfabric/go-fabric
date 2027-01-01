// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

// setAnswer sets what the controller answers a report with.
func (c *fakeController) setAnswer(s contract.Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = s
}

// awaitLapse waits until the silent controller's subscription has ended.
func awaitLapse(t *testing.T, dev *resumeDevice) {
	t.Helper()
	for range 60 {
		if dev.subs.Active() == 0 {
			return
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
	}
	t.Fatal("the subscription of a silent controller still runs after ten minutes")
}

// drainReports empties what the controller received until now.
func (c *fakeController) drainReports() {
	for {
		select {
		case <-c.reports:
		default:
			return
		}
	}
}

// TestAnUnansweredSubscriptionRunsAgain: a subscription that ended because the
// controller did not answer for a while runs again under its id once the controller
// is back, on a session of its own, and keeps its row meanwhile.
func TestAnUnansweredSubscriptionRunsAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		dev := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(dev.addr(t))
		id := subscribeOverCASE(t, dev, ctrl)
		settle(t, "persist", func() bool { return len(st.ids()) == 1 })

		ctrl.setAnswer(silentAnswer)
		awaitLapse(t, dev)
		if got := st.ids(); !slices.Equal(got, []uint32{id}) {
			t.Fatalf("rows after the third unanswered report = %#x, want the subscription's still", got)
		}
		// The first attempt meets a controller that is silent still.
		time.Sleep(formerRetryPause(0) + time.Minute)
		ctrl.setAnswer(contract.StatusSuccess)
		ctrl.drainReports()
		time.Sleep(formerRetryPause(1))
		synctest.Wait()
		if _, err := dev.subs.Get(id); err != nil {
			t.Fatalf("the subscription does not run again after the second attempt: %v", err)
		}
		if got := ctrl.nextReport(t, time.Second); got.subID != id || got.attrs == 0 || got.sessionID == datatype.SessionID(resumeCtrlSIDRun1) {
			t.Errorf("the controller was told %+v, want a full report of %#x on a new session", got, id)
		}
		if got := st.ids(); !slices.Equal(got, []uint32{id}) {
			t.Errorf("rows = %#x, want the subscription's", got)
		}
		if n := dev.br.resumption.former.count(); n != 0 {
			t.Errorf("%d subscriptions are still to be re-established", n)
		}
	})
}

// dialLog is a CASE initiator provider that reaches nobody and records when it was
// asked.
type dialLog struct {
	st *memSubscriptionStore
	mu sync.Mutex
	at []time.Time
	// rows are the stored subscriptions at the last call.
	rows []uint32
}

func (d *dialLog) provide(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.at = append(d.at, time.Now())
	d.rows = d.st.ids()
	return nil, errors.New("nobody there")
}

func (d *dialLog) calls() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.at)
}

// formerRow is the record of a subscription of the controller's.
func formerRow(t *testing.T, st SubscriptionStore, id uint32) {
	t.Helper()
	rec := subscription.PeerSubscription{
		SubscriptionID: id, FabricIndex: resumeFabricIndex, PeerNodeID: datatype.NodeID(resumeCtrlNode),
		AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()},
		MinIntervalFloor:  1, MaxIntervalCeiling: 60, MaxInterval: 60, SendInterval: 48 * time.Second,
	}
	payload, err := subscription.MarshalPeerSubscription(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveServerSubscription(t.Context(), id, rec.FabricIndex, rec.PeerNodeID, payload); err != nil {
		t.Fatal(err)
	}
}

// startUnreached starts a device with one stored subscription whose peer is not
// reached, and makes the attempt of its start.
func startUnreached(t *testing.T) (*resumeDevice, *memSubscriptionStore, *dialLog, *fakeController) {
	t.Helper()
	fab := newResumeFabric(t)
	st := newMemSubscriptionStore()
	formerRow(t, st, 0x55)
	nw := newTestNet()
	ctrl := newFakeController(t, nw, fab)
	log := &dialLog{st: st}
	dev := startResumeDevice(t, nw, st, func(br *Bridge, _ *operational.Manager) {
		br.AttachCaseInitiatorProvider(log.provide)
		br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
	})
	ctrl.setBridge(dev.addr(t))
	if res := dev.br.ReestablishFormerSubscriptions(t.Context()); res.Former != 1 || len(res.Reestablished) != 0 {
		t.Fatalf("result = %+v", res)
	}
	return dev, st, log, ctrl
}

// TestAStoredSubscriptionOutlivesAnUnreachedPeer: a stored subscription keeps its
// row before and after an attempt at the start that reaches nobody — a controller
// that starts later than the node —, is tried again after growing pauses, and is
// given up after the last attempt.
func TestAStoredSubscriptionOutlivesAnUnreachedPeer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		dev, st, log, _ := startUnreached(t)
		if !slices.Equal(log.rows, []uint32{0x55}) || !slices.Equal(st.ids(), []uint32{0x55}) {
			t.Fatalf("rows during the attempt %#x, after it %#x; want the subscription's", log.rows, st.ids())
		}
		want := make([]time.Duration, 0, formerRetryLimit)
		for i := range formerRetryLimit {
			want = append(want, formerRetryPause(i))
		}
		time.Sleep(48 * time.Hour)
		synctest.Wait()
		at := log.calls()
		var got []time.Duration
		for i := 1; i < len(at); i++ {
			got = append(got, at[i].Sub(at[i-1]))
		}
		if !slices.Equal(got, want) {
			t.Errorf("pauses between the attempts = %v, want %v", got, want)
		}
		if rows := st.ids(); len(rows) != 0 || dev.br.resumption.former.count() != 0 {
			t.Errorf("after the last attempt: rows %#x, %d former; want none", rows, dev.br.resumption.former.count())
		}
	})
}

// TestFormerRetryPause: the pauses are five minutes times one more than the Fibonacci
// number of the retries so far, and six hours after more than ten.
func TestFormerRetryPause(t *testing.T) {
	t.Parallel()
	want := []time.Duration{5, 10, 10, 15, 20, 30, 45, 70, 110, 175, 280, 360, 360}
	for i, minutes := range want {
		if got := formerRetryPause(i); got != minutes*time.Minute {
			t.Errorf("pause %d = %s, want %s", i, got, minutes*time.Minute)
		}
	}
}

// TestWhatEndsTheAttemptsForAPeer: a subscription the peer makes by itself, the
// removal of its fabric and the stop of the node end them. The rows go with the
// first two; the next run finds them after the stop.
func TestWhatEndsTheAttemptsForAPeer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// end ends them and returns the ids the store has then.
		end func(t *testing.T, dev *resumeDevice, ctrl *fakeController) []uint32
	}{
		"the peer subscribes": {end: func(t *testing.T, dev *resumeDevice, ctrl *fakeController) []uint32 {
			t.Helper()
			return []uint32{subscribeOverCASE(t, dev, ctrl)}
		}},
		"the fabric goes": {end: func(_ *testing.T, dev *resumeDevice, _ *fakeController) []uint32 {
			dev.br.EmitFabricRemoved(context.Background(), resumeFabricIndex)
			return nil
		}},
		"the node stops": {end: func(_ *testing.T, dev *resumeDevice, _ *fakeController) []uint32 {
			dev.stop()
			return []uint32{0x55}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				dev, st, log, ctrl := startUnreached(t)
				want := c.end(t, dev, ctrl)
				synctest.Wait()
				if got := st.ids(); !slices.Equal(got, want) {
					t.Errorf("rows = %#x, want %#x", got, want)
				}
				for range 20 {
					time.Sleep(formerRetryPause(0) / 5)
					ctrl.drainReports()
				}
				if n := len(log.calls()); n != 1 {
					t.Errorf("%d attempts, want the one of the start", n)
				}
			})
		})
	}
}

// TestALapseWithoutARecordIsNotTriedAgain: with persistence off, as an intermittently
// connected device runs, a subscription the peer does not answer ends for good.
func TestALapseWithoutARecordIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		log := &dialLog{st: st}
		dev := startResumeDeviceWith(t, nw, st, []store.ACLEntry{{FabricIndex: resumeFabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}, nil, func(br *Bridge, _ *operational.Manager) {
			br.SetSubscriptionPersistence(false)
			br.AttachCaseInitiatorProvider(log.provide)
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(dev.addr(t))
		_ = subscribeOverCASE(t, dev, ctrl)
		ctrl.setAnswer(silentAnswer)
		awaitLapse(t, dev)
		time.Sleep(time.Hour)
		if n := len(log.calls()); n != 0 {
			t.Errorf("%d attempts, want none", n)
		}
	})
}

// TestALapseKeepsAFabricsBound: the former subscriptions of a fabric stay within
// its subscription quota, the oldest goes first, and another fabric's stay.
func TestALapseKeepsAFabricsBound(t *testing.T) {
	t.Parallel()
	f := &formerSubscriptions{}
	rec := func(id uint32, fabric datatype.FabricIndex, node datatype.NodeID) subscription.PeerSubscription {
		return subscription.PeerSubscription{SubscriptionID: id, FabricIndex: fabric, PeerNodeID: node}
	}
	f.lapse(rec(1, 2, 0xA), 0, 2)
	f.lapse(rec(10, 1, 0xA), 0, 2)
	f.lapse(rec(11, 1, 0xB), 0, 2)
	f.lapse(rec(12, 1, 0xC), 0, 2)
	if f.holds(10) || !f.holds(11) || !f.holds(12) || !f.holds(1) {
		t.Errorf("held: 10 %v, 11 %v, 12 %v, 1 %v; want all but the oldest of fabric 1", f.holds(10), f.holds(11), f.holds(12), f.holds(1))
	}
	if got := f.takeGone(); !slices.Equal(got, []uint32{10}) {
		t.Errorf("rows to delete = %v, want 10", got)
	}
}

// TestAPassingFailureKeepsTheFormerSubscription: an attempt that reaches the peer
// but fails for something that passes — the session ends before the subscription
// is put on it, the fabric has no room for another one — is no answer about the
// subscription: it stays former, with its row, and the next attempt has it back.
func TestAPassingFailureKeepsTheFormerSubscription(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// fail makes the first attempt fail, and returns what ends the cause.
		fail func(t *testing.T, dev *resumeDevice, endSession *atomic.Bool) (pass func())
	}{
		"the session ended": {func(_ *testing.T, _ *resumeDevice, endSession *atomic.Bool) func() {
			endSession.Store(true)
			return func() { endSession.Store(false) }
		}},
		"the fabric is at its quota": {func(t *testing.T, dev *resumeDevice, _ *atomic.Bool) func() {
			t.Helper()
			var ids []uint32
			for i := range dev.subs.MaxSubscriptionsPerFabric() {
				sub, err := dev.subs.Restore(subscription.PeerSubscription{
					SubscriptionID: uint32(0x1000 + i), FabricIndex: resumeFabricIndex, PeerNodeID: 0x77, //nolint:gosec // small
					AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}, MaxIntervalCeiling: 60, MaxInterval: 60,
				}, 0x7777, nil)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, sub.ID)
			}
			return func() {
				for _, id := range ids {
					_ = dev.subs.Release(id)
				}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				fab := newResumeFabric(t)
				st := newMemSubscriptionStore()
				formerRow(t, st, 0x55)
				nw := newTestNet()
				ctrl := newFakeController(t, nw, fab)
				var endSession atomic.Bool
				dev := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
					provide := resumeInitiatorProvider(fab, sessions)
					br.AttachCaseInitiatorProvider(func(ctx context.Context, f datatype.FabricIndex, n datatype.NodeID) (*CaseInitiation, error) {
						init, err := provide(ctx, f, n)
						if err != nil {
							return nil, err
						}
						opened := init.OnEstablished
						init.OnEstablished = func(ctx context.Context, res sigma.InitiatorResult, p *sessionparams.Parameters) error {
							err := opened(ctx, res, p)
							if endSession.Load() {
								sessions.CloseFabric(f)
							}
							return err
						}
						return init, nil
					})
					br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
				})
				ctrl.setBridge(dev.addr(t))
				pass := c.fail(t, dev, &endSession)
				if res := dev.br.ReestablishFormerSubscriptions(t.Context()); res.Former != 1 || len(res.Reestablished) != 0 {
					t.Fatalf("result = %+v, want the one subscription not re-established", res)
				}
				<-ctrl.sigma1s
				if got := st.ids(); !slices.Equal(got, []uint32{0x55}) {
					t.Fatalf("rows after the attempt = %#x, want the subscription's", got)
				}
				pass()
				time.Sleep(formerRetryPause(0))
				synctest.Wait()
				if _, err := dev.subs.Get(0x55); err != nil {
					t.Errorf("the subscription does not run after the next attempt: %v", err)
				}
			})
		})
	}
}
