// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/diagrecord"
)

// keepReport is the controller's keeper (internal/controllerseam).
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var keepReport = controllerseam.KeepReport.(func(*controller.Controller, context.Context, *diagreport.Report))

// The bounds of the camera recorder.
const (
	// camSessions is how many sessions the recorder follows at once; a
	// start beyond it records nothing.
	camSessions = 64
	// camSignals is how many signals a session's record keeps, the first
	// and the newest ([diagrecord.Bounded]); camCandidates how many
	// candidates of one signal.
	camSignals    = 64
	camCandidates = 16
	// camMedia, camCodecs and camDirections are how many media lines, codec
	// names and direction lines of one SDP a record keeps, camTerm how many
	// bytes of a term of an SDP or a candidate, and camAddress how many of a
	// candidate's address (a DNS name has at most 255, RFC 1035 §2.3.4). The
	// others are this module's judgement: a session has a few of each.
	camMedia      = 16
	camCodecs     = 32
	camDirections = 16
	camTerm       = 32
	camAddress    = 255
	// camSignalTimeout is how long the module waits for the camera's
	// first signal of a session — its Offer for a solicited offer, its
	// Answer for a provided one — before the record names the silence:
	// connectedhomeip's controller waits 5 s for it, 30 s only for a
	// deferred offer, which this module never requests.
	camSignalTimeout = 5 * time.Second
	// camCutLimit bounds the cut of one report: the host's sections take
	// at most diagrecord's own bound within it.
	camCutLimit = 10 * time.Second
)

// camRecorder is the camera Service's recorder: one record per stream
// session — the start's request as a summary (the offer's media, codecs
// and directions, the ICE servers' schemes, hosts and ports, never a
// credential), the streams it got or the typed failure, every signal the
// camera sent with its candidates' types and addresses, a first signal
// that did not come within camSignalTimeout, and the end with its cause.
// A start that failed and a session that ended cut a report; it is kept
// in the controller's keeper with the host's sections, which carry the
// peer connection's ICE state and whether media arrived
// (diagreport.CameraHostICEState, CameraHostMedia).
type camRecorder struct {
	// keep keeps a report in the controller's keeper (keepReport).
	keep func(context.Context, *diagreport.Report)
	now  func() time.Time
	// after arms the signalling timeout (the controller's clock).
	after func(time.Duration, func()) (stop func() bool)
	// clk is the controller's clock, which bounds a cut; nil is the system
	// clock.
	clk clock.Clock
	// values is the service's lifetime, whose values a cut report is
	// kept under (cutContext); nil is context.Background().
	values context.Context

	mu      sync.Mutex
	live    map[sessionKey]*camRecord
	stopped bool
	wg      sync.WaitGroup
}

// A nil *camRecorder — a Service a test assembled without newService —
// records nothing; so does a nil *camRecord, a start begun on it.

// camRecord is one session's record.
type camRecord struct {
	body    diagreport.CameraSession
	start   time.Time
	signals diagrecord.Bounded[diagreport.CameraSignal]
	// sdpDropped is how many entries of the SDPs their bounds left out.
	sdpDropped int
	// expect is the first signal the session waits for, "" once it came;
	// stopTimer disarms its timeout.
	expect    string
	stopTimer func() bool
	// seen are the signal kinds that arrived: the camera's Offer or Answer
	// may arrive between bind and started, before expect is set.
	seen map[string]bool
	// life is the session's identity: a late end of an older session
	// under the same id leaves this record alone.
	life *lifecycle
}

func newCamRecorder(life context.Context, ctrl *controller.Controller) *camRecorder {
	clk := ctrl.Clock()
	return &camRecorder{
		values: life,
		keep:   func(ctx context.Context, r *diagreport.Report) { keepReport(ctrl, ctx, r) }, clk: clk, now: clk.Now, live: map[sessionKey]*camRecord{},
		after: func(d time.Duration, f func()) func() bool { return clk.AfterFunc(d, f).Stop },
	}
}

