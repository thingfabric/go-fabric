// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

// The node's reported session intervals (Config.Sessions): matter.js
// ServerNetworkRuntime.ts:364-367 spreads sessions.intervals into the
// session manager's parameters, which the PASE and CASE responders report.
// matter.js refuses an active threshold above 65535 ms
// (SessionManager.ts:71-77, assertActiveThreshold).

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
)

func TestResponderSessionParamsCarryIntervals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in                *SessionIntervals
		idle, active      uint32
		threshold         uint16
		advertisedSAT     time.Duration
		advertisedIdleSII time.Duration
	}{
		"nil is the defaults":     {nil, 500, 300, 4000, 4 * time.Second, 500 * time.Millisecond},
		"zero fields are default": {&SessionIntervals{Active: 200 * time.Millisecond}, 500, 200, 4000, 4 * time.Second, 500 * time.Millisecond},
		"all set":                 {&SessionIntervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 65535 * time.Millisecond}, 5000, 1000, 65535, 65535 * time.Millisecond, 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := responderSessionParams(versiontest.Profile(), bridge.TCPConfig{}, 0, tc.in)
			if p.SessionIdleInterval != tc.idle || p.SessionActiveInterval != tc.active || p.SessionActiveThreshold != tc.threshold {
				t.Fatalf("intervals %d/%d/%d, want %d/%d/%d", p.SessionIdleInterval, p.SessionActiveInterval, p.SessionActiveThreshold, tc.idle, tc.active, tc.threshold)
			}
			if a := resolvedSessions(tc.in); a.ActiveThreshold != tc.advertisedSAT || a.Idle != tc.advertisedIdleSII {
				t.Errorf("advertised %+v", a)
			}

			sessions := operational.NewManager()
			ca, err := buildCaseAdapter(context.Background(), sessions, newCaseIdentities(slog.Default(), nil), p, slog.New(slog.DiscardHandler), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := bridgeseam.AdapterOf(ca).SessionParameters(); got == nil || got.SessionIdleInterval != tc.idle || got.SessionActiveThreshold != tc.threshold {
				t.Errorf("CASE responder parameters %+v", got)
			}
			vc, err := spake2.NewVerifierContext(20202021, []byte("SPAKE2P Key Salt"), 1000)
			if err != nil {
				t.Fatal(err)
			}
			pa, err := buildPaseAdapterFromContext(context.Background(), sessions, &RootClusters{}, vc, []byte("SPAKE2P Key Salt"), 1000, p)
			if err != nil {
				t.Fatal(err)
			}
			respBytesReply, err := pa.ProcessPBKDFParamRequest(pbkdfParamRequest())
			respBytes := respBytesReply.Payload
			if err != nil {
				t.Fatal(err)
			}
			resp, err := spake2.DecodePBKDFParamResponse(respBytes)
			if err != nil {
				t.Fatal(err)
			}
			if resp.ResponderSessionParams == nil || resp.ResponderSessionParams.SessionActiveInterval != tc.active {
				t.Errorf("PASE responder parameters %+v", resp.ResponderSessionParams)
			}
		})
	}
}

func TestSessionIntervalsValidate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   *SessionIntervals
		is   error
		want string
	}{
		"nil":                  {nil, nil, ""},
		"zero":                 {&SessionIntervals{}, nil, ""},
		"threshold at bound":   {&SessionIntervals{ActiveThreshold: 65535 * time.Millisecond}, nil, ""},
		"threshold over bound": {&SessionIntervals{ActiveThreshold: 65536 * time.Millisecond}, sessionparams.ErrActiveThresholdTooLarge, "ActiveThreshold"},
		"negative idle":        {&SessionIntervals{Idle: -time.Millisecond}, sessionparams.ErrIntervalNotRepresentable, "Idle"},
		"sub-millisecond":      {&SessionIntervals{Active: 1500 * time.Microsecond}, sessionparams.ErrIntervalNotRepresentable, "Active"},
		"idle over uint32":     {&SessionIntervals{Idle: time.Duration(math.MaxUint32+1) * time.Millisecond}, sessionparams.ErrIntervalNotRepresentable, "Idle"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			errs := sessionsErrors(tc.in)
			if tc.is == nil {
				if len(errs) != 0 {
					t.Fatalf("errors %v, want none", errs)
				}
				return
			}
			if len(errs) != 1 || !errors.Is(errs[0], tc.is) || !strings.Contains(errs[0].Error(), "node: Sessions: ") || !strings.Contains(errs[0].Error(), tc.want) {
				t.Fatalf("errors %v, want one %v naming %s", errs, tc.is, tc.want)
			}
		})
	}
}
