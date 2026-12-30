// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// midUpdateStore runs during once, in the GetIdentity UpdateNOC makes
// between its read of the fabric row and its one write.
type midUpdateStore struct {
	restartStore
	during atomic.Pointer[func()]
}

func (s *midUpdateStore) GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (mstore.IdentityRecord, error) {
	if f := s.during.Swap(nil); f != nil {
		(*f)()
	}
	return s.restartStore.GetIdentity(ctx, fabricIndex)
}

// TestOpcreds_UpdateNOCKeepsAVendorIDWrittenDuringIt: a vendor id
// written while an UpdateNOC runs — after it read the fabric row, before
// its write — is the fabric's once the update commits. The update writes
// what it changes only, not the vendor id it read.
func TestOpcreds_UpdateNOCKeepsAVendorIDWrittenDuringIt(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := &midUpdateStore{restartStore: open(t)}
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
			if err != nil {
				t.Fatal(err)
			}
			_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
			nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID+7)
			const written = 0x1357
			during := func() {
				vendor := datatype.VendorID(written)
				if err := st.UpdateFabricVendorVerification(ctx, idx, mstore.FabricVendorUpdate{VendorID: &vendor}); err != nil {
					t.Errorf("UpdateFabricVendorVerification: %v", err)
				}
			}
			st.during.Store(&during)
			if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
				t.Fatalf("UpdateNOC: %+v, %v", resp, err)
			}
			if st.during.Load() != nil {
				t.Fatal("the write between UpdateNOC's read and its write did not run")
			}
			commitForTest(t, oc) // CommissioningComplete
			fab, err := st.GetFabric(ctx, idx)
			if err != nil {
				t.Fatal(err)
			}
			if fab.VendorID != written {
				t.Fatalf("vendor id after the committed UpdateNOC = %#x, want %#x (written during it)", fab.VendorID, written)
			}
		})
	}
}