// begin is the record of a start of req, before the camera is asked.
func (r *camRecorder) begin(req StartRequest) *camRecord {
	if r == nil {
		return nil
	}
	rec := &camRecord{start: r.now(), signals: diagrecord.Ring[diagreport.CameraSignal](camSignals)}
	b := &rec.body
	if req.Node != nil {
		if a, ok := req.Node.PeerAddress(); ok {
			b.Node = fmt.Sprintf("%016X", uint64(a.NodeID))
		}
	}
	b.Endpoint = uint16(req.Endpoint)
	b.Request = diagreport.CameraRequest{
		Usage: uint8(req.Usage), Video: trackWord(req.Video.Declined(), req.Video.state == trackDemanded),
		Audio: trackWord(req.Audio.Declined(), req.Audio.state == trackDemanded), ICETransportPolicy: string(req.ICETransportPolicy),
		Talkback: req.Talkback,
	}
	if req.Offer != nil {
		b.Request.Offer, rec.sdpDropped = sdpSummary(*req.Offer)
		b.Mode = string(ModeProvideOffer)
	} else {
		b.Mode = string(ModeSolicitOffer)
	}
	for _, s := range req.ICEServers {
		b.Request.ICEServers = append(b.Request.ICEServers, iceServers(s)...)
	}
	return rec
}

func trackWord(declined, demanded bool) string {
	switch {
	case declined:
		return "declined"
	case demanded:
		return "demanded"
	}
	return ""
}

// bind registers rec under the session's id once the camera named it.
func (r *camRecorder) bind(k sessionKey, rec *camRecord, life *lifecycle) {
	if r == nil || rec == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id := k.id
	rec.body.SessionID, rec.life = &id, life
	if r.stopped || len(r.live) >= camSessions {
		return
	}
	r.live[k] = rec
}

// started records the start's result and arms the first signal's timeout.
func (r *camRecorder) started(k sessionKey, rec *camRecord, res *startResult) {
	if r == nil || rec == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec.body.Mode = string(res.mode)
	for _, st := range []struct {
		kind StreamKind
		s    *resolvedStream
	}{{StreamVideo, res.video}, {StreamAudio, res.audio}} {
		if st.s == nil {
			continue
		}
		cs := diagreport.CameraStream{Kind: string(st.kind), ID: st.s.streamID, Degraded: st.s.degraded}
		l := leaseOf(st.kind, st.s)
		switch {
		case l.Video != nil:
			cs.Codec = videoCodecName(uint8(l.Video.Codec))
		case l.Audio != nil:
			cs.Codec = audioCodecName(uint8(l.Audio.Codec))
		}
		rec.body.Streams = append(rec.body.Streams, cs)
	}
	if r.live[k] != rec || rec.expect != "" {
		return
	}
	expect := "offer"
	if res.mode == ModeProvideOffer {
		expect = "answer"
	}
	if rec.seen[expect] {
		return // it came before the start returned: nothing to wait for
	}
	rec.expect = expect
	since := r.now()
	rec.stopTimer = r.after(camSignalTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if rec.expect != "" && r.live[k] == rec {
			rec.body.SignalTimeout = &diagreport.CameraTimeout{Since: since, Expected: rec.expect, BoundMS: camSignalTimeout.Milliseconds()}
		}
	})
}

// failed cuts the report of a start that failed with err; connected is
// the node's operational state over UDP at that moment: a camera the
// controller holds a session with that could not be reached over TCP
// is a TCP failure, not an offline camera.
func (r *camRecorder) failed(k *sessionKey, rec *camRecord, err error, connected bool) {
	if r == nil || rec == nil {
		return
	}
	r.mu.Lock()
	if k != nil && r.live[*k] == rec {
		delete(r.live, *k)
	}
	rec.expect = ""
	if rec.stopTimer != nil {
		rec.stopTimer()
	}
	rec.body.Trigger = diagreport.TriggerStartFailed
	f := cameraFailure(err)
	var unreachable *peer.UnreachableError
	if f.Class == diagreport.CameraOther && connected && errors.As(err, &unreachable) {
		f.Class = diagreport.CameraTCP
	}
	rec.body.Failure = f
	r.mu.Unlock()
	outcome := diagreport.OutcomeFailed
	if f.Class == diagreport.CameraCancelled {
		outcome = diagreport.OutcomeCancelled
	}
	r.cut(rec, outcome)
}

