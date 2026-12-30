// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// oneRecord is a responder's store of one resumption record.
type oneRecord struct{ rec sigma.ResumptionRecord }

func (s oneRecord) GetByID(id []byte) (*sigma.ResumptionRecord, error) {
	if !bytes.Equal(id, s.rec.ResumptionID) {
		return nil, errors.New("no record")
	}
	rec := s.rec
	return &rec, nil
}

func (oneRecord) ClaimResumptionID([]byte) (func(), bool) { return func() {}, true }

// TestCASEPeerRevision: what the session of a CASE the controller opened
// knows of the peer's Interaction Model revision, and with it the record it
// saves. The peer's answer decides whenever it states one. When it states no
// session parameters, a resumption goes by the record and a full handshake by
// what the controller knew of the peer before, the parameters the peer
// reported last: matter.js opens the unsecured session with them
// (packages/protocol/src/peer/PeerConnection.ts:580-584 sessionParameters,
// packages/protocol/src/peer/Peer.ts:287-297 sessionParameters at 2fc8945be) and lays the
// Sigma2's over that session's
// (packages/protocol/src/session/case/CaseClient.ts:252-255 peerSessionParameters).
func TestCASEPeerRevision(t *testing.T) {
	t.Parallel()
	ca, fabric := commissionedFabricOffline(t)
	at := func(revision uint16) *sessionparams.Parameters {
		return &sessionparams.Parameters{InteractionModelRevision: revision}
	}
	for name, tc := range map[string]struct {
		resume                bool
		known, record, stated *sessionparams.Parameters
		want                  uint16
	}{
		"full, nothing stated":          {false, at(14), nil, nil, 14},
		"full, nothing stated or known": {false, nil, nil, nil, exchange.FallbackInteractionModelRevision},
		"full, stated":                  {false, at(13), nil, at(14), 14},
		"full, stated lower":            {false, at(14), nil, at(13), 13},
		"resumed, nothing stated":       {true, at(13), at(14), nil, 14},
		"resumed, stated":               {true, at(13), at(13), at(14), 14},
		"resumed, stated lower":         {true, at(14), at(14), at(13), 13},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			peer := exchange.PeerAddress{FabricIndex: fabric.Identity.FabricIndex, NodeID: testNodeID}
			node := ca.ControllerIdentity(testNodeID)
			responder := sigma.ResponderConfig{Identity: &node, Verifier: fabric.Verifier, SessionID: 0x2001, SessionParameters: tc.stated}
			store := &handshake.MemoryResumptionStore{}
			if tc.resume {
				secret, id := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, sigma.ResumptionIDSize)
				responder.Resumption = oneRecord{sigma.ResumptionRecord{SharedSecret: secret, ResumptionID: id, FabricIndex: node.FabricIndex, PeerNodeID: fabric.Identity.NodeID}}
				if err := store.SaveResumptionRecord(t.Context(), handshake.ResumptionRecord{Peer: peer, SharedSecret: secret, ResumptionID: id, SessionParameters: *tc.record}); err != nil {
					t.Fatal(err)
				}
			}
			r := sigma.NewResponder(responder)
			success := mrp.StatusReport{General: mrp.GeneralStatusSuccess, Protocol: uint16(mrp.SecureChannelStatusSuccess)}.Encode()
			m, _ := newScripted(t, func(opcode mrp.SCOpcode, payload []byte) (reply, bool) {
				if opcode == mrp.SCOpcodeSigma1 {
					res, err := r.ProcessSigma1(payload)
					switch {
					case err != nil:
						t.Errorf("the responder refused the Sigma1: %v", err)
						return reply{}, false
					case res.Sigma2Resume != nil:
						return reply{mrp.SCOpcodeSigma2Resume, sigma.MarshalSigma2Resume(*res.Sigma2Resume)}, true
					default:
						return reply{mrp.SCOpcodeSigma2, res.Sigma2.Marshal()}, true
					}
				}
				if opcode == mrp.SCOpcodeSigma3 {
					if _, err := r.ProcessSigma3(payload); err != nil {
						t.Errorf("the responder refused the Sigma3: %v", err)
						return reply{}, false
					}
					return reply{mrp.SCOpcodeStatusReport, success}, true
				}
				return reply{}, false
			})
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			s, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(scriptAddr), fabric, testNodeID, handshake.CASEOptions{PeerParameters: tc.known, Resumption: store})
			if err != nil {
				t.Fatal(err)
			}
			if resumed != tc.resume || (s.ReportedParameters() == nil) != (tc.stated == nil) {
				t.Fatalf("resumed %t, reported %+v; want resumed %t, reported %+v", resumed, s.ReportedParameters(), tc.resume, tc.stated)
			}
			if got := s.Parameters().InteractionModelRevision; got != tc.want {
				t.Errorf("the session has the peer at revision %d, want %d", got, tc.want)
			}
			rec, ok, err := store.FindResumptionRecord(ctx, peer)
			if err != nil || !ok || rec.SessionParameters.InteractionModelRevision != tc.want {
				t.Errorf("the record saved: %+v, %t, %v; want revision %d", rec.SessionParameters, ok, err, tc.want)
			}
		})
	}
}
