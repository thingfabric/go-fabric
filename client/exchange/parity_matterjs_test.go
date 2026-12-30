// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

// Parity of the exchange layer's constants and formulas with matter.js at
// 2fc8945be (packages/protocol/src). The expected values are computed by
// hand from the cited TypeScript, not by the Go code under test.

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestParityMRPConstants: protocol/MRP.ts:33-61 and
// ExchangeManager.ts:62, :171, SessionManager.ts:208, MessageCodec.ts:33.
func TestParityMRPConstants(t *testing.T) {
	t.Parallel()
	checks := []struct {
		name      string
		got, want any
	}{
		{"MAX_TRANSMISSIONS (MRP.ts:33)", MaxTransmissions, 5},
		{"BACKOFF_BASE (MRP.ts:36)", mrp.MRPBackoffThreshold, 1.6},
		{"BACKOFF_JITTER (MRP.ts:39)", mrp.MRPBackoffJitterFactor, 0.25},
		{"BACKOFF_MARGIN (MRP.ts:42)", mrp.MRPBackoffMargin, 1.1},
		{"STANDALONE_ACK_TIMEOUT (MRP.ts:48)", mrp.DefaultStandaloneAckDelay, 200 * time.Millisecond},
		{"DEFAULT_EXPECTED_PROCESSING_TIME (MRP.ts:55)", DefaultExpectedProcessingTime, 2 * time.Second},
		{"PEER_RESPONSE_TIME_BUFFER (MRP.ts:61)", peerResponseTimeBuffer, 5 * time.Second},
		{"MAXIMUM_CONCURRENT_OUTGOING_EXCHANGES_PER_SESSION (ExchangeManager.ts:62)", MaxConcurrentExchangesPerSession, 30},
		{"exchange index flag (ExchangeManager.ts:171)", initiatedExchangeFlag, uint32(0x10000)},
		{"ID_SPACE_UPPER_BOUND (SessionManager.ts:208)", sessionIDUpperBound, datatype.SessionID(0xFFFF)},
		{"UNICAST_UNSECURE_SESSION_ID (MessageCodec.ts:33)", datatype.UnsecuredSessionID, datatype.SessionID(0)},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// TestParityRetransmissionInterval: MRP.ts:162-190 —
// floor(base · 1.1 · 1.6^max(0, n−1) · (1 + r · 0.25)), base the active
// interval for an active peer and the idle interval otherwise.
func TestParityRetransmissionInterval(t *testing.T) {
	t.Parallel()
	defaults := IntervalsOf(sessionparams.Parameters{})
	for _, c := range []struct {
		n      int
		active bool
		r      float64
		want   time.Duration
	}{
		{0, true, 0, 330},      // 300·1.1
		{1, true, 0, 330},      // threshold 1: no growth on the first retry
		{2, true, 0, 528},      // 330·1.6
		{3, true, 1, 1056},     // 330·2.56·1.25
		{4, true, 1, 1689},     // 330·4.096·1.25 = 1689.6
		{0, false, 1, 687},     // 500·1.1·1.25 = 687.5
		{4, false, 0.5, 2534},  // 550·4.096·1.125 = 2534.4
		{5, false, 1, 4505},    // 550·6.5536·1.25 = 4505.6
		{1, false, 0.999, 687}, // 550·1.24975 = 687.36
	} {
		if got := RetransmissionInterval(c.n, defaults, c.active, c.r, Pad{}); got != c.want*time.Millisecond {
			t.Errorf("RetransmissionInterval(%d, active=%v, r=%v) = %v, want %vms", c.n, c.active, c.r, got, c.want)
		}
	}
}

// TestParityMaxPeerResponseTime: MRP.ts:79-120 and :198-224 for UDP —
// our side assumed active, an active peer turning idle past its active
// threshold, the expected processing time and the 5 s buffer.
func TestParityMaxPeerResponseTime(t *testing.T) {
	t.Parallel()
	local := IntervalsOf(DefaultLocalParameters(versiontest.Profile()))
	// Local, active throughout: 412 + 412 + 660 + 1056 + 1689 = 4229.
	if got := MaxPeerResponseTime(nil, false, local, DefaultExpectedProcessingTime, Pad{}); got != 11229*time.Millisecond {
		t.Errorf("without peer = %v, want 11229ms", got)
	}
	// An idle peer with the defaults: 687 + 687 + 1100 + 1760 + 2816 = 7050.
	if got := MaxPeerResponseTime(&local, false, local, DefaultExpectedProcessingTime, Pad{}); got != 18279*time.Millisecond {
		t.Errorf("with idle peer = %v, want 18279ms", got)
	}
	// A peer with a 500 ms active threshold: 412, 412 (412 ≤ 500), then
	// idle from the third transmission (824 > 500): 1100 + 1760 + 2816.
	short := Intervals{Idle: 500 * time.Millisecond, Active: 300 * time.Millisecond, ActiveThreshold: 500 * time.Millisecond}
	if got := MaxPeerResponseTime(&short, true, local, 0, Pad{}); got != (6500+4229+5000)*time.Millisecond {
		t.Errorf("active peer turning idle = %v, want 15729ms", got)
	}
}

// TestParitySessionParameterFallbacks: SessionIntervals.ts:45-49,
// SessionParameters.ts:48-91, :147-199 and Specification.ts:113-127.
func TestParitySessionParameterFallbacks(t *testing.T) {
	t.Parallel()
	got := PeerParameters(nil)
	want := sessionparams.Parameters{
		SessionIdleInterval: 500, SessionActiveInterval: 300, SessionActiveThreshold: 4000,
		DataModelRevision: 17, InteractionModelRevision: 11, SpecificationVersion: 0, MaxPathsPerInvoke: 1,
	}
	if got != want {
		t.Errorf("PeerParameters(nil) = %+v, want %+v", got, want)
	}
	// TCP is cleared below Matter 1.5; MaxTCPMessageSize only with TCP
	// and 64000 when not stated.
	old := PeerParameters(&sessionparams.Parameters{SpecificationVersion: 0x01040000, SupportedTransports: sessionparams.TransportTCPServer, MaxTCPMessageSize: 9000})
	if old.SupportedTransports != 0 || old.MaxTCPMessageSize != 0 {
		t.Errorf("1.4 peer keeps TCP: %+v", old)
	}
	tcp := PeerParameters(&sessionparams.Parameters{SpecificationVersion: 0x01050000, SupportedTransports: sessionparams.TransportTCPServer})
	if tcp.SupportedTransports != sessionparams.TransportTCPServer || tcp.MaxTCPMessageSize != 64000 {
		t.Errorf("1.5 peer with TCP: %+v", tcp)
	}
	local := DefaultLocalParameters(versiontest.Profile())
	if local.DataModelRevision != 21 || local.SpecificationVersion != 0x01060100 ||
		local.InteractionModelRevision != uint16(versiontest.IM()) || versiontest.IM() != 12 || local.MaxPathsPerInvoke != 1 ||
		local.SessionIdleInterval != 500 || local.SessionActiveInterval != 300 || local.SessionActiveThreshold != 4000 {
		t.Errorf("DefaultLocalParameters = %+v", local)
	}
	// The object spread of PaseClient.ts:168-171 / CaseClient.ts:185-189.
	over := Overlay(want, &sessionparams.Parameters{
		SessionIdleInterval: 1, SessionActiveInterval: 2, SessionActiveThreshold: 3, DataModelRevision: 4,
		InteractionModelRevision: 5, SpecificationVersion: 6, MaxPathsPerInvoke: 7, SupportedTransports: 8, MaxTCPMessageSize: 9,
	})
	if over != (sessionparams.Parameters{
		SessionIdleInterval: 1, SessionActiveInterval: 2, SessionActiveThreshold: 3, DataModelRevision: 4,
		InteractionModelRevision: 5, SpecificationVersion: 6, MaxPathsPerInvoke: 7, SupportedTransports: 8, MaxTCPMessageSize: 9,
	}) {
		t.Errorf("Overlay = %+v", over)
	}
	if Overlay(want, nil) != want || Overlay(want, &sessionparams.Parameters{}) != want {
		t.Error("Overlay with nothing stated changed the base")
	}
}

// TestParityStatusReport: ProtocolStatusMessage.ts:39-66 and
// SecureChannelMessenger.ts:251-276.
func TestParityStatusReport(t *testing.T) {
	t.Parallel()
	body := mrp.StatusReport{General: 1, ProtocolID: 0, Protocol: 2, Data: []byte{0xAA}}.Encode()
	if string(body) != "\x01\x00\x00\x00\x00\x00\x02\x00\xAA" {
		t.Fatalf("Encode = %x", body)
	}
	r, ok := mrp.DecodeStatusReport(body)
	if !ok || r.General != 1 || r.Protocol != 2 || string(r.Data) != "\xAA" {
		t.Fatalf("Decode = %+v", r)
	}
	if _, ok := mrp.DecodeStatusReport(body[:7]); ok {
		t.Fatal("a 7-byte body decoded")
	}
	if err := CheckStatusReport(mrp.StatusReport{}.Encode()); err != nil {
		t.Fatalf("Success: %v", err)
	}
	err := CheckStatusReport(body)
	var se *StatusReportError
	if !errors.As(err, &se) || se.Report.Protocol != 2 || !errors.Is(err, ErrTransient) || se.Error() == "" {
		t.Fatalf("failure = %v", err)
	}
	// General success with a protocol code other than Success fails too.
	if CheckStatusReport(mrp.StatusReport{Protocol: 3}.Encode()) == nil {
		t.Fatal("CloseSession accepted as success")
	}
	if CheckStatusReport(nil) == nil {
		t.Fatal("empty body accepted")
	}
	pu := &PeerUnresponsiveError{Waited: time.Second}
	pm := &PeerMessageMissingError{Timeout: time.Second}
	// RetransmissionLimitReachedError (protocol/errors.ts:17) is a
	// NoResponseTimeoutError, not a transient peer error.
	if errors.Is(ErrRetransmissionLimit, ErrTransient) {
		t.Fatal("ErrRetransmissionLimit is transient")
	}
	if pu.Error() == "" || pm.Error() == "" || pm.Is(ErrFlow) {
		t.Fatal("error strings")
	}
}

// TestParityPeerOpenedExchangeDispatch: which handler a peer-opened
// exchange's first message reaches — ExchangeManager.ts:440-531 with the
// requiresSecureSession of the handlers matter.js installs: the Secure
// Channel handler takes any session (SecureChannelProtocol.ts:34, undefined)
// and dispatches Sigma1 to the CASE server (SecureChannelProtocol.ts:132-134) and a
// PBKDFParamRequest without a PASE server to an InvalidParam answer
// (SecureChannelProtocol.ts:121-129); the IM handlers require a secure session
// (ClientSubscriptionHandler.ts:25, true). The matter.js cases run on an
// unsecured session a peer opened; on one this node opened the Secure
// Channel opens nothing — ahead of matter.js. On a secure session a Sigma1
// reaches no handler here, unlike matter.js
// (BD-Matter-Controller-Sigma1OnSecureSessionIgnored).
func TestParityPeerOpenedExchangeDispatch(t *testing.T) {
	t.Parallel()
	m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	installed := func(*Exchange, *Message) {}
	m.SetProtocolHandler(mrp.SecureChannelProtocolID, installed)
	m.SetProtocolHandler(im.InteractionModelProtocolID, installed)
	unsecured := &Session{inbound: true}
	initiated := &Session{}
	secure := &Session{secure: mustChannel(t)}
	for _, c := range []struct {
		name     string
		s        *Session
		protocol uint16
		opcode   uint8
		want     string
	}{
		{"Sigma1 unsecured (SecureChannelProtocol.ts:132-134)", unsecured, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), "installed"},
		{"PBKDFParamRequest unsecured (SecureChannelProtocol.ts:121-129)", unsecured, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodePBKDFParamRequest), "refusal"},
		{"StatusReport unsecured (SecureChannelProtocol.ts:69-77, SecureChannelProtocol.ts:138-139, no answer but the ack)", unsecured, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeStatusReport), "none"},
		{"Sigma1 secure (built-in StatusReport-only handler)", secure, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), "none"},
		{"ReportData secure (ClientSubscriptionHandler.ts:25)", secure, im.InteractionModelProtocolID, im.OpcodeReportData, "installed"},
		{"ReportData unsecured (requiresSecureSession mismatch, ExchangeManager.ts:442-460)", unsecured, im.InteractionModelProtocolID, im.OpcodeReportData, "none"},
		{"Sigma1 on a session this node opened (ahead)", initiated, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), "none"},
		{"PBKDFParamRequest on a session this node opened (ahead)", initiated, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodePBKDFParamRequest), "none"},
		{"Check-In on a session this node opened (ahead)", initiated, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeIcdCheckIn), "none"},
	} {
		h := m.handlerFor(c.s, &Message{ProtocolID: c.protocol, Opcode: c.opcode})
		got := "none"
		switch {
		case h == nil:
		case c.protocol == mrp.SecureChannelProtocolID && mrp.SCOpcode(c.opcode) == mrp.SCOpcodePBKDFParamRequest:
			got = "refusal"
		default:
			got = "installed"
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func mustChannel(t *testing.T) *channel.Session {
	t.Helper()
	ch, err := channel.New(newSecureConfig())
	if err != nil {
		t.Fatal(err)
	}
	return ch
}