// signal records one signal of a session the recorder follows.
func (r *camRecorder) signal(k sessionKey, sig controller.CameraSignal) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.live[k]
	if rec == nil {
		return
	}
	s := diagreport.CameraSignal{At: r.now()}
	dropped := 0
	switch sig.Kind {
	case controller.CameraSignalOffer:
		s.Kind = "offer"
		s.SDP, dropped = sdpSummary(sig.SDP)
	case controller.CameraSignalAnswer:
		s.Kind = "answer"
		s.SDP, dropped = sdpSummary(sig.SDP)
	case controller.CameraSignalICECandidates:
		s.Kind = "ice-candidates"
		for i, c := range sig.Candidates {
			if i == camCandidates {
				break
			}
			s.Candidates = append(s.Candidates, iceCandidate(c.Candidate))
		}
	case controller.CameraSignalEnd:
		reason := uint8(sig.Reason)
		s.Kind, s.Reason = "end", &reason
	case controller.CameraSignalRefused:
		s.Kind, s.Refused = "refused", string(sig.Refused)
	default:
		return
	}
	if rec.seen == nil {
		rec.seen = map[string]bool{}
	}
	rec.seen[s.Kind] = true
	if s.Kind == rec.expect {
		rec.expect = ""
		if rec.stopTimer != nil {
			rec.stopTimer()
		}
	}
	rec.signals.Add(s)
	rec.sdpDropped += dropped
}

// refused records a signal the requestor refused for a session it knew
// no longer: on the session of that id the recorder follows, if any.
func (r *camRecorder) refused(sig controller.CameraSignal) {
	if r == nil {
		return
	}
	r.signal(sessionKey{target{sig.Session.PeerNodeId, sig.Session.PeerEndpointId}, sig.Session.Id}, sig)
}

// ended cuts the report of a session that ended.
func (r *camRecorder) ended(e cameraSessionEnded) {
	if r == nil {
		return
	}
	k := e.sessionKey
	r.mu.Lock()
	rec := r.live[k]
	if rec == nil || (rec.life != nil && e.life != rec.life) {
		r.mu.Unlock()
		return
	}
	delete(r.live, k)
	if rec.stopTimer != nil {
		rec.stopTimer()
	}
	end := &diagreport.CameraEnd{At: r.now(), Cause: string(e.cause)}
	if e.hasReason {
		reason := e.reason
		end.Reason = &reason
	}
	rec.body.End, rec.body.Trigger = end, diagreport.TriggerSessionEnded
	r.mu.Unlock()
	r.cut(rec, diagreport.OutcomeSucceeded)
}

// cut builds rec's report and hands it to the controller's keeper on a
// goroutine of its own, which stop waits for.
func (r *camRecorder) cut(rec *camRecord, outcome diagreport.Outcome) {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	body := rec.body
	body.Signals = rec.signals.Items()
	dropped, sdpDropped := rec.signals.Dropped, rec.sdpDropped
	r.wg.Add(1)
	r.mu.Unlock()
	rep := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindCamera, Variant: diagreport.Full, ID: diagrecord.NewReportID(),
		Role: diagreport.RoleController, Start: rec.start, End: r.now(), Outcome: outcome,
		Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(), Steps: []diagreport.Step{}, Camera: &body,
	}
	rep.NoteTruncated("camera.signals", dropped)
	rep.NoteTruncated("camera.sdp", sdpDropped)
	go func() {
		defer r.wg.Done()
		ctx, cancel := clock.WithTimeout(r.cutContext(), r.clk, camCutLimit)
		defer cancel()
		r.keep(ctx, rep)
	}()
}

