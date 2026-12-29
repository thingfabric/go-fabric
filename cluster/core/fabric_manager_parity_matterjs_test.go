// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

// A port of matter.js packages/protocol/test/fabric/FabricManagerTest.ts at
// 2fc8945be: replacing a fabric (UpdateNOC) keeps its group and access
// control state, a restore keeps group changes made meanwhile, and a
// replacement from another root is refused.
//
// matter.js FabricManager.replaceFabric swaps the Fabric object and hands it
// the previous one's groups, access control and ICD state. A Go fabric is a
// store row; UpdateNOC rewrites its identity and node id, the group and ACL
// rows stay keyed by the fabric index, and the fail-safe expiry restores the
// previous identity. The replacement is reported through OnFabricUpdated.
// The module's ICD registrations are store rows keyed by the fabric index as
// well (icd_management.go); this file sets none up, so the ICD part of the
// matter.js case (REGISTRATION, FabricManagerTest.ts:195-196) is not ported here.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"testing"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	mstore "thingfabric.dev/go-fabric/store"
)

const (
	fabricManagerGroup    = datatype.GroupID(0x0101) // FabricManagerTest.ts:27
	fabricManagerKeySetID = uint16(0x1a1)            // FabricManagerTest.ts:28
)

// fabricManagerReplaceable is replaceable() (FabricManagerTest.ts:171-176)
// with provisionGroup (:55-69): a commissioned fabric with key set 0x1a1,
// group 0x0101 mapped to it with endpoint 1 and the IanaAddr policy.
type fabricManagerReplaceable struct {
	fs       *fakeStore
	oc       *core.OperationalCredentials
	mgr      *groups.Manager
	rootPriv *ecdsa.PrivateKey
	idx      datatype.FabricIndex
	fabCtx   context.Context
}

