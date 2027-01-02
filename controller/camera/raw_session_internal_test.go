// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
)

// The module's part of the raw route in matterjs-server's
// packages/ws-controller/test/WebSocketCredentialsApiTest.ts at 9df552b: the id
// of the session an offer opens comes ahead of its events (:745,
// "sends a new raw-route session's"; :769, "drops a raw-route session's held"; :830, "holds nothing for a raw-route re-offer"; :850, "does not
// hold the end"), which connection gets which event being the host's (:794,
// webrtc_callback), and candidates for a session (:1056, "splits candidates for an
// open session"; :1159, "tries every invoke after a refused"; :1169, "sends no
// further invoke").

var psKey = sessionKey{target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9}

func (f *psFixture) rawProvider(t *testing.T) *Provider {
	t.Helper()
	return &Provider{s: f.svc, node: cmdErrNode(t), t: psKey.target}
}

// TestSessionOpenedComesBeforeTheFirstSignal: a camera that answers inside its
// ProvideOffer handling, ahead of the response; the host has the session's id
// before the signal (:745).
func TestSessionOpenedComesBeforeTheFirstSignal(t *testing.T) {
	t.Parallel()
	held := make(chan struct{}, 1)
	answers := make(chan error, 1)
	d := newDevSiteWith(t, false, func(d *devSite) {
		d.port.duringOffer = func(ctx context.Context, session wpdef.WebRTCSessionStruct) {
			if err := d.provider().UpsertSession(context.WithoutCancel(ctx), session); err != nil {
				answers <- err
				return
			}
			go func() { answers <- d.provider().Answer(context.Background(), session.Id, psAnswer) }()
			select {
			case <-held:
			case <-ctx.Done():
			}
		}
	}, func(cfg *controller.Config) { cfg.Clock = heldClock{Clock: cfg.Clock, held: held} })
	d.startService()
	p, err := d.svc.Provider(d.n, d.ep)
	if err != nil {
		t.Fatal(err)
	}
	var opened []uint16
	d.run(func(ctx context.Context) error {
		resp, _, err := p.ProvideOffer(ctx, rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{SessionOpened: func(_ context.Context, id uint16) {
			if early := d.signals(); len(early) != 0 {
				t.Errorf("%d signals ahead of the id", len(early))
			}
			opened = append(opened, id)
		}})
		if err != nil {
			return err
		}
		if !slices.Equal(opened, []uint16{resp.WebRtcSessionId}) {
			return fmt.Errorf("opened %v, want the response's %d", opened, resp.WebRtcSessionId)
		}
		return <-answers
	})
	d.eventually("the Answer at the observer", func() bool {
		return slices.ContainsFunc(d.signals(), func(s controller.CameraSignal) bool {
			return s.Kind == controller.CameraSignalAnswer && s.Session.Id == opened[0]
		})
	})
}

