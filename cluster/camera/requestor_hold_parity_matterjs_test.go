// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// WebRtcTransportRequestor's hold of early signals (matter.js #5045): a port of the
// groups "holdUnknownSignals" (WebRtcTransportRequestorServerTest.ts:712-1038) and "signals invoked through the
// interaction server" (WebRtcTransportRequestorServerTest.ts:1040-1446) of matter.js
// packages/node/test/behaviors/web-rtc-transport-requestor/
// WebRtcTransportRequestorServerTest.ts at 2fc8945be, by meaning. Left out,
// with the reasons in notes/parity/matterjs_tests.md: "throws
// ImplementationError for an endpoint without the requestor"
// (WebRtcTransportRequestorServerTest.ts:1035), "delivers the signals of one
// session in the order they arrived while they wait for the lock"
// (WebRtcTransportRequestorServerTest.ts:1339) and "registers a session inside
// a transaction that already locked the requestor"
// (WebRtcTransportRequestorServerTest.ts:1388). The hold
// group's signals run through MatterInvoke under the context the bridge
// stamps for a CASE invoke, on a driven clock; the cases that need the
// interaction server run over the wire on a commissioned pair (fabrictest).
package camera_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// holdFixture is the "holdUnknownSignals" fixture
// (WebRtcTransportRequestorServerTest.ts:712-821): a requestor on a driven
// clock, its port the recorder.
type holdFixture struct {
	r   *camera.Requestor
	rec *recorder
	clk *clocktest.Fake
}

func newHoldFixture(t *testing.T) holdFixture {
	t.Helper()
	clk := clocktest.New(fabrictest.DefaultStart)
	rec := &recorder{}
	r, err := camera.NewRequestor(camera.RequestorConfig{Version: versiontest.Profile(), Port: rec, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	return holdFixture{r: r, rec: rec, clk: clk}
}

// signal invokes c as fabricIndex's node peerNodeID on its own goroutine
// (signal, WebRtcTransportRequestorServerTest.ts:754-766); the channel carries the outcome.
func (f holdFixture) signal(c commandCase, id uint16, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) <-chan error {
	out := make(chan error, 1)
	go func() { out <- c.invoke(peer(fabricIndex, peerNodeID), f.r, id) }()
	return out
}

func (f holdFixture) offer(id uint16) <-chan error {
	return f.signal(commandCases[0], id, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
}

// held starts an offer for id and returns once it waits: its hold timer
// is armed.
func (f holdFixture) held(t *testing.T, id uint16) <-chan error {
	t.Helper()
	before := f.clk.Pending()
	out := f.offer(id)
	f.waitArmed(t, before+1)
	return out
}

// waitArmed waits until n hold timers are armed (holdTimers, WebRtcTransportRequestorServerTest.ts:798-800).
func (f holdFixture) waitArmed(t *testing.T, n int) {
	t.Helper()
	for range patience {
		if f.clk.Pending() == n {
			return
		}
		f.clk.Yield()
	}
	t.Fatalf("%d hold timers armed, want %d", f.clk.Pending(), n)
}

func (f holdFixture) register(t *testing.T, id uint16) {
	t.Helper()
	upsert(t, f.r, makeSession(withID(id), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1)))
}

// pause is the tests' pause between looks: the fake clock's Yield, a
// scheduler hint and a short real pause (clocktest.Fake.Yield). Its own
// time is never moved.
var pause = clocktest.New(fabrictest.DefaultStart)

// patience is the number of pauses a wait looks before it fails; each is
// at least a millisecond.
const patience = 5000

// receive waits for a value on ch, at most [patience] pauses.
func receive[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	for range patience {
		select {
		case v := <-ch:
			return v
		default:
			pause.Yield()
		}
	}
	var zero T
	t.Fatalf("timed out waiting for %s", what)
	return zero
}

// quiet reports that nothing arrives on out across n pauses.
func quiet[T any](t *testing.T, what string, out <-chan T, n int) {
	t.Helper()
	for range n {
		select {
		case v := <-out:
			t.Fatalf("%s settled: %v", what, v)
		default:
			pause.Yield()
		}
	}
}

// pending reports that out has not settled across twenty pauses
// (isSettled false).
func pending(t *testing.T, out <-chan error) {
	t.Helper()
	quiet(t, "the held signal", out, 20)
}

// settled waits for out (settlesPromptly true).
func settled(t *testing.T, out <-chan error) error {
	t.Helper()
	return receive(t, "the held signal to settle", out)
}

func (r *recorder) delivered(name string) []uint16 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []uint16
	switch name {
	case "offer":
		for _, s := range r.offers {
			ids = append(ids, s.Id)
		}
	case "end":
		for _, s := range r.ends {
			ids = append(ids, s.Id)
		}
	}
	return ids
}

func (r *recorder) counts() (answers, ice int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.answers), r.ice
}

