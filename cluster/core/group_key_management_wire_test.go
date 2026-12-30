// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// TestGroupKeyManagementAnswersInBytes holds the encoded answers to
// KeySetRead and KeySetReadAllIndices, field by field: no key, the start time
// of a slot in use, null for an unused one, 0 and not null for the IPK's. The
// next version has no multicast policy, field 8, and answers without it.
func TestGroupKeyManagementAnswersInBytes(t *testing.T) {
	t.Parallel()
	st := icdStore(t) // memstore, which lists the key sets in the order of their ids
	ctx := context.Background()
	const fabric datatype.FabricIndex = 1
	key := make([]byte, 16)
	for _, ks := range []mstore.GroupKeySet{
		{GroupKeySetID: 0, EpochKey0: key},
		{GroupKeySetID: 1, EpochKey0: key, EpochStart0: 5},
		{GroupKeySetID: 2, EpochKey0: key, EpochStart0: 5, EpochKey1: key, EpochStart1: 300},
		{GroupKeySetID: 0x1234, EpochKey0: key, EpochStart0: 5, EpochKey1: key, EpochStart1: 70000, EpochKey2: key, EpochStart2: 1 << 40},
	} {
		ks.FabricIndex = fabric
		if err := st.UpsertGroupKeySet(ctx, ks); err != nil {
			t.Fatal(err)
		}
	}
	at := func(p *schema.VersionProfile) *core.GroupKeyManagement {
		gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: p, Store: st})
		if err != nil {
			t.Fatal(err)
		}
		return gkm
	}
	now, next := at(versiontest.Profile()), at(versiontest.NextProfile())
	admin := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric})
	for _, tc := range []struct {
		cmd    datatype.CommandID
		fields any
		want   string
	}{
		{gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 0}, "15 3500 2400 00 2401 00 3402 2403 00 3404 3405 3406 3407 2408 00 18 18"},
		{gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 1}, "15 3500 2400 01 2401 00 3402 2403 05 3404 3405 3406 3407 2408 00 18 18"},
		{gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 2}, "15 3500 2400 02 2401 00 3402 2403 05 3404 2505 2c01 3406 3407 2408 00 18 18"},
		{gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 0x1234}, "15 3500 2500 3412 2401 00 3402 2403 05 3404 2605 70110100 3406 2707 0000000000010000 2408 00 18 18"},
		{gkmdef.CmdKeySetReadAllIndices, gkmdef.KeySetReadAllIndicesRequest{}, "15 3600 04 00 04 01 04 02 05 3412 18 18"},
	} {
		for want, gkm := range map[string]*core.GroupKeyManagement{tc.want: now, strings.Replace(tc.want, " 2408 00 18 18", " 18 18", 1) + " ": next} {
			resp, err := gkm.MatterInvoke(admin, tc.cmd, tc.fields)
			if err != nil {
				t.Fatal(err)
			}
			enc := tlv.NewEncoder()
			resp.(spec.ResponsePayload).EncodeTLV(enc, tlv.AnonymousTag())
			got, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.ReplaceAll(want, " ", ""); hex.EncodeToString(got) != want {
				t.Errorf("%+v:\n%x, want\n%s", tc.fields, got, want)
			}
		}
	}
}
