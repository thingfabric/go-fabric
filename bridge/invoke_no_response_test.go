// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/paritytest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// noResponseInvoker answers every command with im.NoResponse.
type noResponseInvoker struct{ paritytest.Dispatcher }

func (noResponseInvoker) Invoke(_ context.Context, subject contract.Subject, p im.ConcreteCommandPath, _ any) im.InvokeResult {
	return im.InvokeResult{Path: p, Status: contract.StatusSuccess, Response: im.NoResponse{}}
}

// wildcardNoResponseInvoker also expands a wildcard-endpoint command to
// endpoints 0 and 1 and answers each with im.NoResponse.
type wildcardNoResponseInvoker struct{ noResponseInvoker }

func (wildcardNoResponseInvoker) InvokeAuthorized(_ context.Context, subject contract.Subject, p im.WildcardCommandPath, _ any, _ im.CommandAuthorizer) []im.InvokeResult {
	out := make([]im.InvokeResult, 0, 2)
	for _, ep := range []uint16{0, 1} {
		q := p.At(datatype.EndpointNumber(ep))
		out = append(out, im.InvokeResult{Path: q, Status: contract.StatusSuccess, Response: im.NoResponse{}})
	}
	return out
}

// TestInvokeAnsweredWithNothingSendsNoResponse (review II,
// R2-P6-fsm-1001, F-db021da0-10; decision 182): an InvokeRequest whose
// every concrete command a handler answers with im.NoResponse gets no
// InvokeResponse; a wildcard-endpoint command is always answered, every
// target that returned im.NoResponse left out — an empty InvokeResponse
// when all did.
func TestInvokeAnsweredWithNothingSendsNoResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		wildcard bool
	}{{"concrete", false}, {"wildcard", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				peerConn, peerAddr := newSubscribeTestPeer(t, nw)
				var path im.CommandPath = im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0031, Command: 0x06}
				if tc.wildcard {
					path = im.WildcardCommandPath{Cluster: 0x0031, Command: 0x06}
				}
				req := im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: path}}}
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeInvokeRequest, ExchangeID: 0x31, Initiator: true}
				attachPASETestPeer(t, b)
				if err := b.dispatchInvokeRequest(context.Background(), inbound{src: peerAddr, hdr: &message.Header{SessionID: paseTestSessionID, MessageCounter: 7, HasSourceNodeID: true, SourceNodeID: 0x1234}, proto: proto}, wildcardNoResponseInvoker{}, req); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 1500)
				for {
					_ = peerConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
					n, _, err := peerConn.ReadFromUDP(buf)
					var ne net.Error
					if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
						if tc.wildcard {
							t.Fatal("a wildcard command answered with nothing got no InvokeResponse")
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					got := openTestReplyFor(t, b, buf[:n])
					_, hl, err := message.UnmarshalHeader(got)
					if err != nil {
						t.Fatal(err)
					}
					p, pl, err := message.UnmarshalProtocolHeader(got[hl:])
					if err != nil || p.ProtocolID != im.InteractionModelProtocolID {
						continue
					}
					if !tc.wildcard {
						t.Fatalf("a request answered with nothing got IM opcode 0x%02X", p.Opcode)
					}
					if p.Opcode != im.OpcodeInvokeResponse {
						t.Fatalf("wildcard: IM opcode 0x%02X, want InvokeResponse", p.Opcode)
					}
					resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(got[hl+pl:]), nil)
					if err != nil {
						t.Fatal(err)
					}
					if len(resp.Responses) != 0 {
						t.Fatalf("wildcard: %d entries, want none (every target left out)", len(resp.Responses))
					}
					return
				}
			})
		})
	}
}
