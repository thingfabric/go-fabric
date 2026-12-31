// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock/clocktest"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
)

// TestCameraFailureByType holds the start's failure classes to the
// error's type, wrapped as the start wraps it.
func TestCameraFailureByType(t *testing.T) {
	cs := uint8(3)
	for _, c := range []struct {
		err   error
		class string
	}{
		{&PrivacyError{Modes: []PrivacyMode{PrivacyHard}, DeviceStatus: contract.StatusInvalidInState}, diagreport.CameraPrivacy},
		{&IncompatibleError{Reason: ReasonCodec, Track: TrackVideo}, diagreport.CameraIncompatible},
		{&ExhaustedError{}, diagreport.CameraExhausted},
		{&InUseError{StreamID: 2}, diagreport.CameraInUse},
		{&NotSupportedError{Missing: []datatype.ClusterID{0x0553}}, diagreport.CameraNotSupported},
		{stackError("answer for an unknown session"), diagreport.CameraStack},
		{invalidArguments("Usage %d is unknown", 9), diagreport.CameraInvalidArgument},
		{peer.ErrTCPUnsupported, diagreport.CameraTCP},
		{peer.ErrNoTCP, diagreport.CameraTCP},
		{&interaction.StatusError{Status: contract.StatusFailure, ClusterStatus: &cs}, diagreport.CameraStatus},
		{context.Canceled, diagreport.CameraCancelled},
		{errors.New("something else"), diagreport.CameraOther},
	} {
		f := cameraFailure(fmt.Errorf("camera: start: %w", c.err))
		if f.Class != c.class {
			t.Errorf("%T: class %q, want %q", c.err, f.Class, c.class)
		}
	}
	f := cameraFailure(&PrivacyError{Modes: []PrivacyMode{PrivacyHard}, DeviceStatus: contract.StatusInvalidInState})
	if !slices.Equal(f.Modes, []string{"hard_mode_on"}) || f.Status == nil || *f.Status != 0xcb {
		t.Errorf("privacy failure %+v", f)
	}
	f = cameraFailure(&interaction.StatusError{Status: contract.StatusFailure, ClusterStatus: &cs})
	if f.ClusterStatus == nil || *f.ClusterStatus != 3 {
		t.Errorf("cluster status %+v", f)
	}
}

