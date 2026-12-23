// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/sha256"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// stepExchange is the exchange [pairingPeer] pairs on.
const stepExchange = datatype.ExchangeID(0x0101)

// pairingPeer is a commissioner that pairs with the bridge message by
// message, each one acknowledging the bridge's last.
type pairingPeer struct {
	*pipelinePeer
	ack     datatype.MessageCounter
	context []byte
}

// beginPairing sends a PBKDFParamRequest from nodeID and reads the answer.
func beginPairing(t *testing.T, r *unsecuredRig, nodeID datatype.NodeID) *pairingPeer {
	t.Helper()
	p := &pairingPeer{pipelinePeer: newPipelinePeer(t, r.b, r.net, nodeID)}
	request := freshPBKDFParamRequest(t)
	if err := p.send(mrp.SCOpcodePBKDFParamRequest, stepExchange, request, nil); err != nil {
		t.Fatalf("PBKDFParamRequest: %v", err)
	}
	response, counter, _ := p.recv(mrp.SCOpcodePBKDFParamResponse, "the PBKDFParamRequest")
	h := sha256.New()
	h.Write([]byte(spake2.MatterContext))
	h.Write(request)
	h.Write(response)
	p.ack, p.context = counter, h.Sum(nil)
	return p
}

// prover is the commissioner's side of the key exchange, over the pairing's
// own parameters.
func (p *pairingPeer) prover() *spake2.Prover {
	p.t.Helper()
	prover, err := spake2.NewProver(20202021, []byte("SPAKE2P Key Salt"), 1000, nil, nil, p.context)
	if err != nil {
		p.t.Fatal(err)
	}
	return prover
}

// pake1 is a Pake1 of prover.
func (p *pairingPeer) pake1(prover *spake2.Prover) []byte {
	p.t.Helper()
	pA, err := prover.GeneratePake1()
	if err != nil {
		p.t.Fatal(err)
	}
	return spake2.EncodePake1(pA)
}

// pake3 reads the Pake2 that answers prover's Pake1 and returns the Pake3
// that follows it.
func (p *pairingPeer) pake3(prover *spake2.Prover) []byte {
	p.t.Helper()
	pake2, counter, _ := p.recv(mrp.SCOpcodePake2, "the Pake1")
	p.ack = counter
	pB, cB, err := spake2.DecodePake2(pake2)
	if err != nil {
		p.t.Fatal(err)
	}
	cA, err := prover.ProcessPake2(pB, cB)
	if err != nil {
		p.t.Fatal(err)
	}
	return spake2.EncodePake3(cA)
}

// step sends one message of the pairing, acknowledging the bridge's last.
func (p *pairingPeer) step(opcode mrp.SCOpcode, payload []byte) error {
	return p.send(opcode, stepExchange, payload, &p.ack)
}

// wantReport reads the StatusReport the bridge sends next and compares its
// codes.
func (p *pairingPeer) wantReport(general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode, what string) {
	p.t.Helper()
	body, _, _ := p.recv(mrp.SCOpcodeStatusReport, what)
	if sr, ok := mrp.DecodeStatusReport(body); !ok || sr.General != general || sr.Protocol != uint16(code) {
		p.t.Fatalf("%s: report general %#x code %#x, want %#x / %#x", what, sr.General, sr.Protocol, general, code)
	}
}

// wantPairingRefused checks what a refused step leaves: one failure report,
// one counted attempt, no pairing.
func (p *pairingPeer) wantPairingRefused(what string) {
	p.t.Helper()
	p.wantReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam, what)
	p.none(300*time.Millisecond, what)
	if got := p.b.gate.attempts(); got != 1 {
		p.t.Errorf("%s: %d failed attempts, want 1", what, got)
	}
	if p.b.paseHandshakeOfAnother(HandshakeKey{}) {
		p.t.Errorf("%s: the pairing still holds the slot", what)
	}
}

// paseAdapterRig is a bridge whose PASE provider hands out the adapters
// made returns.
func paseAdapterRig(t *testing.T, made func() *PaseAdapter) (*unsecuredRig, *PerExchangePaseProvider) {
	t.Helper()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	r := newUnsecuredRigOn(t, clk)
	provider := NewPerExchangePaseProvider(made)
	provider.SetClock(clk)
	r.b.AttachPaseHandlerProvider(provider.Resolve)
	return r, provider
}

