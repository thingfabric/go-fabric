// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// The camera's WebRTC signalling, as connectedhomeip's camera-app at the
// harness pin 6170af84 does it
// (examples/camera-app/linux/src/clusters/webrtc-provider/
// webrtc-provider-manager.cpp): a ProvideOffer counts the session's
// streams (AcquireAudioVideoStreams, :522), the offer goes to the peer
// connection and its answer to the requestor as the Answer command once
// the local description is there (:531-532, OnLocalDescription
// :1124-1150, ScheduleAnswerSend :865-889, SendAnswerCommand :1189-1218);
// a session's end releases the streams (CleanupSession :1021-1032); soft
// livestream privacy turned on ends every session with End reason
// PrivacyMode (LiveStreamPrivacyModeChanged :1063-1087, the End at
// :990-1000; camera-device.cpp:1670-1677).
//
// The camera-app has a media stack that describes its sessions; this
// simulation has none and writes the descriptions itself, by the rules
// for WebRTC endpoints (JSEP, RFC 8829): an answer to each offered media
// section, an ICE ufrag and pwd of the session, and the SHA-256
// fingerprint of a self-signed certificate generated for the camera. No
// ICE candidate is gathered or sent and no DTLS handshake answered: a
// case that waits for the camera's candidates, a connected peer or media
// (TC-WEBRTCP-2.22, 2.23, 2.33) still times out.

// camSessionStreams are the streams a WebRTC session counted.
type camSessionStreams struct{ videos, audios []uint16 }

// camAnswerAttempts and camAnswerRetry bound the Answer's send. The
// session enters CurrentSessions when the port has returned — the send
// waits for that, on the provider's change notification — and the
// requestor knows it only once it read ProvideOfferResponse
// (WebRTCTransportProviderClient::HandleProvideOfferResponse →
// UpsertSession, src/controller/webrtc/WebRTCTransportProviderClient.cpp:
// 312-334 at 6170af84); before that its Answer handler answers NOT_FOUND
// (WebRTCTransportRequestorCluster.cpp:199-202). The camera-app sends the
// Answer from a lambda scheduled after the command (ScheduleAnswerSend),
// so the response leaves first; here a NOT_FOUND is retried instead, on
// the camera's clock, a few times: the window is the requestor reading
// one response. A requestor that never learns the session (a ProvideOffer
// sent without its provider client) gets camAnswerAttempts Answers, not
// one per retry for seconds.
const (
	camAnswerAttempts = 10
	camAnswerRetry    = 50 * time.Millisecond
)

// camSessionSignal is what a WebRTC session's descriptions share: one ICE
// ufrag and pwd — another pair asks for an ICE restart (RFC 8839
// §4.4.1.1.1), which the harness's peer connection refuses — and one
// session id, whose version each description raises (RFC 8866 §5.2). ended
// is closed when the session ends, which stops a pending Answer.
type camSessionSignal struct {
	ufrag, pwd  string
	sdpID       uint64
	sdpVersions atomic.Uint64
	ended       chan struct{}
}

// local is what the session's next description says of the camera.
func (s *camSessionSignal) local(fingerprint string) camLocal {
	return camLocal{sdpID: s.sdpID, sdpVersion: s.sdpVersions.Add(1), ufrag: s.ufrag, pwd: s.pwd, fingerprint: fingerprint}
}

// sessionSignal is the session's signal, made at its first answer.
func (c *demoCamera) sessionSignal(id uint16) *camSessionSignal {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sig, ok := c.signals[id]; ok {
		return sig
	}
	if c.signals == nil {
		c.signals = map[uint16]*camSessionSignal{}
	}
	sig := &camSessionSignal{ufrag: camICEString(8), pwd: camICEString(24), sdpID: camSDPID(), ended: make(chan struct{})}
	c.signals[id] = sig
	return sig
}

// sessionEnded is the camera-app's CleanupSession (:1021-1050) for the
// simulation: the session's streams are released and its pending Answer
// stopped.
func (c *demoCamera) sessionEnded(ctx context.Context, id uint16) {
	c.releaseStreams(ctx, id)
	c.mu.Lock()
	sig, ok := c.signals[id]
	delete(c.signals, id)
	c.mu.Unlock()
	if ok {
		close(sig.ended)
	}
}

