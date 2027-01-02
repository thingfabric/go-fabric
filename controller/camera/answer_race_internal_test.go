// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	clustercamera "thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/datatype"
)

// Issue 464: the camera sends its Answer as soon as its ProvideOfferResponse
// is out, on the same CASE session, and the controller's served requestor
// answers NOT_FOUND to an Answer that comes before it has the session
// (cluster/camera Requestor.findSessionStrict, matter.js
// WebRtcTransportRequestorServer.ts:320-336 at 2fc8945be, #sessionOrRefuse).
// These cases run the real requestor behind the session layer: the Answer is
// invoked on it with the camera's CASE subject at the points of newSession the
// issue names.

// raceRequestor is the controller's requestor as the session layer sees it
// (client_io.go's requestor), with a seam after the requestor took the
// session: the end of newSession's establishing step.
type raceRequestor struct {
	requestor
	afterUpsert func(wrdef.WebRTCSessionStruct)
}

func (r raceRequestor) upsert(_ context.Context, s wrdef.WebRTCSessionStruct) error {
	if err := r.requestor.upsert(context.Background(), s); err != nil {
		return err
	}
	if r.afterUpsert != nil {
		r.afterUpsert(s)
	}
	return nil
}

// racePort is the requestor's port as the controller's cameraPort wires
// it: every Answer goes to the service's signal routing; refusals are
// recorded.
type racePort struct {
	svc *Service

	mu      sync.Mutex
	refused []uint16
}

func (p *racePort) Offer(context.Context, wrdef.WebRTCSessionStruct, wrdef.OfferRequest) {}

func (p *racePort) Answer(_ context.Context, s wrdef.WebRTCSessionStruct, sdp string) {
	p.svc.onSignal(context.Background(), controller.CameraSignal{Kind: controller.CameraSignalAnswer, Session: s, SDP: sdp})
}

func (p *racePort) IceCandidates(context.Context, wrdef.WebRTCSessionStruct, []wrdef.ICECandidateStruct) {
}

func (p *racePort) End(context.Context, wrdef.WebRTCSessionStruct, wrdef.WebRTCEndReasonEnum) {}

func (p *racePort) Refused(_ context.Context, _ wrdef.Signal, id uint16, _ datatype.FabricIndex, _ datatype.NodeID) {
	p.mu.Lock()
	p.refused = append(p.refused, id)
	p.mu.Unlock()
}

func (p *racePort) refusals() []uint16 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.refused)
}

// cameraAnswers invokes the camera's Answer on the requestor, as its CASE
// session to this controller does (psCamera on psFabric).
func cameraAnswers(r *clustercamera.Requestor, id uint16) error {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(psFabric), NodeID: datatype.NodeID(psCamera)})
	_, err := r.MatterInvoke(ctx, wrdef.CmdAnswer, wrdef.AnswerRequest{WebRtcSessionId: id, Sdp: psAnswer})
	return err
}

// raceFixture is the provider-sessions fixture with the real requestor.
func raceFixture(t *testing.T) (*psFixture, *racePort, *clustercamera.Requestor, *raceRequestor) {
	t.Helper()
	return raceFixtureOn(t, clock.System{})
}

