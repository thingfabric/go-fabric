// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"errors"
	"testing"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// emptyStruct is CommandFields without a field.
var emptyStruct = spec.Node{El: tlv.Element{Type: tlv.TypeStructure, IsContainer: true}}

// TestInvokeResponseWithoutFieldsParity: a response command of the cluster's
// definition is no answer without its CommandFields; with CommandFields it is
// one, also when a mandatory field is missing, and so is a response of a cluster
// without a definition. Mirrors matter.js
// packages/protocol/src/action/client/ClientInteraction.ts:573-580 at
// 2fc8945be (the responseSchema is not TlvVoid).
func TestInvokeResponseWithoutFieldsParity(t *testing.T) {
	t.Parallel()
	answer := armPath
	answer.Command = gencomm.CmdArmFailSafeResponse
	custom := im.ConcreteCommandPath{Endpoint: 1, Cluster: 0xFFF1FC55, Command: 1}
	full := gencomm.ArmFailSafeResponse{}

	for name, tc := range map[string]struct {
		request, answer im.ConcreteCommandPath
		fields          any
		single          func(interaction.Result, error) bool
		batch           func([]interaction.Result, error) bool
	}{
		"no CommandFields": {
			armPath, answer, nil,
			func(_ interaction.Result, err error) bool { return errors.Is(err, interaction.ErrNoResponse) },
			func(r []interaction.Result, err error) bool {
				return err == nil && r[0].Status == contract.StatusNoCommandResponse
			},
		},
		"a mandatory field missing": {
			armPath, answer, emptyStruct,
			func(r interaction.Result, err error) bool { return err == nil && r.HasFields },
			func(r []interaction.Result, err error) bool { return err == nil && r[0].HasFields },
		},
		"every field": {
			armPath, answer, full,
			func(r interaction.Result, err error) bool { return err == nil && r.HasFields },
			func(r []interaction.Result, err error) bool { return err == nil && r[0].HasFields },
		},
		"a cluster without a definition": {
			custom, custom, nil,
			func(r interaction.Result, err error) bool { return err == nil && r.Status == contract.StatusSuccess },
			func(r []interaction.Result, err error) bool {
				return err == nil && r[0].Status == contract.StatusSuccess
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := invokeResponse(t, false, im.InvokeResponseEntry{Path: tc.answer, Response: tc.fields, HasResponse: tc.fields != nil})
			req := interaction.CommandRequest{Endpoint: tc.request.Endpoint, Request: spec.CustomRequest{Cluster: tc.request.Cluster, Command: tc.request.Command}}

			s := newScripted(t)
			c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
			one := make(chan invokeResult, 1)
			go func() {
				res, err := c.Invoke(context.Background(), req.Endpoint, req.Request, interaction.InvokeOptions{})
				one <- invokeResult{res, err}
			}()
			s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeInvokeResponse, response)
			if r := await(t, one); !tc.single(r.res, r.err) {
				t.Errorf("Invoke: %+v (%v)", r.res, r.err)
			}

			s = newScripted(t)
			c = interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
			many := make(chan batchResult, 1)
			go func() {
				res, err := c.InvokeBatch(context.Background(), []interaction.CommandRequest{req}, 1, interaction.InvokeOptions{})
				many <- batchResult{res, err}
			}()
			s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeInvokeResponse, response)
			if r := await(t, many); !tc.batch(r.res, r.err) {
				t.Errorf("InvokeBatch: %+v (%v)", r.res, r.err)
			}
		})
	}
}