// lifeContext is the context the camera's background work ends with: the
// daemon's, from attach; the background one before attach (tests).
func (c *demoCamera) lifeContext() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.life == nil {
		return context.Background()
	}
	return c.life
}

// provider is the camera's WebRtcTransportProvider kit server, through
// its typed server's Host.
func (c *demoCamera) provider() (*wpdef.Server, wpdef.Host, bool) {
	srv := c.camera.WebRtcTransportProvider()
	host := srv.Host()
	return srv, host, host != nil
}

// acquireStreams is AcquireAudioVideoStreams
// (webrtc-provider-manager.cpp:1331-1344 →
// camera-av-stream-manager.cpp:966-1025 OnTransportAcquireAudioVideoStreams):
// each of the session's streams is counted up; one the stream management
// refuses is logged and not counted. What was counted is kept for the
// release.
func (c *demoCamera) acquireStreams(ctx context.Context, id uint16, videos, audios *[]uint16) {
	host := c.camera.CameraAvStreamManagement().Host()
	if host == nil {
		return
	}
	var got camSessionStreams
	for _, a := range deref(audios) {
		if err := host.UpdateAudioStreamRefCount(ctx, a, true); err != nil {
			c.logger.Info("camerasim.acquire", slog.Uint64("session", uint64(id)), slog.Uint64("audio", uint64(a)), slog.Any("err", err))
			continue
		}
		got.audios = append(got.audios, a)
	}
	for _, v := range deref(videos) {
		if err := host.UpdateVideoStreamRefCount(ctx, v, true); err != nil {
			c.logger.Info("camerasim.acquire", slog.Uint64("session", uint64(id)), slog.Uint64("video", uint64(v)), slog.Any("err", err))
			continue
		}
		got.videos = append(got.videos, v)
	}
	c.mu.Lock()
	if c.sessionStreams == nil {
		c.sessionStreams = map[uint16]camSessionStreams{}
	}
	c.sessionStreams[id] = got
	c.mu.Unlock()
}

// releaseStreams is ReleaseAudioVideoStreams (:1346-1359 →
// OnTransportReleaseAudioVideoStreams, camera-av-stream-manager.cpp:
// 1027-1086): the streams the session counted are counted down, once.
func (c *demoCamera) releaseStreams(ctx context.Context, id uint16) {
	c.mu.Lock()
	got, ok := c.sessionStreams[id]
	delete(c.sessionStreams, id)
	c.mu.Unlock()
	host := c.camera.CameraAvStreamManagement().Host()
	if !ok || host == nil {
		return
	}
	for _, a := range got.audios {
		if err := host.UpdateAudioStreamRefCount(ctx, a, false); err != nil {
			c.logger.Info("camerasim.release", slog.Uint64("session", uint64(id)), slog.Uint64("audio", uint64(a)), slog.Any("err", err))
		}
	}
	for _, v := range got.videos {
		if err := host.UpdateVideoStreamRefCount(ctx, v, false); err != nil {
			c.logger.Info("camerasim.release", slog.Uint64("session", uint64(id)), slog.Uint64("video", uint64(v)), slog.Any("err", err))
		}
	}
}

func deref(ids *[]uint16) []uint16 {
	if ids == nil {
		return nil
	}
	return *ids
}

// answerOffer builds the answer to a ProvideOffer's SDP and sends it to
// the requestor as the Answer command, from its own goroutine (the
// camera-app's ScheduleAnswerSend). The goroutine runs on ctx without its
// cancellation — the command that carried the offer has answered by then
// — and ends with the daemon (lifeContext) and with the session
// (sessionEnded): no Answer goes out for an ended session. Every answer
// of a session carries the session's ICE credentials (sessionSignal). An
// offer the answer cannot be built from — no media section — is logged
// and not answered.
//
// Each step logs a Debug line — the wait for the session, the session
// seen, every attempt and its outcome, and each exit that sends nothing
// (no provider, the session ended, the daemon stopping) — so a run in
// which no Answer reached the requestor says where the goroutine stopped;
// [camera.Provider.Answer]'s own lines say whether the send to the
// requestor returned (issue #596 B).
func (c *demoCamera) answerOffer(ctx context.Context, id uint16, offer string) {
	fingerprint, err := c.dtlsFingerprint()
	if err != nil {
		c.logger.Info("camerasim.answer", slog.Uint64("session", uint64(id)), slog.Any("err", err))
		return
	}
	sig := c.sessionSignal(id)
	answer, err := camAnswerSDP(offer, sig.local(fingerprint))
	if err != nil {
		c.logger.Info("camerasim.answer", slog.Uint64("session", uint64(id)), slog.Any("err", err))
		return
	}
	c.sendSDP(ctx, id, "answer", func(ctx context.Context, provider wpdef.Host) error { return provider.Answer(ctx, id, answer) })
}

