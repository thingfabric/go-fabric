// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// refusingPaseHandler refuses every message once released.
type refusingPaseHandler struct {
	noopPaseHandler
	release chan struct{}
}

func (h refusingPaseHandler) refuse([]byte) (mrp.HandshakeReply, error) {
	<-h.release
	return mrp.HandshakeReply{}, errors.New("refused by the test")
}

func (h refusingPaseHandler) ProcessPake1(p []byte) (mrp.HandshakeReply, error) { return h.refuse(p) }

func (h refusingPaseHandler) ProcessPake3(p []byte) (mrp.HandshakeReply, error) { return h.refuse(p) }

// TestAPairingCountsOnce: a pairing that ends without a session is one
// failed attempt, however many of its messages are being handled when it
// ends. The message that ends it is answered; what the others find is a
// pairing that is over, acknowledged and no more. Mirrors matter.js, whose
// PASE server reports a pairing's failure once, after its run
// (packages/protocol/src/session/pase/PaseServer.ts:98-120 at effbe2151);
// connectedhomeip clears the session at the first error and counts there
// (src/protocols/secure_channel/PASESession.cpp:994-1002 at 043d5633).
func TestAPairingCountsOnce(t *testing.T) {
	t.Parallel()
	peerFailed := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
	type sent struct {
		opcode  mrp.SCOpcode
		payload []byte
	}
	for name, others := range map[string][]sent{
		"two Pake1s":                            {{mrp.SCOpcodePake1, nil}},
		"a Pake1 and a Pake3":                   {{mrp.SCOpcodePake3, nil}},
		"a Pake1 and a repeated request":        {{mrp.SCOpcodePBKDFParamRequest, nil}},
		"a Pake1 and the peer's failure report": {{mrp.SCOpcodeStatusReport, peerFailed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				h := refusingPaseHandler{release: make(chan struct{})}
				r.b.attachSharedPaseHandler(h)
				beginPase(t, r.b, HandshakeKey{InitiatorNodeID: 0xC0FFEE, ExchangeID: stepExchange})
				p := newPipelinePeer(t, r.b, r.net, 0xC0FFEE)
				var wg sync.WaitGroup
				for _, m := range append([]sent{{mrp.SCOpcodePake1, nil}}, others...) {
					p.counter++
					msg := *p
					wg.Go(func() { _ = msg.send(m.opcode, stepExchange, m.payload, nil) })
					synctest.Wait()
				}
				close(h.release)
				wg.Wait()
				if got := r.b.gate.attempts(); got != 1 {
					t.Errorf("%d failed attempts for one pairing, want 1", got)
				}
				if others[0].opcode != mrp.SCOpcodeStatusReport {
					p.recv(mrp.SCOpcodeStatusReport, "the message that ended the pairing")
				}
				p.none(300*time.Millisecond, "the pairing's other message")
				if r.b.paseHandshakeOfAnother(HandshakeKey{}) {
					t.Error("the ended pairing holds the slot")
				}
			})
		})
	}
}

// TestALateFailureLeavesTheNextPairing: a message of a pairing whose time ran
// out fails once the same initiator began another pairing on the exchange.
// The first counted when the second took its place; the second goes on.
func TestALateFailureLeavesTheNextPairing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		h := refusingPaseHandler{release: make(chan struct{})}
		b.attachSharedPaseHandler(h)
		beginPase(t, b, scKey(1))
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePake1, 1, false, 0)}, nil)
		}()
		synctest.Wait()
		time.Sleep(pasePairingTimeout + time.Second)
		beginPase(t, b, scKey(1))
		close(h.release)
		<-done
		if got := b.gate.attempts(); got != 1 {
			t.Errorf("%d failed attempts, want the first pairing's 1", got)
		}
		if !b.sc.paseClaimLive(scKey(1), b.clk().Now()) {
			t.Error("the first pairing's message ended the second")
		}
	})
}
