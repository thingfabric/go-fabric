// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// twoAddrResolverW2B2a resolves every peer to two addresses.
type twoAddrResolverW2B2a struct{}

func (twoAddrResolverW2B2a) ResolveOperational(context.Context, [8]byte, datatype.NodeID) (OperationalInstance, error) {
	return OperationalInstance{Addresses: []*net.UDPAddr{
		{IP: net.IPv6loopback, Port: 5541},
		{IP: net.IPv6loopback, Port: 5542},
	}}, nil
}

// TestCaseInitiatorStopsWhenTheNextInitiatorFailsW2B2a (C4, case_initiator.go
// initiateCASE, the provider guard of a further address): a handshake to
// the first address that fails for a reason other than ctx moves on to the
// second address with a fresh initiator; when the provider cannot give
// one, the attempt ends with the first address's error — no handshake runs
// without an initiator.
func TestCaseInitiatorStopsWhenTheNextInitiatorFailsW2B2a(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// An initiator that has sent its Sigma1 already refuses a second
		// GenerateSigma1: the first address fails at once, before any send.
		used := newFixtureInitiator(t, newCaseTestIdentity(t, 1, 1, [16]byte{}), caseTestVerifier{}, 1)
		if _, err := used.GenerateSigma1(); err != nil {
			t.Fatal(err)
		}
		errNoInitiator := errors.New("bridge: test: no second initiator")
		var calls atomic.Int32
		provider := func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
			if calls.Add(1) == 1 {
				return &CaseInitiation{Initiator: used}, nil
			}
			return nil, errNoInitiator
		}
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("initiateCASE panicked: %v — a handshake ran without an initiator", p)
			}
		}()
		_, err := b.initiateCASE(context.Background(), provider, twoAddrResolverW2B2a{}, 1, 0x1234)
		if !errors.Is(err, sigma.ErrSessionState) {
			t.Fatalf("initiateCASE = %v, want the first address's %v", err, sigma.ErrSessionState)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("provider called %d times, want 2 (the first address, then the second's fresh initiator)", got)
		}
	})
}

// TestAwaitInitiatedSkipsAStrayMessageW2B2a (C4, case_initiator.go
// awaitInitiated): with opcodes given, a message of another opcode is a
// stray retransmission and skipped; the wait returns the one it waits for.
func TestAwaitInitiatedSkipsAStrayMessageW2B2a(t *testing.T) {
	t.Parallel()
	ex := &initiatedExchange{ch: make(chan initiatedMessage, 4)}
	ex.ch <- initiatedMessage{opcode: mrp.SCOpcodeSigma1}
	ex.ch <- initiatedMessage{opcode: mrp.SCOpcodeSigma2, counter: 7}
	msg, err := awaitInitiated(context.Background(), ex, mrp.SCOpcodeSigma2, mrp.SCOpcodeSigma2Resume)
	if err != nil {
		t.Fatal(err)
	}
	if msg.opcode != mrp.SCOpcodeSigma2 || msg.counter != 7 {
		t.Fatalf("awaitInitiated returned opcode %#x (counter %d), want the Sigma2 after the stray Sigma1", msg.opcode, msg.counter)
	}
}

// TestSigma3ThatEstablishedNothingCompletesNothingW2B2a: the reply to a
// Sigma3 step of a [CaseAdapter] that established nothing completes and
// closes no session, whatever session the adapter names.
func TestSigma3ThatEstablishedNothingCompletesNothingW2B2a(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		for _, outcome := range []stepOutcome{stepRefused, stepOfCompleted} {
			r := newUnsecuredRig(t)
			a := NewCaseAdapter(CaseConfig{})
			a.setOnCompletion(func(id datatype.SessionID, completed bool) bool {
				t.Errorf("outcome %d: session %#x reported completed %v", outcome, id, completed)
				return completed
			})
			hdr, proto := r.request(mrp.SCOpcodeSigma3, 0x3302)
			if err := r.b.handleCase(routeOf(r.peer.LocalAddr()), hdr, proto, nil, caseAwaitSigma3, func([]byte) (stepResult, error) {
				return stepResult{reply: mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: caseSigma3Refusal()}, outcome: outcome, adapter: a}, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// resumingHandlerW2B2a is a [CaseHandler] other than [CaseAdapter] that
// answers every step with Sigma2_Resume and reports the session it
// established ([establishedSessionReporter]).
type resumingHandlerW2B2a struct{ session uint16 }

func (h resumingHandlerW2B2a) ProcessSigma1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2Resume, Payload: []byte{0x15, 0x18}}, nil
}

func (h resumingHandlerW2B2a) ProcessSigma3([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2Resume, Payload: []byte{0x15, 0x18}}, nil
}

func (h resumingHandlerW2B2a) ProcessSigma2Resume([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, errors.New("bridge: test: unused")
}

func (h resumingHandlerW2B2a) establishedSession() (datatype.SessionID, bool) {
	return datatype.SessionID(h.session), true
}

func (h resumingHandlerW2B2a) step(stage caseStage, payload []byte) (stepResult, error) {
	return namingCaseStep(h, stage, payload)
}

// TestForeignSigma1ResumeNamesItsSessionW2B2a (C4, handshake_step.go
// hostCaseHandler): a handler other than [CaseAdapter] that answers
// Sigma1 with Sigma2_Resume established a session, and the Sigma1 step
// names it, taken at the step.
func TestForeignSigma1ResumeNamesItsSessionW2B2a(t *testing.T) {
	t.Parallel()
	const sid = 0x4711
	h := resumingHandlerW2B2a{session: sid}
	res, err := caseStepperOf(h).step(caseAwaitSigma1, []byte{0x15, 0x18})
	if err != nil {
		t.Fatal(err)
	}
	if res.outcome != stepEstablished || res.session != sid {
		t.Fatalf("the Sigma1 step: outcome %d, session %#x; want the resumed %#x", res.outcome, res.session, uint16(sid))
	}
}

// TestForeignSigma3AnsweringResumeIsToleratedW2B2a (C4, marginal,
// securechannel.go handleCase): only a Sigma1 step of a [CaseAdapter]
// installs a resumed session; a handler other than [CaseAdapter] whose
// ProcessSigma3 answers with Sigma2_Resume — outside its contract — is
// sent on and does not take the router down.
func TestForeignSigma3AnsweringResumeIsToleratedW2B2a(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		const x = uint16(0x3301)
		h := caseStepperOf(resumingHandlerW2B2a{session: 0x0A0A})
		hdr, proto := r.request(mrp.SCOpcodeSigma3, datatype.ExchangeID(x))
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("handleCase panicked on a foreign Sigma3's Sigma2_Resume: %v", p)
			}
		}()
		if err := r.b.handleCase(routeOf(r.peer.LocalAddr()), hdr, proto, nil, caseAwaitSigma3, func(p []byte) (stepResult, error) { return h.step(caseAwaitSigma3, p) }); err != nil {
			t.Fatalf("handleCase: %v", err)
		}
	})
}
