// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

type batchResult struct {
	res []interaction.Result
	err error
}

// TestInvokeBatchOneExchange: three commands within MaxPathsPerInvoke go
// in one InvokeRequest numbered by CommandRef; the answers are matched by
// it whatever their order, a response for no command of the batch is
// dropped, and a command without an answer is NoCommandResponse
// (ClientInteraction.ts:529-536, :638-668 at 2fc8945be).
func TestInvokeBatchOneExchange(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	cmds := []interaction.CommandRequest{
		{Endpoint: armPath.Endpoint, Request: gencomm.ArmFailSafeRequest{ExpiryLengthSeconds: 60}},
		{Endpoint: armPath.Endpoint, Request: spec.CustomRequest{Cluster: armPath.Cluster, Command: armPath.Command}},
		{Endpoint: armPath.Endpoint, Request: spec.CustomRequest{Cluster: armPath.Cluster, Command: armPath.Command}},
	}
	done := make(chan batchResult, 1)
	go func() {
		res, err := c.InvokeBatch(context.Background(), cmds, 10, interaction.InvokeOptions{})
		done <- batchResult{res, err}
	}()
	req := s.next(t)
	parsed, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(req.payload), nil)
	if err != nil || len(parsed.Invokes) != 3 {
		t.Fatalf("request %+v (%v)", parsed, err)
	}
	for i, inv := range parsed.Invokes {
		if !inv.HasCommandRef || int(inv.CommandRef) != i {
			t.Fatalf("invoke %d: CommandRef %d (%v)", i, inv.CommandRef, inv.HasCommandRef)
		}
	}
	path := armPath
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeInvokeResponse, invokeResponse(t, false,
		im.InvokeResponseEntry{Path: path, IsStatus: true, Status: im.StatusIB{Status: contract.StatusBusy}, CommandRef: 1, HasCommandRef: true},
		im.InvokeResponseEntry{Path: path, IsStatus: true, Status: im.StatusIB{Status: contract.StatusSuccess}, CommandRef: 0, HasCommandRef: true},
		im.InvokeResponseEntry{Path: path, IsStatus: true, Status: im.StatusIB{Status: contract.StatusSuccess}, CommandRef: 9, HasCommandRef: true},
	))
	r := await(t, done)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.res) != 3 || r.res[0].Status != contract.StatusSuccess || r.res[1].Status != contract.StatusBusy || r.res[2].Status != contract.StatusNoCommandResponse {
		t.Fatalf("results %+v", r.res)
	}
	if !r.res[0].Received || !r.res[1].Received || r.res[2].Received {
		t.Errorf("results %+v, want the peer's two answers marked and the missing one not", r.res)
	}
}

// TestInvokeBatchRefusals: no command, and a batch size below one.
func TestInvokeBatchRefusals(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	if _, err := c.InvokeBatch(context.Background(), nil, 1, interaction.InvokeOptions{}); !errors.Is(err, interaction.ErrNoCommands) {
		t.Fatalf("no command: %v", err)
	}
	if _, err := c.InvokeBatch(context.Background(), []interaction.CommandRequest{{Endpoint: armPath.Endpoint, Request: spec.CustomRequest{Cluster: armPath.Cluster, Command: armPath.Command}}}, 0, interaction.InvokeOptions{}); err == nil {
		t.Fatal("a batch size of 0 was accepted")
	}
}
