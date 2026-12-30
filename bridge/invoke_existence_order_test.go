// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestDispatchInvoke_ExistenceBeforePayload drives Bridge.dispatch with a
// Thermostat SetpointRaiseLower whose Mode is a string — a payload the
// generated definition's decoder refuses with INVALID_COMMAND — on an
// endpoint that does not serve Thermostat and on one that does not exist.
// The path owes UNSUPPORTED_CLUSTER / UNSUPPORTED_ENDPOINT, not the decode
// status: matter.js answers UnsupportedEndpoint, UnsupportedCluster and
// UnsupportedCommand (CommandInvokeResponse.ts:269-277) before it decodes
// the request (#decodeWithSchema, CommandInvokeResponse.ts:490).
// connectedhomeip's TC-IDM-1.2 sends the first command of an unsupported
// cluster and asserts UnsupportedCluster.
func TestDispatchInvoke_ExistenceBeforePayload(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		if spec.DefinitionsOf(versiontest.Profile()).Cluster(tdef.ClusterID) == nil {
			t.Fatal("the Thermostat definition is not registered; the test would not reach the generated decoder")
		}
		for _, c := range []struct {
			endpoint datatype.EndpointNumber
			want     contract.Status
		}{
			{1, contract.StatusUnsupportedCluster},
			{9, contract.StatusUnsupportedEndpoint},
		} {
			b, nw := newStartedBridgeNet(t)
			peerConn := memPeer(t, nw)
			peerAddr, _ := peerConn.LocalAddr().(*net.UDPAddr)

			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(0), false)
			enc.PutBool(tlv.ContextTag(1), false)
			enc.StartArray(tlv.ContextTag(2))
			enc.StartStruct(tlv.AnonymousTag())
			im.ConcreteCommandPath{Endpoint: c.endpoint, Cluster: tdef.ClusterID, Command: tdef.CmdSetpointRaiseLower}.MarshalTLV(enc, tlv.ContextTag(0))
			enc.StartStruct(tlv.ContextTag(1)) // CommandFields
			enc.PutUTF8(tlv.ContextTag(0), "heat")
			enc.PutInt(tlv.ContextTag(1), 5)
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			payload, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			buf := secureTestDatagram(t, b, buildProtocolHeader(im.InteractionModelProtocolID, im.OpcodeInvokeRequest), payload)
			if err := b.dispatch(context.Background(), buf, routeOf(peerAddr)); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
			rbuf := make([]byte, 1500)
			n, _, err := peerConn.ReadFromUDP(rbuf)
			if err != nil {
				t.Fatalf("ReadFromUDP: %v", err)
			}
			got := openTestReplyFor(t, b, rbuf[:n])
			_, hdrLen, err := message.UnmarshalHeader(got)
			if err != nil {
				t.Fatal(err)
			}
			_, protoLen, err := message.UnmarshalProtocolHeader(got[hdrLen:])
			if err != nil {
				t.Fatal(err)
			}
			if status, found := firstStatusIBCode(t, got[hdrLen+protoLen:]); !found || status != c.want {
				t.Errorf("endpoint %d: path status = %v (found %v), want %v", c.endpoint, status, found, c.want)
			}
		}
	})
}
