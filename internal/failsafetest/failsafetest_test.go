// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package failsafetest_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/internal/failsafetest"
)

// TestRole pins what the test role does: it is bound to the server it
// builds, starts removing nothing, commits the terms only, and runs the
// expiry hook a test sets with the server's expiry.
func TestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gc, role := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{})
	ctl := role.Control()
	if ctl == nil {
		t.Fatal("the role was not bound")
	}
	if removed := role.FailSafeStarting(ctx); removed != nil {
		t.Fatalf("FailSafeStarting removed %v", removed)
	}
	committed := false
	role.FailSafeCommit(ctx, func(commit func(context.Context) error) { committed = commit == nil })
	if !committed {
		t.Fatal("FailSafeCommit did not complete with a nil commit")
	}
	var expired []core.FailSafeExpiry
	role.OnExpiry(func(_ context.Context, e core.FailSafeExpiry) { expired = append(expired, e) })
	if err := ctl.ArmFailSafeFor(ctx, 60, 2); err != nil {
		t.Fatal(err)
	}
	if !gc.FailSafeArmed() {
		t.Fatal("the control's arm did not reach the server")
	}
	ctl.ExpireFailSafe(ctx)
	if len(expired) != 1 || expired[0].ArmedFabric != 2 {
		t.Fatalf("expiries %+v, want one of fabric 2", expired)
	}
	if c := failsafetest.Control(t); c == nil || c.FailSafeArmed() {
		t.Fatalf("Control = %v, want the control of a disarmed fail-safe", c)
	}
}
