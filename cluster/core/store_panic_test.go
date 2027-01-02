// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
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

// halfRemoved is a store that fails its removals of a fabric, after the row went when
// removes is set, and that then cannot read a fabric while blind is set.
type halfRemoved struct {
	restartStore
	removes, panics, blind, fails bool
}

func (s *halfRemoved) RemoveFabric(ctx context.Context, idx datatype.FabricIndex) error {
	if !s.fails {
		return s.restartStore.RemoveFabric(ctx, idx)
	}
	if s.removes {
		if err := s.restartStore.RemoveFabric(ctx, idx); err != nil {
			return err
		}
	}
	if s.panics {
		panic("the store is broken")
	}
	return errCrashed
}

func (s *halfRemoved) GetFabric(ctx context.Context, idx datatype.FabricIndex) (store.FabricRecord, error) {
	if s.blind {
		return store.FabricRecord{}, errCrashed
	}
	return s.restartStore.GetFabric(ctx, idx)
}

// TestARemovalTheStoreFailedAfterIsFinished: a store that removed the fabric's row and
// then failed has removed the fabric, so its sessions are told to close and its instance
// is withdrawn, once. Where the store cannot say at first, the next removal finishes it,
// and no other fabric gets the index before. A fabric whose row stays stays.
func TestARemovalTheStoreFailedAfterIsFinished(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		st *halfRemoved
		// first and retry: whether the removal succeeds and whether it does again.
		first, retry bool
	}{
		"an error":                           {st: &halfRemoved{removes: true}, first: true},
		"a panic":                            {st: &halfRemoved{removes: true, panics: true}, first: true},
		"the store cannot say, row gone":     {st: &halfRemoved{removes: true, blind: true}, retry: true},
		"the store cannot say, row stays":    {st: &halfRemoved{blind: true}, retry: true},
		"the row stays":                      {st: &halfRemoved{}, retry: true},
		"a panic that left the row standing": {st: &halfRemoved{panics: true}, retry: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := tc.st
			st.restartStore = memstore.New()
			removed, withdrawn, left := 0, 0, 0
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
				Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0),
				OnFabricWithdraw: func(context.Context, [8]byte, datatype.NodeID) { withdrawn++ },
			})
			if err != nil {
				t.Fatal(err)
			}
			_, _, idx := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			oc.ClearPendingState()
			oc.OnFabricLeaving(func(context.Context, datatype.FabricIndex) { left++ })
			oc.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { removed++ })

			st.fails = true
			blind := st.blind
			st.blind = false
			if blind { // blind from the leaving on: the row is read, then the store fails
				oc.OnFabricLeaving(func(context.Context, datatype.FabricIndex) { st.blind = true })
			}
			err = observe.Caught(func() error { return oc.RemoveFabric(ctx, idx) })
			if (err == nil) != tc.first || (removed == 1) != tc.first {
				t.Fatalf("the removal: %v, %d told, want success %t", err, removed, tc.first)
			}
			st.fails, st.blind = false, false
			if blind && st.removes {
				if _, _, other := commissionTestFabric(ctx, t, oc); other == idx {
					t.Error("a new fabric got the index whose removal is not finished")
				}
				commitForTest(t, oc)
			}
			err = oc.RemoveFabric(ctx, idx)
			if (err == nil) != tc.retry {
				t.Errorf("the next removal: %v, want success %t", err, tc.retry)
			}
			if removed != 1 || withdrawn != 1 || left < 1 {
				t.Errorf("removed told %d times, withdrawn %d, leaving %d; want 1, 1 and at least 1", removed, withdrawn, left)
			}
			if err := oc.RemoveFabric(ctx, idx); !errors.Is(err, store.ErrFabricNotFound) {
				t.Errorf("a removal after the end: %v, want ErrFabricNotFound", err)
			}
		})
	}
}

// TestAPanicIsLoggedWithItsStackOnce: a server that returns its store's panic leaves the
// stack to the caller that gets it, and one that answers nobody logs it.
func TestAPanicIsLoggedWithItsStackOnce(t *testing.T) {
	t.Parallel()
	t.Run("SetDSTOffset of no offsets returns it", func(t *testing.T) {
		t.Parallel()
		var logs syncBuffer
		st := &panickingSettings{settingsFake: newSettingsFake(), broken: true}
		srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{
			Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{}); !observe.Panicked(err) {
			t.Errorf("answered %v, want the store's panic", err)
		}
		if strings.Contains(logs.String(), "matter.timesync.panic") {
			t.Errorf("the panic the command returned is logged as well:\n%s", logs.String())
		}
	})
	t.Run("OnWithRecallGlobalScene logs it", func(t *testing.T) {
		t.Parallel()
		var logs syncBuffer
		st := mustNew(core.NewScenesState(core.ScenesStateConfig{
			Version: versiontest.Profile(), Load: func(context.Context) ([]byte, error) { panic("the store is broken") }, Save: func(context.Context, []byte) error { return nil },
			Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		}))
		s, err := core.NewScenesManagement(core.ScenesConfig{
			Version: versiontest.Profile(), State: st, Siblings: func() []contract.ClusterServer { return nil },
			GroupKnown:  func(context.Context, datatype.FabricIndex, datatype.GroupID) bool { return true },
			ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		s.RecallGlobalScene(context.Background(), 1)
		if got := strings.Count(logs.String(), "matter.scenes.panic"); got != 1 {
			t.Errorf("the panic is logged %d times, want once:\n%s", got, logs.String())
		}
	})
}
