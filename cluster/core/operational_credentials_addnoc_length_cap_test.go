// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPin_AddNOC_LengthCap pins that AddNOC refuses NOC and ICAC payloads
// larger than 400 bytes with the IM status ConstraintError, before the TLV
// decoder sees them: NocValue and IcacValue carry "max 400" in the model
// (matter.js 2fc8945be packages/model/src/standard/elements/
// operational-credentials.element.ts:96-97), which matter.js's request
// validation enforces before addNoc runs
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:490-492).
//
// The 400-byte case is the negative control that ties the assertion to the
// boundary itself: a payload exactly at the cap passes the length gate and
// is answered in band, for a different reason (no trusted root, the first
// of addNoc's in-band answers). Without it a broken cap (say, "reject
// everything") would still satisfy the over-cap cases.
func TestPin_AddNOC_LengthCap(t *testing.T) {
	t.Parallel()

	const (
		atCap   = 400
		overCap = 401
	)

	cases := []struct {
		name string
		noc  []byte
		icac []byte
		// overCap: the request is refused with ConstraintError; otherwise
		// it clears the gate and the next check answers in band.
		overCap bool
	}{
		{name: "NOC one byte over the cap", noc: make([]byte, overCap), overCap: true},
		{name: "ICAC one byte over the cap", noc: make([]byte, atCap), icac: make([]byte, overCap), overCap: true},
		{name: "NOC exactly at the cap clears the length gate", noc: make([]byte, atCap), icac: make([]byte, atCap)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
				Version:          versiontest.Profile(),
				Store:            newFakeStore(),
				FailSafe:         core.FixedFailSafe(0, false),
				SupportedFabrics: 5,
			})
			if err != nil {
				t.Fatalf("NewOperationalCredentials: %v", err)
			}
			// The window is armed so the request at the cap reaches the
			// handler's in-band answer (Matter §11.18.6.8).
			oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, true }))

			resp, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x06, opcredsdef.AddNocRequest{
				NocValue:         tc.noc,
				IcacValue:        new(tc.icac),
				IpkValue:         make([]byte, 16),
				CaseAdminSubject: 0x0001_0203_0405_0607,
				AdminVendorId:    0x1234,
			})
			if tc.overCap {
				if got := specserver.StatusOf(err); got != contract.StatusConstraintError {
					t.Fatalf("AddNOC over the cap: status %v (resp %+v, err %v), want ConstraintError", got, resp, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("AddNOC at the cap: unexpected IM error: %v", err)
			}
			nocResp, ok := nocAnswerOf(resp)
			if !ok {
				t.Fatalf("AddNOC response type = %T, want core.NOCResponse", resp)
			}
			if nocResp.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidNoc || nocResp.DebugText != "no trusted root" {
				t.Errorf("AddNOC at the cap = %d %q, want InvalidNOC \"no trusted root\"", nocResp.StatusCode, nocResp.DebugText)
			}
		})
	}
}

// TestAddNOCRequestLengthsAreJudgedBeforeTheHandler holds that AddNOC's
// length constraints (IpkValue "16", NocValue and IcacValue "max 400",
// operational-credentials.element.ts:96-98 at 2fc8945be) are judged before
// the handler's own checks: matter.js validates the request against its
// schema before the invoker runs (packages/protocol/src/action/server/
// CommandInvokeResponse.ts:490-493 at 2fc8945be), so a request that also
// names a reserved AdminVendorId (the handler's first check,
// OperationalCredentialsServer.ts:218-223) or arrives without an armed
// fail-safe answers CONSTRAINT_ERROR.
func TestAddNOCRequestLengthsAreJudgedBeforeTheHandler(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		req  opcredsdef.AddNocRequest
	}{
		{"an IPK of 15 bytes with a reserved AdminVendorId", opcredsdef.AddNocRequest{IpkValue: make([]byte, 15), AdminVendorId: 0}},
		{"a NOC of 401 bytes with a reserved AdminVendorId", opcredsdef.AddNocRequest{NocValue: make([]byte, 401), IpkValue: make([]byte, 16), AdminVendorId: 0}},
		{"an ICAC of 401 bytes with a reserved AdminVendorId", opcredsdef.AddNocRequest{IcacValue: new(make([]byte, 401)), IpkValue: make([]byte, 16), AdminVendorId: 0}},
		{"a NOC of 401 bytes without an armed fail-safe", opcredsdef.AddNocRequest{NocValue: make([]byte, 401), IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
			if err != nil {
				t.Fatalf("NewOperationalCredentials: %v", err)
			}
			_, err = oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x06, tc.req)
			if got := specserver.StatusOf(err); got != contract.StatusConstraintError {
				t.Fatalf("AddNOC: status %v (err %v), want ConstraintError", got, err)
			}
		})
	}
}
