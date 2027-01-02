// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// panickingSettings is a settingsFake whose writes panic while broken is set.
type panickingSettings struct {
	*settingsFake
	broken bool
}

func (s *panickingSettings) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if s.broken {
		panic("the store is broken")
	}
	return s.settingsFake.SetSetting(ctx, key, value)
}

// TestTermsTheStorePanickedOverAreNotAccepted: the command fails, the accepted version is
// as before it, and the same acceptance again is stored.
func TestTermsTheStorePanickedOverAreNotAccepted(t *testing.T) {
	t.Parallel()
	st := &panickingSettings{settingsFake: newSettingsFake()}
	gc := newTermsGencomm(t, st, nil)
	accepted := func() any {
		v, _ := gc.MatterRead(caseCtx(), gencommdef.AttrTcAcceptedVersion)
		return v
	}
	before := accepted()
	accept := gencommdef.SetTcAcknowledgementsRequest{TcVersion: 1, TcUserResponse: 1}
	st.broken = true
	if _, err := gc.MatterInvoke(caseCtx(), gencommdef.CmdSetTcAcknowledgements, accept); !observe.Panicked(err) {
		t.Errorf("answered %v, want the store's panic", err)
	}
	if got := accepted(); got != before {
		t.Errorf("accepted version %v after the panic, want %v as before", got, before)
	}
	st.broken = false
	if _, err := gc.MatterInvoke(caseCtx(), gencommdef.CmdSetTcAcknowledgements, accept); err != nil {
		t.Fatal(err)
	}
	if got := accepted(); got != uint16(1) || len(st.kv) == 0 {
		t.Errorf("accepted version %v and %d settings stored, want 1 and the acceptance", got, len(st.kv))
	}
}

// TestASceneTheStorePanickedOverIsNotStored: the command fails, the scene is not in the
// table, and the next command finds the table free.
func TestASceneTheStorePanickedOverIsNotStored(t *testing.T) {
	t.Parallel()
	broken := true
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile(), Load: func(context.Context) ([]byte, error) { return nil, nil }, Save: func(context.Context, []byte) error {
		if broken {
			panic("the store is broken")
		}
		return nil
	}}))
	s, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{&sceneOnOff{on: true}} },
		GroupKnown:  func(context.Context, datatype.FabricIndex, datatype.GroupID) bool { return true },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := observe.Caught(func() error {
		_, err := s.MatterInvoke(fabric1, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 1})
		return err
	}); !observe.Panicked(err) {
		t.Errorf("answered %v, want the store's panic", err)
	}
	if got := st.Fabrics(); len(got) != 0 {
		t.Errorf("fabrics %v after the panic, want none: nothing was stored", got)
	}
	broken = false
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusSuccess {
		t.Errorf("the next StoreScene: %v", r.Status)
	}
}

// panickingFabrics is a store whose write of a fabric's identity panics while broken is
// set.
type panickingFabrics struct {
	*fakeStore
	broken bool
}

func (s *panickingFabrics) UpsertIdentity(ctx context.Context, rec store.IdentityRecord) error {
	if s.broken {
		panic("the store is broken")
	}
	return s.fakeStore.UpsertIdentity(ctx, rec)
}

// TestAFabricTheStorePanickedOverIsRolledBack: an AddNOC whose store panics after the
// fabric's row was written leaves no fabric, and the same commissioning in the next
// fail-safe succeeds.
func TestAFabricTheStorePanickedOverIsRolledBack(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := &panickingFabrics{fakeStore: newFakeStore(), broken: true}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, true }))
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv)}
	addNOC := func() (any, error) {
		t.Helper()
		if _, err := oc.MatterInvoke(ctx, 0x0B, root); err != nil {
			t.Fatalf("AddTrustedRootCertificate: %v", err)
		}
		pub := issueCSRPendingPubKey(ctx, t, oc, false)
		var resp any
		err := observe.Caught(func() (err error) {
			resp, err = oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
				NocValue: buildCoreSignedCertForPubKey(t, pub, false, rootPriv, testDefaultFabricID, testDefaultNodeID), IpkValue: make([]byte, 16),
				CaseAdminSubject: uint64(testDefaultNodeID), AdminVendorId: 0xFFF1,
			})
			return err
		})
		return resp, err
	}
	if resp, err := addNOC(); !observe.Panicked(err) {
		t.Errorf("AddNOC answered %+v, %v; want the store's panic", resp, err)
	}
	if fabrics, err := st.ListFabrics(ctx); err != nil || len(fabrics) != 0 {
		t.Fatalf("fabrics %+v, %v after the panic, want none", fabrics, err)
	}
	st.broken = false
	oc.OnFailSafeExpiry(ctx, 0)
	if resp, err := addNOC(); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Errorf("the next AddNOC: %+v, %v", resp, err)
	}
}
