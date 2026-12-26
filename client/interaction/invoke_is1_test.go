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
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestInvokeRefusesWhatWouldGoOutCut: a command whose fields hold a character
// string with U+001F is refused before anything is sent, alone, timed and
// beside a command that is fine, typed or as a node read cut; matter.js's
// command builder validates the fields and refuses it
// (packages/protocol/src/action/request/Invoke.ts:241-243,
// packages/types/src/tlv/TlvString.ts:88-91 at 2fc8945be,
// INFORMATION_SEPARATOR_1).
func TestInvokeRefusesWhatWouldGoOutCut(t *testing.T) {
	t.Parallel()
	cut, err := spec.ReadElement(tlv.NewDecoder([]byte("\x15\x2C\x01\x05ab\x1Fcd\x18")))
	if err != nil {
		t.Fatal(err)
	}
	country := gencomm.SetRegulatoryConfigRequest{CountryCode: "a\x1F"}
	for name, req := range map[string]spec.RequestPayload{
		"typed":  country,
		"custom": spec.CustomRequest{Cluster: gencomm.ClusterID, Command: gencomm.CmdSetRegulatoryConfig, Fields: country},
		"a node": spec.CustomRequest{Cluster: gencomm.ClusterID, Command: gencomm.CmdSetRegulatoryConfig, Fields: cut},
	} {
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // an invoke that is not refused does not wait for an answer
		if _, err := c.Invoke(ctx, 0, req, interaction.InvokeOptions{Timed: true}); !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: Invoke %v, want ErrUnencodableValue", name, err)
		}
		if _, err := c.InvokeBatch(ctx, []interaction.CommandRequest{{Request: gencomm.ArmFailSafeRequest{}}, {Request: req}}, 1, interaction.InvokeOptions{}); !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: InvokeBatch %v, want ErrUnencodableValue", name, err)
		}
		if n := len(s.conn.destinations()); n != 0 {
			t.Errorf("%s: %d messages sent, want none", name, n)
		}
	}
}
