// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/camera"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/thobserve"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/transport/route"
)

// TC-WEBRTCR-2.1 to 2.7: chip's scripts with chip-camera-app as TH_SERVER and
// the Go controller with its camera service (controller/camera) as the DUT,
// after matter.js's tc-webrtcr-support.ts and TC-WEBRTCR-2.x.test.ts at
// effbe2151. What each prompt asks is carried out through the service; what is
// answered is what the service, the requestor cluster and the peer connection
// report.
//
// A refusal alone proves little: a requestor that refuses every command would
// answer each of the four refusal cases right. They therefore also take that
// the session the DUT holds is still held and that the same signal is accepted
// for a second session once the fault, armed for one call, is spent
// (expectControlAccepted, tc-webrtcr-support.ts:829-860). The three that refuse
// an id also take that this id was not accepted as well.

func init() {
	for _, c := range []func() goCertCase{
		caseWEBRTCR21, caseWEBRTCR22, caseWEBRTCR23, caseWEBRTCR24, caseWEBRTCR25, caseWEBRTCR26, caseWEBRTCR27,
	} {
		registerGoCert(c)
	}
}

const (
	webrtcrSupport = "tc-webrtcr-support.ts"
	// webrtcrDiscriminator and webrtcrPasscode are the camera app's where the
	// script opens no window and names no code (FIXED_DISCRIMINATOR,
	// FIXED_PASSCODE, tc-webrtcr-support.ts:413-414).
	webrtcrDiscriminator = 1234
	webrtcrPasscode      = 20202021
	webrtcrCommission    = time.Minute      // COMMISSION_TIMEOUT, tc-webrtcr-support.ts:74
	webrtcrSignal        = 30 * time.Second // SIGNAL_TIMEOUT, tc-webrtcr-support.ts:67
	webrtcrInvoke        = 30 * time.Second // INVOKE_TIMEOUT, tc-webrtcr-support.ts:68
	webrtcrConnect       = 90 * time.Second
)

// rtcRun is one case's state.
type rtcRun struct {
	th   *goTH
	ctrl *gocontroller.Controller
	svc  *camera.Service
	node *client.Node
	ep   datatype.EndpointNumber
	peer *rtcPeer
	// signals are the camera's commands on the DUT's requestor, invokes the
	// same as the DUT's Interaction Model answered them: a command refused by
	// its definition reaches no server and is only there.
	signals record[gocontroller.CameraSignal]
	invokes record[thobserve.Invoke]
	// output is what the script and the camera printed.
	output  lineRecord
	started int
	// established is the session connects opened last; TC-WEBRTCR-2.5 reads and
	// ends it.
	established *camera.Session
}

// record is what arrived so far, and a wait for more.
type record[T any] struct {
	mu   sync.Mutex
	all  []T
	more chan struct{}
}

func (r *record[T]) add(v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, v)
	if r.more != nil {
		close(r.more)
		r.more = nil
	}
}

// from are the entries from index at on, and a channel closed by the next.
func (r *record[T]) from(at int) (entries []T, next <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.more == nil {
		r.more = make(chan struct{})
	}
	return append([]T(nil), r.all[at:]...), r.more
}

func (r *record[T]) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.all)
}

// wait is the first entry from index at on that match takes, within d.
func (r *record[T]) wait(ctx context.Context, at int, d time.Duration, match func(T) bool) (T, bool) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		got, more := r.from(at)
		for _, v := range got {
			if match(v) {
				return v, true
			}
		}
		select {
		case <-more:
		case <-ctx.Done():
			var none T
			return none, false
		}
	}
}

