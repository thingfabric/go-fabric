// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// maxCommitted is what a step of a handshake that ctx does not reach may take.
const maxCommitted = 5 * time.Minute

// slowestPeer states the longest intervals a handshake adopts.
var slowestPeer = sessionparams.Parameters{
	SessionIdleInterval: sessionparams.MaxUnauthenticatedInterval, SessionActiveInterval: sessionparams.MaxUnauthenticatedInterval,
	SessionActiveThreshold: 65535,
}

// drive runs run on f, which it advances from timer to timer while every
// goroutine of the bubble waits, and returns f's time run took.
func drive(t *testing.T, f *clocktest.Fake, run func() error) (time.Duration, error) {
	t.Helper()
	start := f.Now()
	done := make(chan error, 1)
	go func() { done <- run() }()
	for {
		synctest.Wait()
		select {
		case err := <-done:
			return f.Now().Sub(start), err
		default:
		}
		if _, ok := f.AdvanceToNext(); !ok {
			t.Fatal("the handshake waits and no timer is armed")
		}
	}
}

// pairingDevice scripts a device with testPasscode that states slowestPeer's
// intervals, up to its Pake2.
func pairingDevice(t *testing.T) func(mrp.SCOpcode, []byte) (reply, bool) {
	t.Helper()
	salt := []byte("SPAKE2P Key Salt")
	const iterations = 1000
	resp := spake2.PBKDFParamResponse{
		InitiatorRandom: make([]byte, 32), ResponderRandom: make([]byte, 32), ResponderSessionID: 0x4444,
		Parameters: &spake2.PBKDFParameters{Iterations: iterations, Salt: salt}, ResponderSessionParams: &slowestPeer,
	}
	answer := resp.Marshal()
	transcript := sha256.New()
	return func(op mrp.SCOpcode, payload []byte) (reply, bool) {
		switch op {
		case mrp.SCOpcodePBKDFParamRequest:
			transcript.Write([]byte(spake2.MatterContext))
			transcript.Write(payload)
			transcript.Write(answer)
			return reply{mrp.SCOpcodePBKDFParamResponse, answer}, true
		case mrp.SCOpcodePake1:
			pA, err := spake2.DecodePake1(payload)
			if err != nil {
				t.Error(err)
				return reply{}, false
			}
			vc, err := spake2.NewVerifierContext(testPasscode, salt, iterations)
			if err != nil {
				t.Error(err)
				return reply{}, false
			}
			out, err := spake2.NewVerifier(vc, nil, nil, transcript.Sum(nil)).ProcessPake1(pA)
			if err != nil {
				t.Error(err)
				return reply{}, false
			}
			return reply{mrp.SCOpcodePake2, spake2.EncodePake2(out)}, true
		default:
			return reply{}, false
		}
	}
}

// TestPASEPastPake3IsBounded: from Pake3 on the caller's ctx ends nothing, so
// a device that states the longest intervals and leaves Pake3 unanswered ends
// the handshake after five minutes, as one that stopped responding.
func TestPASEPastPake3IsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := clocktest.New(time.Unix(4_000_000, 0))
		m, c := newScriptedOn(t, f, pairingDevice(t))
		c.deaf = func(op mrp.SCOpcode) bool { return op == mrp.SCOpcodePake3 }
		took, err := drive(t, f, func() error {
			_, err := handshake.PASE(context.Background(), m, route.FromUDPAddr(scriptAddr), testPasscode, handshake.PASEOptions{})
			return err
		})
		var gone *exchange.PeerUnresponsiveError
		if !errors.As(err, &gone) {
			t.Errorf("PASE = %v, want a PeerUnresponsiveError", err)
		}
		if took > maxCommitted {
			t.Errorf("PASE took %s, want at most %s", took, maxCommitted)
		}
	})
}

// TestFailureReportIsBounded: the InvalidParam a failed handshake reports
// waits at most five minutes for a peer that does not acknowledge it, and the
// handshake's error stays the one that ended it.
func TestFailureReportIsBounded(t *testing.T) {
	t.Parallel()
	_, fabric := commissionedFabricOffline(t)
	for _, tc := range []struct {
		name string
		run  func(*exchange.Manager) error
	}{
		{"PASE", func(m *exchange.Manager) error {
			_, err := handshake.PASE(context.Background(), m, route.FromUDPAddr(scriptAddr), testPasscode, handshake.PASEOptions{PeerParameters: &slowestPeer})
			return err
		}},
		{"CASE", func(m *exchange.Manager) error {
			_, _, err := handshake.CASE(context.Background(), m, route.FromUDPAddr(scriptAddr), fabric, testNodeID, handshake.CASEOptions{PeerParameters: &slowestPeer})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := clocktest.New(time.Unix(4_000_000, 0))
				m, c := newScriptedOn(t, f, func(op mrp.SCOpcode, _ []byte) (reply, bool) {
					switch op {
					case mrp.SCOpcodePBKDFParamRequest:
						return reply{mrp.SCOpcodePBKDFParamResponse, []byte{0x15, 0x18}}, true
					case mrp.SCOpcodeSigma1:
						return reply{mrp.SCOpcodeSigma2, []byte{0x15, 0x18}}, true
					default:
						return reply{}, false
					}
				})
				c.deaf = func(op mrp.SCOpcode) bool { return op == mrp.SCOpcodeStatusReport }
				took, err := drive(t, f, func() error { return tc.run(m) })
				if !errors.Is(err, handshake.ErrUnexpectedData) {
					t.Errorf("the handshake = %v, want ErrUnexpectedData", err)
				}
				if c.invalidParams() == 0 {
					t.Error("no InvalidParam was reported")
				}
				if took > maxCommitted {
					t.Errorf("the handshake took %s, want at most %s", took, maxCommitted)
				}
			})
		})
	}
}
