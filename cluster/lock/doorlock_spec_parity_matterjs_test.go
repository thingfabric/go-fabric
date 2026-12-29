// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	doorlockcluster "thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestServerMatchesTheGeneratedDefinition holds the server against matter.js
// door-lock-cluster.element.ts (spectest.CheckServer) with Unbolting as
// its one selected feature.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: &stubSource{}}))
	spectest.CheckServer(t, srv, lockdef.Definition(versiontest.Profile()), uint32(lockdef.FeatureUnbolting))
}

// TestRequestsTakeTheGeneratedStructs pins the shapes the bridge hands
// over — the three requests as the generated structs — and the write
// statuses the definition answers: UNSUPPORTED_WRITE for a served read-only
// attribute, UNSUPPORTED_ATTRIBUTE for one the server does not serve,
// CONSTRAINT_ERROR for a value outside OperatingModeEnum.
func TestRequestsTakeTheGeneratedStructs(t *testing.T) {
	t.Parallel()
	src := &stubSource{}
	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: src}))
	// No PINCode: the lock holds no PIN credential, and a PIN it carried
	// would be refused as a wrong code (TestLockCommandPinIsCheckedWithoutCOTA).
	for cmd, req := range map[datatype.CommandID]any{
		lockdef.CmdLockDoor:   lockdef.LockDoorRequest{},
		lockdef.CmdUnlockDoor: lockdef.UnlockDoorRequest{},
		lockdef.CmdUnboltDoor: lockdef.UnboltDoorRequest{},
	} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), cmd, req); err != nil {
			t.Errorf("command 0x%02X: %v", cmd, err)
		}
	}
	if len(src.invoked) != 3 {
		t.Errorf("LockInvoke calls %v, want three", src.invoked)
	}
	for _, c := range []struct {
		attr  datatype.AttributeID
		value any
		want  contract.Status
	}{
		{lockdef.AttrLockType, uint8(0), contract.StatusUnsupportedWrite},
		{lockdef.AttrDoorOpenEvents, uint32(0), contract.StatusUnsupportedAttribute},
		{lockdef.AttrOperatingMode, uint8(5), contract.StatusConstraintError},
	} {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attr, c.value)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != c.want {
			t.Errorf("write 0x%04X = %v: %v, want status 0x%02X", c.attr, c.value, err, c.want)
		}
	}
}