// webrtcrCase is a case of the group: file and line of its certCameraCase
// call, how its script asks for the commissioning, and its further prompts.
func webrtcrCase(n string, line int, manualCode bool, handlers func(r *rtcRun) []promptHandler) goCertCase {
	r := &rtcRun{}
	return goCertCase{
		tc: "TC-WEBRTCR-2." + n, line: line, role: roleDUT, noDaemon: true, image: true, finalize: func(*goTH) { r.close() },
		steps: []goStep{{n: "run", line: 323, file: webrtcrSupport, title: "TC_WEBRTCR_2_" + n + ".py with the DUT as requestor", run: func(th *goTH) error {
			if err := r.start(th); err != nil {
				return err
			}
			return th.runPrompted(promptScript{
				file: "TC_WEBRTCR_2_" + n + ".py", test: "test_TC_WebRTCR_2_" + n, app: "chip-camera-app", timeout: 5 * time.Minute, output: &r.output,
				args:     []string{"--string-arg", "th_server_app_path:/bin/chip-camera-app"},
				handlers: append([]promptHandler{r.commissionPrompt(manualCode)}, handlers(r)...),
			})
		}}},
	}
}

func (r *rtcRun) start(th *goTH) (err error) {
	r.th = th
	r.ctrl, err = th.controllerWith("dut", func(c *gocontroller.Config) {
		c.Camera = &gocontroller.CameraConfig{}
		// An SDP needs a large message; the camera serves TCP
		// (gocert_camera_test.go).
		c.TCP = gocontroller.TCPConfig{Outgoing: true}
		c.TransportPreference = route.TransportTCP
		c.HandlerContext = func(ctx context.Context) context.Context { return thobserve.With(ctx, r.invokes.add) }
	})
	if err != nil {
		return err
	}
	r.ctrl.OnCameraSignal(func(_ context.Context, sig gocontroller.CameraSignal) { r.signals.add(sig) })
	return nil
}

// close ends what the run started. The node stays commissioned: TH_SERVER went
// with its script, and the controller's store goes with the test.
func (r *rtcRun) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if r.peer != nil {
		r.peer.close()
	}
	if r.svc != nil {
		_ = r.svc.Close(ctx)
	}
}

var (
	reRTCCommissionCode  = regexp.MustCompile(`^Please commission the server app from DUT: manual code='(\d+)'`)
	reRTCCommissionFixed = regexp.MustCompile(`^Please commission the server app from DUT:$`)
	reRTCSolicit         = regexp.MustCompile(`^Send 'SolicitOffer' command to the server app from DUT:$`)
	reRTCProvide         = regexp.MustCompile(`^Send 'ProvideOffer' command to the server app from DUT:$`)
	reRTCRead            = regexp.MustCompile(`^Read CurrentSessions attribute from DUT:$`)
	reRTCEstablish       = regexp.MustCompile(`^Establish WebRTC session between TH_SERVER and DUT:$`)
	reRTCEnd             = regexp.MustCompile(`^End the WebRTC session:$`)
)

// commissionPrompt answers the script's commissioning prompt and starts the
// camera service on the node.
func (r *rtcRun) commissionPrompt(manualCode bool) promptHandler {
	match := reRTCCommissionFixed
	if manualCode {
		match = reRTCCommissionCode
	}
	return promptHandler{step: "commission", match: match, min: 1, max: 1, answer: func(ctx context.Context, prompt string) (promptAnswer, error) {
		code, err := setup.ManualCode(webrtcrDiscriminator, webrtcrPasscode)
		if manualCode {
			code = reRTCCommissionCode.FindStringSubmatch(headLine(prompt))[1]
		}
		if err != nil {
			return promptAnswer{}, err
		}
		n, a, err := commissionAnswer(ctx, r.ctrl, code, webrtcrCommission)
		if err != nil || n == nil {
			return a, err
		}
		r.node = n
		if !waitFor(ctx, webrtcrSignal, func() bool {
			for _, e := range n.Endpoints() {
				if e.Cluster(wpdef.ClusterID) != nil && e.Cluster(csdef.ClusterID) != nil {
					r.ep = e.Number()
					return true
				}
			}
			return false
		}) {
			return promptAnswer{}, errors.New("TH_SERVER's report shows no endpoint with WebRtcTransportProvider and CameraAvStreamManagement")
		}
		r.svc, err = camera.New(r.th.ctx, r.ctrl, camera.Config{Logger: r.th.log})
		return a, err
	}}
}

// --- the sessions -----------------------------------------------------------------

