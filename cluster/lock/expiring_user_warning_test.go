// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
)

// TestExpiringUserWithoutTimeoutWarnsParityMatterJS: a command that
// provisions an ExpiringUser on a lock without ExpiringUserTimeout warns, as
// matter.js's #warnIfExpiryUnbounded (packages/node/src/behaviors/door-lock/
// DoorLockServer.ts:1233-1239 at 2fc8945be), which its three provisioning
// commands call.
// matter.js has no test for it.
func TestExpiringUserWithoutTimeoutWarnsParityMatterJS(t *testing.T) {
	t.Parallel()
	const line = "matter.doorlock.expiring_user_denied"
	expiring := spec.ValueOf(lockdef.UserTypeExpiringUser)
	for _, tc := range []struct {
		name    string
		timeout bool
		run     func(t *testing.T, srv *lock.DoorLockServer)
		want    int
	}{
		{"SetUser Add", false, func(t *testing.T, srv *lock.DoorLockServer) {
			t.Helper()
			req := setUserReq(lockdef.DataOperationTypeAdd, 2)
			req.UserType = expiring
			mustInvoke(t, srv, req)
		}, 1},
		{"SetUser Modify", false, func(t *testing.T, srv *lock.DoorLockServer) {
			t.Helper()
			req := setUserReq(lockdef.DataOperationTypeModify, 1)
			req.UserType = expiring
			mustInvoke(t, srv, req)
		}, 1},
		{"SetUser Modify that names no type", false, func(t *testing.T, srv *lock.DoorLockServer) {
			t.Helper()
			mustInvoke(t, srv, setUserReq(lockdef.DataOperationTypeModify, 1))
		}, 0},
		{"SetCredential that creates the user", false, func(t *testing.T, srv *lock.DoorLockServer) {
			t.Helper()
			req := addPin(2, "4711", spec.NullOf[uint16]())
			req.UserType = expiring
			res, err := srv.MatterInvoke(withPairFabric(), lockdef.CmdSetCredential, req)
			if err != nil || res.(lockdef.SetCredentialResponse).UserIndex.Null {
				t.Fatalf("SetCredential: %+v, %v", res, err)
			}
		}, 1},
		{"with ExpiringUserTimeout", true, func(t *testing.T, srv *lock.DoorLockServer) {
			t.Helper()
			req := setUserReq(lockdef.DataOperationTypeAdd, 2)
			req.UserType = expiring
			mustInvoke(t, srv, req)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			srv, _ := newLocal(t, func(c *lock.Config) {
				c.Logger = slog.New(slog.NewTextHandler(&buf, nil))
				if tc.timeout {
					minutes := uint16(5)
					c.ExpiringUserTimeout = &minutes
				}
			})
			tc.run(t, srv)
			if got := strings.Count(buf.String(), line); got != tc.want {
				t.Errorf("%d warnings, want %d; log:\n%s", got, tc.want, buf.String())
			}
		})
	}
}

func mustInvoke(t *testing.T, srv *lock.DoorLockServer, req lockdef.SetUserRequest) {
	t.Helper()
	if _, err := srv.MatterInvoke(withPairFabric(), lockdef.CmdSetUser, req); err != nil {
		t.Fatalf("SetUser: %v", err)
	}
}