func newFabricManagerReplaceable(t *testing.T) *fabricManagerReplaceable {
	t.Helper()
	ctx := context.Background()
	r := &fabricManagerReplaceable{fs: newFakeStore()}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: r.fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	r.oc = oc
	_, r.rootPriv, r.idx = commissionTestFabric(ctx, t, r.oc)
	r.fabCtx = contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: r.idx, FabricFiltered: true})
	epoch, err := hex.DecodeString("d0d1d2d3d4d5d6d7d8d9dadbdcdddedf") // FabricManagerTest.ts:59
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		r.fs.UpsertGroupKeySet(ctx, mstore.GroupKeySet{
			FabricIndex: r.idx, GroupKeySetID: fabricManagerKeySetID,
			SecurityPolicy: mstore.SecurityPolicyTrustFirst, EpochKey0: epoch, EpochStart0: 1,
		}),
		r.fs.SetGroupKeyMapping(ctx, mstore.GroupKeyMapping{FabricIndex: r.idx, GroupID: fabricManagerGroup, GroupKeySetID: fabricManagerKeySetID}),
		r.fs.UpsertGroupTableEntry(ctx, mstore.GroupTableEntry{FabricIndex: r.idx, GroupID: fabricManagerGroup, Endpoints: []datatype.EndpointNumber{1}}),
		r.fs.UpsertGroupcastGroup(ctx, mstore.GroupcastGroup{FabricIndex: r.idx, GroupID: fabricManagerGroup, McastAddrPolicy: uint8(groupcastdef.MulticastAddrPolicyIanaAddr)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if r.mgr, err = groups.NewManager(r.fs, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

// operationalKey is the operational key of group 0x0101's key set as the
// store holds it now.
func (r *fabricManagerReplaceable) operationalKey(t *testing.T) []byte {
	t.Helper()
	ctx := context.Background()
	fab, err := r.fs.GetFabric(ctx, r.idx)
	if err != nil {
		t.Fatal(err)
	}
	ks, err := r.fs.GetGroupKeySet(ctx, r.idx, fabricManagerKeySetID)
	if err != nil {
		t.Fatal(err)
	}
	key, err := groups.OperationalKey(ks.EpochKey0, fab.CompressedID)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// replace sends UpdateNOC with a NOC of the same root for nodeID.
func (r *fabricManagerReplaceable) replace(t *testing.T, signer *ecdsa.PrivateKey, nodeID datatype.NodeID) nocResult {
	t.Helper()
	noc := mintUpdateNOC(r.fabCtx, t, r.oc, signer, testDefaultFabricID, nodeID)
	resp, err := r.oc.MatterInvoke(r.fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: noc})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	return nocAnswer(resp)
}

// groupState is what the replaced listener reads (FabricManagerTest.ts:182-188).
type fabricManagerGroupState struct {
	keySetID  uint16
	endpoints []datatype.EndpointNumber
	address   string
}

func (r *fabricManagerReplaceable) groupState(ctx context.Context, t *testing.T) fabricManagerGroupState {
	t.Helper()
	if err := r.mgr.Reload(ctx, r.idx); err != nil {
		t.Fatal(err)
	}
	var s fabricManagerGroupState
	ms, err := r.mgr.GroupcastMemberships(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.FabricIndex == r.idx && m.GroupID == fabricManagerGroup {
			s.keySetID, s.endpoints = m.KeySetID, m.Endpoints
		}
	}
	addr, err := r.mgr.MulticastAddressFor(ctx, r.idx, fabricManagerGroup)
	if err != nil {
		t.Fatal(err)
	}
	s.address = addr.String()
	return s
}

func TestFabricManagerReplacingFabrics(t *testing.T) {
	t.Parallel()

	t.Run("shares groups, access control and ICD state with the replacement before it reports it", func(t *testing.T) {
		t.Parallel()
		r := newFabricManagerReplaceable(t)
		key := r.operationalKey(t)
		aclBefore, err := r.fs.ListACL(context.Background(), r.idx)
		if err != nil || len(aclBefore) == 0 {
			t.Fatalf("ACL before = %v, %v; want the AddNOC admin entry", aclBefore, err)
		}
		var seen *fabricManagerGroupState
		var aclSeen []mstore.ACLEntry
		r.oc.OnFabricUpdated(func(ctx context.Context, idx datatype.FabricIndex) {
			s := r.groupState(ctx, t)
			seen = &s
			aclSeen, _ = r.fs.ListACL(ctx, idx)
		})

		if nr := r.replace(t, r.rootPriv, testDefaultNodeID+1); nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
			t.Fatalf("UpdateNOC = %d (%s), want OK", nr.StatusCode, nr.DebugText)
		}

		want := fabricManagerGroupState{keySetID: fabricManagerKeySetID, endpoints: []datatype.EndpointNumber{1}, address: "ff05::fa"} // FabricManagerTest.ts:192
		if seen == nil || seen.keySetID != want.keySetID || !slices.Equal(seen.endpoints, want.endpoints) || seen.address != want.address {
			t.Fatalf("replaced listener saw %+v, want %+v", seen, want)
		}
		if len(aclSeen) != len(aclBefore) || !slices.Equal(aclSeen[0].Subjects, aclBefore[0].Subjects) || aclSeen[0].Privilege != aclBefore[0].Privilege {
			t.Fatalf("access control after the replacement = %+v, want %+v", aclSeen, aclBefore)
		}
		if !bytes.Equal(r.operationalKey(t), key) {
			t.Fatal("the group's operational key changed with the replacement")
		}
	})

	t.Run("keeps group changes made while replaced when the previous fabric is restored", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		r := newFabricManagerReplaceable(t)
		before, err := r.fs.GetFabric(ctx, r.idx)
		if err != nil {
			t.Fatal(err)
		}
		if nr := r.replace(t, r.rootPriv, testDefaultNodeID+1); nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
			t.Fatalf("UpdateNOC = %d (%s), want OK", nr.StatusCode, nr.DebugText)
		}
		if err := r.fs.RemoveGroupKeyMapping(ctx, r.idx, fabricManagerGroup); err != nil {
			t.Fatal(err)
		}

		r.oc.OnFailSafeExpiry(ctx, r.idx) // restores the previous fabric

		if f, _ := r.fs.GetFabric(ctx, r.idx); f.NodeID != before.NodeID {
			t.Fatalf("restored fabric node id 0x%X, want 0x%X", f.NodeID, before.NodeID)
		}
		maps, err := r.fs.ListGroupKeyMappings(ctx, r.idx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(maps, func(m mstore.GroupKeyMapping) bool { return m.GroupID == fabricManagerGroup }) {
			t.Fatal("the group mapping removed while replaced came back with the restore")
		}
	})

	t.Run("refuses a replacement from another root", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		r := newFabricManagerReplaceable(t)
		before, _ := r.fs.GetIdentity(ctx, r.idx)
		other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if nr := r.replace(t, other, testDefaultNodeID); nr.StatusCode == opcredsdef.NodeOperationalCertStatusOk {
			t.Fatal("UpdateNOC from another root accepted")
		}
		if after, _ := r.fs.GetIdentity(ctx, r.idx); !bytes.Equal(after.NOC, before.NOC) {
			t.Fatal("the refused replacement changed the fabric")
		}
	})
}