func (r *recorder) refused() []refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.refusals)
}

// TestHeldSignalsOfAPeerAreBounded: a hold keeps a bounded number of one
// peer's signals; one more is refused at once, as after its wait. Another
// peer's have a place of their own, and a wait that ends frees one.
func TestHeldSignalsOfAPeerAreBounded(t *testing.T) {
	t.Parallel()
	const held = 32
	f := newHoldFixture(t)
	other := datatype.NodeID(peerNode + 1)
	f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
	f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), other)
	waiting := make([]<-chan error, held)
	for i := range waiting {
		waiting[i] = f.held(t, uint16(100+i)) //nolint:gosec // a small test count
	}
	if err := settled(t, f.offer(sessionID)); statusOf(err) != contract.StatusNotFound {
		t.Fatalf("the signal above the bound: %v, want NOT_FOUND", err)
	}
	if got := f.clk.Pending(); got != held {
		t.Fatalf("%d signals wait, want %d", got, held)
	}
	f.signal(commandCases[0], sessionID, datatype.FabricIndex(fabric1), other)
	f.waitArmed(t, held+1)

	f.register(t, 100)
	if err := settled(t, waiting[0]); err != nil {
		t.Fatal(err)
	}
	f.waitArmed(t, held)
	f.held(t, sessionID)
	f.clk.Advance(camera.EarlySignalHoldTime)
}