// raceFixtureOn is raceFixture with the clock a held signal's wait runs on.
func raceFixtureOn(t *testing.T, clk clock.Clock) (*psFixture, *racePort, *clustercamera.Requestor, *raceRequestor) {
	t.Helper()
	f := newPSFixture()
	port := &racePort{svc: f.svc}
	r, err := clustercamera.NewRequestor(clustercamera.RequestorConfig{Version: versiontest.Profile(), Port: port, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	rr := &raceRequestor{requestor: requestor{r: r}}
	f.svc.ps.requestor = rr
	return f, port, r, rr
}

// startEstablishing is Service.StartStream's establishing closure
// (session.go): the session is the service's from the id on.
func startEstablishing(f *psFixture, sess *Session) func(uint16) {
	return func(id uint16) {
		sess.ID = id
		f.svc.mu.Lock()
		f.svc.sessions[sessionKey{target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, id}] = sess
		f.svc.mu.Unlock()
	}
}

// awaitSessionSignal is the session's next signal; its mailbox hands it
// over from a goroutine of its own.
func awaitSessionSignal(t *testing.T, sess *Session) controller.CameraSignal {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case sig := <-sess.Signals():
		return sig
	case <-timer.C:
		t.Fatal("the Answer did not reach the session's signals")
		return controller.CameraSignal{}
	}
}

func TestCameraAnswerAtEstablishing(t *testing.T) {
	t.Run("an Answer served at the end of the establishing step reaches the session's signals", func(t *testing.T) {
		f, port, r, rr := raceFixture(t)
		sess := &Session{box: newMailbox(t.Context(), nil)}
		var answerErr error
		answered := false
		rr.afterUpsert = func(s wrdef.WebRTCSessionStruct) {
			// newSession is held here: the requestor holds the session,
			// newSession has not returned.
			answered = true
			answerErr = cameraAnswers(r, s.Id)
		}
		if _, err := f.svc.ps.establish(context.Background(), target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, provideOffer(psOfferRequest(nil)), unregistered(startEstablishing(f, sess))); err != nil {
			t.Fatal(err)
		}
		if !answered || answerErr != nil {
			t.Fatalf("the Answer at the end of the establishing step: invoked %v, err %v", answered, answerErr)
		}
		if got := port.refusals(); len(got) != 0 {
			t.Fatalf("the requestor refused %v", got)
		}
		if sig := awaitSessionSignal(t, sess); sig.Kind != controller.CameraSignalAnswer || sig.Session.Id != 9 || sig.SDP != psNarrowed {
			t.Errorf("the session's signal %+v", sig)
		}
	})
	t.Run("the establishing step runs establishing, the offer and the requestor's upsert back to back", func(t *testing.T) {
		f, _, _, rr := raceFixture(t)
		var steps []string
		rr.afterUpsert = func(s wrdef.WebRTCSessionStruct) {
			if _, ok := f.svc.ps.offerOf(f.svc.ps.key(target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, s.Id)); ok {
				steps = append(steps, "offer")
			}
			steps = append(steps, "upsert")
		}
		establishing := func(id uint16) {
			if f.svc.ps.tracks(f.svc.ps.key(target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, id)) {
				steps = append(steps, "held-before-establishing")
			}
			steps = append(steps, "establishing")
		}
		if _, err := f.svc.ps.establish(context.Background(), target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, provideOffer(psOfferRequest(nil)), unregistered(establishing)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(steps, []string{"establishing", "offer", "upsert"}) {
			t.Errorf("steps %v", steps)
		}
	})
	t.Run("an Answer before the requestor holds the session waits for it", func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		f, port, r, _ := raceFixtureOn(t, clk)
		var out <-chan error
		establishing := func(id uint16) { out = earlyAnswer(t, clk, r, id) }
		if _, err := f.svc.ps.establish(context.Background(), target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, provideOffer(psOfferRequest(nil)), unregistered(establishing)); err != nil {
			t.Fatal(err)
		}
		if err := answered(t, out); err != nil {
			t.Fatalf("the early Answer: %v", err)
		}
		if got := port.refusals(); len(got) != 0 {
			t.Errorf("refusals %v", got)
		}
	})
}

// earlyAnswer sends the camera's Answer while the caller stands in for the
// camera, ahead of its response, and returns once the requestor holds it or
// has answered it. clk is the requestor's: a held signal arms its only timer.
func earlyAnswer(t *testing.T, clk *clocktest.Fake, r *clustercamera.Requestor, id uint16) <-chan error {
	t.Helper()
	out := make(chan error, 1)
	go func() { out <- cameraAnswers(r, id) }()
	for deadline := time.Now().Add(10 * time.Second); clk.Pending() == 0 && len(out) == 0; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Error("the Answer was neither held nor answered")
			break
		}
	}
	return out
}

