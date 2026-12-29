// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// TestFailedAddNOCAcksOnlyItsOwnOwedEvent: an earlier rollback of fabric
// index 1 is still owed — its delivery's hooks wait in the node's queue —
// when an AddNOC gets index 1 again (the double hands the index out
// again, which a real store does only after its counter wrapped) and
// fails after AddFabric. The failed AddNOC acknowledges the removal its
// own rollback recorded, not the earlier one.
func TestFailedAddNOCAcksOnlyItsOwnOwedEvent(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	inner := newFakeStore()
	inner.owedID = 1
	inner.owed = []mstore.OwedFabricEvent{{ID: 1, Kind: mstore.FabricPendingAdd, Fabric: mstore.FabricRecord{FabricIndex: 1}}}
	wrapped := &upsertIdentityFailStore{fakeStore: inner, upsertIdentityErr: errors.New("injected UpsertIdentity failure")}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: wrapped, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, true }))
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv)}); err != nil {
		t.Fatal(err)
	}
	nocRaw := buildCoreSignedCertForPubKey(t, issueCSRPendingPubKey(ctx, t, oc, false), false, rootPriv, testDefaultFabricID, testDefaultNodeID)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue: nocRaw, IpkValue: make([]byte, 16), CaseAdminSubject: 0x0001_0203_0405_0607, AdminVendorId: 0x1234,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := nocAnswerOf(resp); !ok || r.StatusCode == opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC = %+v, want the injected failure", resp)
	}
	owed, err := inner.OwedFabricEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 || owed[0].ID != 1 {
		t.Fatalf("owed after the failed AddNOC = %+v, want the earlier rollback's event 1 alone", owed)
	}
}
