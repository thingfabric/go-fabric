// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/client/interaction"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestInvokeBatchSplitsRefLessParity: a two-command invoke for a peer of
// MaxPathsPerInvoke 1 goes as two InvokeRequests of one command each,
// neither with a CommandRef, and each result comes back for its command;
// a stray CommandDataIB for no sent command is discarded
// (packages/protocol/test/action/client/ClientInteractionInvokeTest.ts:159-184,
// :394-434 at effbe2151; ClientInteraction.ts:529-536, :676-710).
func TestInvokeBatchSplitsRefLessParity(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	on := im.ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 1}
	off := on
	off.Command = 0
	done := make(chan batchResult, 1)
	go func() {
		res, err := c.InvokeBatch(context.Background(), []interaction.CommandRequest{{Endpoint: 1, Request: onoffdef.OnRequest{}}, {Endpoint: 1, Request: onoffdef.OffRequest{}}}, 1, interaction.InvokeOptions{})
		done <- batchResult{res, err}
	}()
	for range 2 {
		req := s.next(t)
		parsed, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(req.payload), nil)
		if err != nil || len(parsed.Invokes) != 1 || parsed.Invokes[0].HasCommandRef {
			t.Fatalf("request %+v (%v)", parsed, err)
		}
		p := parsed.Invokes[0].Path
		status := contract.StatusSuccess
		if p.CommandID() == 0 {
			status = contract.StatusBusy
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeInvokeResponse, invokeResponse(t, false,
			im.InvokeResponseEntry{Path: p.(im.ConcreteCommandPath), IsStatus: true, Status: im.StatusIB{Status: status}}))
	}
	r := await(t, done)
	if r.err != nil || len(r.res) != 2 || r.res[0].Status != contract.StatusSuccess || r.res[1].Status != contract.StatusBusy {
		t.Fatalf("results %+v (%v)", r.res, r.err)
	}

	go func() {
		res, err := c.InvokeBatch(context.Background(), []interaction.CommandRequest{{Endpoint: 1, Request: onoffdef.OnRequest{}}, {Endpoint: 1, Request: onoffdef.OffRequest{}}}, 10, interaction.InvokeOptions{})
		done <- batchResult{res, err}
	}()
	req := s.next(t)
	resp := on
	resp.Command = 0x40
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeInvokeResponse, invokeResponse(t, false,
		im.InvokeResponseEntry{Path: on, IsStatus: true, Status: im.StatusIB{Status: contract.StatusSuccess}, CommandRef: 0, HasCommandRef: true},
		im.InvokeResponseEntry{Path: off, IsStatus: true, Status: im.StatusIB{Status: contract.StatusSuccess}, CommandRef: 1, HasCommandRef: true},
		im.InvokeResponseEntry{Path: resp, HasResponse: true, Response: gencomm.ArmFailSafeResponse{}, CommandRef: 99, HasCommandRef: true},
	))
	r = await(t, done)
	if r.err != nil || len(r.res) != 2 || r.res[0].Status != contract.StatusSuccess || r.res[1].Status != contract.StatusSuccess || r.res[0].HasFields {
		t.Fatalf("results %+v (%v)", r.res, r.err)
	}
}