func TestSessionOpenedIsForTheSessionAnOfferOpened(t *testing.T) {
	t.Run("either offer command tells its session's id, before the requestor takes it", func(t *testing.T) {
		f := newPSFixture()
		p := f.rawProvider(t)
		var opened []uint16
		opts := OfferOptions{SessionOpened: func(_ context.Context, id uint16) {
			if len(f.sessions()) != 0 {
				t.Error("the requestor has the session already")
			}
			opened = append(opened, id)
		}}
		if _, _, err := p.ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), opts); err != nil {
			t.Fatal(err)
		}
		f.svc.ps.removeTracked(psKey)
		if _, err := p.SolicitOffer(t.Context(), wpdef.SolicitOfferRequest{StreamUsage: 3, VideoStreams: &[]uint16{1}}, opts); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(opened, []uint16{9, 9}) {
			t.Errorf("opened %v, want 9 from each", opened)
		}
	})
	t.Run("a re-offer and a refused offer tell none", func(t *testing.T) { // :830, :769
		f := newPSFixture()
		p := f.rawProvider(t)
		opts := OfferOptions{SessionOpened: func(_ context.Context, id uint16) { t.Errorf("opened %d", id) }}
		if _, _, err := p.ProvideOffer(t.Context(), wpdef.ProvideOfferRequest{WebRtcSessionId: spec.ValueOf[uint16](9), Sdp: psOffer}, opts); err != nil {
			t.Fatal(err)
		}
		f.respond = func(string) (any, error) { return nil, statusErr(contract.StatusResourceExhausted) }
		if _, _, err := p.ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), opts); err == nil {
			t.Error("the refused offer succeeded")
		}
	})
	t.Run("the end of a lost session that had the id comes first", func(t *testing.T) { // :850
		f := newPSFixture()
		var order []string
		f.svc.cfg.Observer.SessionEnded = func(_ context.Context, e SessionEnd) { order = append(order, "ended "+string(e.Cause)) }
		f.openManaged(t)
		if _, _, err := f.rawProvider(t).ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{SessionOpened: func(context.Context, uint16) { order = append(order, "opened") }}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(order, []string{"ended camera_restarted", "opened"}) {
			t.Errorf("order %q", order)
		}
	})
	t.Run("a panic of it leaves the offer as it is", func(t *testing.T) {
		f := newPSFixture()
		resp, _, err := f.rawProvider(t).ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{SessionOpened: func(context.Context, uint16) { panic("host") }})
		if err != nil || resp.WebRtcSessionId != 9 || len(f.sessions()) != 1 {
			t.Errorf("session %d, %v; the requestor holds %d", resp.WebRtcSessionId, err, len(f.sessions()))
		}
	})
}

// openManaged opens session 9 as one of the registry and the requestor.
func (f *psFixture) openManaged(t *testing.T) *lifecycle {
	t.Helper()
	r := f.svc.m.sessions
	s := beginAt(r, psKey.nodeID, psKey.endpointID, "host", "")
	if _, err := f.svc.ps.establish(t.Context(), psKey.target, offerOf(psOfferRequest(nil)), func(id uint16) *lifecycle {
		r.established(s, id)
		return s
	}); err != nil {
		t.Fatal(err)
	}
	if got := r.track(s); got != trackAccepted {
		t.Fatalf("track = %v", got)
	}
	r.finish(s)
	return s
}

// threeSends are candidates that take three commands.
func threeSends() []wpdef.ICECandidateStruct {
	half := iceCandidatesByteBudget/2 + 1
	return []wpdef.ICECandidateStruct{sigCandidateOfBytes(half, "a0"), sigCandidateOfBytes(half, "a1"), sigCandidateOfBytes(half, "a2")}
}

// candidateLink has the service's commands answered by answer, which gets the
// number of the command, and returns the labels sent.
func candidateLink(f *psFixture, answer func(n int) error) func() []string {
	var sent []string
	f.svc.io = &clientIO{link: &scriptedLink{send: func(_ context.Context, _ target, _ datatype.ClusterID, _ datatype.CommandID, fields spec.Encodable) (any, error) {
		for _, c := range fields.(wpdef.ProvideIceCandidatesRequest).IceCandidates {
			sent = append(sent, c.Candidate[:2])
		}
		return nil, answer(len(sent) - 1)
	}}}
	return func() []string { return sent }
}