// TestCameraSummariesKeepNoSecret: the SDP, ICE server and candidate
// summaries keep the shape — media, codecs, directions, scheme, host,
// port, candidate type and address class — and never a credential.
func TestCameraSummariesKeepNoSecret(t *testing.T) {
	sdp, _ := sdpSummary("v=0\r\na=ice-ufrag:abc\r\na=ice-pwd:secretpwd\r\na=fingerprint:sha-256 AA:BB\r\nm=video 9 UDP/TLS/RTP/SAVPF 96 97\r\na=rtpmap:96 H264/90000\r\na=rtpmap:97 H264/90000\r\na=sendonly\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=recvonly\r\n")
	if !slices.Equal(sdp.Media, []string{"video", "audio"}) || !slices.Equal(sdp.Codecs, []string{"H264", "opus"}) ||
		!slices.Equal(sdp.Directions, []string{"sendonly", "recvonly"}) || !sdp.ICEUfrag || !sdp.ICEPwd || !sdp.Fingerprint {
		t.Errorf("sdp summary %+v", sdp)
	}
	user, cred := "u", "c"
	got := iceServers(wpdef.ICEServerStruct{Urls: []string{"turns:user:pw@turn.example.org:5349?transport=tcp", "stun:[2001:db8::1]:3478", "stun:stun.example.org"}, Username: &user, Credential: &cred})
	want := []diagreport.ICEServer{
		{Scheme: "turns", Host: "turn.example.org", Port: "5349", HasUsername: true, HasCredential: true},
		{Scheme: "stun", Host: "2001:db8::1", Port: "3478", HasUsername: true, HasCredential: true},
		{Scheme: "stun", Host: "stun.example.org", HasUsername: true, HasCredential: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ICE servers %+v, want %+v", got, want)
	}
	for _, c := range []struct {
		line string
		want diagreport.ICECandidate
	}{
		{"candidate:1 1 UDP 2122260223 192.0.2.7 54400 typ host", diagreport.ICECandidate{Type: "host", Transport: "udp", Address: "192.0.2.7", Class: diagreport.ClassOf(mustAddr("192.0.2.7"))}},
		{"a=candidate:2 1 udp 1686052607 203.0.113.9 3478 typ srflx raddr 0.0.0.0 rport 0", diagreport.ICECandidate{Type: "srflx", Transport: "udp", Address: "203.0.113.9", Class: diagreport.ClassOf(mustAddr("203.0.113.9"))}},
		{"candidate:3 1 udp 2122260223 4a1b2c3d-1111.local 54400 typ host", diagreport.ICECandidate{Type: "host", Transport: "udp", Address: "4a1b2c3d-1111.local", MDNS: true}},
	} {
		if got := iceCandidate(c.line); got != c.want {
			t.Errorf("%q: %+v, want %+v", c.line, got, c.want)
		}
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

// TestCameraRecorderSignalTimeout: the first signal a session waits for
// disarms its timeout; one that does not come within the bound is
// recorded, and the end cuts one report with the signals in order.
func TestCameraRecorderSignalTimeout(t *testing.T) {
	var (
		mu    sync.Mutex
		kept  []*diagreport.Report
		fire  []func()
		clock = time.Date(2026, time.December, 15, 9, 0, 0, 0, time.UTC)
	)
	r := &camRecorder{
		keep: func(_ context.Context, rep *diagreport.Report) { mu.Lock(); kept = append(kept, rep); mu.Unlock() },
		now:  func() time.Time { return clock },
		after: func(d time.Duration, f func()) func() bool {
			if d != camSignalTimeout {
				t.Errorf("timeout %s, want %s", d, camSignalTimeout)
			}
			fire = append(fire, f)
			return func() bool { return true }
		},
		live: map[sessionKey]*camRecord{},
	}
	run := func(id uint16, mode Mode, answer bool) *diagreport.Report {
		t.Helper()
		k := sessionKey{target{7, 1}, id}
		rec := r.begin(StartRequest{})
		life := &lifecycle{}
		r.bind(k, rec, life)
		r.started(k, rec, &startResult{sessionID: id, mode: mode})
		if answer {
			r.signal(k, controller.CameraSignal{Kind: controller.CameraSignalAnswer, SDP: "v=0\r\nm=video 9 X 96\r\n"})
		}
		fire[len(fire)-1]()
		r.signal(k, controller.CameraSignal{Kind: controller.CameraSignalICECandidates, Candidates: []wrdef.ICECandidateStruct{{Candidate: "candidate:1 1 udp 1 192.0.2.1 9 typ host"}}})
		r.ended(cameraSessionEnded{sessionEnd: sessionEnd{cause: "released"}, life: life, sessionKey: sessionKey{target{7, 1}, id}})
		r.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return kept[len(kept)-1]
	}
	silent := run(11, ModeProvideOffer, false)
	if to := silent.Camera.SignalTimeout; to == nil || to.Expected != "answer" || to.BoundMS != 5000 {
		t.Errorf("no answer: timeout %+v", to)
	}
	if d := diagreport.Classify(silent); d.Code != diagreport.CodeCameraSignallingTimeout {
		t.Errorf("no answer: %q", d.Code)
	}
	answered := run(12, ModeProvideOffer, true)
	if answered.Camera.SignalTimeout != nil {
		t.Errorf("answered: timeout %+v", answered.Camera.SignalTimeout)
	}
	if kinds := []string{answered.Camera.Signals[0].Kind, answered.Camera.Signals[1].Kind}; !slices.Equal(kinds, []string{"answer", "ice-candidates"}) {
		t.Errorf("signals %v", kinds)
	}
	// The camera's Answer may arrive between bind and started: started
	// arms no timeout for a signal already received.
	{
		k := sessionKey{target{7, 1}, 14}
		rec := r.begin(StartRequest{})
		life := &lifecycle{}
		r.bind(k, rec, life)
		r.signal(k, controller.CameraSignal{Kind: controller.CameraSignalAnswer, SDP: "v=0\r\n"})
		armed := len(fire)
		r.started(k, rec, &startResult{sessionID: 14, mode: ModeProvideOffer})
		if len(fire) != armed {
			t.Error("started armed the timeout for an answer already received")
		}
		r.ended(cameraSessionEnded{sessionEnd: sessionEnd{cause: "released"}, life: life, sessionKey: sessionKey{target{7, 1}, 14}})
		r.wg.Wait()
		mu.Lock()
		early := kept[len(kept)-1]
		mu.Unlock()
		if early.Camera.SignalTimeout != nil {
			t.Errorf("early answer: timeout %+v", early.Camera.SignalTimeout)
		}
		if d := diagreport.Classify(early); d.Code == diagreport.CodeCameraSignallingTimeout {
			t.Errorf("early answer: classified %q", d.Code)
		}
	}
	// A start that fails after its timeout was armed disarms it.
	{
		stopped := false
		after := r.after
		r.after = func(time.Duration, func()) func() bool { return func() bool { stopped = true; return true } }
		k := sessionKey{target{7, 1}, 15}
		rec := r.begin(StartRequest{})
		r.bind(k, rec, &lifecycle{})
		r.started(k, rec, &startResult{sessionID: 15, mode: ModeSolicitOffer})
		r.failed(&k, rec, errors.New("late failure"), true)
		r.wg.Wait()
		r.after = after
		if !stopped {
			t.Error("failed left the signal timeout armed")
		}
	}
	// A late end of an older session under the id leaves the record alone.
	k := sessionKey{target{7, 1}, 13}
	rec := r.begin(StartRequest{})
	r.bind(k, rec, &lifecycle{})
	r.ended(cameraSessionEnded{sessionEnd: sessionEnd{cause: "peer"}, life: &lifecycle{}, sessionKey: sessionKey{target{7, 1}, 13}})
	r.mu.Lock()
	_, live := r.live[k]
	r.mu.Unlock()
	if !live {
		t.Error("a stale end cut the newer session's record")
	}
	r.stop()
}

// lifeKey is a value the service's lifetime carries.
type lifeKey struct{}

// TestCameraCutUnderServiceLifetime: a report the recorder cuts on its own
// is kept under the service's lifetime values, and a lifetime the
// service's Close already ended does not end the keep (issue 814).
func TestCameraCutUnderServiceLifetime(t *testing.T) {
	life, cancel := context.WithCancel(context.WithValue(context.Background(), lifeKey{}, "daemon"))
	cancel() // Close cancels the lifetime before it stops the recorder.
	type keptUnder struct {
		value string
		err   error
	}
	got := make(chan keptUnder, 1)
	r := &camRecorder{
		values: life,
		keep: func(ctx context.Context, _ *diagreport.Report) {
			v, _ := ctx.Value(lifeKey{}).(string)
			got <- keptUnder{v, ctx.Err()}
		},
		now:   time.Now,
		after: func(time.Duration, func()) func() bool { return func() bool { return true } },
		live:  map[sessionKey]*camRecord{},
	}
	r.cut(r.begin(StartRequest{}), diagreport.OutcomeFailed)
	r.wg.Wait()
	if k := <-got; k.value != "daemon" || k.err != nil {
		t.Fatalf("kept under value %q, err %v; want the lifetime's %q and no end", k.value, k.err, "daemon")
	}
}

// TestCameraCutBoundOnTheControllersClock: the bound of a cut report's keep runs
// on the controller's clock.
func TestCameraCutBoundOnTheControllersClock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC))
	under := make(chan context.Context)
	r := &camRecorder{
		clk: clk, now: clk.Now, live: map[sessionKey]*camRecord{},
		keep: func(ctx context.Context, _ *diagreport.Report) { under <- ctx; <-ctx.Done() },
	}
	r.cut(r.begin(StartRequest{}), diagreport.OutcomeFailed)
	ctx := <-under
	if armed := clk.Armed(); !slices.Contains(armed, camCutLimit) {
		t.Fatalf("the clock holds %v, want the bound of %v", armed, camCutLimit)
	}
	clk.Advance(camCutLimit)
	r.wg.Wait()
	if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("at the bound: %v", err)
	}
}