// open starts a session on the camera's video: with an offer of the DUT, or,
// with "", asking the camera for one.
func (r *rtcRun) open(ctx context.Context, offer string, audio camera.AudioTrack) (*camera.Session, error) {
	if r.svc == nil {
		return nil, errors.New("the script asks for a session before the DUT commissioned TH_SERVER")
	}
	r.started++
	req := camera.StartRequest{
		Node: r.node, Endpoint: r.ep, Usage: csdef.StreamUsageLiveView, Audio: audio,
		SessionRef: camera.SessionRef{Owner: camera.OwnerOf("webrtcr"), Key: strconv.Itoa(r.started)},
	}
	if offer != "" {
		req.Offer = &offer
	}
	ctx, cancel := context.WithTimeout(ctx, webrtcrInvoke)
	defer cancel()
	s, err := r.svc.StartStream(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("the DUT's session start: %w", err)
	}
	return s, nil
}

func (r *rtcRun) solicit(ctx context.Context) (*camera.Session, error) {
	return r.open(ctx, "", camera.DeclineAudio())
}

// provide offers a session no peer connection stands behind: the refusal
// cases exercise the signalling alone.
func (r *rtcRun) provide(ctx context.Context) (*camera.Session, error) {
	return r.open(ctx, cameraGoOffer, camera.DeclineAudio())
}

// offerCandidates sends the DUT's candidates once the camera has one of its
// own for the session. The camera sends its candidates once for each
// ProvideICECandidates that finds a remote description — at once, or after its
// Answer where that is not out yet — and once for a ProvideAnswer; without a
// remote description it holds the DUT's candidates and sends none
// (webrtc-provider-manager.cpp:699-720, :654-655 at 043d5633). When none has
// reached its Matter thread by then it sends nothing, although it answered
// SUCCESS, and nothing later makes up for it (SendICECandidatesCommand,
// :1377-1381). Its log says when it has one
// (WebrtcTransport::AddLocalCandidate, webrtc-transport.cpp:308-311).
func (r *rtcRun) offerCandidates(ctx context.Context, s *camera.Session, candidates []wpdef.ICECandidateStruct) error {
	gathered := fmt.Sprintf("ICE Candidate received for sessionID: %d", s.ID)
	if _, ok := r.output.wait(ctx, 0, webrtcrSignal, func(line string) bool { return strings.HasSuffix(strings.TrimSpace(line), gathered) }); !ok {
		return fmt.Errorf("the camera gathered no candidate for session %d within %v", s.ID, webrtcrSignal)
	}
	if err := s.ProvideICECandidates(ctx, candidates); err != nil {
		return fmt.Errorf("ProvideICECandidates: %w", err)
	}
	return nil
}

// provideWithCandidate is provide with a candidate of the DUT, without which
// the camera sends none of its own.
func (r *rtcRun) provideWithCandidate(ctx context.Context) (*camera.Session, error) {
	s, err := r.provide(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, webrtcrInvoke)
	defer cancel()
	if err := r.offerCandidates(ctx, s, []wpdef.ICECandidateStruct{cameraGoCandidate}); err != nil {
		return nil, err
	}
	return s, nil
}

// held are the ids of the DUT's CurrentSessions.
func (r *rtcRun) held() ([]uint16, error) {
	req := r.ctrl.CameraRequestor()
	if req == nil {
		return nil, errors.New("the DUT serves no WebRtcTransportRequestor")
	}
	var ids []uint16
	for _, s := range req.Sessions() {
		ids = append(ids, s.Id)
	}
	return ids, nil
}

func (r *rtcRun) requireHeld(id uint16) error {
	ids, err := r.held()
	if err != nil {
		return err
	}
	for _, h := range ids {
		if h == id {
			return nil
		}
	}
	return fmt.Errorf("the DUT's CurrentSessions is %v, without the session %d it started", ids, id)
}

// signalKinds are the accepted forms of the commands the refusal cases name.
var signalKinds = map[wrdef.Signal]gocontroller.CameraSignalKind{
	wrdef.SignalOffer: gocontroller.CameraSignalOffer, wrdef.SignalAnswer: gocontroller.CameraSignalAnswer,
	wrdef.SignalIceCandidates: gocontroller.CameraSignalICECandidates,
}

