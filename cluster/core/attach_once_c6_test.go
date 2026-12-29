// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"testing"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAttachWindowControllerIsOnce: the window the
// AdministratorCommissioning commands open is attached once — nil is
// refused, the same controller again is a no-op, another one is refused
// and the first stays.
func TestAttachWindowControllerIsOnce(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAdministratorCommissioning(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: neverArmed})
	if err != nil {
		t.Fatal(err)
	}
	if err := ac.AttachWindowController(nil); err == nil {
		t.Fatal("a nil controller was attached")
	}
	first := &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusEnhancedWindowOpen, AdminFabricIndex: 2}}
	second := &fakeWindowController{}
	if err := ac.AttachWindowController(first); err != nil {
		t.Fatal(err)
	}
	if err := ac.AttachWindowController(first); err != nil {
		t.Fatalf("the same controller again: %v, want nil", err)
	}
	if err := ac.AttachWindowController(second); !errors.Is(err, core.ErrWindowControllerAttached) {
		t.Fatalf("another controller: %v, want ErrWindowControllerAttached", err)
	}
	local := contract.WithSubject(context.Background(), contract.InternalSubject())
	if v, _ := ac.MatterRead(local, 0x0001); v == nil {
		t.Fatalf("AdminFabricIndex = %v, want the first controller's fabric 2", v)
	}
}

// valueController is a WindowController of a type that is not
// comparable: its func field makes == on two interface values holding it
// panic.
type valueController struct{ f func() }

func (valueController) CurrentWindow(context.Context) core.WindowStatusSnapshot {
	return core.WindowStatusSnapshot{}
}
func (valueController) OpenWindow(context.Context, core.OpenWindowParams) error { return nil }
func (valueController) OnWindowChange(func()) (stop func())                     { return func() {} }
func (valueController) RevokeWindow(context.Context) error                      { return nil }

// valueSessions is a CommissioningSessions port of a type that is not
// comparable.
type valueSessions struct{ f func() }

func (valueSessions) CloseFailSafeSessions(context.Context) []datatype.SessionID { return nil }
func (valueSessions) TrackFailSafeAttempt(context.Context, bool)                 {}
func (valueSessions) EndCommissioning()                                          {}
func (valueSessions) CommissioningWindowOpen() bool                              { return false }
func (valueSessions) CloseCommissioningSessions()                                {}

// TestAttachOfANonComparablePortIsRefusedNotPanicking: a second attach
// of a port of a type that is not comparable is another port — refused,
// the first stays — instead of a run-time panic on the comparison of
// the two interface values.
func TestAttachOfANonComparablePortIsRefusedNotPanicking(t *testing.T) {
	t.Parallel()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: core.NewTestFailSafe()})
	if err != nil {
		t.Fatal(err)
	}
	if err := gc.AttachCommissioningSessions(valueSessions{f: func() {}}); err != nil {
		t.Fatal(err)
	}
	if err := gc.AttachCommissioningSessions(valueSessions{f: func() {}}); !errors.Is(err, contract.ErrCommissioningSessionsAttached) {
		t.Fatalf("second non-comparable sessions port: %v, want ErrCommissioningSessionsAttached", err)
	}
	ac, err := core.NewAdministratorCommissioning(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: neverArmed})
	if err != nil {
		t.Fatal(err)
	}
	if err := ac.AttachWindowController(valueController{f: func() {}}); err != nil {
		t.Fatal(err)
	}
	if err := ac.AttachWindowController(valueController{f: func() {}}); !errors.Is(err, core.ErrWindowControllerAttached) {
		t.Fatalf("second non-comparable controller: %v, want ErrWindowControllerAttached", err)
	}
}

// TestExpiryClosesTheSessionsWhenTheRolePanics: the role's
// FailSafeExpired runs host code (the node's fail-safe participants); a
// panic there still closes the fail-safe's PASE sessions before it goes
// on, so none keeps its implicit Administer past the fail-safe's end.
func TestExpiryClosesTheSessionsWhenTheRolePanics(t *testing.T) {
	t.Parallel()
	role := core.NewTestFailSafe()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: role})
	if err != nil {
		t.Fatal(err)
	}
	var sessions closeCounter
	if err := gc.AttachCommissioningSessions(&sessions); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer func() { _ = role.Control().Close(ctx) }()
	if err := role.Control().ArmFailSafeFor(ctx, 60, 0); err != nil {
		t.Fatal(err)
	}
	gc.SetOnFailSafeExpiryForTest(func(context.Context, core.FailSafeExpiry) { panic("participant") })
	recovered := func() (p any) {
		defer func() { p = recover() }()
		role.Control().ExpireFailSafe(ctx)
		return nil
	}()
	if recovered == nil {
		t.Fatal("the role's panic did not reach the caller")
	}
	if sessions.n != 1 {
		t.Fatalf("fail-safe session closes after the role's panic: %d, want 1", sessions.n)
	}
}

// TestFailSafeControlCloseEndsTheArms: the fail-safe's close is the
// control's — the server a host reaches has none — and from it on no arm
// is taken.
func TestFailSafeControlCloseEndsTheArms(t *testing.T) {
	t.Parallel()
	role := core.NewTestFailSafe()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: role})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := role.Control().Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := role.Control().ArmFailSafeFor(ctx, 60, 1); err == nil || gc.FailSafeArmed() {
		t.Fatalf("arm after the control's Close: %v, armed %v; want refused", err, gc.FailSafeArmed())
	}
}

// TestCredentialsAreTheControls: OperationalCredentials' start, commit
// and rollback of its pending state are reached through the fail-safe's
// control it was built with, and a control serves one
// OperationalCredentials server.
func TestCredentialsAreTheControls(t *testing.T) {
	t.Parallel()
	role := core.NewTestFailSafe()
	if _, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: role}); err != nil {
		t.Fatal(err)
	}
	ctl := role.Control()
	ctx := context.Background()
	committed := false
	ctl.CommitCredentials(ctx, func(commit func(context.Context) error) { committed = commit == nil })
	if !committed {
		t.Fatal("CommitCredentials without an OperationalCredentials server: want complete with a nil commit")
	}
	if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: ctl}); err != nil {
		t.Fatal(err)
	}
	if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: ctl}); err == nil {
		t.Fatal("a second OperationalCredentials server was built with the same control")
	}
	var commit func(context.Context) error
	ctl.CommitCredentials(ctx, func(c func(context.Context) error) { commit = c })
	if commit == nil {
		t.Fatal("CommitCredentials with an OperationalCredentials server: want its commit")
	}
	if removed := ctl.PrepareCredentials(ctx); len(removed) != 0 {
		t.Fatalf("PrepareCredentials of a server with nothing pending removed %v", removed)
	}
	ctl.RollBackCredentials(ctx, 0)
}