// offerSolicited builds the camera's offer for a session SolicitOffer
// opened and sends it to the requestor as the Offer command, as
// answerOffer sends an answer: the camera-app creates the offer whether
// or not the response deferred it (HandleSolicitOffer,
// webrtc-provider-manager.cpp at 043d5633: outDeferredOffer is set at
// :238 and nothing after it branches on it; past the OutOfResources
// early return :306-322, Start, AddAudioTrack, AddVideoTrack :324-326,
// CreateOffer :338-339; OnLocalDescription :1239-1241 schedules
// HandleLocalDescription :1267, which calls ScheduleOfferSend :1290-1291,
// defined :946; SendOfferCommand :1208). TC-WEBRTCP-2.11 waits 30 s for
// it (TC_WEBRTCP_2_11.py:149-163).
func (c *demoCamera) offerSolicited(ctx context.Context, id uint16) {
	fingerprint, err := c.dtlsFingerprint()
	if err != nil {
		c.logger.Info("camerasim.offer", slog.Uint64("session", uint64(id)), slog.Any("err", err))
		return
	}
	sig := c.sessionSignal(id)
	offer := camOfferSDP(sig.local(fingerprint))
	c.sendSDP(ctx, id, "offer", func(ctx context.Context, provider wpdef.Host) error { return provider.Offer(ctx, id, offer) })
}