// answered is the outcome of an earlyAnswer. The clock stands still, so a
// signal that would wait for its limit fails here.
func answered(t *testing.T, out <-chan error) error {
	t.Helper()
	if out == nil {
		t.Fatal("the camera got no offer")
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-out:
		return err
	case <-timer.C:
		t.Fatal("the Answer is still held")
		return nil
	}
}

func isNotFound(err error) bool {
	var status *spec.StatusError
	return errors.As(err, &status) && status.Status == contract.StatusNotFound
}

// TestCameraAnswerBeforeTheResponseParityMatterjsServer is the camera that
// signals while it handles the offer, describe("camera signals before the
// ProvideOffer response") (WebRtcProviderDeviceTest.ts:282-345, matterjs-server
// at 9df552b), against the served requestor, with the untracked re-offer and
// the offer whose session is not kept beside its cases.
func TestCameraAnswerBeforeTheResponseParityMatterjsServer(t *testing.T) {
	at := target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("relays the camera's answer once the session is registered", func(t *testing.T) {
		clk := clocktest.New(start)
		f, port, r, _ := raceFixtureOn(t, clk)
		sess := &Session{box: newMailbox(t.Context(), nil)}
		var out <-chan error
		f.respond = func(string) (any, error) {
			out = earlyAnswer(t, clk, r, 9)
			return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil
		}
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), unregistered(startEstablishing(f, sess))); err != nil {
			t.Fatal(err)
		}
		if err := answered(t, out); err != nil {
			t.Fatalf("the Answer ahead of the response: %v", err)
		}
		if got := port.refusals(); len(got) != 0 {
			t.Errorf("the requestor refused %v", got)
		}
		if sig := awaitSessionSignal(t, sess); sig.Kind != controller.CameraSignalAnswer || sig.Session.Id != 9 || sig.SDP != psNarrowed {
			t.Errorf("the session's signal %+v", sig)
		}
	})
	t.Run("relays the answer to a re-offer of a session the requestor does not have", func(t *testing.T) {
		clk := clocktest.New(start)
		f, port, r, _ := raceFixtureOn(t, clk)
		var out <-chan error
		f.respond = func(string) (any, error) {
			out = earlyAnswer(t, clk, r, 9)
			return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil
		}
		if _, err := f.svc.ps.establish(context.Background(), at, reOffer9(), nil); err != nil {
			t.Fatal(err)
		}
		if err := answered(t, out); err != nil {
			t.Fatalf("the Answer ahead of the response: %v", err)
		}
		if got := port.refusals(); len(got) != 0 {
			t.Errorf("the requestor refused %v", got)
		}
	})
	for _, c := range []struct {
		name string
		o    offer
	}{
		{"refuses the camera's answer with NOT_FOUND right away when the offer fails", provideOffer(psOfferRequest(nil))},
		{"refuses the answer to a refused re-offer right away", reOffer9()},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk := clocktest.New(start)
			f, port, r, _ := raceFixtureOn(t, clk)
			var out <-chan error
			f.respond = func(string) (any, error) {
				out = earlyAnswer(t, clk, r, 9)
				return nil, &interaction.StatusError{Status: contract.StatusInvalidInState}
			}
			if _, err := f.svc.ps.establish(context.Background(), at, c.o, nil); err == nil {
				t.Fatal("the refused offer succeeded")
			}
			if err := answered(t, out); !isNotFound(err) {
				t.Fatalf("the Answer during the offer answered %v, want NOT_FOUND", err)
			}
			if got := port.refusals(); !slices.Equal(got, []uint16{9}) {
				t.Errorf("refusals %v", got)
			}
		})
	}
	t.Run("refuses a held answer before the untrackable session is ended", func(t *testing.T) {
		clk := clocktest.New(start)
		f, _, r, _ := raceFixtureOn(t, clk)
		var out <-chan error
		var atEnd error
		f.respond = func(command string) (any, error) {
			if command == callEndSession {
				atEnd = answered(t, out)
				return nil, nil //nolint:nilnil // EndSession is answered by a status alone
			}
			out = earlyAnswer(t, clk, r, 9)
			return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil
		}
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(func(q *wpdef.ProvideOfferRequest) { q.StreamUsage = nil })), nil); err == nil {
			t.Fatal("the untrackable session was established")
		}
		if !isNotFound(atEnd) {
			t.Errorf("the Answer at the EndSession answered %v, want NOT_FOUND", atEnd)
		}
	})
}

