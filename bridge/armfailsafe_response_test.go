// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

// White-box test for wire.ResponseCommandOf: an invoke response that
// carries data names the response command in its path.

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/wire"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// ─── ArmFailSafe response command-ID rewrite ────────────────────────────────

// TestArmFailSafe_ResponseRoundtrip: a handler returns the response value
// while the entry's path still carries the request's command id
// (ArmFailSafe = 0x00). connectedhomeip's TypedCommandCallback compares the
// path's cluster and command id with those of the response type it expects
// and reports CHIP_ERROR_SCHEMA_MISMATCH otherwise, also for a payload that
// decodes (src/controller/TypedCommandCallback.h:125-127), so the path must
// name the response command (ArmFailSafeResponse = 0x01).
//
// wire.ResponseCommandOf (cluster/wire/appcodec.go) sets it for every
// InvokeResponseEntry before the response is serialised. This test drives
// that function directly with all three GeneralCommissioning response
// types and verifies that Path.Command is rewritten to the response
// command ID.
func TestArmFailSafe_ResponseRoundtrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		requestCmd uint32
		response   any
		wantCmdID  datatype.CommandID
	}{
		{
			name:       "ArmFailSafe request=0x00 → response=0x01",
			requestCmd: 0x00,
			response:   gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorOk},
			wantCmdID:  0x01,
		},
		{
			name:       "SetRegulatoryConfig request=0x02 → response=0x03",
			requestCmd: 0x02,
			response:   gencommdef.SetRegulatoryConfigResponse{ErrorCode: gencommdef.CommissioningErrorOk},
			wantCmdID:  0x03,
		},
		{
			name:       "CommissioningComplete request=0x04 → response=0x05",
			requestCmd: 0x04,
			response:   gencommdef.CommissioningCompleteResponse{ErrorCode: gencommdef.CommissioningErrorOk},
			wantCmdID:  0x05,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// What a handler's entry looks like before the rewrite:
			// Path.Command is the request command ID.
			ent := im.InvokeResponseEntry{
				Path: im.ConcreteCommandPath{
					Cluster:  0x0030,
					Command:  datatype.CommandID(tc.requestCmd), // the request ID
					Endpoint: 0,
				},
				Response:    tc.response,
				HasResponse: true,
				IsStatus:    false,
			}

			// Apply the rewrite.
			wire.ResponseCommandOf(&ent)

			// Path.Command must be the response command ID, not the
			// request command ID.
			if ent.Path.Command != tc.wantCmdID {
				t.Errorf("Path.Command = 0x%02X, want 0x%02X (response ID, not request ID 0x%02X)",
					ent.Path.Command, tc.wantCmdID, tc.requestCmd)
			}
		})
	}
}

// TestRewriteInvokeResponseCommand_StatusEntryUnchanged verifies that
// wire.ResponseCommandOf is a no-op for IsStatus==true entries: a status
// entry answers the request, so its path keeps the request's command ID.
func TestRewriteInvokeResponseCommand_StatusEntryUnchanged(t *testing.T) {
	t.Parallel()

	const requestCmdID datatype.CommandID = 0x00

	ent := im.InvokeResponseEntry{
		Path: im.ConcreteCommandPath{
			Cluster: 0x0030,
			Command: requestCmdID,
		},
		IsStatus: true,
		Status:   im.StatusIB{Status: contract.StatusUnsupportedCommand},
	}

	wire.ResponseCommandOf(&ent)

	if ent.Path.Command != requestCmdID {
		t.Errorf("status entry: Path.Command = 0x%02X, want 0x%02X (must be unchanged for IsStatus entries)",
			ent.Path.Command, requestCmdID)
	}
}

// TestRewriteInvokeResponseCommand_NilResponseUnchanged verifies that
// wire.ResponseCommandOf is a no-op when Response is nil (no
// payload, status-only success path).
func TestRewriteInvokeResponseCommand_NilResponseUnchanged(t *testing.T) {
	t.Parallel()

	const requestCmdID datatype.CommandID = 0x00

	ent := im.InvokeResponseEntry{
		Path: im.ConcreteCommandPath{
			Cluster: 0x0030,
			Command: requestCmdID,
		},
		Response:    nil,
		HasResponse: false,
		IsStatus:    false,
	}

	wire.ResponseCommandOf(&ent)

	if ent.Path.Command != requestCmdID {
		t.Errorf("nil-response entry: Path.Command = 0x%02X, want 0x%02X (must be unchanged when Response is nil)",
			ent.Path.Command, requestCmdID)
	}
}
