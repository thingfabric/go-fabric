// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// newUnsecuredRigOn is [newUnsecuredRig] with the bridge on clk.
func newUnsecuredRigOn(t *testing.T, clk clock.Clock) *unsecuredRig {
	t.Helper()
	n := newTestNet()
	b := startOn(t, n, wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: clk}, nil)
	b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
	return &unsecuredRig{b: b, net: n}
}

// TestResumedHandshakeIsRecordedCompletedAtItsSigma1: a CASE handshake a
// provider's adapter completes by resumption is recorded as completed at
// its Sigma1, and the resumption installs one session.
func TestResumedHandshakeIsRecordedCompletedAtItsSigma1(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		ipk := newCaseTestIPK(t)
		sigma1Bytes, secret, rid := buildResumeSigma1(t)
		established := 0
		provider := NewPerExchangeCaseProvider(func() *CaseAdapter {
			responder := sigma.ResponderConfig{
				SessionParameters: ownParameters(),
				Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
				Resumption: &fakeResumptionStore{id: rid, secret: secret},
			}
			a := NewCaseAdapter(CaseConfig{Responder: responder})
			a.setOnEstablished(func(sigma.Established) error { established++; return nil })
			return a
		})
		provider.OnEvict(r.b.ForgetSigma1Replied)
		r.b.AttachCaseHandlerProvider(provider)

		const exchange = 0x0400
		p := newPipelinePeer(t, r.b, r.net, 0xD00D)
		if err := p.send(mrp.SCOpcodeSigma1, exchange, sigma1Bytes, nil); err != nil {
			t.Fatal(err)
		}
		p.recv(mrp.SCOpcodeSigma2Resume, "Sigma2_Resume")
		if established != 1 {
			t.Fatalf("the resumption installed %d sessions, want 1", established)
		}
		if ok := r.b.handshakeCompleted(HandshakeKey{InitiatorNodeID: 0xD00D, ExchangeID: exchange}); !ok {
			t.Fatal("the handshake the resumption completed is not recorded as completed")
		}
	})
}

// TestHandshakeErrorEndsItsRecord: a Sigma3 the handler fails with an error
// — here the session's pickup — ends the handshake as a failure report
// does: the record goes, and once the failure report is acknowledged so
// does the unsecured window.
func TestHandshakeErrorEndsItsRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		c := beginCASE(t, newUnsecuredRig(t), clocktest.New(time.Unix(1_700_000_000, 0)))
		a, ok := c.provider.Resolve(HandshakeKey{InitiatorNodeID: datatype.NodeID(completedCaseInitiator), ExchangeID: datatype.ExchangeID(completedCaseExchange)}).(*CaseAdapter)
		if !ok {
			t.Fatal("no CASE adapter for the handshake")
		}
		a.setOnEstablished(func(sigma.Established) error { return errors.New("pickup refused") })
		if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err == nil {
			t.Fatal("the Sigma3 whose session pickup failed was handled without an error")
		}
		failure := c.expectReport(t, c.controller, mrp.GeneralStatusFailure, "the Sigma3 the handler failed")
		if c.recordHeld() {
			t.Fatal("the record outlived the Sigma3 the handler failed")
		}
		if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &failure); err != nil {
			t.Fatal(err)
		}
		expectNoHandshakeState(t, c.r.b, "after the failure report was acknowledged")
	})
}
