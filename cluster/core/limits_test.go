// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestAccessControlLimits: the capacity attributes report the configured
// limits ([core.AccessControlConfig].Limits), a zero field keeps the default, and an ACL write is held to the set
// limit — ResourceExhausted one past it, as matter.js
// AccessControlServer.ts:179-198 at 2fc8945be throws.
func TestAccessControlLimits(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{
		Version: versiontest.Profile(),
		Store:   &fakeACLStore{},
		Limits:  core.AccessControlLimits{EntriesPerFabric: 6, TargetsPerEntry: 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		attr datatype.AttributeID
		want uint16
	}{
		{0x0002, core.DefaultSubjectsPerAccessControlEntry},
		{0x0003, 5},
		{0x0004, 6},
	} {
		v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attr)
		if !ok || v.(uint16) != tc.want {
			t.Errorf("attribute %#x = %v (%v), want %d", tc.attr, v, ok, tc.want)
		}
	}
	entries := func(n int) []acldef.AccessControlEntryStruct {
		out := make([]acldef.AccessControlEntryStruct, n)
		for i := range out {
			out[i] = acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{uint64(i + 1)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1}
		}
		return out
	}
	if err := writeACL(ac, entries(6)); err != nil {
		t.Fatalf("six entries under a limit of six: %v", err)
	}
	err = writeACL(ac, entries(7))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusResourceExhausted {
		t.Errorf("seven entries under a limit of six = %v, want ResourceExhausted", err)
	}
}

// TestLimitDefaults: the exported defaults are matter.js's
// (AccessControlServer.ts:58-66, GroupKeyManagementServer.ts:788-789 at
// 2fc8945be).
func TestLimitDefaults(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ got, want uint16 }{
		"AccessControlEntriesPerFabric": {core.DefaultAccessControlEntriesPerFabric, 4},
		"SubjectsPerAccessControlEntry": {core.DefaultSubjectsPerAccessControlEntry, 4},
		"TargetsPerAccessControlEntry":  {core.DefaultTargetsPerAccessControlEntry, 4},
		"MaxGroupsPerFabric":            {core.DefaultMaxGroupsPerFabric, 22},
		"MaxGroupKeysPerFabric":         {core.DefaultMaxGroupKeysPerFabric, 20},
	} {
		if tc.got != tc.want {
			t.Errorf("%s default = %d, want %d", name, tc.got, tc.want)
		}
	}
}