// cutContext is the parent of a cut report's keep: the service's
// lifetime values, not its end — stop waits for the keep, which runs
// after the service's Close cancelled the lifetime.
func (r *camRecorder) cutContext() context.Context {
	if r.values == nil {
		return context.Background()
	}
	return context.WithoutCancel(r.values)
}

// stop ends the recording, disarms the timeouts and waits for the
// reports being kept.
func (r *camRecorder) stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stopped = true
	for k, rec := range r.live {
		if rec.stopTimer != nil {
			rec.stopTimer()
		}
		delete(r.live, k)
	}
	r.mu.Unlock()
	r.wg.Wait()
}

// cameraFailure classifies a start's error by its type: the typed errors
// of this package, a TCP session that could not be had, a status the
// camera answered, a cancelled start.
func cameraFailure(err error) *diagreport.CameraFailure {
	f := &diagreport.CameraFailure{Class: diagreport.CameraOther, Text: err.Error()}
	var (
		inc  *IncompatibleError
		exh  *ExhaustedError
		use  *InUseError
		ns   *NotSupportedError
		priv *PrivacyError
		stk  *StackError
		ise  *interaction.StatusError
		cse  *contract.StatusError
	)
	status := func(s contract.Status) *uint8 { v := uint8(s); return &v }
	switch {
	case errors.As(err, &priv):
		f.Class, f.Status = diagreport.CameraPrivacy, status(priv.DeviceStatus)
		for _, m := range priv.Modes {
			f.Modes = append(f.Modes, string(m))
		}
	case errors.As(err, &inc):
		f.Class, f.Reason, f.Track, f.Feature = diagreport.CameraIncompatible, string(inc.Reason), string(inc.Track), inc.Feature
		if inc.Bound != nil {
			f.Bound = string(inc.Bound.Field)
		}
		if inc.DeviceStatus != nil {
			f.Status = status(*inc.DeviceStatus)
		}
	case errors.As(err, &exh):
		f.Class = diagreport.CameraExhausted
	case errors.As(err, &use) || errors.Is(err, ErrStreamInUse):
		f.Class = diagreport.CameraInUse
	case errors.As(err, &ns):
		f.Class = diagreport.CameraNotSupported
		for _, c := range ns.Missing {
			f.Missing = append(f.Missing, uint32(c))
		}
	case errors.As(err, &stk):
		f.Class = diagreport.CameraStack
	case errors.Is(err, ErrInvalidArgument):
		f.Class = diagreport.CameraInvalidArgument
	case errors.Is(err, peer.ErrTCPUnsupported) || errors.Is(err, peer.ErrNoTCP):
		f.Class = diagreport.CameraTCP
	case errors.As(err, &ise):
		f.Class, f.Status, f.ClusterStatus = diagreport.CameraStatus, status(ise.Status), ise.ClusterStatus
	case errors.As(err, &cse):
		f.Class, f.Status, f.ClusterStatus = diagreport.CameraStatus, status(cse.Status), cse.ClusterStatus
	case errors.Is(err, context.Canceled):
		f.Class = diagreport.CameraCancelled
	}
	return f
}

// sdpSummary is what a report keeps of an SDP: its length, the media
// lines' kinds, the codecs of the rtpmap lines, the directions, and
// whether ICE credentials and a fingerprint are present — never their
// values nor the body. The lists are bounded; dropped is what the bounds
// left out.
func sdpSummary(sdp string) (s *diagreport.SDPSummary, dropped int) {
	s = &diagreport.SDPSummary{Length: len(sdp)}
	keep := func(list []string, limit int, term string) []string {
		if len(list) >= limit {
			dropped++
			return list
		}
		return append(list, bounded(term, camTerm))
	}
	for line := range strings.SplitSeq(sdp, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "m="):
			if kind, _, ok := strings.Cut(line[2:], " "); ok {
				s.Media = keep(s.Media, camMedia, kind)
			}
		case strings.HasPrefix(line, "a=rtpmap:"):
			if _, enc, ok := strings.Cut(line, " "); ok {
				name, _, _ := strings.Cut(enc, "/")
				if name != "" && !slices.Contains(s.Codecs, bounded(name, camTerm)) {
					s.Codecs = keep(s.Codecs, camCodecs, name)
				}
			}
		case line == "a=sendrecv" || line == "a=sendonly" || line == "a=recvonly" || line == "a=inactive":
			s.Directions = keep(s.Directions, camDirections, line[2:])
		case strings.HasPrefix(line, "a=ice-ufrag:"):
			s.ICEUfrag = true
		case strings.HasPrefix(line, "a=ice-pwd:"):
			s.ICEPwd = true
		case strings.HasPrefix(line, "a=fingerprint:"):
			s.Fingerprint = true
		}
	}
	return s, dropped
}