// TestCameraAnswerAtArrival: the session is registered when the response
// arrives, on the receive path, before newSession reads the invoke's
// result (issue 464, the queue notifier of client.InvokeOptions
// .ResponseArrived).
func TestCameraAnswerAtArrival(t *testing.T) {
	at := target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}
	t.Run("an Answer served between the response's arrival and newSession's result reaches the session's signals", func(t *testing.T) {
		f, port, r, _ := raceFixture(t)
		sess := &Session{box: newMailbox(t.Context(), nil)}
		var answerErr error
		f.held = func(any) error {
			// newSession is held here: the response arrived, the invoke
			// has not returned it.
			answerErr = cameraAnswers(r, 9)
			return nil
		}
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), unregistered(startEstablishing(f, sess))); err != nil {
			t.Fatal(err)
		}
		if answerErr != nil {
			t.Fatalf("the Answer after the arrival answered %v", answerErr)
		}
		if got := port.refusals(); len(got) != 0 {
			t.Fatalf("the requestor refused %v", got)
		}
		if sig := awaitSessionSignal(t, sess); sig.Kind != controller.CameraSignalAnswer || sig.Session.Id != 9 || sig.SDP != psNarrowed {
			t.Errorf("the session's signal %+v", sig)
		}
	})
	t.Run("the session is registered once, at its arrival", func(t *testing.T) {
		f, _, _, rr := raceFixture(t)
		var steps []string
		f.held = func(any) error { steps = append(steps, "result"); return nil }
		rr.afterUpsert = func(wrdef.WebRTCSessionStruct) { steps = append(steps, "upsert") }
		establishing := func(uint16) { steps = append(steps, "establishing") }
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), unregistered(establishing)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(steps, []string{"establishing", "upsert", "result"}) {
			t.Errorf("steps %v", steps)
		}
	})
	t.Run("a result naming another session than its arrival is refused, and both sessions ended", func(t *testing.T) {
		f, _, _, _ := raceFixture(t)
		f.arrival = wpdef.ProvideOfferResponse{WebRtcSessionId: 7}
		var local *StackError
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), nil); !errors.As(err, &local) {
			t.Fatalf("err %v, want a stack error", err)
		}
		if f.svc.ps.tracks(f.svc.ps.key(at, 7)) || f.svc.ps.tracks(f.svc.ps.key(at, 9)) {
			t.Error("the requestor kept a session")
		}
		if _, ok := f.svc.ps.offerOf(f.svc.ps.key(at, 7)); ok {
			t.Error("the arrival's offer was not withdrawn")
		}
		if !raceEnded(f, 7) || !raceEnded(f, 9) {
			t.Errorf("the arrival's and the result's sessions were not both ended: %v", f.calls)
		}
	})
	t.Run("an invoke that fails after the arrival ends the session and drops it from the requestor", func(t *testing.T) {
		f, _, _, _ := raceFixture(t)
		cut := errors.New("the exchange closed")
		f.held = func(any) error { return cut }
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), nil); !errors.Is(err, cut) {
			t.Fatalf("err %v", err)
		}
		if f.svc.ps.tracks(f.svc.ps.key(at, 9)) {
			t.Error("the requestor kept the session")
		}
		if _, ok := f.svc.ps.offerOf(f.svc.ps.key(at, 9)); ok {
			t.Error("the offer was not withdrawn")
		}
		if !raceEnded(f, 9) {
			t.Errorf("the session was not ended: %v", f.calls)
		}
	})
	t.Run("an arrival heard after the invoke failed registers nothing", func(t *testing.T) {
		f, _, _, rr := raceFixture(t)
		cut := errors.New("the context ended")
		f.lateErr = cut
		established, upserted := false, false
		rr.afterUpsert = func(wrdef.WebRTCSessionStruct) { upserted = true }
		if _, err := f.svc.ps.establish(context.Background(), at, provideOffer(psOfferRequest(nil)), unregistered(func(uint16) { established = true })); !errors.Is(err, cut) {
			t.Fatalf("err %v", err)
		}
		f.late() // the receive path delivers the response now
		if established || upserted || f.svc.ps.tracks(f.svc.ps.key(at, 9)) {
			t.Errorf("the late arrival registered the session: establishing %v, upsert %v", established, upserted)
		}
		if _, ok := f.svc.ps.offerOf(f.svc.ps.key(at, 9)); ok {
			t.Error("the late arrival recorded the offer")
		}
	})
}

