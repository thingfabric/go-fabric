// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package thread_test

import (
	"testing"

	"thingfabric.dev/go-fabric/thread"
)

// TestDeviceRoleAttached: Attached is the completion an activation waits for,
// an attached role, neither disabled nor detached (`kConnectivity_Established`,
// connectedhomeip GenericThreadBorderRouterDelegate.cpp:151-163 at 043d5633).
func TestDeviceRoleAttached(t *testing.T) {
	t.Parallel()
	for role, want := range map[thread.DeviceRole]bool{
		thread.RoleDisabled: false, thread.RoleDetached: false, "": false, "unknown": false,
		thread.RoleChild: true, thread.RoleRouter: true, thread.RoleLeader: true,
	} {
		if got := role.Attached(); got != want {
			t.Errorf("%q.Attached() = %v, want %v", role, got, want)
		}
	}
}
