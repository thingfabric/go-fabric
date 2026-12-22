// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestPumpOrigins is the origin audit of the pull PumpConfigurationAndControl
// server. The state lives in the host's StateSource, so the server holds
// nothing of its own and reports no attribute change itself (it is no
// contract.AttributeChangeNotifier, which spectest.CheckOrigins needs; the
// source's ChangeNotifier is the route a change takes): the host's Set is
// refused (ErrNotHeld), a controller's write of the writable OperationMode
// reaches the source and a read-only attribute refuses a write. No command
// row: the cluster defines no command.
func TestPumpOrigins(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{st: pumpdef.State{OperationMode: pumpdef.OperationModeNormal}}
	srv := newFull(t, d)

	mode := pumpdef.OperationModeMaximum
	if err := wrapseam.Wrap[pumpdef.Server](srv).Set(context.Background(), pumpdef.Patch{OperationMode: &mode}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("host set: %v, want ErrNotHeld", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(pumpdef.OperationModeMaximum)); err != nil || d.st.OperationMode != pumpdef.OperationModeMaximum {
		t.Errorf("controller write: %v, the source holds mode %d, want Maximum", err, d.st.OperationMode)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrCapacity, uint64(1)); err == nil {
		t.Error("a write of the read-only Capacity succeeded")
	}
}