// raceEnded reports whether the fixture's camera was sent EndSession for
// id.
func raceEnded(f *psFixture, id uint16) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, callEndSession+":") && strings.Contains(c, fmt.Sprintf(`"webRtcSessionId":%d,`, id))
	})
}

// TestCameraRefusalReachesTheObserver: a command the requestor refused
// goes to Observer.Signal, never to a session, even one of that id.
func TestCameraRefusalReachesTheObserver(t *testing.T) {
	s := sigService()
	sess := &Session{box: newMailbox(t.Context(), nil)}
	s.sessions[sessionKey{target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9}] = sess
	var observed []controller.CameraSignal
	s.cfg.Observer.Signal = func(_ context.Context, sig controller.CameraSignal) { observed = append(observed, sig) }
	refused := controller.CameraSignal{Kind: controller.CameraSignalRefused, Refused: wrdef.Signal("answer"), Session: wrdef.WebRTCSessionStruct{Id: 9, PeerNodeId: datatype.NodeID(psCamera), FabricIndex: datatype.FabricIndex(psFabric)}}
	s.onSignal(context.Background(), refused)
	if len(observed) != 1 || observed[0].Kind != controller.CameraSignalRefused || observed[0].Refused != "answer" || observed[0].Session.Id != 9 {
		t.Fatalf("observed %+v", observed)
	}
	select {
	case sig := <-sess.Signals():
		t.Fatalf("the session got %+v", sig)
	default:
	}
}

// arrivalProbe is the client stack's provider route with a probe on the
// establishing call: whether the response was heard at its arrival, and
// whether the requestor held the session when the invoke handed its
// result back.
type arrivalProbe struct {
	*clientIO
	ps *providerSessions

	mu               sync.Mutex
	arrivals         int
	heldBeforeResult bool
}

func (a *arrivalProbe) sendOffer(ctx context.Context, t target, o offer, arrived func(offerAnswer)) (*offerAnswer, error) {
	answer, err := a.clientIO.sendOffer(ctx, t, o, func(v offerAnswer) {
		arrived(v)
		a.mu.Lock()
		a.arrivals++
		a.mu.Unlock()
	})
	if err == nil && answer != nil {
		held := a.ps.tracks(a.ps.key(t, answer.sessionID))
		a.mu.Lock()
		a.heldBeforeResult = held
		a.mu.Unlock()
	}
	return answer, err
}