// TestCandidatesStopWithTheirSession: both forms try every command and answer
// the first failure (:1159), and stop once the session they were sent for has
// ended (:1169), however it ended; an id the service holds no session for gets
// every command.
func TestCandidatesStopWithTheirSession(t *testing.T) {
	busy := statusErr(contract.StatusBusy)
	byID := func(t *testing.T, f *psFixture) error {
		t.Helper()
		return f.svc.provideICECandidates(t.Context(), cmdErrNode(t), psKey, threeSends(), f.svc.endOf(psKey))
	}
	managed := func(t *testing.T, f *psFixture) { t.Helper(); f.openManaged(t) }
	raw := func(t *testing.T, f *psFixture) {
		t.Helper()
		if _, _, err := f.rawProvider(t).ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	peerEnd := func(t *testing.T, f *psFixture) {
		t.Helper()
		s := f.sessions()[0]
		f.svc.onSignal(t.Context(), controller.CameraSignal{Kind: controller.CameraSignalEnd, Session: s})
	}
	nothing := func(*testing.T, *psFixture) {}
	for _, c := range []struct {
		name  string
		open  func(*testing.T, *psFixture)
		after func(*testing.T, *psFixture) // during the first command
		first error
		want  error
		sent  int
	}{
		{"a managed session that stays", managed, nothing, nil, nil, 3},
		{"a refused first command", managed, nothing, busy, busy, 3},
		{"a managed session the camera ends", managed, peerEnd, nil, ErrSessionEnded, 1},
		{"a managed session whose id is given anew", managed, raw, nil, ErrSessionEnded, 1},
		{"a raw session that stays", raw, nothing, nil, nil, 3},
		{"a raw session the camera ends", raw, peerEnd, nil, ErrSessionEnded, 1},
		{"a raw session whose id is given anew", raw, raw, nil, ErrSessionEnded, 1},
		{"a refusal before the end", raw, peerEnd, busy, busy, 1},
		{"an id of no session", nothing, nothing, busy, busy, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newPSFixture()
			c.open(t, f)
			sent := candidateLink(f, func(n int) error {
				if n > 0 {
					return nil
				}
				c.after(t, f)
				return c.first
			})
			if err := byID(t, f); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if got := sent(); !slices.Equal(got, []string{"a0", "a1", "a2"}[:c.sent]) {
				t.Errorf("sent %q, want the first %d", got, c.sent)
			}
		})
	}
	t.Run("a Session that ended sends nothing, also when its id names another", func(t *testing.T) {
		f := newPSFixture()
		s := &Session{Node: cmdErrNode(t), ID: 9, life: f.openManaged(t), svc: f.svc, t: psKey.target}
		raw(t, f)
		sent := candidateLink(f, func(int) error { return nil })
		err := s.ProvideICECandidates(t.Context(), threeSends())
		if _, status := deviceStatusOf(err); !errors.Is(err, ErrSessionEnded) || status {
			t.Errorf("err = %v, want ErrSessionEnded and no status", err)
		}
		if got := sent(); len(got) != 0 {
			t.Errorf("sent %q", got)
		}
		answers := 0
		f.svc.io = &clientIO{link: &scriptedLink{send: func(context.Context, target, datatype.ClusterID, datatype.CommandID, spec.Encodable) (any, error) {
			answers++
			return nil, nil
		}}}
		if err := s.ProvideAnswer(t.Context(), psOffer); !errors.Is(err, ErrSessionEnded) || answers != 0 {
			t.Errorf("ProvideAnswer = %v after %d commands, want ErrSessionEnded after none", err, answers)
		}
	})
	t.Run("a given-up offer leaves no record", func(t *testing.T) {
		f := newPSFixture()
		f.held = func(any) error { return errors.New("cut") }
		if _, err := f.establish(t, psKey.endpointID, psOfferRequest(nil)); err == nil {
			t.Fatal("the offer succeeded")
		}
		if n := len(f.svc.ps.records); n != 0 {
			t.Errorf("%d records", n)
		}
	})
}