// accepted waits for signal to be accepted for a session.
func (r *rtcRun) accepted(ctx context.Context, signal wrdef.Signal, id uint16) error {
	if _, ok := r.signals.wait(ctx, 0, webrtcrSignal, func(s gocontroller.CameraSignal) bool {
		return s.Kind == signalKinds[signal] && s.Session.Id == id
	}); !ok {
		return fmt.Errorf("the DUT accepted no %s for session %d, opened with the fault spent, within %v: its refusal says nothing about what it refused", signal, id, webrtcrSignal)
	}
	return nil
}

// refused answers a prompt that asks whether the DUT refuses a signal naming a
// session it does not hold (expectRefusal, expectSessionHeld,
// expectNoneAccepted and expectControlAccepted, tc-webrtcr-support.ts:721-889).
func (r *rtcRun) refused(signal wrdef.Signal, open func(context.Context) (*camera.Session, error)) func(context.Context, string) (promptAnswer, error) {
	return func(ctx context.Context, _ string) (promptAnswer, error) {
		s, err := open(ctx)
		if err != nil {
			return promptAnswer{}, err
		}
		ref, ok := r.signals.wait(ctx, 0, webrtcrSignal, func(sig gocontroller.CameraSignal) bool {
			return sig.Kind == gocontroller.CameraSignalRefused && sig.Refused == signal
		})
		if !ok {
			return promptAnswer{}, fmt.Errorf("the DUT refused no %s within %v of starting session %d", signal, webrtcrSignal, s.ID)
		}
		if ref.Session.Id == s.ID {
			return promptAnswer{}, fmt.Errorf("the DUT refused the %s for session %d, which it holds: the refusal rests on something other than the id", signal, s.ID)
		}
		if err := r.requireHeld(s.ID); err != nil {
			return promptAnswer{}, err
		}
		all, _ := r.signals.from(0)
		for i := range all {
			if sig := &all[i]; sig.Kind == signalKinds[signal] && sig.Session.Id == ref.Session.Id {
				return promptAnswer{}, fmt.Errorf("the DUT also accepted the %s for session %d, which it had refused", signal, ref.Session.Id)
			}
		}
		control, err := open(ctx)
		if err != nil {
			return promptAnswer{}, fmt.Errorf("the control session: %w", err)
		}
		if err := r.accepted(ctx, signal, control.ID); err != nil {
			return promptAnswer{}, err
		}
		return yes(observed("the DUT's requestor", "refused the %s for session %d with NOT_FOUND, holds session %d, and accepted the %s for session %d",
			signal, ref.Session.Id, s.ID, signal, control.ID))
	}
}

// constraintRefused answers TC-WEBRTCR-2.7: the camera's candidate list is
// emptied, so the session it names is one the DUT holds and what is refused is
// the payload. The definition refuses it before the requestor runs, so the
// answer is read where the DUT's Interaction Model gave it.
func (r *rtcRun) constraintRefused(ctx context.Context, _ string) (promptAnswer, error) {
	s, err := r.provide(ctx)
	if err != nil {
		return promptAnswer{}, err
	}
	from := r.invokes.len()
	ictx, cancel := context.WithTimeout(ctx, webrtcrInvoke)
	defer cancel()
	if err := r.offerCandidates(ictx, s, []wpdef.ICECandidateStruct{cameraGoCandidate}); err != nil {
		return promptAnswer{}, err
	}
	isCandidates := func(in thobserve.Invoke) bool {
		return in.Cluster == wrdef.ClusterID && in.Command == wrdef.CmdIceCandidates
	}
	ref, ok := r.invokes.wait(ctx, from, webrtcrSignal, func(in thobserve.Invoke) bool { return isCandidates(in) && in.Status != contract.StatusSuccess })
	if !ok {
		return promptAnswer{}, fmt.Errorf("the DUT refused no ICECandidates within %v", webrtcrSignal)
	}
	if ref.Status != contract.StatusConstraintError {
		return promptAnswer{}, fmt.Errorf("the DUT answered ICECandidates with %s, not CONSTRAINT_ERROR", ref.Status)
	}
	if err := r.requireHeld(s.ID); err != nil {
		return promptAnswer{}, err
	}
	control, err := r.provideWithCandidate(ctx)
	if err != nil {
		return promptAnswer{}, fmt.Errorf("the control session: %w", err)
	}
	if err := r.accepted(ctx, wrdef.SignalIceCandidates, control.ID); err != nil {
		return promptAnswer{}, err
	}
	return yes(observed("the DUT's Interaction Model", "answered an ICECandidates with %s, holds session %d, and accepted the ICECandidates for session %d", ref.Status, s.ID, control.ID))
}