// TestCameraArrivalOnTheFabric: over the TCP CASE session to a camera,
// the client stack hands the ProvideOfferResponse to the session layer at
// its arrival, decoded from the wire, and the requestor holds the session
// before the invoke returns its result (issue 464). An in-process camera
// answers too late to lose the race without this, so the order itself is
// what the test holds.
func TestCameraArrivalOnTheFabric(t *testing.T) {
	t.Parallel()
	d := newDevSite(t)
	d.startService()
	at, err := targetOf(d.n, d.ep)
	if err != nil {
		t.Fatal(err)
	}
	probe := &arrivalProbe{clientIO: d.svc.io}
	ps := newProviderSessions(context.Background(), probe, requestor{d.c.CameraRequestor()}, d.c.Fabric().FabricIndex, nil, clock.System{}, slog.New(slog.DiscardHandler))
	probe.ps = ps
	usage := wpdef.StreamUsageLiveView
	var id uint16
	d.run(func(ctx context.Context) error {
		resp, err := ps.establish(ctx, at, provideOffer(wpdef.ProvideOfferRequest{WebRtcSessionId: spec.Nullable[uint16]{Null: true}, Sdp: psOffer, StreamUsage: &usage, VideoStreams: &[]uint16{1}}), nil)
		if err == nil {
			id = resp.sessionID
		}
		return err
	})
	probe.mu.Lock()
	arrivals, held := probe.arrivals, probe.heldBeforeResult
	probe.mu.Unlock()
	if arrivals != 1 || !held {
		t.Fatalf("the response was heard at its arrival %d times; the requestor held session %d before the result: %v", arrivals, id, held)
	}
}

// heldClock tells when the requestor starts the wait of a held signal, the
// controller's only timer of that length.
type heldClock struct {
	clock.Clock
	held chan struct{}
}

func (c heldClock) NewTimer(d time.Duration) clock.Timer {
	t := c.Clock.NewTimer(d)
	if d == clustercamera.EarlySignalHoldTime {
		select {
		case c.held <- struct{}{}:
		default:
		}
	}
	return t
}

// TestCameraAnswerAheadOfTheResponseOnTheFabric: over one CASE session the
// camera's Answer is at the controller's requestor before the camera has
// answered the ProvideOffer. The held Answer keeps neither that response nor
// its registration back, and is delivered once the session is there.
// Without the hold nothing reports a wait, and the request runs out of time.
func TestCameraAnswerAheadOfTheResponseOnTheFabric(t *testing.T) {
	t.Parallel()
	held, answers := make(chan struct{}, 1), make(chan error, 1)
	d := newDevSiteWith(t, false, func(d *devSite) {
		d.port.duringOffer = func(ctx context.Context, session wpdef.WebRTCSessionStruct) {
			// The provider signals sessions in its table only; the command
			// stores this one again when the port returns.
			if err := d.provider().UpsertSession(context.WithoutCancel(ctx), session); err != nil {
				answers <- err
				return
			}
			out := make(chan error, 1)
			go func() { out <- d.provider().Answer(context.Background(), session.Id, psAnswer) }()
			select {
			case <-held:
				go func() { answers <- <-out }()
			case err := <-out:
				answers <- fmt.Errorf("answered before the response: %w", err)
			case <-ctx.Done():
				answers <- ctx.Err()
			}
		}
	}, func(cfg *controller.Config) { cfg.Clock = heldClock{Clock: cfg.Clock, held: held} })
	d.startService()
	p, err := d.svc.Provider(d.n, d.ep)
	if err != nil {
		t.Fatal(err)
	}
	d.run(func(ctx context.Context) error {
		if _, _, err := p.ProvideOffer(ctx, rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{}); err != nil {
			return err
		}
		return <-answers
	})
	d.eventually("the Answer at the service", func() bool {
		return slices.ContainsFunc(d.signals(), func(s controller.CameraSignal) bool {
			return s.Kind == controller.CameraSignalAnswer && s.SDP == psNarrowed
		})
	})
}