// sendSDP sends the session's offer or answer (what) from its own
// goroutine once the session is in CurrentSessions, retrying a NOT_FOUND
// of the requestor (camAnswerAttempts, camAnswerRetry).
func (c *demoCamera) sendSDP(ctx context.Context, id uint16, what string, send func(context.Context, wpdef.Host) error) {
	sig := c.sessionSignal(id)
	srv, provider, ok := c.provider()
	if !ok {
		c.logger.Debug("camerasim."+what+".stopped", slog.Uint64("session", uint64(id)), slog.String("reason", "no WebRtcTransportProvider kit server"))
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(c.lifeContext(), cancel) //nolint:contextcheck // the daemon's life ends the send, not the request's
	changed := make(chan struct{}, 1)
	unsubscribe := specserver.Changes(srv.Underlying(), func(context.Context, contract.Change) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	go func() {
		defer cancel()
		defer stop()
		defer unsubscribe()
		session := slog.Uint64("session", uint64(id))
		seen := false
		for attempt := 1; ; {
			if _, ok := c.currentSession(id); !ok {
				// Not yet in CurrentSessions: the server stores it when the
				// port has returned.
				c.logger.Debug("camerasim."+what+".waiting", session)
				select {
				case <-changed:
					continue
				case <-sig.ended:
					c.logger.Debug("camerasim."+what+".stopped", session, slog.String("reason", "session ended while waiting for it"))
					return
				case <-ctx.Done():
					c.logger.Debug("camerasim."+what+".stopped", session, slog.String("reason", "daemon stopping while waiting for the session"))
					return
				}
			}
			if !seen {
				seen = true
				c.logger.Debug("camerasim."+what+".session_seen", session)
			}
			c.logger.Debug("camerasim."+what+".attempt", session, slog.Int("attempt", attempt))
			err := send(ctx, provider)
			if err == nil {
				c.logger.Debug("camerasim."+what+".sent", session, slog.Int("attempt", attempt))
				return
			}
			if specserver.StatusOf(err) != contract.StatusNotFound || attempt >= camAnswerAttempts {
				c.logger.Info("camerasim."+what, session, slog.Int("attempt", attempt), slog.Any("err", err))
				return
			}
			c.logger.Debug("camerasim."+what+".retry", session, slog.Int("attempt", attempt), slog.Any("err", err))
			attempt++
			t := c.clk.NewTimer(camAnswerRetry)
			select {
			case <-t.C():
			case <-sig.ended:
				t.Stop()
				c.logger.Debug("camerasim."+what+".stopped", session, slog.String("reason", "session ended before the retry"))
				return
			case <-ctx.Done():
				t.Stop()
				c.logger.Debug("camerasim."+what+".stopped", session, slog.String("reason", "daemon stopping before the retry"))
				return
			}
		}
	}()
}

// livestreamPrivacyOn is LiveStreamPrivacyModeChanged(true)
// (webrtc-provider-manager.cpp:1063-1087): every session ends with End
// reason PrivacyMode (the End chosen at :990-997 while
// mSoftLiveStreamPrivacyEnabled) and is cleaned up (:999-1000,
// CleanupSession: its streams released). The camera-app sends End
// asynchronously and releases at once; here the release comes first, so
// a requestor that reads the counts after End sees them released either
// way. [camera.Provider.End] takes the session out of CurrentSessions.
func (c *demoCamera) livestreamPrivacyOn(ctx context.Context) {
	_, provider, ok := c.provider()
	if !ok {
		return
	}
	for _, s := range provider.Sessions() {
		c.sessionEnded(ctx, s.Id)
		if err := provider.End(c.lifeContext(), s.Id, wpdef.WebRTCEndReasonPrivacyMode); err != nil { //nolint:contextcheck // the daemon's life ends the session's end, not the privacy change that asked for it
			c.logger.Info("camerasim.privacyend", slog.Uint64("session", uint64(s.Id)), slog.Any("err", err))
		}
	}
}

// dtlsFingerprint is the SHA-256 fingerprint of the camera's DTLS
// certificate, a self-signed ECDSA P-256 one made at the first answer.
// Its key never takes part in a handshake: no ICE pair forms.
func (c *demoCamera) dtlsFingerprint() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fingerprint != "" {
		return c.fingerprint, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", fmt.Errorf("DTLS key: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "camerasim"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", fmt.Errorf("DTLS certificate: %w", err)
	}
	c.fingerprint = camFingerprint(der)
	return c.fingerprint, nil
}

// camFingerprint is the SDP form of a certificate's SHA-256 fingerprint
// (RFC 8122 §5): upper-case hex bytes joined by colons.
func camFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// camICEString is a random string of n ice-chars (RFC 8839 §5.4:
// ALPHA / DIGIT / "+" / "/"); the ufrag takes at least 4, the pwd at
// least 22.
func camICEString(n int) string {
	const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand.Read does not fail (Go 1.24+)
	}
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

// camSDPID is a session id for the o= line: 63 random bits, as RFC 8829
// §5.2.1 recommends.
func camSDPID() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand.Read does not fail (Go 1.24+)
	}
	return binary.BigEndian.Uint64(b[:]) >> 1
}

// camLocal is what a description says of the camera itself.
type camLocal struct {
	sdpID, sdpVersion       uint64
	ufrag, pwd, fingerprint string
}

// transport are the attributes of the camera's transport: its ICE
// credentials (RFC 8839 §5.4), its certificate (RFC 8122 §5) and its DTLS
// role (RFC 8842 §5.2, §5.3).
func (l camLocal) transport(role string) []string {
	return []string{"ice-ufrag:" + l.ufrag, "ice-pwd:" + l.pwd, "fingerprint:sha-256 " + l.fingerprint, "setup:" + role}
}

// camMedia is a media section the camera describes.
type camMedia struct {
	kind, proto, format string
	attrs               []string
}