func caseWEBRTCR21() goCertCase {
	return webrtcrCase("1", 16, true, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "5", match: reRTCSolicit, min: 1, max: 1, answer: r.refused(wrdef.SignalOffer, r.solicit)}}
	})
}

func caseWEBRTCR22() goCertCase {
	return webrtcrCase("2", 16, true, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "5", match: reRTCProvide, min: 1, max: 1, answer: r.refused(wrdef.SignalAnswer, r.provide)}}
	})
}

func caseWEBRTCR23() goCertCase {
	return webrtcrCase("3", 9, false, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "2", match: reRTCSolicit, min: 1, max: 1, answer: r.connects(false)}}
	})
}

func caseWEBRTCR24() goCertCase {
	return webrtcrCase("4", 9, false, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "2", match: reRTCProvide, min: 1, max: 1, answer: r.connects(true)}}
	})
}

func caseWEBRTCR25() goCertCase {
	return webrtcrCase("5", 28, true, func(r *rtcRun) []promptHandler {
		return []promptHandler{
			{step: "4, 6, 8", match: reRTCRead, min: 3, max: 3, answer: r.reads},
			{step: "5", match: reRTCEstablish, min: 1, max: 1, answer: r.connects(true)},
			{step: "7", match: reRTCEnd, min: 1, max: 1, answer: r.ends},
		}
	})
}

func caseWEBRTCR26() goCertCase {
	return webrtcrCase("6", 17, true, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "5", match: reRTCProvide, min: 1, max: 1, answer: r.refused(wrdef.SignalIceCandidates, r.provideWithCandidate)}}
	})
}

func caseWEBRTCR27() goCertCase {
	return webrtcrCase("7", 16, true, func(r *rtcRun) []promptHandler {
		return []promptHandler{{step: "5", match: reRTCProvide, min: 1, max: 1, answer: r.constraintRefused}}
	})
}

// reads answers the three reads of the DUT's CurrentSessions: the prompt that
// expects a session asks for its id, the other two whether the list is empty.
func (r *rtcRun) reads(_ context.Context, prompt string) (promptAnswer, error) {
	ids, err := r.held()
	if err != nil {
		return promptAnswer{}, err
	}
	seen := observed("the DUT's CurrentSessions", "%v", ids)
	switch {
	case strings.Contains(prompt, "enter the session ID"):
		if r.established == nil || len(ids) != 1 || ids[0] != r.established.ID {
			return no(seen)
		}
		return typed(strconv.Itoa(int(ids[0])), seen)
	case strings.Contains(prompt, "returns an empty list"):
		if len(ids) != 0 {
			return no(seen)
		}
		return yes(seen)
	}
	return promptAnswer{}, fmt.Errorf("the prompt asks for neither an empty list nor a session id: %q", prompt)
}

func (r *rtcRun) ends(ctx context.Context, _ string) (promptAnswer, error) {
	if r.established == nil {
		return promptAnswer{}, errors.New("the script asks to end a session the DUT never established")
	}
	ctx, cancel := context.WithTimeout(ctx, webrtcrInvoke)
	defer cancel()
	ended, err := r.established.Stop(ctx)
	if err != nil {
		return promptAnswer{}, fmt.Errorf("EndSession: %w", err)
	}
	if !ended {
		return promptAnswer{}, fmt.Errorf("TH_SERVER no longer held session %d", r.established.ID)
	}
	return yes(observed("TH_SERVER's answer to EndSession", "SUCCESS for session %d", r.established.ID))
}

// --- an established session ----------------------------------------------------