// bounded is a copy of the first limit bytes of s: a peer's text is kept
// neither at any length nor as a part of the message it came in.
func bounded(s string, limit int) string {
	return strings.Clone(s[:min(len(s), limit)])
}

// iceServers are the URLs of one ICE server as a report keeps them: the
// scheme, the host and the port, and whether a username and a credential
// were set — never their values.
func iceServers(s wpdef.ICEServerStruct) []diagreport.ICEServer {
	out := make([]diagreport.ICEServer, 0, len(s.Urls))
	for _, u := range s.Urls {
		scheme, rest, _ := strings.Cut(u, ":")
		rest, _, _ = strings.Cut(strings.TrimPrefix(rest, "//"), "?")
		if i := strings.LastIndex(rest, "@"); i >= 0 {
			rest = rest[i+1:] // userinfo never travels
		}
		host, port := rest, ""
		if h, p, err := splitHostPort(rest); err == nil {
			host, port = h, p
		}
		out = append(out, diagreport.ICEServer{
			Scheme: strings.ToLower(scheme), Host: host, Port: port,
			HasUsername: s.Username != nil, HasCredential: s.Credential != nil,
		})
	}
	return out
}

// splitHostPort splits host:port, the host bracketed when IPv6; a
// string without a port is an error.
func splitHostPort(s string) (host, port string, err error) {
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", "", errors.New("camera: unclosed bracket")
		}
		host, rest := s[1:end], s[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return host, "", nil
		}
		return host, rest[1:], nil
	}
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", "", errors.New("camera: no port")
	}
	if _, err := strconv.ParseUint(s[i+1:], 10, 16); err != nil {
		return "", "", err
	}
	return s[:i], s[i+1:], nil
}

// iceCandidate is what a report keeps of an ICE candidate line
// ("candidate:<foundation> <component> <transport> <priority> <address>
// <port> typ <type> …", RFC 8839 §5.1): its type, transport and address
// with the address's class; an mDNS name (".local") is flagged.
func iceCandidate(line string) diagreport.ICECandidate {
	f := strings.Fields(strings.TrimPrefix(strings.TrimPrefix(line, "a="), "candidate:"))
	var c diagreport.ICECandidate
	if len(f) >= 6 {
		c.Transport, c.Address = strings.ToLower(bounded(f[2], camTerm)), bounded(f[4], camAddress)
		if a, err := netip.ParseAddr(c.Address); err == nil {
			c.Class = diagreport.ClassOf(a)
		} else if strings.HasSuffix(strings.ToLower(c.Address), ".local") {
			c.MDNS = true
		}
	}
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "typ" {
			c.Type = bounded(f[i+1], camTerm)
			break
		}
	}
	return c
}

// videoCodecName and audioCodecName name the CameraAvStreamManagement
// codec enums.
func videoCodecName(c uint8) string {
	switch c {
	case 0:
		return "H264"
	case 1:
		return "HEVC"
	case 2:
		return "VVC"
	case 3:
		return "AV1"
	}
	return fmt.Sprintf("codec-%d", c)
}

func audioCodecName(c uint8) string {
	switch c {
	case 0:
		return "Opus"
	case 1:
		return "AAC-LC"
	}
	return fmt.Sprintf("codec-%d", c)
}