// camSDP writes a session description (RFC 8866 §5). What the session part
// says is fixed by RFC 8829 §5.2.1: no user name, no address and no name of
// the session, no time bounds. Every section has port 9 and the
// unspecified address, which stand for "no candidate yet" (RFC 8840
// §4.1.1). No ICE option is named: the camera trickles no candidate.
func camSDP(local camLocal, groups [][]string, media []camMedia) string {
	lines := []string{
		"v=0", fmt.Sprintf("o=- %d %d IN IP4 0.0.0.0", local.sdpID, local.sdpVersion), "s=-", "t=0 0",
	}
	for _, mids := range groups {
		lines = append(lines, "a=group:BUNDLE "+strings.Join(mids, " "))
	}
	for _, m := range media {
		lines = append(lines, fmt.Sprintf("m=%s 9 %s %s", m.kind, m.proto, m.format), "c=IN IP4 0.0.0.0")
		for _, a := range m.attrs {
			lines = append(lines, "a="+a)
		}
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

// camOfferSDP is the camera's offer. What it offers is what the camera-app
// adds to its peer connection (AddAudioTrack, AddVideoTrack,
// webrtc-provider-manager.cpp:325-326 at 043d5633): opus audio in both
// directions at payload type 111 in the section "audio" and H264 video to
// the requestor at 96 in the section "video" (webrtc-transport.h:116-119).
// opus is always 48000/2 in an rtpmap (RFC 7587 §7); the H264 profile is
// constrained baseline, level 3.1, in non-interleaved mode (RFC 6184 §8.1).
//
// Both sections are bundled, and as no answer has agreed to that yet each
// carries the transport (RFC 9143 §7.1.3). The offerer's DTLS role is
// actpass (RFC 8842 §5.2).
func camOfferSDP(local camLocal) string {
	section := func(kind, direction, format, codec, parameters string) camMedia {
		attrs := []string{"rtpmap:" + format + " " + codec, "fmtp:" + format + " " + parameters, direction, "mid:" + kind}
		return camMedia{kind: kind, proto: "UDP/TLS/RTP/SAVPF", format: format, attrs: append(append(attrs, local.transport("actpass")...), "rtcp-mux")}
	}
	return camSDP(local, [][]string{{"audio", "video"}}, []camMedia{
		section("audio", "sendrecv", "111", "opus/48000/2", "useinbandfec=1"),
		section("video", "sendonly", "96", "H264/90000", "packetization-mode=1;profile-level-id=42e01f"),
	})
}

// camAnswerSDP is the answer to offer: one section for each offered one,
// in the offer's order (RFC 3264 §6), with
//
//   - the offer's kind and protocol, and its mid if it has one (RFC 8829
//     §5.3.1);
//   - one of the offered formats (chooseFormat), with the offer's rtpmap and
//     fmtp values for it;
//   - the opposite direction (RFC 3264 §6.1);
//   - for a data channel the SCTP port in place of the direction (RFC 8841
//     §5.1).
//
// The bundles offered are taken as they are. The camera's transport stands
// in the first section of a bundle, for all of its sections, and in every
// section outside one (RFC 9143 §7.1.3, §7.3.1), with rtcp-mux if the offer
// has it (RFC 5761 §5.1.1). Sections outside a bundle share the session's
// one pair of ICE credentials, where RFC 8829 §5.3.1 wants a pair for each:
// no pair of the camera is ever used. The DTLS role is active, the
// answerer's to an offer of actpass (RFC 8842 §5.3).
//
// The harness's peer connection drops an answer without ICE credentials
// and a fingerprint (ValidateSdpFields, src/controller/webrtc/
// WebRTCClient.cpp:72-82 at 6170af84), refuses one without an active media
// section, and finds its tracks by mid.
//
// An offer without a media section is an error.
func camAnswerSDP(offer string, local camLocal) (string, error) {
	offered, err := camParseOffer(offer)
	if err != nil {
		return "", err
	}
	media := make([]camMedia, 0, len(offered.sections))
	for _, s := range offered.sections {
		m := camMedia{kind: s.kind, proto: s.proto, format: s.chooseFormat()}
		if s.isData() {
			m.attrs = append(m.attrs, "sctp-port:5000")
		} else {
			for _, name := range []string{"rtpmap", "fmtp"} {
				for _, value := range s.values(name) {
					if format, _, _ := strings.Cut(value, " "); format == m.format {
						m.attrs = append(m.attrs, name+":"+value)
					}
				}
			}
			m.attrs = append(m.attrs, camOpposite(s.direction()))
		}
		mid, named := s.value("mid")
		if named {
			m.attrs = append(m.attrs, "mid:"+mid)
		}
		if !named || !offered.bundledIntoAnother(mid) {
			m.attrs = append(m.attrs, local.transport("active")...)
			if _, mux := s.value("rtcp-mux"); mux {
				m.attrs = append(m.attrs, "rtcp-mux")
			}
		}
		media = append(media, m)
	}
	return camSDP(local, offered.bundles, media), nil
}

// camOpposite is the direction that answers an offered one.
func camOpposite(direction string) string {
	switch direction {
	case "sendonly":
		return "recvonly"
	case "recvonly":
		return "sendonly"
	}
	return direction
}

// camOffer is what the answer is made from.
type camOffer struct {
	// bundles are the mids of each BUNDLE group.
	bundles  [][]string
	sections []camOffered
}

// bundledIntoAnother reports whether the section mid shares the transport
// of another one, the first of its bundle.
func (o camOffer) bundledIntoAnother(mid string) bool {
	return slices.ContainsFunc(o.bundles, func(mids []string) bool { return slices.Index(mids, mid) > 0 })
}

// camOffered is an offered media section. Its attributes are those of the
// section, then those of the session, which hold for each section that does
// not have its own (RFC 8829 §5.3.1).
type camOffered struct {
	kind, proto string
	formats     []string
	attrs       []string
}

// values are the values of the attributes called name; that of an
// attribute without one is "".
func (s camOffered) values(name string) []string {
	var out []string
	for _, a := range s.attrs {
		if key, value, _ := strings.Cut(a, ":"); key == name {
			out = append(out, value)
		}
	}
	return out
}

func (s camOffered) value(name string) (string, bool) {
	if v := s.values(name); len(v) > 0 {
		return v[0], true
	}
	return "", false
}

// direction is the offered direction, sendrecv without one (RFC 3264 §5.1).
func (s camOffered) direction() string {
	for _, a := range s.attrs {
		switch a {
		case "sendrecv", "sendonly", "recvonly", "inactive":
			return a
		}
	}
	return "sendrecv"
}

// isData reports a data channel's section (RFC 8841 §4.2).
func (s camOffered) isData() bool { return strings.HasSuffix(s.proto, "/SCTP") }

// chooseFormat is the answered format: H264 for video and opus for audio,
// the codecs the camera-app answers with (GetPayloadType,
// webrtc-provider-manager.cpp:502-517), else the first offered.
func (s camOffered) chooseFormat() string {
	codec := map[string]string{"video": "H264", "audio": "opus"}[s.kind]
	for _, value := range s.values("rtpmap") {
		format, encoding, _ := strings.Cut(value, " ")
		name, _, _ := strings.Cut(encoding, "/")
		if strings.EqualFold(name, codec) && slices.Contains(s.formats, format) {
			return format
		}
	}
	return s.formats[0]
}

// camParseOffer reads the bundles and the media sections of an offer. One
// without a section, or with an m= line short of a protocol or a format
// (RFC 8866 §5.14), is an error.
func camParseOffer(offer string) (camOffer, error) {
	var out camOffer
	var session []string
	for line := range strings.Lines(offer) {
		line = strings.TrimRight(line, "\r\n")
		if media, ok := strings.CutPrefix(line, "m="); ok {
			f := strings.Fields(media)
			if len(f) < 4 {
				return camOffer{}, fmt.Errorf("offer media line %q: no protocol or format", line)
			}
			out.sections = append(out.sections, camOffered{kind: f[0], proto: f[2], formats: f[3:]})
			continue
		}
		attr, ok := strings.CutPrefix(line, "a=")
		if !ok {
			continue
		}
		if n := len(out.sections); n > 0 {
			out.sections[n-1].attrs = append(out.sections[n-1].attrs, attr)
			continue
		}
		if mids, ok := strings.CutPrefix(attr, "group:BUNDLE "); ok {
			out.bundles = append(out.bundles, strings.Fields(mids))
			continue
		}
		session = append(session, attr)
	}
	if len(out.sections) == 0 {
		return camOffer{}, errors.New("offer has no media section")
	}
	for i := range out.sections {
		out.sections[i].attrs = append(out.sections[i].attrs, session...)
	}
	return out, nil
}
