// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// acceptingPaseHandler is a host's own handler that answers whatever it is
// handed and keeps no order.
type acceptingPaseHandler struct{ taken []mrp.SCOpcode }

func (h *acceptingPaseHandler) answer(taken, reply mrp.SCOpcode, payload []byte) (mrp.HandshakeReply, error) {
	h.taken = append(h.taken, taken)
	return mrp.HandshakeReply{Opcode: reply, Payload: payload}, nil
}

func (h *acceptingPaseHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	return h.answer(mrp.SCOpcodePBKDFParamRequest, mrp.SCOpcodePBKDFParamResponse, []byte{0x15, 0x18})
}

func (h *acceptingPaseHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	return h.answer(mrp.SCOpcodePake1, mrp.SCOpcodePake2, []byte{0x15, 0x18})
}

func (h *acceptingPaseHandler) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	return h.answer(mrp.SCOpcodePake3, mrp.SCOpcodeStatusReport, secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess))
}

// TestTheBridgeKeepsThePairingsOrder: the bridge hands a PASE handler, a
// host's own included, each message of a pairing once and in order. Any other
// one reaches no handler: it is answered InvalidParameter, ends the pairing
// and counts as one failed attempt, and what follows it begins nothing.
func TestTheBridgeKeepsThePairingsOrder(t *testing.T) {
	t.Parallel()
	const (
		request = mrp.SCOpcodePBKDFParamRequest
		pake1   = mrp.SCOpcodePake1
		pake3   = mrp.SCOpcodePake3
	)
	answers := map[mrp.SCOpcode]mrp.SCOpcode{request: mrp.SCOpcodePBKDFParamResponse, pake1: mrp.SCOpcodePake2, pake3: mrp.SCOpcodeStatusReport}
	for name, tc := range map[string]struct {
		taken  []mrp.SCOpcode
		wrong  mrp.SCOpcode // 0: the pairing completes
		behind mrp.SCOpcode
	}{
		"in order":                    {taken: []mrp.SCOpcode{request, pake1, pake3}},
		"a Pake3 before the Pake1":    {[]mrp.SCOpcode{request}, pake3, pake1},
		"another Pake1":               {[]mrp.SCOpcode{request, pake1}, pake1, pake3},
		"another request":             {[]mrp.SCOpcode{request}, request, pake1},
		"another request after Pake1": {[]mrp.SCOpcode{request, pake1}, request, pake3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				h := &acceptingPaseHandler{}
				r.b.attachSharedPaseHandler(h)
				p := &pairingPeer{pipelinePeer: newPipelinePeer(t, r.b, r.net, 0xC0FFEE)}
				for i, op := range tc.taken {
					ack := &p.ack
					if i == 0 {
						ack = nil
					}
					if err := p.send(op, stepExchange, nil, ack); err != nil {
						t.Fatalf("opcode %#x: %v", op, err)
					}
					_, p.ack, _ = p.recv(answers[op], "a message in its order")
				}
				if tc.wrong != 0 {
					_ = p.step(tc.wrong, nil)
					p.wantPairingRefused("a message out of order")
					_ = p.step(tc.behind, nil)
					p.none(300*time.Millisecond, "a message of the ended pairing")
				}
				if !slices.Equal(h.taken, tc.taken) {
					t.Errorf("the handler took %#x, want %#x", h.taken, tc.taken)
				}
			})
		})
	}
}