// TestParityMatterJS_RequestorHoldUnknownSignals is "holdUnknownSignals"
// (WebRtcTransportRequestorServerTest.ts:712-1038).
func TestParityMatterJS_RequestorHoldUnknownSignals(t *testing.T) { //nolint:gocognit,gocyclo,funlen,maintidx // one subtest per matter.js case
	for _, c := range commandCases { // signalCases, WebRtcTransportRequestorServerTest.ts:823-841
		t.Run("delivers "+c.name+" that arrives before the session is registered", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:824
			f := newHoldFixture(t)
			f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
			out := f.signal(c, sessionID, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
			f.waitArmed(t, 1)
			pending(t, out)

			f.register(t, sessionID)
			if err := settled(t, out); err != nil {
				t.Fatal(err)
			}
			answers, ice := f.rec.counts()
			switch c.name {
			case "answer":
				if answers != 1 {
					t.Fatalf("%d answers", answers)
				}
			case "iceCandidates":
				if ice != 1 {
					t.Fatalf("%d iceCandidates", ice)
				}
			default:
				if got := f.rec.delivered(c.name); !slices.Equal(got, []uint16{sessionID}) {
					t.Fatalf("delivered %v", got)
				}
			}
			if got := f.rec.refused(); len(got) != 0 {
				t.Fatalf("refusals %+v", got)
			}
		})
	}
	t.Run("releases a held signal once its session is registered, while the hold remains", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:843
		f := newHoldFixture(t)
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		f.register(t, sessionID)
		if err := settled(t, out); err != nil {
			t.Fatal(err)
		}
		if n := f.clk.Pending(); n != 0 {
			t.Fatalf("%d hold timers left", n)
		}
	})
	// WebRtcTransportRequestorServerTest.ts:858, and WebRtcTransportRequestorServerTest.ts:873 in its Go form: the registration is stored (the
	// table is the one Sessions reads) before the held signal reaches the
	// port, so a signal is never delivered for a registration that did not
	// complete.
	t.Run("emits a held signal only after the session registration committed", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:858, WebRtcTransportRequestorServerTest.ts:873
		clk := clocktest.New(fabrictest.DefaultStart)
		var r *camera.Requestor
		var trackedAtOffer []uint16
		port := &offerProbe{onOffer: func() {
			for _, s := range r.Sessions() {
				trackedAtOffer = append(trackedAtOffer, s.Id)
			}
		}}
		var err error
		r, err = camera.NewRequestor(camera.RequestorConfig{Version: versiontest.Profile(), Port: port, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		f := holdFixture{r: r, rec: &recorder{}, clk: clk}
		r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		f.register(t, sessionID)
		if err := settled(t, out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(trackedAtOffer, []uint16{sessionID}) {
			t.Fatalf("tracked at the offer %v", trackedAtOffer)
		}
	})
	t.Run("refuses a held signal once the hold is disposed and its session is still unknown", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:889
		f := newHoldFixture(t)
		release := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, 99)
		f.register(t, sessionID)
		pending(t, out)

		release()
		wantStatus(t, settled(t, out), contract.StatusNotFound)
		if want := []refusal{{wrdef.Signal("offer"), 99, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)}}; !slices.Equal(f.rec.refused(), want) {
			t.Fatalf("refusals %+v, want %+v", f.rec.refused(), want)
		}
	})
	t.Run("refuses a held signal at once when the hold is disposed without a registration", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:905
		f := newHoldFixture(t)
		release := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		release()
		wantStatus(t, settled(t, out), contract.StatusNotFound)
		if got := f.r.Sessions(); len(got) != 0 {
			t.Fatalf("sessions %+v", got)
		}
	})
	t.Run("keeps holding while another hold for the same peer remains, even if one is disposed twice", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:917
		f := newHoldFixture(t)
		first := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		second := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		first()
		first()
		pending(t, out)

		second()
		wantStatus(t, settled(t, out), contract.StatusNotFound)
	})
	t.Run("refuses a held signal after the hold time from its arrival", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:931
		f := newHoldFixture(t)
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		f.clk.Advance(4 * time.Second)
		out := f.held(t, sessionID)
		f.clk.Advance(4 * time.Second)
		pending(t, out)
		if got := f.rec.refused(); len(got) != 0 {
			t.Fatalf("refusals %+v", got)
		}

		f.clk.Advance(time.Second)
		wantStatus(t, settled(t, out), contract.StatusNotFound)
		if want := []refusal{{wrdef.Signal("offer"), sessionID, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)}}; !slices.Equal(f.rec.refused(), want) {
			t.Fatalf("refusals %+v, want %+v", f.rec.refused(), want)
		}
	})
	t.Run("counts the hold time from the signal's arrival, not restarted by a registration of another session", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:950
		f := newHoldFixture(t)
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		f.clk.Advance(3 * time.Second)
		f.register(t, sessionID+1)
		pending(t, out)
		if got := f.clk.Armed(); !slices.Equal(got, []time.Duration{2 * time.Second}) {
			t.Fatalf("armed %v, want the arrival's timer with 2s left", got)
		}

		f.clk.Advance(2 * time.Second)
		wantStatus(t, settled(t, out), contract.StatusNotFound)
	})
	t.Run("does not hold a signal from another peer node or fabric", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:965
		f := newHoldFixture(t)
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		for _, other := range []struct {
			fabric datatype.FabricIndex
			node   datatype.NodeID
		}{{datatype.FabricIndex(fabric1), 99}, {2, datatype.NodeID(peerNode)}} {
			wantStatus(t, settled(t, f.signal(commandCases[0], sessionID, other.fabric, other.node)), contract.StatusNotFound)
		}
		if n := f.clk.Pending(); n != 0 {
			t.Fatalf("%d hold timers armed", n)
		}
	})
	// The node going offline (WebRtcTransportRequestorServerTest.ts:978), the requestor's endpoint closing
	// (WebRtcTransportRequestorServerTest.ts:1013) and resetting (WebRtcTransportRequestorServerTest.ts:1024) end the holds through one Go hook:
	// the bridge quiesces the server when it leaves the topology or stops.
	t.Run("refuses a held signal when the node goes offline, the endpoint closes or resets", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:978, WebRtcTransportRequestorServerTest.ts:1013, WebRtcTransportRequestorServerTest.ts:1024
		f := newHoldFixture(t)
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		_ = f.r.MatterClose(context.Background())
		wantStatus(t, settled(t, out), contract.StatusNotFound)
		if want := []refusal{{wrdef.Signal("offer"), sessionID, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)}}; !slices.Equal(f.rec.refused(), want) {
			t.Fatalf("refusals %+v, want %+v", f.rec.refused(), want)
		}
	})
	t.Run("does not hold signals with a hold taken before the node went offline", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:990
		f := newHoldFixture(t)
		release := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		_ = f.r.MatterClose(context.Background())
		wantStatus(t, settled(t, f.offer(sessionID)), contract.StatusNotFound)
		release() // a hold the quiesce ended is released without effect
	})
	t.Run("holds signals again after the node comes back online", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1000
		f := newHoldFixture(t)
		_ = f.r.MatterClose(context.Background())
		f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
		out := f.held(t, sessionID)
		f.register(t, sessionID)
		if err := settled(t, out); err != nil {
			t.Fatal(err)
		}
	})
}