// TestPASEPake3BeforePake1IsRefusedAndCounted: a Pake3 that follows the
// PBKDFParamResponse ends the pairing as a refused step.
func TestPASEPake3BeforePake1IsRefusedAndCounted(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r, _ := newPaseClaimRig(t)
		p := beginPairing(t, r, 0xC0FFEE)
		if err := p.step(mrp.SCOpcodePake3, spake2.EncodePake3(make([]byte, 32))); err == nil {
			t.Error("the Pake3 was accepted")
		}
		p.wantPairingRefused("a Pake3 before the Pake1")
	})
}

// TestPASESecondPake1EndsThePairingAndCounts: a pairing takes one Pake1.
// Another one — a new message, not the first sent again — ends the pairing
// as a refused step, and a Pake3 that would have completed it begins and
// establishes nothing.
func TestPASESecondPake1EndsThePairingAndCounts(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r, _ := newPaseClaimRig(t)
		p := beginPairing(t, r, 0xC0FFEE)
		prover := p.prover()
		if err := p.step(mrp.SCOpcodePake1, p.pake1(prover)); err != nil {
			t.Fatal(err)
		}
		pake3 := p.pake3(prover)
		if err := p.step(mrp.SCOpcodePake1, p.pake1(p.prover())); err == nil {
			t.Error("the second Pake1 was accepted")
		}
		p.wantPairingRefused("a second Pake1")
		_ = p.step(mrp.SCOpcodePake3, pake3)
		p.none(300*time.Millisecond, "a Pake3 of the ended pairing")
		if got := r.b.gate.attempts(); got != 1 {
			t.Errorf("%d failed attempts after the Pake3, want 1", got)
		}
	})
}

// TestPASERetransmittedStepsLeaveThePairing: a datagram the commissioner
// sends again — the same message counter — is acknowledged and changes
// nothing, at every step; the pairing completes.
func TestPASERetransmittedStepsLeaveThePairing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r, _ := newPaseClaimRig(t)
		p := beginPairing(t, r, 0xC0FFEE)
		again := func(opcode mrp.SCOpcode, payload []byte) {
			t.Helper()
			p.counter--
			if err := p.step(opcode, payload); err != nil {
				t.Fatalf("opcode %#x again: %v", opcode, err)
			}
			p.none(300*time.Millisecond, "a retransmitted message")
		}
		prover := p.prover()
		pake1 := p.pake1(prover)
		if err := p.step(mrp.SCOpcodePake1, pake1); err != nil {
			t.Fatal(err)
		}
		pake3 := p.pake3(prover)
		again(mrp.SCOpcodePake1, pake1)
		if err := p.step(mrp.SCOpcodePake3, pake3); err != nil {
			t.Fatal(err)
		}
		p.wantReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess, "the Pake3")
		again(mrp.SCOpcodePake3, pake3)
		if got := r.b.gate.attempts(); got != 0 {
			t.Errorf("%d failed attempts, want none", got)
		}
	})
}

// TestPASEMissingPBKDFParamsAnswersInvalidParamAndCounts: an adapter the
// host gave no PBKDF parameters refuses the PBKDFParamRequest as any other
// step it cannot take.
func TestPASEMissingPBKDFParamsAnswersInvalidParamAndCounts(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r, _ := paseAdapterRig(t, func() *PaseAdapter { return newPaseAdapterWithVerifier(t) })
		p := &pairingPeer{pipelinePeer: newPipelinePeer(t, r.b, r.net, 0xC0FFEE)}
		if err := p.send(mrp.SCOpcodePBKDFParamRequest, stepExchange, freshPBKDFParamRequest(t), nil); err == nil {
			t.Error("the PBKDFParamRequest was accepted")
		}
		p.wantPairingRefused("a PBKDFParamRequest without PBKDF parameters")
	})
}

// TestPASEStakeNotReleasedWhenProviderDropsDuringPickup: the provider lets
// the adapter go while the host installs the session of its Pake3. The
// session stays, under the id staked for it.
func TestPASEStakeNotReleasedWhenProviderDropsDuringPickup(t *testing.T) {
	t.Parallel()
	mgr := operational.NewManager()
	stake, err := mgr.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	var provider *PerExchangePaseProvider
	key := HandshakeKey{InitiatorNodeID: 0xC0FFEE, ExchangeID: stepExchange}
	provider = NewPerExchangePaseProvider(func() *PaseAdapter {
		a := newPaseAdapterWithVerifier(t)
		a.setOnUnfinished(func(datatype.SessionID) { mgr.ReleaseStake(stake) })
		a.setOnEstablished(func(est PaseEstablished) error {
			_, openErr := mgr.OpenFromPase(stake, operational.PASESession{PeerSessionID: est.PeerSessionID, SharedSecret: est.SharedSecret, PeerParameters: est.PeerParameters})
			provider.Forget(key)
			return openErr
		})
		return a
	})
	a, ok := provider.Resolve(key).(*PaseAdapter)
	if !ok {
		t.Fatal("no adapter")
	}
	if _, _, err := paseRoundTrip(t, a); err != nil {
		t.Fatalf("the pairing: %v", err)
	}
	if _, err := mgr.Get(stake.ID); err != nil {
		t.Errorf("the session of the pairing: %v, want it open", err)
	}
	if provider.Active() != 0 {
		t.Errorf("%d adapters after the drop, want none", provider.Active())
	}
}

