// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// TestAdmCommBusyIsTheClusterSpecificStatus pins Busy as FAILURE with the
// AdministratorCommissioning cluster status Busy (0x02), as matter.js
// AdministratorCommissioningServer.ts throws BusyError; the IM-level BUSY
// (0x9C) is a different status that TC-CADMIN-1.5 step 14 rejects.
func TestAdmCommBusyIsTheClusterSpecificStatus(t *testing.T) {
	t.Parallel()
	var cs im.MatterClusterStatusError
	if !errors.As(ErrAdmCommBusy, &cs) {
		t.Fatal("ErrAdmCommBusy carries no cluster status")
	}
	if code, has := cs.MatterClusterStatus(); cs.MatterStatusCode() != contract.StatusFailure || !has || code != 0x02 {
		t.Fatalf("Busy = status %v, cluster status %#x (%v); want FAILURE with 0x02", cs.MatterStatusCode(), code, has)
	}
}