// connects answers a prompt that asks for an established session, which is a
// connected peer connection (establishSession, exchangeCandidates and
// expectEstablished, tc-webrtcr-support.ts:566-675). offers has the DUT offer;
// without it the camera does.
func (r *rtcRun) connects(offers bool) func(context.Context, string) (promptAnswer, error) {
	return func(ctx context.Context, _ string) (promptAnswer, error) {
		ctx, cancel := context.WithTimeout(ctx, webrtcrConnect)
		defer cancel()
		if r.peer == nil {
			p, err := startRTCPeer(r.th)
			if err != nil {
				return promptAnswer{}, err
			}
			r.peer = p
		}
		offer := ""
		if offers {
			sdp, err := r.peer.describe("offer", "")
			if err != nil {
				return promptAnswer{}, err
			}
			offer = sdp
		}
		s, err := r.open(ctx, offer, camera.AudioTrack{})
		if err != nil {
			return promptAnswer{}, err
		}
		r.established = s
		settled, err := r.connect(ctx, s, offers)
		if err != nil {
			return promptAnswer{}, fmt.Errorf("session %d: %w", s.ID, err)
		}
		note := ""
		if settled {
			note = "; TH_SERVER's answer left the DTLS role open (a=setup:actpass) and the harness settled it as active"
		}
		return yes(observed("the DUT's peer connection", "session %d is connected%s", s.ID, note))
	}
}

// connect trades descriptions and candidates until the connection stands.
// settled reports that the camera's answer had to be given a DTLS role: an
// answer may not leave it open (RFC 8842 §5.3), chip's camera does, and
// libdatachannel refuses such an answer (`accept`, webrtc-peer.ts:78-97,
// which names connectedhomeip issue 74310).
func (r *rtcRun) connect(ctx context.Context, s *camera.Session, offers bool) (settled bool, err error) {
	var early []wrdef.ICECandidateStruct
	described := false
	mids := []string(nil)
	take := func(sig gocontroller.CameraSignal) error {
		switch sig.Kind {
		case gocontroller.CameraSignalAnswer:
			sdp := strings.ReplaceAll(sig.SDP, "a=setup:actpass", "a=setup:active")
			settled = sdp != sig.SDP
			mids = sdpMids(sdp)
			if err := r.peer.accept(sdp); err != nil {
				return err
			}
		case gocontroller.CameraSignalOffer:
			mids = sdpMids(sig.SDP)
			answer, err := r.peer.describe("answer", sig.SDP)
			if err != nil {
				return err
			}
			if err := s.ProvideAnswer(ctx, answer); err != nil {
				return fmt.Errorf("ProvideAnswer: %w", err)
			}
		case gocontroller.CameraSignalICECandidates:
			early = append(early, sig.Candidates...)
			if !described {
				return nil
			}
		default:
			return fmt.Errorf("the camera sent signal kind %d before the connection stood", sig.Kind)
		}
		described = true
		err := r.peer.add(early, mids)
		early = nil
		return err
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	state := "new"
	for {
		select {
		case sig, ok := <-s.Signals():
			if !ok {
				return settled, errors.New("the session ended before the connection stood")
			}
			if err := take(sig); err != nil {
				return settled, err
			}
		case <-tick.C:
			st, err := r.peer.state()
			if err != nil {
				return settled, err
			}
			state = st.State
			if st.Connected {
				return settled, nil
			}
			if len(st.Candidates) > 0 {
				ours := make([]wpdef.ICECandidateStruct, 0, len(st.Candidates))
				for _, c := range st.Candidates {
					// The index of the section is not known here, and null
					// states that.
					ours = append(ours, wpdef.ICECandidateStruct{Candidate: c.Candidate, SdpMid: spec.Nullable[string]{Value: c.Mid}, SdpmLineIndex: spec.Nullable[uint16]{Null: true}})
				}
				if err := r.offerCandidates(ctx, s, ours); err != nil {
					return settled, err
				}
			}
		case <-ctx.Done():
			return settled, fmt.Errorf("no connected peer connection within %v; it reports %q, a description arrived: %v (the DUT offered: %v)", webrtcrConnect, state, described, offers)
		}
	}
}

var reSDPMid = regexp.MustCompile(`(?m)^a=mid:(\S+)`)

// sdpMids are the media sections of a description, in its order.
func sdpMids(sdp string) []string {
	found := reSDPMid.FindAllStringSubmatch(sdp, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1])
	}
	return out
}

