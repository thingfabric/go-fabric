// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/sha256"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestSigma3TheHandlerDidNotTakeKeepsTheTrackedReport: a Sigma3 that reaches
// a handshake's handler once that handler has established its session — a
// garbage Sigma3 racing the one that completed it, before the router marked
// the record completed — is acknowledged and not answered, and it leaves
// the reply still waiting for its acknowledgement tracked: the replies are
// abandoned only for a Sigma3 the handler took.
func TestSigma3TheHandlerDidNotTakeKeepsTheTrackedReport(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
		a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: 0x2000}})
		a.stage = caseEstablished
		b.AttachCaseHandlerProvider(caseHandlerFunc(func(HandshakeKey) CaseHandler { return a }))
		const exchange = uint16(9)
		key := scKey(datatype.ExchangeID(exchange))
		hash := markOfHash(sha256.Sum256([]byte("Sigma1")))
		b.markSigma1Replied(key, hash)
		b.outboundReliable.trackUnsecured(77, key, []byte{0x01}, loopbackSrc(), time.Now(), nil)

		_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodeSigma3, datatype.ExchangeID(exchange), false, 0)}, []byte{0xEE})
		if got := pendingOnUnsecuredExchange(b, datatype.ExchangeID(exchange)); got != 1 {
			t.Fatalf("the tracked report after a Sigma3 the handler did not take: %d pending, want 1", got)
		}
	})
}
