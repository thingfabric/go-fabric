// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// initiatedHandshake is a CASE handshake this node opened towards the rig's
// peer: the headers of its Sigma1, the context it runs under and the
// channel its outcome arrives on.
type initiatedHandshake struct {
	ctx      context.Context //nolint:containedctx // the handshake's own deadline, shared with the test's dispatches
	cancel   context.CancelFunc
	sigma1   message.Header
	exchange message.ProtocolHeader
	done     <-chan error
}

// startInitiatedHandshake runs a CASE handshake this node opens towards
// the rig's peer and waits for its Sigma1.
func startInitiatedHandshake(t *testing.T, r *unsecuredRig) initiatedHandshake {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	initiator, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity:      newCaseTestIdentity(t, 0xBBBB, 1, newCaseTestIPK(t)),
		Verifier:      caseTestVerifier{},
		SessionID:     0x1003,
		PeerNodeID:    0xAAAA,
		RootPublicKey: elliptic.Marshal(elliptic.P256(), root.X, root.Y), //nolint:staticcheck // SA1019: test fixture
	})
	if err != nil {
		t.Fatalf("NewPeerInitiator: %v", err)
	}
	peerAddr, _ := r.peer.LocalAddr().(*net.UDPAddr)
	done := make(chan error, 1)
	go func() {
		_, err := r.b.runCASEInitiator(ctx, peerAddr, &CaseInitiation{Initiator: initiator}, sessionparams.Intervals{})
		done <- err
	}()
	hdr, proto := r.nextMessage(t, "the Sigma1 this node sends")
	if mrp.SCOpcode(proto.Opcode) != mrp.SCOpcodeSigma1 {
		t.Fatalf("the peer got opcode %#x, want Sigma1", proto.Opcode)
	}
	return initiatedHandshake{ctx: ctx, cancel: cancel, sigma1: hdr, exchange: proto, done: done}
}

// responderDatagram is a responder's message on the unsecured session,
// addressed to the initiator destNodeID.
func responderDatagram(counter datatype.MessageCounter, destNodeID datatype.NodeID, proto message.ProtocolHeader, payload []byte) []byte {
	hdr := message.Header{MessageCounter: counter, DestSize: message.DestNodeID, DestNodeID: uint64(destNodeID)}
	datagram := append(headerBytes(hdr), headerBytes(proto)...)
	return append(datagram, payload...)
}

// TestInitiatedHandshakeTakesRepliesOfItsPeerOnly: a CASE handshake this
// node opens is answered by the responder it addressed — a message on its
// exchange id that names another initiator belongs to another unsecured
// session and does not reach it. matter.js finds the unsecured session of
// a response by the destination node id it carries, "Responses include our
// ephemeral initiator nodeId as destNodeId"
// (packages/protocol/src/protocol/ExchangeManager.ts:305-311 at effbe2151),
// and the exchange inside that session (:397-400); the responder side has
// the same rule ([HandshakeKey], review II R2-P3-lan-dev-01).
func TestInitiatedHandshakeTakesRepliesOfItsPeerOnly(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		h := startInitiatedHandshake(t, r)
		ctx, sigma1Hdr, sigma1, done := h.ctx, h.sigma1, h.exchange, h.done

		// A failure StatusReport on the handshake's exchange id, addressed to
		// another initiator.
		failure := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
		other := message.ProtocolHeader{
			Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: sigma1.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID, NeedsAck: true,
		}
		if err := r.b.dispatch(ctx, responderDatagram(500, datatype.NodeID(sigma1Hdr.SourceNodeID^1), other, failure), r.peer.LocalAddr()); err != nil {
			t.Fatalf("dispatch(StatusReport of another initiator): %v", err)
		}
		// The peer the handshake addressed answers with a Sigma2 that does
		// not decode: the handshake ends on it, with its own error.
		sigma2 := message.ProtocolHeader{
			Opcode: uint8(mrp.SCOpcodeSigma2), ExchangeID: sigma1.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
			NeedsAck: true, HasAck: true, AckCounter: sigma1Hdr.MessageCounter,
		}
		if err := r.b.dispatch(ctx, responderDatagram(77, datatype.NodeID(sigma1Hdr.SourceNodeID), sigma2, []byte{0xFF}), r.peer.LocalAddr()); err != nil {
			t.Fatalf("dispatch(Sigma2): %v", err)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("the handshake accepted a Sigma2 that does not decode")
			}
			if errors.Is(err, ErrCaseRejected) {
				t.Fatalf("the handshake ended on a StatusReport addressed to another initiator: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("the handshake did not end")
		}
	})
}

// TestCASEInitiatorRefusesAFailureStatusReport holds the success test of a
// CASE initiator (R2-P6-fsm-0818): only the triple (general Success, Secure
// Channel, SessionEstablishmentSuccess) is success. statusReportSuccess,
// the check after Sigma3, answers ErrCaseRejected for any report off it —
// a general failure with protocol code 0, another protocol's code 0, a
// Secure Channel failure code under general Success — and a handshake
// that gets such a report in place of its Sigma2 ends with ErrCaseRejected.
func TestCASEInitiatorRefusesAFailureStatusReport(t *testing.T) {
	t.Parallel()
	if err := statusReportSuccess(secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)); err != nil {
		t.Fatalf("the success report: %v", err)
	}
	for _, c := range []struct {
		name   string
		report mrp.StatusReport
	}{
		{"general failure, code 0", mrp.StatusReport{General: mrp.GeneralStatusFailure, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusSuccess)}},
		{"another protocol, code 0", mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: mrp.SecureChannelProtocolID + 1, Protocol: uint16(mrp.SecureChannelStatusSuccess)}},
		{"another vendor, code 0", mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: mrp.SecureChannelProtocolID, VendorID: 0xFFF1, Protocol: uint16(mrp.SecureChannelStatusSuccess)}},
		{"general success, a failure code", mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusInvalidParam)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				report := c.report.Encode()
				if err := statusReportSuccess(report); !errors.Is(err, ErrCaseRejected) {
					t.Fatalf("statusReportSuccess: %v, want ErrCaseRejected", err)
				}
				r := newUnsecuredRig(t)
				h := startInitiatedHandshake(t, r)
				proto := message.ProtocolHeader{
					Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: h.exchange.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
					NeedsAck: true, HasAck: true, AckCounter: h.sigma1.MessageCounter,
				}
				if err := r.b.dispatch(h.ctx, responderDatagram(77, datatype.NodeID(h.sigma1.SourceNodeID), proto, report), r.peer.LocalAddr()); err != nil {
					t.Fatalf("dispatch(StatusReport): %v", err)
				}
				select {
				case err := <-h.done:
					if !errors.Is(err, ErrCaseRejected) {
						t.Fatalf("the handshake ended with %v, want ErrCaseRejected", err)
					}
				case <-h.ctx.Done():
					t.Fatal("the handshake did not end")
				}
			})
		})
	}
}
