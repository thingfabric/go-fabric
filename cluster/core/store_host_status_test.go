// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	mstore "thingfabric.dev/go-fabric/store"
)

// errHostBusy is a store error that carries a host status in its chain.
var errHostBusy = fmt.Errorf("store: %w", contract.StatusError{Status: contract.StatusBusy, Message: "host store busy"})

// hostStatusStore fails RemoveFabric, ListFabrics and the read of fabric
// 1's stored Extension with errHostBusy: the first two while fail is set,
// the read while failExt is.
type hostStatusStore struct {
	*fakeStore
	fail, failExt atomic.Bool
}

func (s *hostStatusStore) RemoveFabric(ctx context.Context, idx datatype.FabricIndex) error {
	if s.fail.Load() {
		return errHostBusy
	}
	return s.fakeStore.RemoveFabric(ctx, idx)
}

func (s *hostStatusStore) ListFabrics(ctx context.Context) ([]mstore.FabricRecord, error) {
	if s.fail.Load() {
		return nil, errHostBusy
	}
	return s.fakeStore.ListFabrics(ctx)
}

func (s *hostStatusStore) GetSetting(ctx context.Context, key mstore.SettingKey) (value string, ok bool, err error) {
	if s.failExt.Load() && strings.HasSuffix(key.Name(), ".extension.1") {
		return "", false, errHostBusy
	}
	return s.fakeStore.GetSetting(ctx, key)
}

// A store error on the security paths answers FAILURE even when it carries
// a host's contract.StatusError: FAILURE is the command's or the write's
// status there, and the store's chain does not reach the wire (review II,
// R2-P6-err-1027).
func TestStoreHostStatusOnSecurityPathsIsFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	if _, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: 1, RootPublicKey: []byte{4, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetSetting(ctx, mstore.Setting("access_control.extension.1"), "1718"); err != nil {
		t.Fatal(err)
	}
	st := &hostStatusStore{fakeStore: fs}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	st.fail.Store(true)
	if resp, err := oc.MatterInvoke(fabricCtx(1), 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: 1}); specserver.StatusOf(err) != im.StatusFailure {
		t.Errorf("RemoveFabric with a host status from the store = %#v, %v (status %v), want FAILURE", resp, err, specserver.StatusOf(err))
	}
	if resp, err := oc.MatterInvoke(fabricCtx(1), 0x09, opcredsdef.UpdateFabricLabelRequest{Label: "kitchen"}); specserver.StatusOf(err) != im.StatusFailure {
		t.Errorf("UpdateFabricLabel with a host status from the store = %#v, %v (status %v), want FAILURE", resp, err, specserver.StatusOf(err))
	}

	st.fail.Store(false)
	st.failExt.Store(true)
	ac, err := core.NewAccessControl(ctx, core.AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	ext := []core.AccessControlExtensionEntry{{Data: encodeExtensionTLV(t), FabricIndex: 1}}
	if _, err := ac.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0001, ext); specserver.StatusOf(err) != im.StatusFailure {
		t.Errorf("Extension write with a host status from the store: %v (status %v), want FAILURE", err, specserver.StatusOf(err))
	}
}
