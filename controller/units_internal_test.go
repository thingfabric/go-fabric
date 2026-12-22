// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// TestSessionIntervalsAreSessionparams: the controller's Sessions is the
// one Intervals type of both roles; New refuses what Intervals.Validate
// refuses as ErrConfiguration, and the handshake parameters carry the
// set fields over the Matter defaults.
func TestSessionIntervalsAreSessionparams(t *testing.T) {
	t.Parallel()
	s := &sessionparams.Intervals{Active: 400 * time.Millisecond}
	p := localParameters(TCPConfig{}, s)
	if p == nil || p.SessionIdleInterval != 500 || p.SessionActiveInterval != 400 || p.SessionActiveThreshold != 4000 {
		t.Fatalf("parameters %+v", p)
	}
	if validSessions(nil) != nil || validSessions(s) != nil {
		t.Fatal("valid intervals refused")
	}
	if localParameters(TCPConfig{}, nil) != nil {
		t.Fatal("no intervals and no TCP: parameters")
	}
	for name, c := range map[string]struct {
		bad  *SessionIntervals
		want error
	}{
		"negative":   {&SessionIntervals{Idle: -time.Millisecond}, sessionparams.ErrIntervalNotRepresentable},
		"fractional": {&SessionIntervals{Active: 1500 * time.Microsecond}, sessionparams.ErrIntervalNotRepresentable},
		"too long":   {&SessionIntervals{ActiveThreshold: 70 * time.Second}, sessionparams.ErrActiveThresholdTooLarge},
	} {
		if err := validSessions(c.bad); !errors.Is(err, ErrConfiguration) || !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want ErrConfiguration and %v", name, err, c.want)
		}
	}
}

// TestFieldsAs takes the fields by value or by pointer and refuses a nil
// pointer and another type as InvalidCommand.
func TestFieldsAs(t *testing.T) {
	t.Parallel()
	type req struct{ N int }
	if got, err := fieldsAs[req](req{N: 1}); err != nil || got.N != 1 {
		t.Fatalf("value: %+v, %v", got, err)
	}
	if got, err := fieldsAs[req](&req{N: 2}); err != nil || got.N != 2 {
		t.Fatalf("pointer: %+v, %v", got, err)
	}
	for _, fields := range []any{(*req)(nil), "other", nil} {
		_, err := fieldsAs[req](fields)
		var sc im.StatusCodeError
		if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusInvalidCommand || err.Error() == "" {
			t.Errorf("fields %T: %v, want InvalidCommand", fields, err)
		}
	}
}

// TestServedQualities marks no Diagnostics cluster and no Fixed
// attribute of a cluster or attribute without a definition.
func TestServedQualities(t *testing.T) {
	t.Parallel()
	q := servedQualities{}
	if q.DiagnosticsCluster(wrdef.ClusterID) || q.AttributeFixed(0xFFF1FC00, 0) || q.AttributeFixed(wrdef.ClusterID, 0xFFF0) {
		t.Fatal("served qualities")
	}
}

// TestCameraPortFansOut: every requestor signal reaches each listener
// with its kind and payload.
func TestCameraPortFansOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got := make(chan CameraSignal, 8)
	s := &served{listeners: map[uint64]func(context.Context, CameraSignal){1: func(_ context.Context, sig CameraSignal) { got <- sig }}}
	p := cameraPort{s: s}
	session := wrdef.WebRTCSessionStruct{Id: 7}
	p.Offer(ctx, session, wrdef.OfferRequest{Sdp: "offer"})
	p.Answer(ctx, session, "answer")
	p.IceCandidates(ctx, session, []wrdef.ICECandidateStruct{{Candidate: "c"}})
	p.End(ctx, session, 3)
	p.Refused(ctx, wrdef.Signal("answer"), 7, 2, 0x55)
	want := []CameraSignalKind{CameraSignalOffer, CameraSignalAnswer, CameraSignalICECandidates, CameraSignalEnd, CameraSignalRefused}
	for _, kind := range want {
		sig := <-got
		if sig.Kind != kind || sig.Session.Id != 7 {
			t.Fatalf("signal %+v, want kind %v", sig, kind)
		}
		switch kind {
		case CameraSignalOffer:
			if sig.SDP != "offer" {
				t.Fatalf("offer SDP %q", sig.SDP)
			}
		case CameraSignalAnswer:
			if sig.SDP != "answer" {
				t.Fatalf("answer SDP %q", sig.SDP)
			}
		case CameraSignalICECandidates:
			if len(sig.Candidates) != 1 || sig.Candidates[0].Candidate != "c" {
				t.Fatalf("candidates %+v", sig.Candidates)
			}
		case CameraSignalEnd:
			if sig.Reason != 3 {
				t.Fatalf("reason %d", sig.Reason)
			}
		case CameraSignalRefused:
			if sig.Refused != wrdef.Signal("answer") || sig.Session.PeerNodeId != 0x55 || sig.Session.FabricIndex != 2 {
				t.Fatalf("refusal %+v", sig)
			}
		}
	}
}

// TestCameraPortRefusalLevels: a refused Offer or Answer logs a warning,
// a refused ICECandidates or End logs at info.
func TestCameraPortRefusalLevels(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	p := cameraPort{s: &served{listeners: map[uint64]func(context.Context, CameraSignal){}}, log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	want := map[wrdef.Signal]string{wrdef.SignalOffer: "WARN", wrdef.SignalAnswer: "WARN", wrdef.SignalIceCandidates: "INFO", wrdef.SignalEnd: "INFO"}
	for signal, level := range want {
		buf.Reset()
		p.Refused(context.Background(), signal, 7, 1, 0x55)
		if line := buf.String(); !strings.Contains(line, "level="+level) || !strings.Contains(line, "camera.requestor.refused") || !strings.Contains(line, "kind="+string(signal)) {
			t.Errorf("%s: %q", signal, line)
		}
	}
}

// TestControllerAccessorsWithoutServices: without an OTA provider there
// is no BDX responder.
func TestControllerAccessorsWithoutServices(t *testing.T) {
	t.Parallel()
	c := &Controller{tcp: TCPConfig{}}
	if c.BDX() != nil || c.Groups() != nil || c.Clock() != nil || c.TCP() != (TCPConfig{}) {
		t.Fatal("accessors of a bare controller")
	}
}
