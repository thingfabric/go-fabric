// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// initiatedPeerRevision runs one CASE this node opens, over the wire and
// through [Bridge.initiateCASE], against a responder that states params (nil:
// none) in its Sigma2 or, with resume, its Sigma2_Resume, and returns the
// peer's Interaction Model revision of the session it opened. record is what
// the node's resumption record holds of the peer.
func initiatedPeerRevision(t *testing.T, resume bool, record, params *sessionparams.Parameters) uint16 {
	t.Helper()
	var revision uint16
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rootPub := elliptic.Marshal(elliptic.P256(), root.X, root.Y) //nolint:staticcheck // the tests' encoding of the root key
		ipk := newCaseTestIPK(t)
		peerID := newCaseTestIdentity(t, 0xAAAA, 1, ipk)
		secret, id := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, sigma.ResumptionIDSize)
		responder := sigma.ResponderConfig{
			Identity: peerID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
			Resolver:          oneFabricResolver{ours: peerID, rootPub: rootPub},
			SessionParameters: cmp.Or(params, &sessionparams.Parameters{}), // empty: it states none
		}
		initiator := sigma.InitiatorConfig{
			Identity: newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{},
			PeerNodeID: 0xAAAA, RootPublicKey: rootPub,
		}
		if resume {
			responder.Resumption = resumeRecords{string(id): secret}
			initiator.Resumption = &sigma.ResumptionRecord{SharedSecret: secret, ResumptionID: id, FabricIndex: 1, PeerNodeID: 0xAAAA}
		}
		adapter := NewCaseAdapter(CaseConfig{Responder: responder})
		sessions := operational.NewManager()
		var entry *operational.Entry
		resumed := false
		provider := func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
			stake, err := sessions.AllocateStake()
			if err != nil {
				return nil, err
			}
			initiator.SessionID = stake.ID
			ini, err := sigma.NewPeerInitiator(initiator)
			if err != nil {
				return nil, err
			}
			return &CaseInitiation{
				Initiator:           ini,
				KnownPeerParameters: record,
				OnEstablished: func(_ context.Context, res sigma.InitiatorResult, known *sessionparams.Parameters) error {
					resumed = res.Resumed
					var oerr error
					entry, oerr = sessions.OpenFromSigmaAsInitiator(stake, operational.CASESession{FabricIndex: 1, LocalNodeID: 0xBBBB, PeerNodeID: res.PeerNodeID, PeerSessionID: res.PeerSessionID, PeerCATs: res.PeerCATs, Keys: res.Keys, PeerParameters: res.PeerSessionParams, KnownParameters: known})
					return oerr
				},
				OnAbandoned: func() { sessions.ReleaseStake(stake) },
			}, nil
		}
		peerAddr, _ := r.peer.LocalAddr().(*net.UDPAddr)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := r.b.initiateCASE(ctx, provider, staticResolver{addr: peerAddr}, 1, 0xAAAA)
			done <- err
		}()
		answer := func(counter datatype.MessageCounter, process func([]byte) (mrp.SCOpcode, []byte, error)) {
			t.Helper()
			hdr, proto, payload := readPayloadAR630(t, r, "a handshake message of this node")
			op, reply, err := process(payload)
			if err != nil {
				t.Fatalf("the responder refused opcode %#x: %v", proto.Opcode, err)
			}
			answered := message.ProtocolHeader{
				Opcode: uint8(op), ExchangeID: proto.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
				NeedsAck: true, HasAck: true, AckCounter: hdr.MessageCounter,
			}
			if err := r.b.dispatch(ctx, responderDatagram(counter, datatype.NodeID(hdr.SourceNodeID), answered, reply), routeOf(r.peer.LocalAddr())); err != nil {
				t.Fatalf("dispatch(%#x): %v", op, err)
			}
		}
		answer(77, func(p []byte) (mrp.SCOpcode, []byte, error) { return replyParts(adapter.ProcessSigma1(p)) })
		if !resume {
			answer(78, func(p []byte) (mrp.SCOpcode, []byte, error) { return replyParts(adapter.ProcessSigma3(p)) })
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("initiateCASE: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("the handshake did not end")
		}
		if resumed != resume {
			t.Fatalf("resumed %t, want %t", resumed, resume)
		}
		revision = entry.PeerInteractionModelRevision()
	})
	return revision
}

// TestInitiatedSessionPeerRevision: what the session of a CASE this node
// opened knows of the peer's Interaction Model revision, which decides
// whether its requests leave their false flags out
// ([TestPeerSessionInvokeFalseFlags]). The peer's answer decides whenever it
// states one. When it states no session parameters, a resumption goes by the
// record, and a full handshake knows none, whatever the record held: the peer
// may have become another one since.
func TestInitiatedSessionPeerRevision(t *testing.T) {
	t.Parallel()
	of := func(v surface.Version) *sessionparams.Parameters {
		p := DefaultSessionParameters(versiontest.Of(string(v)))
		return &p
	}
	now, next := uint16(versiontest.Of(string(surface.Matter16)).InteractionModelRevision()), uint16(versiontest.Of(string(surface.Matter17)).InteractionModelRevision())
	if now == next {
		t.Fatalf("both versions are at Interaction Model revision %d", now)
	}
	for name, tc := range map[string]struct {
		resume         bool
		record, stated *sessionparams.Parameters
		want           uint16
	}{
		"full, nothing stated":             {false, of(surface.Matter17), nil, 0},
		"full, nothing stated or recorded": {false, nil, nil, 0},
		"full, stated":                     {false, of(surface.Matter16), of(surface.Matter17), next},
		"full, stated lower":               {false, of(surface.Matter17), of(surface.Matter16), now},
		"resumed, nothing stated":          {true, of(surface.Matter17), nil, next},
		"resumed, stated":                  {true, of(surface.Matter16), of(surface.Matter17), next},
		"resumed, stated lower":            {true, of(surface.Matter17), of(surface.Matter16), now},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := initiatedPeerRevision(t, tc.resume, tc.record, tc.stated); got != tc.want {
				t.Errorf("the peer is at revision %d, want %d", got, tc.want)
			}
		})
	}
}
