// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

// A port of matter.js packages/protocol/test/common/FailsafeContextTest.ts at
// 2fc8945be: the fail-safe context's admin subject check when it builds the
// fabric.
//
// matter.js calls FailsafeContext.buildFabric; the Go fabric is built by the
// AddNOC handler of the Operational Credentials server, so the cases send
// AddNOC with the test's empty NOC and its subject and read the NOCResponse:
// InvalidAdminSubject is MatterFabricInvalidAdminSubjectError.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
)

// failsafeContextBuildFabric sends AddNOC under an armed fail-safe with a
// pending CSR and a trusted root, an empty NOC (FailsafeContextTest.ts:83)
// and caseAdminSubject, and returns the response status.
func failsafeContextBuildFabric(t *testing.T, caseAdminSubject uint64) opcredsdef.NodeOperationalCertStatusEnum {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, true }))
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv),
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	issueCSRPendingPubKey(ctx, t, oc, false)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         []byte{},
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: caseAdminSubject,
		AdminVendorId:    0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	noc, ok := nocAnswerOf(resp)
	if !ok {
		t.Fatalf("AddNOC response %T, want NOCResponse", resp)
	}
	return noc.StatusCode
}

func TestFailsafeContextBuildFabric(t *testing.T) {
	t.Parallel()

	t.Run("refuses a CAT admin subject with version 0", func(t *testing.T) {
		t.Parallel()
		if got := failsafeContextBuildFabric(t, 0xffff_fffd_0001_0000); got != opcredsdef.NodeOperationalCertStatusInvalidAdminSubject {
			t.Fatalf("status = %d, want InvalidAdminSubject", got)
		}
	})

	t.Run("does not refuse a CAT admin subject with a version other than 0", func(t *testing.T) {
		t.Parallel()
		// The empty NOC still fails, only not for the subject.
		got := failsafeContextBuildFabric(t, 0xffff_fffd_0001_0001)
		if got == opcredsdef.NodeOperationalCertStatusOk || got == opcredsdef.NodeOperationalCertStatusInvalidAdminSubject {
			t.Fatalf("status = %d, want an error other than InvalidAdminSubject", got)
		}
	})

	t.Run("refuses an admin subject that is neither an operational node ID nor a CAT", func(t *testing.T) {
		t.Parallel()
		if got := failsafeContextBuildFabric(t, 0xffff_ffff_0000_0001); got != opcredsdef.NodeOperationalCertStatusInvalidAdminSubject {
			t.Fatalf("status = %d, want InvalidAdminSubject", got)
		}
	})
}