// offerProbe is a RequestorPort that runs onOffer at the Offer.
type offerProbe struct{ onOffer func() }

func (p *offerProbe) Offer(context.Context, wrdef.WebRTCSessionStruct, wrdef.OfferRequest) {
	p.onOffer()
}
func (*offerProbe) Answer(context.Context, wrdef.WebRTCSessionStruct, string) {}
func (*offerProbe) IceCandidates(context.Context, wrdef.WebRTCSessionStruct, []wrdef.ICECandidateStruct) {
}
func (*offerProbe) End(context.Context, wrdef.WebRTCSessionStruct, wrdef.WebRTCEndReasonEnum) {}

// blockNextChange makes the requestor's next change wait, once stored,
// until the returned release, so the change holds the requestor's table
// (its publication lock) meanwhile — the Go form of a transaction that
// holds matter.js's lock (holdRequestor WebRtcTransportRequestorServerTest.ts:1184-1199, endHoldingTheLock
// WebRtcTransportRequestorServerTest.ts:1314-1335). A change listener does
// not stand for it: matter.js
// calls its change handlers after the transaction released its locks
// (packages/general/src/transaction/Tx.ts at 2fc8945be: #executeCommit
// finalizes (#finalize, Tx.ts:768), #reset releases the locks Tx.ts:592-597, then succeeded runs
// the post-commit executor Tx.ts:738-743). entered is closed when the change
// waits.
func blockNextChange(r *camera.Requestor) (entered <-chan struct{}, release func()) {
	in, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	camera.SetChangeHeldHook(r, func() {
		first := false
		once.Do(func() { first = true })
		if first {
			close(in)
			<-gate
		}
	})
	var done sync.Once
	return in, func() {
		done.Do(func() { close(gate) })
	}
}

func goEnd(r *camera.Requestor, id uint16) <-chan error {
	out := make(chan error, 1)
	go func() { out <- end(r, datatype.FabricIndex(fabric1), datatype.NodeID(peerNode), id) }()
	return out
}

func wait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	receive(t, "the signal", ch)
}

func ids(sessions []wrdef.WebRTCSessionStruct) []uint16 {
	out := make([]uint16, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, s.Id)
	}
	return out
}