// TestSecureChannelRefusalOrder: of several reasons to refuse a PASE
// message, the first in this order decides: the lockout, a closed window
// without an acceptor, an established PASE session, another pairing in
// progress, a repeated request.
func TestSecureChannelRefusalOrder(t *testing.T) {
	t.Parallel()
	const (
		ours  = datatype.NodeID(0xC0FFEE)
		other = datatype.NodeID(0xBAD)
	)
	for _, tc := range []struct {
		name                             string
		lockedOut, windowClosed, session bool
		claim                            datatype.NodeID
		cause                            string // of the refused PBKDFParamRequest, "" for none recorded
		reported                         bool   // the PBKDFParamRequest is answered with a failure report
		attempts, steps                  int32  // steps: a Pake1 and a Pake3 that reach the handler
	}{
		{"every reason", true, true, true, other, "locked-out", false, 0, 0},
		{"a closed window, a session, another pairing", false, true, true, other, "window-closed", true, 0, 0},
		{"a session and another pairing", false, false, true, other, "session-exists", false, 0, 0},
		{"a session and the pairing itself", false, false, true, ours, "session-exists", false, 0, 0},
		{"another pairing", false, false, false, other, "busy", false, 0, 0},
		{"the pairing itself", false, false, false, ours, "", true, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				var mu sync.Mutex
				var causes []string
				r.b.gate.setPairingSink(func(e pairsignal.Event) {
					if e.Kind == pairsignal.PASERefused {
						mu.Lock()
						causes = append(causes, e.Cause)
						mu.Unlock()
					}
				})
				if err := r.b.AttachCommissioningWindow(NewDisarmedWindowForTest()); err != nil {
					t.Fatal(err)
				}
				h := &recordingPaseHandler{pake1RespCode: mrp.SCOpcodePake2, pake1Resp: []byte{0x15, 0x18}}
				if !tc.windowClosed {
					r.b.attachSharedPaseHandler(h)
				}
				if tc.session {
					r.b.mu.Lock()
					r.b.sessionRegistry = paseListingRegistry{id: 9}
					r.b.mu.Unlock()
				}
				beginPase(t, r.b, HandshakeKey{InitiatorNodeID: tc.claim, ExchangeID: stepExchange})
				if tc.lockedOut {
					r.b.gate.lockOut(r.b.clk().Now())
				}
				p := newPipelinePeer(t, r.b, r.net, ours)
				// The continuations first: none of them ends the pairing here.
				_ = p.send(mrp.SCOpcodePake1, stepExchange, nil, nil)
				if tc.steps > 0 {
					_, counter, _ := p.recv(mrp.SCOpcodePake2, "the Pake1")
					_ = p.send(mrp.SCOpcodePake3, stepExchange, nil, &counter)
					beginPase(t, r.b, HandshakeKey{InitiatorNodeID: tc.claim, ExchangeID: stepExchange})
				} else {
					_ = p.send(mrp.SCOpcodePake3, stepExchange, nil, nil)
				}
				if got := h.pake1Calls.Load() + h.pake3Calls.Load(); got != tc.steps {
					t.Errorf("%d continuations reached the handler, want %d", got, tc.steps)
				}
				p.none(300*time.Millisecond, "the continuations")
				_ = p.send(mrp.SCOpcodePBKDFParamRequest, stepExchange, freshPBKDFParamRequest(t), nil)
				if tc.reported {
					p.recv(mrp.SCOpcodeStatusReport, "the PBKDFParamRequest")
				}
				p.none(300*time.Millisecond, "the PBKDFParamRequest")
				if got := h.pbkdfCalls.Load(); got != 0 {
					t.Errorf("%d PBKDFParamRequests reached the handler, want none", got)
				}
				mu.Lock()
				defer mu.Unlock()
				var cause string
				if len(causes) > 0 {
					cause = causes[0]
				}
				if cause != tc.cause || len(causes) > 1 {
					t.Errorf("refusals recorded %q, want %q", causes, tc.cause)
				}
				if got := r.b.gate.attempts(); got != tc.attempts {
					t.Errorf("%d failed attempts, want %d", got, tc.attempts)
				}
			})
		})
	}
}
