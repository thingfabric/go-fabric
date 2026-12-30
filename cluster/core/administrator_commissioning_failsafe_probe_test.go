// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAdmComm_FailSafeProbeRequired: a server without its FailSafeArmed
// probe is not built — the open commands' Busy pre-condition
// (AdministratorCommissioningServer.ts:216-224 at 2fc8945be, chip
// AdministratorCommissioningLogic.cpp:53, :94) has no path on which it is
// skipped. A zero-value server, which the constructor never returns,
// fails closed: Busy.
func TestAdmComm_FailSafeProbeRequired(t *testing.T) {
	t.Parallel()
	for _, cfg := range []core.AdministratorCommissioningConfig{{Version: versiontest.Profile()}, {Version: versiontest.Profile(), BasicCommissioning: true}} {
		if ac, err := core.NewAdministratorCommissioning(cfg); !errors.Is(err, core.ErrFailSafeProbeMissing) || ac != nil {
			t.Errorf("NewAdministratorCommissioning(%+v) = %v, %v; want nil, ErrFailSafeProbeMissing", cfg, ac, err)
		}
	}
	zero := &core.AdministratorCommissioning{}
	ctrl := &fakeWindowController{}
	zero.SetControllerForTest(ctrl)
	if _, err := zero.MatterInvoke(caseSubject(1), admCommCmdOpenWindow, validOpenWindowParams()); !errors.Is(err, core.ErrAdmCommBusy) {
		t.Errorf("zero-value server, OpenCommissioningWindow: %v, want ErrAdmCommBusy", err)
	}
	if ctrl.openWindowCalls != 0 {
		t.Errorf("zero-value server reached the controller %d times", ctrl.openWindowCalls)
	}
}

// TestAdmComm_FailSafeArmedBusyOrder pins the order of both open commands
// as matter.js runs it (AdministratorCommissioningServer.ts:70-113 and
// :116-127 at 2fc8945be): the administrator's fabric (#adminFabric
// :171-180, PAKEParameterError), then Busy — the armed fail-safe first,
// then an administrator's open window (#assertNoCommissioningInProgress
// :216-224) — then the parameters. Busy answers OpenBasicCommissioningWindow
// too (chip AdministratorCommissioningLogic.cpp:94).
func TestAdmComm_FailSafeArmedBusyOrder(t *testing.T) {
	t.Parallel()
	badEnhanced := validOpenWindowParams()
	badEnhanced.PakePasscodeVerifier = make([]byte, 10)
	badBasic := admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 0}
	for _, tc := range []struct {
		name   string
		cmd    datatype.CommandID
		fields any
	}{
		{"OpenCommissioningWindow", admCommCmdOpenWindow, badEnhanced},
		{"OpenBasicCommissioningWindow", admCommCmdOpenBasicWindow, badBasic},
	} {
		newServer := func(armed bool, window admdef.CommissioningWindowStatusEnum) (*core.AdministratorCommissioning, *fakeWindowController, *int) {
			calls := new(int)
			ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{
				Version:            versiontest.Profile(),
				BasicCommissioning: true,
				FailSafeArmed:      func() bool { *calls++; return armed },
			})
			ctrl := &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: window}}
			ac.SetControllerForTest(ctrl)
			return ac, ctrl, calls
		}

		// No fabric before Busy: the probe is not consulted.
		ac, ctrl, calls := newServer(true, admdef.CommissioningWindowStatusEnhancedWindowOpen)
		if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, tc.fields); !errors.Is(err, core.ErrAdmCommPakeParameter) {
			t.Errorf("%s, no fabric, armed: %v, want ErrAdmCommPakeParameter", tc.name, err)
		}
		if *calls != 0 || ctrl.openWindowCalls != 0 {
			t.Errorf("%s, no fabric: probe calls %d, controller calls %d; want 0, 0", tc.name, *calls, ctrl.openWindowCalls)
		}

		// Armed fail-safe before the open window and the parameters.
		ac, ctrl, calls = newServer(true, admdef.CommissioningWindowStatusWindowNotOpen)
		if _, err := ac.MatterInvoke(caseSubject(1), tc.cmd, tc.fields); !errors.Is(err, core.ErrAdmCommBusy) {
			t.Errorf("%s, armed, bad parameters: %v, want ErrAdmCommBusy", tc.name, err)
		}
		if *calls != 1 || ctrl.openWindowCalls != 0 {
			t.Errorf("%s, armed: probe calls %d, controller calls %d; want 1, 0", tc.name, *calls, ctrl.openWindowCalls)
		}

		// Disarmed, window open: Busy, before the parameters.
		ac, ctrl, _ = newServer(false, admdef.CommissioningWindowStatusBasicWindowOpen)
		if _, err := ac.MatterInvoke(caseSubject(1), tc.cmd, tc.fields); !errors.Is(err, core.ErrAdmCommBusy) {
			t.Errorf("%s, window open, bad parameters: %v, want ErrAdmCommBusy", tc.name, err)
		}
		if ctrl.openWindowCalls != 0 {
			t.Errorf("%s, window open: the controller was reached", tc.name)
		}
	}

	// Disarmed and closed: the enhanced command's parameters answer.
	ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: neverArmed})
	ac.SetControllerForTest(&fakeWindowController{})
	if _, err := ac.MatterInvoke(caseSubject(1), admCommCmdOpenWindow, badEnhanced); !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Errorf("disarmed, bad verifier: %v, want ErrAdmCommPakeParameter", err)
	}
}

// TestAdmComm_FailSafeProbeCalledWithoutLock: the probe runs outside the
// server's lock, so a probe that reaches back into the server — a
// GeneralCommissioning that itself waits on the node — cannot deadlock
// the open commands.
func TestAdmComm_FailSafeProbeCalledWithoutLock(t *testing.T) {
	t.Parallel()
	ctrl := &fakeWindowController{}
	var ac *core.AdministratorCommissioning
	ac = core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{
		Version:            versiontest.Profile(),
		BasicCommissioning: true,
		FailSafeArmed: func() bool {
			_ = ac.AttachWindowController(ctrl) // takes the write lock
			return false
		},
	})
	if err := ac.AttachWindowController(ctrl); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []struct {
		id     datatype.CommandID
		fields any
	}{
		{admCommCmdOpenWindow, validOpenWindowParams()},
		{admCommCmdOpenBasicWindow, admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180}},
	} {
		// A probe under the lock deadlocks here; the test binary's timeout
		// reports it.
		if _, err := ac.MatterInvoke(caseSubject(1), cmd.id, cmd.fields); err != nil {
			t.Errorf("command 0x%02X: %v, want the window opened", cmd.id, err)
		}
	}
}

func caseSubject(fabric datatype.FabricIndex) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
}

func validOpenWindowParams() admdef.OpenCommissioningWindowRequest {
	return admdef.OpenCommissioningWindowRequest{
		CommissioningTimeout: 300,
		PakePasscodeVerifier: make([]byte, 97),
		Iterations:           1000,
		Salt:                 make([]byte, 16),
	}
}
