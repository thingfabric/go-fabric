// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// diagLogsWire invokes RetrieveLogsRequest as a request over the wire
// reaches the server: decoded through the definition's decoder, held to the
// request gate ([specserver.CheckRequest]), then the server.
func diagLogsWire(t *testing.T, d *core.DiagnosticLogs, req diaglogsdef.RetrieveLogsRequestRequest) error {
	t.Helper()
	enc := tlv.NewEncoder()
	req.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dec := tlv.NewDecoder(raw)
	open, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	fields, ok, err := spec.DefinitionsOf(versiontest.Profile()).DecodeRequest(diaglogsdef.ClusterID, diaglogsdef.CmdRetrieveLogsRequest, dec, open)
	if !ok {
		t.Fatal("RetrieveLogsRequest has no request decoder")
	}
	if err != nil {
		return err
	}
	ctx, _ := invokeCtx(newDLOpener())
	if err := specserver.CheckRequest(ctx, diaglogsdef.Definition(versiontest.Profile()), 0, diaglogsdef.CmdRetrieveLogsRequest, fields, nil); err != nil {
		return err
	}
	_, err = d.MatterInvoke(ctx, diaglogsdef.CmdRetrieveLogsRequest, fields)
	return err
}

// TestDiagLogsWire_UnknownEnumIsInvalidCommand: an Intent or
// RequestedProtocol outside its enum reaches the server, which answers
// INVALID_COMMAND as chip's handler does (DiagnosticLogsCluster.cpp:194-197
// at 043d5633; TC_DLOG_2_1.py:387-390, :396-397) where matter.js's generic
// gate would answer CONSTRAINT_ERROR (script/clustergen/relaxed.go); a
// designator over 32 characters keeps the model's CONSTRAINT_ERROR
// (TC_DLOG_2_1.py:416-418, step 14). TC-DLOG-2.1 steps 11, 12 and 14.
func TestDiagLogsWire_UnknownEnumIsInvalidCommand(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: &dlCollector{logs: []byte{1}}}))
	designator := "logs.txt"
	for _, tc := range []struct {
		name string
		req  diaglogsdef.RetrieveLogsRequestRequest
	}{
		{"intent 3, BDX", diaglogsdef.RetrieveLogsRequestRequest{Intent: 3, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &designator}},
		{"intent 3, response payload", diaglogsdef.RetrieveLogsRequestRequest{Intent: 3, RequestedProtocol: diaglogsdef.TransferProtocolResponsePayload}},
		{"protocol 2", diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: 2}},
	} {
		if got := dlStatusOf(t, diagLogsWire(t, d, tc.req)); got != contract.StatusInvalidCommand {
			t.Errorf("%s: status %v, want INVALID_COMMAND", tc.name, got)
		}
	}
	long := strings.Repeat("a", 44)
	req := diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &long}
	if got := dlStatusOf(t, diagLogsWire(t, d, req)); got != contract.StatusConstraintError {
		t.Errorf("44-character designator: status %v, want CONSTRAINT_ERROR", got)
	}
}