// TestOfferLeftOnTheCameraIsSwept: an endpoint that was swept gets another sweep
// for a session an offer may have left on the camera, in whichever later report
// the camera lists it.
func TestOfferLeftOnTheCameraIsSwept(t *testing.T) {
	timeout := errors.New("no answer")
	turns := func(r *wpdef.ProvideOfferRequest) {
		r.IceServers = &[]wpdef.ICEServerStruct{{Urls: []string{"turns:turn.example.org"}}}
	}
	ends := func(f *psFixture) int {
		n := 0
		for _, c := range f.callsNow() {
			if strings.HasPrefix(c, callEndSession) {
				n++
			}
		}
		return n
	}
	for _, c := range []struct {
		name    string
		offer   func(*wpdef.ProvideOfferRequest)
		respond func(offers int, command string) (any, error)
		late    bool
		before  int // EndSessions of the offer itself
		swept   int
	}{
		{"no answer", nil, func(int, string) (any, error) { return nil, timeout }, false, 0, 1},
		{"an answer without a session", nil, func(int, string) (any, error) { return nil, nil }, false, 0, 1},
		{"an answer after the offer gave up", nil, func(int, string) (any, error) { return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil }, true, 0, 1},
		{"no answer to the offer sent again with the time", turns, func(n int, _ string) (any, error) {
			if n == 1 {
				return nil, statusErr(contract.StatusInvalidInState)
			}
			return nil, timeout
		}, false, 0, 1},
		{"an untrackable session whose end fails", func(r *wpdef.ProvideOfferRequest) { r.StreamUsage = nil }, func(_ int, command string) (any, error) {
			if command == callEndSession {
				return nil, statusErr(contract.StatusBusy)
			}
			return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil
		}, false, 1, 1},
		{"a refusal", nil, func(int, string) (any, error) { return nil, statusErr(contract.StatusResourceExhausted) }, false, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newPSFixture()
			f.batch()
			offers := 0
			f.respond = func(command string) (any, error) {
				if command != callEndSession {
					offers++
				}
				return c.respond(offers, command)
			}
			if c.late {
				f.lateErr = timeout
			}
			if _, err := f.establish(t, psKey.endpointID, psOfferRequest(c.offer)); err == nil {
				t.Fatal("the offer succeeded")
			}
			if f.late != nil {
				f.late()
			}
			if got := ends(f); got != c.before {
				t.Fatalf("%d EndSessions of the offer, want %d", got, c.before)
			}
			f.respond = nil
			f.batch() // a report built before the camera lists the session
			f.batch()
			f.setCamera(psKey.endpointID, []sessionPeer{{9, datatype.NodeID(psServer)}})
			f.batch()
			if got := ends(f) - c.before; got != c.swept {
				t.Errorf("%d EndSessions of the sweep, want %d", got, c.swept)
			}
		})
	}
}

// TestMissedSessionSweep are the bounds of a sweep that follows every batch.
func TestMissedSessionSweep(t *testing.T) {
	node := datatype.NodeID(wCamera)
	t.Run("waits for an offer under way, and spares its session", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.sweepAgain(tTarget5())
		f.set(datatype.EndpointNumber(wEndpoint), ours(7, 8))
		_, _ = establishingDo(w, tTarget5(), func() (struct{}, error) {
			w.reportCompleted(node)
			w.wait()
			wantEnded(t, f)
			f.mu.Lock()
			f.requestor[8] = true
			f.mu.Unlock()
			return struct{}{}, nil
		})
		w.reportCompleted(node)
		w.wait()
		wantEnded(t, f, 7)
	})
	t.Run("stops for an offer that comes between two ends", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(7, 8, 9))
		f.endGate = make(chan struct{})
		w.reportCompleted(node)
		for begun := 0; begun == 0; _, _, begun = f.snapshot() { // until the sweep is at 7
			runtime.Gosched()
		}
		_, _ = establishingDo(w, tTarget5(), func() (struct{}, error) {
			close(f.endGate)
			w.wait()
			wantEnded(t, f, 7)
			f.mu.Lock()
			f.requestor[8] = true // the camera gives the offer's session the id
			f.mu.Unlock()
			return struct{}{}, nil
		})
		f.set(datatype.EndpointNumber(wEndpoint), ours(8, 9))
		w.reportCompleted(node)
		w.wait()
		wantEnded(t, f, 7, 9)
	})
	t.Run("ends a second missed session after the first", func(t *testing.T) {
		f, w, clk, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.sweepAgain(tTarget5())
		for _, id := range []uint16{7, 8} {
			f.set(datatype.EndpointNumber(wEndpoint), ours(id))
			w.reportCompleted(node)
			w.wait()
			clk.Advance(leftoverSweepRetryDelay)
		}
		wantEnded(t, f, 7, 8)
	})
	t.Run("leaves a camera that lists a session it does not know", func(t *testing.T) {
		f, w, clk, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.sweepAgain(tTarget5())
		f.set(datatype.EndpointNumber(wEndpoint), ours(7))
		f.endFailure = statusErr(contract.StatusNotFound)
		for range maxFailedLeftoverSweeps + 2 {
			w.reportCompleted(node)
			w.wait()
			clk.Advance(leftoverSweepRetryDelay)
		}
		if _, _, n := f.snapshot(); n != maxFailedLeftoverSweeps {
			t.Errorf("attempts = %d, want %d", n, maxFailedLeftoverSweeps)
		}
	})
}
