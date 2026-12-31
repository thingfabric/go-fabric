// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// openCommands sends both open-window commands of an administrator to a server
// that asks gc for the fail-safe, and answers how each ended.
func openCommands(t *testing.T, gc *core.GeneralCommissioning) (errs []error, opened int) {
	t.Helper()
	ctrl := &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusWindowNotOpen}}
	ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{
		Version: versiontest.Profile(), BasicCommissioning: true, FailSafeArmed: gc.FailSafeArmed,
	})
	ac.SetControllerForTest(ctrl)
	_, enhanced := ac.MatterInvoke(caseSubject(1), admCommCmdOpenWindow, validOpenWindowParams())
	_, basic := ac.MatterInvoke(caseSubject(1), admCommCmdOpenBasicWindow, admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180})
	return []error{enhanced, basic}, ctrl.openWindowCalls
}

// TestOpenWindowIsBusyWhileAFailSafeRollsBack: both open-window commands answer
// Busy until the rollback of an ended fail-safe is through, although the
// credential commands are refused from its end on; afterwards both open.
func TestOpenWindowIsBusyWhileAFailSafeRollsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gc := newArmedGencomm(t)
		release := make(chan struct{})
		gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { <-release })
		go gc.Ctl().ExpireFailSafe(t.Context())
		synctest.Wait()
		errs, opened := openCommands(t, gc)
		for i, err := range errs {
			if !errors.Is(err, core.ErrAdmCommBusy) {
				t.Errorf("open command %d during the rollback: %v, want ErrAdmCommBusy", i, err)
			}
		}
		if opened != 0 {
			t.Errorf("%d windows opened during the rollback", opened)
		}
		if _, armed := gc.FailSafeFabric(); armed {
			t.Error("FailSafeFabric calls the ended fail-safe armed")
		}
		if !gc.Ctl().FailSafeArmed() {
			t.Error("the control calls the node idle during the rollback")
		}
		close(release)
		synctest.Wait()
		if errs, opened := openCommands(t, gc); errors.Join(errs...) != nil || opened != 2 {
			t.Errorf("after the rollback: %v, %d windows, want both opened", errs, opened)
		}
	})
}

// TestOpenWindowIsBusyWhileADueFailSafeWaitsForItsEnd: a fail-safe whose
// deadline has passed and whose end has not begun still answers Busy.
func TestOpenWindowIsBusyWhileADueFailSafeWaitsForItsEnd(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, Clock: clk})
	if err := gc.Ctl().ArmFailSafeFor(t.Context(), 60, 1); err != nil {
		t.Fatal(err)
	}
	clk.StepWall(61 * time.Second)
	if errs, opened := openCommands(t, gc); opened != 0 || !errors.Is(errs[0], core.ErrAdmCommBusy) || !errors.Is(errs[1], core.ErrAdmCommBusy) {
		t.Errorf("open commands over a due fail-safe: %v, %d windows; want Busy", errs, opened)
	}
}