// rtcPeer is the DUT's end of the WebRTC connection: testdata/webrtc_peer.py
// in the harness container, one JSON line each way.
type rtcPeer struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

type rtcCandidate struct {
	Candidate string `json:"candidate"`
	Mid       string `json:"mid"`
}

type rtcAnswer struct {
	Error      string         `json:"error"`
	SDP        string         `json:"sdp"`
	State      string         `json:"state"`
	Connected  bool           `json:"connected"`
	Candidates []rtcCandidate `json:"candidates"`
}

func startRTCPeer(th *goTH) (*rtcPeer, error) {
	h, err := startHarness()
	if err != nil {
		return nil, err
	}
	script, err := os.ReadFile(filepath.Join("testdata", "webrtc_peer.py"))
	if err != nil {
		return nil, err
	}
	file := filepath.Join(newCaseWork(th.t, h), "webrtc_peer.py")
	if err := os.WriteFile(file, script, 0o644); err != nil { //nolint:gosec // read by the container
		return nil, err
	}
	p := &rtcPeer{cmd: exec.CommandContext(th.ctx, "docker", "exec", "-i", h.container, webrtcPython, file)} //nolint:gosec // fixed argv
	p.cmd.Stderr = &th.logs
	if p.in, err = p.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.out = bufio.NewReader(out)
	return p, p.cmd.Start()
}

func (p *rtcPeer) ask(req map[string]any) (rtcAnswer, error) {
	var a rtcAnswer
	b, err := json.Marshal(req)
	if err != nil {
		return a, err
	}
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		return a, fmt.Errorf("the peer connection's helper: %w", err)
	}
	line, err := p.out.ReadBytes('\n')
	if err != nil {
		return a, fmt.Errorf("the peer connection's helper ended at %v: %w", req["op"], err)
	}
	if err := json.Unmarshal(line, &a); err != nil {
		return a, fmt.Errorf("the peer connection's helper answered %q: %w", line, err)
	}
	if a.Error != "" {
		return a, fmt.Errorf("the peer connection at %v: %s", req["op"], a.Error)
	}
	return a, nil
}

// describe makes the DUT's offer, or its answer to an offer.
func (p *rtcPeer) describe(op, sdp string) (string, error) {
	a, err := p.ask(map[string]any{"op": op, "sdp": sdp})
	if err == nil && a.SDP == "" {
		err = fmt.Errorf("the peer connection made an empty %s", op)
	}
	return a.SDP, err
}

func (p *rtcPeer) accept(sdp string) error {
	_, err := p.ask(map[string]any{"op": "accept", "sdp": sdp})
	return err
}

func (p *rtcPeer) state() (rtcAnswer, error) { return p.ask(map[string]any{"op": "state"}) }

// add hands over the camera's candidates. One names its media section by id or
// by its position in the SDP; libdatachannel wants the id.
func (p *rtcPeer) add(candidates []wrdef.ICECandidateStruct, mids []string) error {
	if len(candidates) == 0 {
		return nil
	}
	list := make([]rtcCandidate, 0, len(candidates))
	for _, c := range candidates {
		mid := c.SdpMid.Value
		if c.SdpMid.Null {
			if c.SdpmLineIndex.Null || int(c.SdpmLineIndex.Value) >= len(mids) {
				return fmt.Errorf("the camera's candidate %q names no media section of its description %v", c.Candidate, mids)
			}
			mid = mids[c.SdpmLineIndex.Value]
		}
		list = append(list, rtcCandidate{Candidate: c.Candidate, Mid: mid})
	}
	_, err := p.ask(map[string]any{"op": "add", "candidates": list})
	return err
}

func (p *rtcPeer) close() {
	_ = p.in.Close()
	_ = p.cmd.Wait()
}

// typed is an answer whose text is a value.
func typed(value string, o observation) (promptAnswer, error) {
	return promptAnswer{value, o}, nil
}