// TestParityMatterJS_RequestorSignalsAgainstChanges is the part of
// "signals invoked through the interaction server" (WebRtcTransportRequestorServerTest.ts:1040-1446) that is
// about the requestor's lock: Go's is the publication lock a change of
// the table holds while it stores.
func TestParityMatterJS_RequestorSignalsAgainstChanges(t *testing.T) { //nolint:gocognit,funlen // one subtest per matter.js case
	session := func(id uint16) wrdef.WebRTCSessionStruct {
		return makeSession(withID(id), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1))
	}
	t.Run("waits for another transaction that holds the requestor before an end removes the session", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1211
		r := newRequestor(t, nil)
		upsert(t, r, session(7))
		entered, release := blockNextChange(r)
		go func() { _ = r.UpsertSession(context.Background(), session(8)) }()
		wait(t, entered)
		ended := goEnd(r, 7)
		pending(t, ended)

		release()
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if got := ids(r.Sessions()); !slices.Equal(got, []uint16{8}) {
			t.Fatalf("sessions %v", got)
		}
	})
	t.Run("ends a session once when the peer sends two ends for it at the same time", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1227
		rec := &recorder{}
		r := newRequestor(t, rec)
		upsert(t, r, session(7))
		entered, release := blockNextChange(r)
		go func() { _ = r.UpsertSession(context.Background(), session(8)) }()
		wait(t, entered)
		first, second := goEnd(r, 7), goEnd(r, 7)
		release()

		var success, notFound int
		for _, err := range []error{settled(t, first), settled(t, second)} {
			if err == nil {
				success++
				continue
			}
			wantStatus(t, err, contract.StatusNotFound)
			notFound++
		}
		if success != 1 || notFound != 1 {
			t.Fatalf("%d successes, %d NOT_FOUND", success, notFound)
		}
		if got := rec.delivered("end"); !slices.Equal(got, []uint16{7}) {
			t.Fatalf("ends %v", got)
		}
		if got := rec.refused(); len(got) != 1 || got[0].sessionID != 7 {
			t.Fatalf("refusals %+v", got)
		}
	})
	t.Run("refuses an end for a session the application removed while the end waited for the requestor", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1253
		rec := &recorder{}
		r := newRequestor(t, rec)
		upsert(t, r, session(7))
		entered, release := blockNextChange(r)
		// One change registers 8 and removes 7, as the other transaction
		// does (upsertSession, WebRtcTransportRequestorServerTest.ts:1191;
		// removeSession, WebRtcTransportRequestorServerTest.ts:1263-1265).
		go func() {
			_ = r.SetAttributes(context.Background(), specbase.Values{wrdef.AttrCurrentSessions: spec.List[wrdef.WebRTCSessionStruct]{session(8)}})
		}()
		wait(t, entered)
		ended := goEnd(r, 7)
		release()

		wantStatus(t, settled(t, ended), contract.StatusNotFound)
		if got := rec.delivered("end"); len(got) != 0 {
			t.Fatalf("ends %v", got)
		}
		if got := ids(r.Sessions()); !slices.Equal(got, []uint16{8}) {
			t.Fatalf("sessions %v", got)
		}
	})
	t.Run("registers a session once a signal handler that holds the requestor commits", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1356
		r := newRequestor(t, nil)
		upsert(t, r, session(5))
		entered, release := blockNextChange(r)
		ended := goEnd(r, 5)
		wait(t, entered)
		registered := make(chan error, 1)
		go func() { registered <- r.UpsertSession(context.Background(), session(7)) }()
		pending(t, registered)

		release()
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if err := settled(t, registered); err != nil {
			t.Fatal(err)
		}
		if got := ids(r.Sessions()); !slices.Equal(got, []uint16{7}) {
			t.Fatalf("sessions %v", got)
		}
	})
	t.Run("removes a session once a signal handler that holds the requestor commits", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1368
		r := newRequestor(t, nil)
		upsert(t, r, session(5), session(7))
		entered, release := blockNextChange(r)
		ended := goEnd(r, 5)
		wait(t, entered)
		removed := make(chan error, 1)
		go func() {
			r.RemoveSession(context.Background(), wrdef.KeyOf(session(7)))
			removed <- nil
		}()
		pending(t, removed)

		release()
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		_ = settled(t, removed)
		if got := r.Sessions(); len(got) != 0 {
			t.Fatalf("sessions %+v", got)
		}
	})
	// Go's Offer waits for the End's removal (the delivery lock the End
	// holds through its change) and then looks its session up.
	t.Run("refuses an offer for a session whose end commits while the offer arrives", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1416
		rec := &recorder{}
		r := newRequestor(t, rec)
		upsert(t, r, session(7))
		entered, release := blockNextChange(r)
		ended := goEnd(r, 7)
		wait(t, entered)
		offered := make(chan error, 1)
		go func() {
			_, err := r.MatterInvoke(peer(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)), wrdef.CmdOffer, wrdef.OfferRequest{WebRtcSessionId: 7, Sdp: "offer"})
			offered <- err
		}()
		pending(t, offered)
		release()

		wantStatus(t, settled(t, offered), contract.StatusNotFound)
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if got := rec.delivered("offer"); len(got) != 0 {
			t.Fatalf("offers %v", got)
		}
	})
}