// TestCameraReportBoundsPeerText: what a report keeps of a camera's SDPs
// and candidates is bounded in entries and length whatever the camera
// sends, the cut is named, and the report keeps to its size.
func TestCameraReportBoundsPeerText(t *testing.T) {
	var kept *diagreport.Report
	r := &camRecorder{
		keep:  func(_ context.Context, rep *diagreport.Report) { kept = rep },
		now:   func() time.Time { return time.Date(2026, time.December, 15, 9, 0, 0, 0, time.UTC) },
		after: func(time.Duration, func()) func() bool { return func() bool { return true } },
		live:  map[sessionKey]*camRecord{},
	}
	k, life := sessionKey{target{7, 1}, 11}, &lifecycle{}
	r.bind(k, r.begin(StartRequest{}), life)
	long := strings.Repeat("x", 4000)
	var sdp strings.Builder
	sdp.WriteString("v=0\r\nm=" + long + " 9 X 96\r\na=rtpmap:96 " + long + "/90000\r\n")
	for i := range 2000 {
		fmt.Fprintf(&sdp, "m=video 9 X 96\r\na=rtpmap:96 C%d/90000\r\na=inactive\r\n", i)
	}
	for range camSignals {
		r.signal(k, controller.CameraSignal{Kind: controller.CameraSignalAnswer, SDP: sdp.String()})
	}
	r.signal(k, controller.CameraSignal{Kind: controller.CameraSignalICECandidates, Candidates: []wrdef.ICECandidateStruct{{Candidate: "candidate:1 1 " + long + " 1 " + long + " 9 typ " + long}}})
	r.ended(cameraSessionEnded{sessionEnd: sessionEnd{cause: "released"}, life: life, sessionKey: k})
	r.wg.Wait()
	kept.Fit(diagreport.MaxBytes)
	b, err := kept.JSON(diagreport.Full)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > diagreport.MaxBytes {
		t.Errorf("a report of %d bytes, the limit is %d", len(b), diagreport.MaxBytes)
	}
	if strings.Contains(string(b), strings.Repeat("x", 256)) {
		t.Error("a peer's text is kept at any length")
	}
	s := kept.Camera.Signals[0].SDP
	if s.Length != sdp.Len() || len(s.Media) == 0 || len(s.Codecs) == 0 || len(s.Media)+len(s.Codecs)+len(s.Directions) > 100 {
		t.Errorf("summary of %d bytes: %d media, %d codecs, %d directions", s.Length, len(s.Media), len(s.Codecs), len(s.Directions))
	}
	if !slices.ContainsFunc(kept.Truncated, func(c diagreport.Truncation) bool { return c.Section == "camera.sdp" && c.Dropped > 0 }) {
		t.Errorf("the cut is not named: %+v", kept.Truncated)
	}
}