// TestParityMatterJS_RequestorHeldSignalsOverTheWire is the part of
// "signals invoked through the interaction server" (WebRtcTransportRequestorServerTest.ts:1040-1446) that runs
// through the interaction server: the provider's signals reach the
// requestor over a CASE session while the host holds the provider's
// signals, on a site on the system clock. The requestor's hold timer runs
// on a fake clock that is never moved, so a held signal waits until its
// registration whatever the machine's speed, and a signal that waited
// behind it would never settle.
func TestParityMatterJS_RequestorHeldSignalsOverTheWire(t *testing.T) {
	rec := &recorder{}
	r, err := camera.NewRequestor(camera.RequestorConfig{Version: versiontest.Profile(), Port: rec, Clock: clocktest.New(fabrictest.DefaultStart)})
	if err != nil {
		t.Fatal(err)
	}
	_, pair, ep := cameraPairOn(t, r, clock.System{})
	ctx := wireCtx(t)
	fabs, err := pair.Device.Node().Store().ListFabrics(ctx)
	if err != nil || len(fabs) == 0 {
		t.Fatalf("fabrics %v, %v", fabs, err)
	}
	own := fabs[0].FabricIndex
	ctrl := bridgetest.DefaultControllerNodeID
	register := func(id uint16) {
		t.Helper()
		upsert(t, r, makeSession(withID(id), withPeer(ctrl), withFabric(uint8(own))))
	}
	invoke := func(cmd datatype.CommandID, fields spec.Encodable) <-chan error {
		out := make(chan error, 1)
		go func() {
			res, err := fabrictest.Invoke(ctx, pair, datatype.EndpointNumber(ep), spec.CustomRequest{Cluster: wrdef.ClusterID, Command: cmd, Fields: fields})
			if err == nil && res.Status != contract.StatusSuccess {
				err = fmt.Errorf("status %s", res.Status)
			}
			out <- err
		}()
		return out
	}
	held := func(t *testing.T, out <-chan error) {
		t.Helper()
		quiet(t, "the held signal", out, 300)
	}

	t.Run("delivers an offer the provider invokes before its response is processed", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1174
		release := r.HoldUnknownSignals(own, ctrl)
		defer release()
		offered := invoke(wrdef.CmdOffer, wrdef.OfferRequest{WebRtcSessionId: 7, Sdp: "offer"})
		held(t, offered)
		register(7)
		if err := settled(t, offered); err != nil {
			t.Fatal(err)
		}
		if got := rec.delivered("offer"); !slices.Equal(got, []uint16{7}) {
			t.Fatalf("offers %v", got)
		}
	})
	t.Run("removes the session for an end the provider invokes before its response is processed", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1276
		release := r.HoldUnknownSignals(own, ctrl)
		defer release()
		ended := invoke(wrdef.CmdEnd, wrdef.EndRequest{WebRtcSessionId: 9, Reason: userHangup})
		held(t, ended)
		register(9)
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if got := rec.delivered("end"); !slices.Equal(got, []uint16{9}) {
			t.Fatalf("ends %v", got)
		}
		if slices.Contains(ids(r.Sessions()), 9) {
			t.Fatalf("sessions %v", ids(r.Sessions()))
		}
	})
	// The two signals share the controller's one CASE session, whose
	// messages the device handles in arrival order: the held offer hands
	// the session's turn on, or the candidates would wait behind it until
	// its hold time ran out.
	t.Run("does not hold a signal for another session behind a held one", func(t *testing.T) { // WebRtcTransportRequestorServerTest.ts:1401
		register(5)
		release := r.HoldUnknownSignals(own, ctrl)
		defer release()
		offered := invoke(wrdef.CmdOffer, wrdef.OfferRequest{WebRtcSessionId: 11, Sdp: "offer"})
		held(t, offered)
		_, iceBefore := rec.counts()

		candidates := invoke(wrdef.CmdIceCandidates, wrdef.IceCandidatesRequest{
			WebRtcSessionId: 5,
			IceCandidates:   []wrdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("0"), SdpmLineIndex: spec.ValueOf[uint16](0)}},
		})
		if err := receive(t, "the candidates, not behind the held offer", candidates); err != nil {
			t.Fatal(err)
		}
		if _, ice := rec.counts(); ice != iceBefore+1 {
			t.Fatalf("%d iceCandidates, want %d", ice, iceBefore+1)
		}
		held(t, offered)

		register(11)
		if err := settled(t, offered); err != nil {
			t.Fatal(err)
		}
	})
}
