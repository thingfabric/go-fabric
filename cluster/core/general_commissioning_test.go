// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// ---- helpers ----

func newGencomm(t *testing.T, cfg core.GeneralCommissioningConfig) *core.GeneralCommissioning {
	t.Helper()
	if cfg.FailSafeContext == nil {
		cfg.FailSafeContext = core.NewTestFailSafe()
	}
	if cfg.BasicInformation == nil {
		cfg.BasicInformation = core.NewTestBasicInformation()
	}
	gc, err := core.NewGeneralCommissioning(cfg)
	if err != nil {
		t.Fatalf("NewGeneralCommissioning: %v", err)
	}
	return gc
}

// awaitFailSafeExpiryHook runs inside a synctest bubble after a fail-safe was
// armed with a window of the given length. It pins both sides of the expiry:
// the watcher has not fired one nanosecond before the deadline and has
// fired once the clock reaches it (the watcher's own comparison is
// !expiresAt.After(now), so the deadline itself counts as expired).
func awaitFailSafeExpiryHook(t *testing.T, window time.Duration, fired <-chan uint8) uint8 {
	t.Helper()
	time.Sleep(window - time.Nanosecond)
	synctest.Wait()
	select {
	case idx := <-fired:
		t.Fatalf("expiry hook fired one nanosecond before the deadline (fabricIndex=%d)", idx)
	default:
	}
	time.Sleep(time.Nanosecond)
	synctest.Wait()
	select {
	case idx := <-fired:
		return idx
	default:
		t.Fatal("expiry hook not called at the deadline")
		return 0
	}
}

func defaultGencomm(t *testing.T) *core.GeneralCommissioning {
	t.Helper()
	return newGencomm(t, core.GeneralCommissioningConfig{
		Version:                      versiontest.Profile(),
		LocationCapability:           gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		SupportsConcurrentConnection: true,
	})
}

// ---- ClusterID / Revision ----

func TestGencomm_ClusterID(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	if got := gc.MatterDescribe().ID; got != 0x0030 {
		t.Fatalf("description ID = 0x%04X, want 0x0030", got)
	}
}

func TestGencomm_ClusterRevision(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	v, ok := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 2 {
		t.Fatalf("ClusterRevision = %v, want 2", v)
	}
}

// ---- Constructor validation ----

func TestGencomm_InvalidLocationCapability(t *testing.T) {
	t.Parallel()
	_, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{
		Version:            versiontest.Profile(),
		BasicInformation:   core.NewTestBasicInformation(),
		FailSafeContext:    core.NewTestFailSafe(),
		LocationCapability: 99,
	})
	if err == nil {
		t.Fatal("expected error for LocationCapability=99, got nil")
	}
}

func TestGencomm_CumulativeBelowExpiryRefused(t *testing.T) {
	t.Parallel()
	// MaxCumulativeFailsafeSeconds < FailSafeExpiryLengthSeconds is a construction
	// error, as chip static_asserts the pair
	// (GeneralCommissioningCluster.cpp:186 at 043d5633). The defaults
	// count: 1200 against the default cumulative 900 is refused too.
	for _, cfg := range []core.GeneralCommissioningConfig{
		{Version: versiontest.Profile(), FailSafeExpiryLengthSeconds: 600, MaxCumulativeFailsafeSeconds: 100},
		{Version: versiontest.Profile(), FailSafeExpiryLengthSeconds: 1200},
		{Version: versiontest.Profile(), MaxCumulativeFailsafeSeconds: 59},
	} {
		cfg.LocationCapability = gencommdef.RegulatoryLocationTypeIndoor
		cfg.FailSafeContext = core.NewTestFailSafe()
		cfg.BasicInformation = core.NewTestBasicInformation()
		if gc, err := core.NewGeneralCommissioning(cfg); !errors.Is(err, core.ErrFailSafeLimitsContradict) || gc != nil {
			t.Errorf("NewGeneralCommissioning(%d/%d) = %v, %v; want ErrFailSafeLimitsContradict",
				cfg.FailSafeExpiryLengthSeconds, cfg.MaxCumulativeFailsafeSeconds, gc, err)
		}
	}
	// Equal is accepted.
	newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), FailSafeExpiryLengthSeconds: 900, MaxCumulativeFailsafeSeconds: 900})
}

// ---- Read all initial attributes ----

func TestGencomm_ReadAllInitial(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                      versiontest.Profile(),
		LocationCapability:           gencommdef.RegulatoryLocationTypeIndoor,
		SupportsConcurrentConnection: true,
		FailSafeExpiryLengthSeconds:  600,
		MaxCumulativeFailsafeSeconds: 1200,
	})

	v, ok := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000) // Breadcrumb
	if !ok {
		t.Fatal("Breadcrumb: ok=false")
	}
	if v.(uint64) != 0 {
		t.Fatalf("Breadcrumb = %v, want 0", v)
	}

	// BasicCommissioningInfo.
	v, ok = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("BasicCommissioningInfo: ok=false")
	}
	_ = v.(gencommdef.BasicCommissioningInfo)

	// RegulatoryConfig == LocationCapability initially.
	v, ok = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("RegulatoryConfig: ok=false")
	}
	if v.(gencommdef.RegulatoryLocationTypeEnum) != gencommdef.RegulatoryLocationTypeIndoor {
		t.Fatalf("RegulatoryConfig = %v, want %v", v, gencommdef.RegulatoryLocationTypeIndoor)
	}

	// LocationCapability.
	v, ok = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("LocationCapability: ok=false")
	}
	if v.(gencommdef.RegulatoryLocationTypeEnum) != gencommdef.RegulatoryLocationTypeIndoor {
		t.Fatalf("LocationCapability = %v, want %v", v, gencommdef.RegulatoryLocationTypeIndoor)
	}

	// SupportsConcurrentConnection.
	v, ok = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if !ok {
		t.Fatal("SupportsConcurrentConnection: ok=false")
	}
	if !v.(bool) {
		t.Fatal("SupportsConcurrentConnection = false, want true")
	}

	// FeatureMap == 0.
	v, ok = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) != 0 {
		t.Fatalf("FeatureMap = %v, want 0", v)
	}
}

func TestGencomm_ReadUnknownAttr(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	v, ok := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xDEAD)
	if ok || v != nil {
		t.Fatalf("unknown attr: got (%v, %v), want (nil, false)", v, ok)
	}
}

// ---- Write Breadcrumb ----

func TestGencomm_WriteBreadcrumbValid(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	if _, err := gc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint64(42)); err != nil {
		t.Fatalf("MatterWrite Breadcrumb: %v", err)
	}
	v, ok := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("Breadcrumb: ok=false")
	}
	if v.(uint64) != 42 {
		t.Fatalf("Breadcrumb = %v, want 42", v)
	}
}

func TestGencomm_WriteBreadcrumbWrongType(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	// A written value of the wrong Go type answers INVALID_DATA_TYPE for
	// the path.
	_, err := gc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, "not-a-uint64")
	if specserver.StatusOf(err) != contract.StatusInvalidDataType {
		t.Fatalf("Breadcrumb of the wrong type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidDataType)
	}
}

func TestGencomm_WriteReadOnlyAttr(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	// RegulatoryConfig (0x0002) is read-only via MatterWrite.
	_, err := gc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002, uint8(1))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("write to read-only RegulatoryConfig: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

// ---- Invoke ArmFailSafe ----

func TestGencomm_ArmFailSafe_Disarm(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 0, Breadcrumb: 0})
	if err != nil {
		t.Fatalf("ArmFailSafe disarm: %v", err)
	}
	r := resp.(gencommdef.ArmFailSafeResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d, want OK", r.ErrorCode)
	}
	if gc.FailSafeArmed() {
		t.Fatal("FailSafeArmed = true after disarm, want false")
	}
}

func TestGencomm_ArmFailSafe_Arms(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 0})
	if err != nil {
		t.Fatalf("ArmFailSafe arm: %v", err)
	}
	r := resp.(gencommdef.ArmFailSafeResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d, want OK", r.ErrorCode)
	}
	if !gc.FailSafeArmed() {
		t.Fatal("FailSafeArmed = false after arm, want true")
	}
}

// TestGencomm_ArmFailSafe_AboveMax_ArmsToTheCumulativeLimit: an
// ExpiryLengthSeconds above FailSafeExpiryLengthSeconds arms, as matter.js arms or
// extends with the value as sent (GeneralCommissioningServer.ts:90-107 at
// 2fc8945be) and chip arms it as given (GeneralCommissioningCluster.cpp:439-441
// at 043d5633); the cumulative limit's own timer ends the window
// (FailsafeTimer.ts:33-35, FailSafeContext.cpp:112-119). The server used to
// answer ValueOutsideRange.
func TestGencomm_ArmFailSafe_AboveMax_ArmsToTheCumulativeLimit(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                      versiontest.Profile(),
		LocationCapability:           gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds:  900,
		MaxCumulativeFailsafeSeconds: 1000,
		Clock:                        clk,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 2000, Breadcrumb: 0})
	if err != nil {
		t.Fatalf("ArmFailSafe above max: unexpected error: %v", err)
	}
	if r := resp.(gencommdef.ArmFailSafeResponse); r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d, want OK", r.ErrorCode)
	}
	clk.Advance(999 * time.Second)
	if !gc.FailSafeArmed() {
		t.Fatal("the window ended before the cumulative limit")
	}
	clk.Advance(2 * time.Second)
	// Whether its rollback is through as well is the watcher's timing.
	if _, armed := gc.FailSafeFabric(); armed {
		t.Fatal("the window outlived the cumulative limit")
	}
}

func TestGencomm_ArmFailSafe_SetsBreadcrumb(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	_, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 77})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint64) != 77 {
		t.Fatalf("Breadcrumb = %v, want 77", v)
	}
}

func TestGencomm_ArmFailSafe_OnExpired_Hook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const fabricIndex = datatype.FabricIndex(3)
		called := make(chan uint8, 1)

		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 600,
			FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
				called <- uint8(idx)
			}),
		})

		// Pass fabricIndex via context so handleArmFailSafe captures it as
		// fail-safe's fabric and the expiry hook fires with the right fabric.
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex})
		resp, err := gc.MatterInvoke(ctx, 0x00,
			gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1, Breadcrumb: 0})
		if err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}
		if resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ErrorCode != OK")
		}

		if idx := awaitFailSafeExpiryHook(t, time.Second, called); datatype.FabricIndex(idx) != fabricIndex {
			t.Fatalf("hook called with fabricIndex=%d, want %d", idx, fabricIndex)
		}
	})
}

// TestGencomm_ArmFailSafe_DisarmFiresRevertHook verifies that an
// explicit disarm (ExpiryLengthSeconds=0) of an ARMED fail-safe runs
// the same revert path as the timeout: it fires OnFailSafeExpired so
// OperationalCredentials performs the AddNOC rollback. Without this a
// disarm before CommissioningComplete would leak a half-installed NOC.
// Mirrors chip GeneralCommissioningCluster.cpp:429-432
// (ForceFailSafeTimerExpiry) → FailSafeContext.cpp:66-76 cleanup.
func TestGencomm_ArmFailSafe_DisarmFiresRevertHook(t *testing.T) {
	t.Parallel()
	const fabricIndex = uint8(5)
	called := make(chan uint8, 1)

	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
		FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
			called <- uint8(idx)
		}),
	})

	// Arm with a long window so it cannot time out before we disarm.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabricIndex)})
	if _, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 600, Breadcrumb: 0}); err != nil {
		t.Fatalf("ArmFailSafe arm: %v", err)
	}

	// Explicit disarm must fire the revert hook with the armed fabric.
	resp, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 0, Breadcrumb: 0})
	if err != nil {
		t.Fatalf("ArmFailSafe disarm: %v", err)
	}
	if resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("disarm ErrorCode != OK")
	}
	if gc.FailSafeArmed() {
		t.Fatal("FailSafeArmed = true after disarm, want false")
	}
	select {
	case idx := <-called:
		if idx != fabricIndex {
			t.Fatalf("revert hook fabricIndex=%d, want %d", idx, fabricIndex)
		}
	default:
		t.Fatal("disarm did not fire OnFailSafeExpired revert hook")
	}
}

// TestGencomm_ArmFailSafe_DisarmUnarmedDoesNotFireHook verifies the
// revert hook does NOT fire on a disarm when no fail-safe was armed —
// there is no pending NOC to roll back.
func TestGencomm_ArmFailSafe_DisarmUnarmedDoesNotFireHook(t *testing.T) {
	t.Parallel()
	called := make(chan uint8, 1)
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
		FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
			called <- uint8(idx)
		}),
	})
	if _, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 0, Breadcrumb: 0}); err != nil {
		t.Fatalf("ArmFailSafe disarm: %v", err)
	}
	select {
	case <-called:
		t.Fatal("disarm of unarmed fail-safe fired the revert hook unexpectedly")
	default:
	}
}

// TestGencomm_SetOnFailSafeExpired_OverridesConstructorHook covers a
// fabric expiry hook set after construction (the tests' own setter,
// SetOnFailSafeExpiredForTest) over a role that was built with one: the
// later hook is the one that fires at expiry, the first one stays silent.
func TestGencomm_SetOnFailSafeExpired_OverridesConstructorHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const fabricIndex = uint8(5)
		original := make(chan uint8, 1)
		override := make(chan uint8, 1)

		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 600,
			FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
				original <- uint8(idx)
			}),
		})
		gc.SetOnFailSafeExpiredForTest(func(_ context.Context, idx datatype.FabricIndex) {
			override <- uint8(idx)
		})

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabricIndex)})
		if _, err := gc.MatterInvoke(ctx, 0x00,
			gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1}); err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}

		if got := awaitFailSafeExpiryHook(t, time.Second, override); got != fabricIndex {
			t.Fatalf("override hook fabricIndex=%d, want %d", got, fabricIndex)
		}
		select {
		case <-original:
			t.Fatal("original constructor hook fired; override should win")
		default:
		}
	})
}

// TestGencomm_SetOnFailSafeExpired_NilAtConstruction covers the
// case where the post-setter installs the hook BEFORE the arm. Even
// though the constructor was invoked with a nil OnFailSafeExpired, the
// setter must enable the watcher.
func TestGencomm_SetOnFailSafeExpired_NilAtConstruction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const fabricIndex = uint8(9)
		fired := make(chan uint8, 1)

		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 600,
		})
		gc.SetOnFailSafeExpiredForTest(func(_ context.Context, idx datatype.FabricIndex) {
			fired <- uint8(idx)
		})

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabricIndex)})
		if _, err := gc.MatterInvoke(ctx, 0x00,
			gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1}); err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}

		if got := awaitFailSafeExpiryHook(t, time.Second, fired); got != fabricIndex {
			t.Fatalf("hook fabricIndex=%d, want %d", got, fabricIndex)
		}
	})
}

func TestGencomm_ArmFailSafe_ReArm_ExtendsWindow(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	// First arm.
	_, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("first ArmFailSafe: %v", err)
	}
	if !gc.FailSafeArmed() {
		t.Fatal("not armed after first arm")
	}

	// Re-arm with a longer window.
	resp, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 120})
	if err != nil {
		t.Fatalf("re-arm ArmFailSafe: %v", err)
	}
	if resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("re-arm ErrorCode != OK")
	}
	if !gc.FailSafeArmed() {
		t.Fatal("not armed after re-arm")
	}
}

func TestGencomm_ArmFailSafe_FabricFromContext_HookArg(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const fabricIndex = uint8(7)
		called := make(chan uint8, 1)

		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 600,
			FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
				called <- uint8(idx)
			}),
		})

		// FabricIndex is conveyed through the context (as in production).
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabricIndex)})
		_, err := gc.MatterInvoke(ctx, 0x00,
			gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1})
		if err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}

		if got := awaitFailSafeExpiryHook(t, time.Second, called); got != fabricIndex {
			t.Fatalf("hook fabricIndex=%d, want %d", got, fabricIndex)
		}
	})
}

func TestGencomm_FailSafeArmed_ReturnsFalseAfterWindowExpired(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 600,
		})
		// Arm with a 1-second window.
		_, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00,
			gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1})
		if err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}
		if !gc.FailSafeArmed() {
			t.Fatal("FailSafeArmed = false immediately after arm")
		}
		// FailSafeFabric compares the clock itself, so no watcher is needed.
		// It reports armed while expiresAt.After(now) holds, so the deadline
		// itself is already expired. FailSafeArmed follows once the watcher's
		// rollback is through.
		time.Sleep(time.Second - time.Nanosecond)
		if !gc.FailSafeArmed() {
			t.Fatal("FailSafeArmed = false one nanosecond before the deadline")
		}
		time.Sleep(time.Nanosecond)
		if _, armed := gc.FailSafeFabric(); armed {
			t.Fatal("FailSafeFabric = armed at the deadline")
		}
		synctest.Wait()
		if gc.FailSafeArmed() {
			t.Fatal("FailSafeArmed = true after the rollback")
		}
	})
}

// TestGencomm_CommissioningComplete_AcceptsAfterSetCurrentFabricReArm
// pins a second administrator's commissioning: one controller arms the
// fail-safe on fabric 1, AddNOC installs fabric 2, and
// CommissioningComplete arrives on fabric 2. A successful AddNOC makes
// the new fabric the one of the armed fail-safe (Core §11.18.6.8);
// OperationalCredentials does that through
// FailSafeControl.SetCurrentFabric, and this test verifies the contract
// at the cluster boundary.
func TestGencomm_CommissioningComplete_AcceptsAfterSetCurrentFabricReArm(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})

	// Step 1: ArmFailSafe over Hub#1's CASE session (fabric 1).
	hub1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(1)})
	if _, err := gc.MatterInvoke(hub1, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 0}); err != nil {
		t.Fatalf("ArmFailSafe(hub1): %v", err)
	}

	// Step 2: what AddNOC does once it installed fabric index 2
	// (OperationalCredentials → FailSafeControl.SetCurrentFabric).
	gc.Ctl().SetCurrentFabric(2)

	// Step 3: Hub#2 (system commissioner) opens its own CASE session
	// on fabric 2 and calls CommissioningComplete. Bridge must accept.
	hub2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(2)})
	resp, err := gc.MatterInvoke(hub2, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete(hub2): %v", err)
	}
	completion, ok := resp.(gencommdef.CommissioningCompleteResponse)
	if !ok {
		t.Fatalf("response: got %T, want CommissioningCompleteResponse", resp)
	}
	if completion.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d (%q), want OK — the fail-safe "+
			"is the new fabric's after AddNOC",
			completion.ErrorCode, completion.DebugText)
	}
}

// TestGencomm_CommissioningComplete_RoleThatRunsNoCompletion: a fail-safe
// role whose commit returns without running the completion fails the
// command; it answered success with no response and the fail-safe armed.
func TestGencomm_CommissioningComplete_RoleThatRunsNoCompletion(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	gc.SetFailSafeCommitForTest(func(context.Context, func(func(context.Context) error)) {})
	admin := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if _, err := gc.MatterInvoke(admin, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if resp, err := gc.MatterInvoke(admin, gencommdef.CmdCommissioningComplete, nil); statusOf(err) != contract.StatusFailure || resp != nil {
		t.Fatalf("CommissioningComplete = %v, %v; want no response and FAILURE", resp, err)
	}
	if fabric, armed := gc.FailSafeFabric(); !armed || fabric != 1 {
		t.Errorf("fail-safe after the refusal: armed %t for fabric %d, want armed for 1", armed, fabric)
	}
}

// TestGencomm_CommissioningComplete_RejectsWithoutReArm proves the
// negative: without the SetCurrentFabric re-arm, a CommissioningComplete
// from a different fabric must still be rejected with
// InvalidAuthentication — the spec-conformance side of the same flow.
func TestGencomm_CommissioningComplete_RejectsWithoutReArm(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})

	hub1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(1)})
	if _, err := gc.MatterInvoke(hub1, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 0}); err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}

	// No SetCurrentFabric(2) — the state in which AddNOC did not hand
	// the fail-safe to the new fabric.
	hub2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(2)})
	resp, err := gc.MatterInvoke(hub2, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	completion, ok := resp.(gencommdef.CommissioningCompleteResponse)
	if !ok {
		t.Fatalf("response: got %T, want CommissioningCompleteResponse", resp)
	}
	if completion.ErrorCode != gencommdef.CommissioningErrorInvalidAuthentication {
		t.Fatalf("ErrorCode = %d, want InvalidAuthentication", completion.ErrorCode)
	}
}

// ---- Invoke SetRegulatoryConfig ----

func TestGencomm_SetRegulatoryConfig_ValidIndoor(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02,
		gencommdef.SetRegulatoryConfigRequest{
			NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeIndoor,
			CountryCode:         "DE",
			Breadcrumb:          1,
		})
	if err != nil {
		t.Fatalf("SetRegulatoryConfig: %v", err)
	}
	r := resp.(gencommdef.SetRegulatoryConfigResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d, want OK", r.ErrorCode)
	}
	v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if v.(gencommdef.RegulatoryLocationTypeEnum) != gencommdef.RegulatoryLocationTypeIndoor {
		t.Fatalf("RegulatoryConfig = %v, want Indoor", v)
	}
}

// The definition's constraint "2" refuses an empty code on the wire; the
// server called directly refuses it as any other length.
func TestGencomm_SetRegulatoryConfig_EmptyCountryCodeRefused(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02,
		gencommdef.SetRegulatoryConfigRequest{
			NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeIndoor,
			CountryCode:         "",
		})
	if err != nil {
		t.Fatalf("SetRegulatoryConfig empty CC: %v", err)
	}
	if resp.(gencommdef.SetRegulatoryConfigResponse).ErrorCode != gencommdef.CommissioningErrorValueOutsideRange {
		t.Fatalf("ErrorCode != ValueOutsideRange for empty CountryCode")
	}
}

func TestGencomm_SetRegulatoryConfig_ThreeCharCountryCode_ValueOutsideRange(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02,
		gencommdef.SetRegulatoryConfigRequest{
			NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeIndoor,
			CountryCode:         "DEU",
		})
	if err != nil {
		t.Fatalf("SetRegulatoryConfig 3-char CC: unexpected error: %v", err)
	}
	if resp.(gencommdef.SetRegulatoryConfigResponse).ErrorCode != gencommdef.CommissioningErrorValueOutsideRange {
		t.Fatalf("ErrorCode != ValueOutsideRange for 3-char CountryCode")
	}
}

func TestGencomm_SetRegulatoryConfig_ValueAboveMax_OutsideRange(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02,
		gencommdef.SetRegulatoryConfigRequest{
			NewRegulatoryConfig: 3, // > RegulatoryIndoorOutdoor (2)
			CountryCode:         "DE",
		})
	if err != nil {
		t.Fatalf("SetRegulatoryConfig invalid value: unexpected error: %v", err)
	}
	if resp.(gencommdef.SetRegulatoryConfigResponse).ErrorCode != gencommdef.CommissioningErrorValueOutsideRange {
		t.Fatalf("ErrorCode != ValueOutsideRange for value > 2")
	}
}

// ---- Invoke CommissioningComplete ----

func TestGencomm_CommissioningComplete_NoFailSafe(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	// fabric=1 simulates a CASE session; the PASE-reject (fabric=0) fires
	// first otherwise, masking the NoFailSafe check we want to exercise.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	resp, err := gc.MatterInvoke(ctx, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete (no fail-safe): %v", err)
	}
	r := resp.(gencommdef.CommissioningCompleteResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorNoFailSafe {
		t.Fatalf("ErrorCode = %d, want NoFailSafe", r.ErrorCode)
	}
}

func TestGencomm_CommissioningComplete_AfterArmFailSafe(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	// fabric=1 simulates a CASE session throughout commissioning.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})

	// Arm first.
	_, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}

	resp, err := gc.MatterInvoke(ctx, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	r := resp.(gencommdef.CommissioningCompleteResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode = %d, want OK", r.ErrorCode)
	}
	if gc.FailSafeArmed() {
		t.Fatal("FailSafeArmed = true after CommissioningComplete")
	}
}

func TestGencomm_CommissioningComplete_PASESession_Rejected(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	// Arm under fabric=1 (CASE) to get a valid fail-safe window.
	armCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	_, err := gc.MatterInvoke(armCtx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}

	// CommissioningComplete over a PASE session (fabric=0) must be rejected.
	paseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
	resp, err := gc.MatterInvoke(paseCtx, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete (PASE): %v", err)
	}
	r := resp.(gencommdef.CommissioningCompleteResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorInvalidAuthentication {
		t.Fatalf("ErrorCode = %d, want InvalidAuthentication", r.ErrorCode)
	}
	// FailSafe must still be armed — PASE rejection must not clear it.
	if !gc.FailSafeArmed() {
		t.Fatal("FailSafeArmed = false after PASE-rejected CommissioningComplete")
	}
}

func TestGencomm_CommissioningComplete_FabricMismatch_Rejected(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	// Arm under fabric=3.
	armCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3})
	_, err := gc.MatterInvoke(armCtx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}

	// CommissioningComplete from a different fabric (5) must be rejected.
	mismatchCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 5})
	resp, err := gc.MatterInvoke(mismatchCtx, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete (fabric mismatch): %v", err)
	}
	r := resp.(gencommdef.CommissioningCompleteResponse)
	if r.ErrorCode != gencommdef.CommissioningErrorInvalidAuthentication {
		t.Fatalf("ErrorCode = %d, want InvalidAuthentication", r.ErrorCode)
	}
}

func TestGencomm_CommissioningComplete_BreadcrumbReset(t *testing.T) {
	// Holds matter.js GeneralCommissioningServer.ts:258
	// `this.state.breadcrumb = BigInt(0)` on success.
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})

	// Arm with a non-zero Breadcrumb.
	_, err := gc.MatterInvoke(ctx, 0x00,
		gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 42})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint64) != 42 {
		t.Fatalf("Breadcrumb after ArmFailSafe = %v, want 42", v)
	}

	// CommissioningComplete must reset Breadcrumb to 0.
	resp, err := gc.MatterInvoke(ctx, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	if resp.(gencommdef.CommissioningCompleteResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ErrorCode != OK")
	}
	v, _ = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint64) != 0 {
		t.Fatalf("Breadcrumb after CommissioningComplete = %v, want 0", v)
	}
}

// ---- Invoke unknown command ----

func TestGencomm_Invoke_UnknownCmd(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	_, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFF, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Fatalf("unknown command: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

// ---- the description's Reportable ----

func TestGencomm_Reportable(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	attrs := gc.MatterDescribe().Reportable
	for _, want := range []uint32{0x0000, 0x0002} {
		if !slices.Contains(attrs, datatype.AttributeID(want)) {
			t.Errorf("description Reportable missing attr 0x%04X", want)
		}
	}
}

// ---- Concurrent safety ----

func TestGencomm_Concurrent_Race(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				_, _ = gc.MatterInvoke(ctx, 0x00,
					gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
			case 1:
				_, _ = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
				_, _ = gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
			case 2:
				_, _ = gc.MatterWrite(ctx, 0x0000, uint64(99))
			}
		}(i)
	}
	wg.Wait()
}

// TestArmOnPaseSession_ArmsWhenNotAlreadyArmed verifies that
// ArmOnPaseSession arms the fail-safe when no prior arm exists.
func TestArmOnPaseSession_ArmsWhenNotAlreadyArmed(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	if gc.FailSafeArmed() {
		t.Fatal("precondition: FailSafe should not be armed")
	}
	_ = gc.Ctl().ArmOnPaseSession(context.Background(), 0)
	if !gc.FailSafeArmed() {
		t.Fatal("FailSafe should be armed after ArmOnPaseSession")
	}
}

// TestArmOnPaseSession_ReArmsTheWindowOfNoFabric: ArmOnPaseSession re-arms a
// fail-safe that ArmFailSafeFor armed for no fabric to 60 s from now.
func TestArmOnPaseSession_ReArmsTheWindowOfNoFabric(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                      versiontest.Profile(),
		LocationCapability:           gencommdef.RegulatoryLocationTypeIndoorOutdoor,
		FailSafeExpiryLengthSeconds:  900,
		MaxCumulativeFailsafeSeconds: 900,
		Clock:                        clk,
	})
	ctx := context.Background()
	if err := gc.Ctl().ArmFailSafeFor(ctx, 900, 0); err != nil {
		t.Fatalf("ArmFailSafeFor: %v", err)
	}
	if err := gc.Ctl().ArmOnPaseSession(ctx, 0); err != nil {
		t.Fatalf("ArmOnPaseSession: %v", err)
	}
	clk.StepWall(59 * time.Second)
	if _, armed := gc.FailSafeFabric(); !armed {
		t.Fatal("not armed 59 s after ArmOnPaseSession")
	}
	clk.StepWall(time.Second)
	if _, armed := gc.FailSafeFabric(); armed {
		t.Fatal("still armed 60 s after ArmOnPaseSession")
	}
}

// TestArmOnPaseSession_KeepsTheBreadcrumb: a new PASE session arms the
// fail-safe with the current Breadcrumb, fresh or not, as matter.js does
// (GeneralCommissioningServer.ts:66 `breadcrumb: this.state.breadcrumb`,
// written back at :118-120, at 2fc8945be) — a value written while the
// fail-safe was disarmed stays, and nothing moved that a subscriber would
// miss.
func TestArmOnPaseSession_KeepsTheBreadcrumb(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	defer func() { _ = gc.Close(ctx) }()
	if _, err := gc.MatterWrite(ctx, 0x0000, uint64(5)); err != nil {
		t.Fatal(err)
	}
	_ = gc.Ctl().ArmOnPaseSession(ctx, 0)
	if !gc.FailSafeArmed() {
		t.Fatal("the fresh auto-arm armed nothing")
	}
	if v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint64(5) {
		t.Fatalf("Breadcrumb after a new PASE session's fresh auto-arm = %v, want the written 5", v)
	}
}

func TestGenComm_MatterDataVersion(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	_ = gc.MatterDataVersion() // must not panic
}

func TestGenComm_MatterAttributes(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	list := gc.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	// Breadcrumb (0x0000) and BasicCommissioningInfo (0x0001) are mandatory.
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}

func TestGenComm_MatterAcceptedCommands(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	list := gc.MatterDescribe().AcceptedCommands
	if len(list) == 0 {
		t.Fatal("description AcceptedCommands is empty")
	}
}

func TestGenComm_MatterGeneratedCommands(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	list := gc.MatterDescribe().GeneratedCommands
	if len(list) == 0 {
		t.Fatal("description GeneratedCommands is empty")
	}
}

func TestGenComm_ArmFailSafeForArmsThenExpires(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	// ArmFailSafeFor with a short window (must not block).
	err := gc.Ctl().ArmFailSafeFor(context.Background(), 60, 1)
	if err != nil {
		t.Fatalf("ArmFailSafeFor: %v", err)
	}
}

// TestFailSafeExpiryFromInsideItsRollback: a rollback that asks for the end
// of the fail-safe it rolls back — a role that revokes its window there —
// finds nothing to end and runs once. Entered again it would not stop.
func TestFailSafeExpiryFromInsideItsRollback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), FailSafeExpiryLengthSeconds: 600})
		gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, _ datatype.FabricIndex) {
			// Bounded, so a loop fails the test instead of hanging it.
			if runs.Add(1) < 8 {
				gc.Ctl().ExpireFailSafe(ctx)
				gc.Ctl().ExpireFailSafeArmedOverPASE(ctx)
			}
		})
		if err := gc.Ctl().ArmFailSafeFor(context.Background(), 1, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := runs.Load(); n != 1 {
			t.Fatalf("the rollback ran %d times, want once", n)
		}
	})
}

// TestArmFailSafe_ReArmExtendsWithoutResettingState pins matter.js
// GeneralCommissioningServer #armFailSafe: arming from the disarmed state
// starts a new fail-safe context (the role's starting hook resets the
// pending credentials), a re-arm while armed only extends it — a trusted root
// added under the fail-safe survives it (TC-CGEN-2.2 step 34).
func TestArmFailSafe_ReArmExtendsWithoutResettingState(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	fresh := 0
	gc.SetOnFailSafeStartingForTest(func(context.Context) []datatype.FabricIndex { fresh++; return nil })
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	arm := func(seconds uint16) {
		t.Helper()
		resp, err := gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
		if err != nil {
			t.Fatal(err)
		}
		if r := resp.(gencommdef.ArmFailSafeResponse); r.ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(%d): %v", seconds, r.ErrorCode)
		}
	}
	arm(60)
	arm(120)
	if fresh != 1 {
		t.Fatalf("armed hook ran %d times for an arm and a re-arm, want 1", fresh)
	}
	arm(0)
	arm(60)
	if fresh != 2 {
		t.Fatalf("armed hook ran %d times after a disarm and a new arm, want 2", fresh)
	}
	// The internal arms follow the same rule: the PASE auto-arm on a
	// disarmed fail-safe starts a new context, on an armed one nothing.
	arm(0)
	_ = gc.Ctl().ArmOnPaseSession(ctx, 0)
	if fresh != 3 {
		t.Fatalf("armed hook ran %d times after the PASE auto-arm, want 3", fresh)
	}
	_ = gc.Ctl().ArmFailSafeFor(ctx, 120, 0)
	if fresh != 3 {
		t.Fatalf("an internal re-arm reset the context (%d hook runs)", fresh)
	}
}

// TestExpireFailSafe pins the revoke-time expiry: an armed fail-safe is
// disarmed and its expiry cleanup runs once, for the arming fabric; an
// unarmed one is left alone; a hook that expires again finds nothing.
func TestExpireFailSafe(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	var expired []uint8
	gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, fabric datatype.FabricIndex) {
		expired = append(expired, uint8(fabric))
		gc.Ctl().ExpireFailSafe(ctx)
	})
	ctx := context.Background()
	gc.Ctl().ExpireFailSafe(ctx)
	if len(expired) != 0 {
		t.Fatal("an unarmed fail-safe ran its expiry")
	}
	if _, err := gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	gc.Ctl().ExpireFailSafe(ctx)
	if len(expired) != 1 || expired[0] != 2 || gc.FailSafeArmed() {
		t.Fatalf("expiry ran for %v, armed=%v; want once for fabric 2 and disarmed", expired, gc.FailSafeArmed())
	}
}

// TestSetRegulatoryConfig_HonoursLocationCapability pins matter.js
// setRegulatoryConfig: an Indoor-only or Outdoor-only node accepts only
// that configuration (ValueOutsideRange otherwise); IndoorOutdoor accepts
// all three (TC-CGEN-2.4 step 19).
func TestSetRegulatoryConfig_HonoursLocationCapability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		capability gencommdef.RegulatoryLocationTypeEnum
		ok         []gencommdef.RegulatoryLocationTypeEnum
		refused    []gencommdef.RegulatoryLocationTypeEnum
	}{
		{gencommdef.RegulatoryLocationTypeIndoor, []gencommdef.RegulatoryLocationTypeEnum{gencommdef.RegulatoryLocationTypeIndoor}, []gencommdef.RegulatoryLocationTypeEnum{gencommdef.RegulatoryLocationTypeOutdoor, gencommdef.RegulatoryLocationTypeIndoorOutdoor}},
		{gencommdef.RegulatoryLocationTypeOutdoor, []gencommdef.RegulatoryLocationTypeEnum{gencommdef.RegulatoryLocationTypeOutdoor}, []gencommdef.RegulatoryLocationTypeEnum{gencommdef.RegulatoryLocationTypeIndoor, gencommdef.RegulatoryLocationTypeIndoorOutdoor}},
		{gencommdef.RegulatoryLocationTypeIndoorOutdoor, []gencommdef.RegulatoryLocationTypeEnum{gencommdef.RegulatoryLocationTypeIndoor, gencommdef.RegulatoryLocationTypeOutdoor, gencommdef.RegulatoryLocationTypeIndoorOutdoor}, nil},
	} {
		gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), LocationCapability: tc.capability})
		set := func(v gencommdef.RegulatoryLocationTypeEnum) gencommdef.CommissioningErrorEnum {
			resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02, gencommdef.SetRegulatoryConfigRequest{NewRegulatoryConfig: v, CountryCode: "XX"})
			if err != nil {
				t.Fatal(err)
			}
			return resp.(gencommdef.SetRegulatoryConfigResponse).ErrorCode
		}
		for _, v := range tc.ok {
			if got := set(v); got != gencommdef.CommissioningErrorOk {
				t.Errorf("capability %d, config %d: %d, want OK", tc.capability, v, got)
			}
		}
		for _, v := range tc.refused {
			if got := set(v); got != gencommdef.CommissioningErrorValueOutsideRange {
				t.Errorf("capability %d, config %d: %d, want ValueOutsideRange", tc.capability, v, got)
			}
		}
	}
}

// TestGencomm_ArmFailSafe_HookRunsUnlocked: the role's starting hook runs
// without the cluster lock, before the arm is recorded — a hook that reads
// the cluster (FailSafeArmed takes the lock) returns instead of
// deadlocking, and sees the fail-safe not yet armed.
func TestGencomm_ArmFailSafe_HookRunsUnlocked(t *testing.T) {
	t.Parallel()
	done := make(chan bool, 1)
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
	})
	gc.SetOnFailSafeStartingForTest(func(context.Context) []datatype.FabricIndex { done <- gc.FailSafeArmed(); return nil })
	result := make(chan error, 1)
	go func() {
		_, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		result <- err
	}()
	select {
	case armed := <-done:
		if armed {
			t.Error("the starting hook saw the fail-safe armed before the arm was recorded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the armed hook deadlocked on the cluster lock")
	}
	if err := <-result; err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
}

// TestGencomm_ArmFailSafeZeroLeavesTheBreadcrumb: ArmFailSafe with
// ExpiryLengthSeconds 0 never takes the request's Breadcrumb — an armed
// fail-safe expires and the expiry resets it to 0, a fail-safe not armed is
// left without side effect (matter.js GeneralCommissioningServer.ts:92-104,
// ServerNodeFailsafeContext.ts:84-91; chip GeneralCommissioningCluster.cpp:429-435).
func TestGencomm_ArmFailSafeZeroLeavesTheBreadcrumb(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	breadcrumb := func() uint64 {
		v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
		return v.(uint64)
	}
	arm := func(seconds uint16, crumb uint64) {
		t.Helper()
		resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds, Breadcrumb: crumb})
		if err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(%d, %d) = %+v, %v", seconds, crumb, resp, err)
		}
	}

	arm(0, 7)
	if got := breadcrumb(); got != 0 {
		t.Errorf("not armed, ArmFailSafe(0, 7): Breadcrumb %d, want 0 (no side effect)", got)
	}
	arm(60, 1)
	if got := breadcrumb(); got != 1 {
		t.Fatalf("ArmFailSafe(60, 1): Breadcrumb %d, want 1", got)
	}
	arm(0, 5)
	if got := breadcrumb(); got != 0 {
		t.Errorf("armed, ArmFailSafe(0, 5): Breadcrumb %d, want 0 (reset by the expiry)", got)
	}
	if gc.FailSafeArmed() {
		t.Error("the fail-safe is still armed")
	}
}

// TestGeneralCommissioningReportsAWrittenBreadcrumb: a Breadcrumb another
// server writes (the Wi-Fi NetworkCommissioning commands, chip
// UpdateBreadcrumb) reaches the subscription engine through
// OnAttributeChange; an unchanged value reports nothing (TC-CNET-4.4,
// 4.9).
func TestGeneralCommissioningReportsAWrittenBreadcrumb(t *testing.T) {
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	var got [][]datatype.AttributeID
	unsub := gc.OnAttributeChange(func(_ context.Context, c contract.Change) { got = append(got, c.Attributes) })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, v := range []uint64{6, 6, 0} {
		if _, err := gc.MatterWrite(ctx, 0x0000, v); err != nil {
			t.Fatal(err)
		}
	}
	unsub()
	if _, err := gc.MatterWrite(ctx, 0x0000, uint64(9)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Equal(got[0], []datatype.AttributeID{0x0000}) || !slices.Equal(got[1], []datatype.AttributeID{0x0000}) {
		t.Fatalf("reported %v, want Breadcrumb twice (6, then 0)", got)
	}
}

// TestGeneralCommissioningReportsTheBreadcrumbResetOnExpiry: the fail-safe
// timer's expiry resets Breadcrumb to 0 and reports it — chip's
// kFailSafeTimerExpired branch calls SetBreadCrumb(0)
// (GeneralCommissioningCluster.cpp:145-146 at 043d5633), which notifies
// when the value moved (:377-381). A Breadcrumb already 0 at expiry
// reports nothing. No command of this cluster runs at expiry, so the
// bridge's invoke comparison cannot report it; the notifier must.
func TestGeneralCommissioningReportsTheBreadcrumbResetOnExpiry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		breadcrumb uint64
		want       int
	}{{"non-zero", 7, 1}, {"zero", 0, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fired := make(chan uint8, 1)
				gc := newGencomm(t, core.GeneralCommissioningConfig{
					Version:                     versiontest.Profile(),
					LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
					FailSafeExpiryLengthSeconds: 600,
					FailSafeContext:             core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) { fired <- uint8(idx) }),
				})
				var mu sync.Mutex
				var got [][]datatype.AttributeID
				unsub := gc.OnAttributeChange(func(_ context.Context, c contract.Change) {
					mu.Lock()
					defer mu.Unlock()
					got = append(got, c.Attributes)
				})
				defer unsub()
				ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
				if _, err := gc.MatterInvoke(ctx, 0x00,
					gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1, Breadcrumb: tc.breadcrumb}); err != nil {
					t.Fatalf("ArmFailSafe: %v", err)
				}
				awaitFailSafeExpiryHook(t, time.Second, fired)
				if v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint64(0) {
					t.Fatalf("Breadcrumb after expiry = %v, want 0", v)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(got) != tc.want || (tc.want == 1 && !slices.Equal(got[0], []datatype.AttributeID{0x0000})) {
					t.Fatalf("reported %v, want %d Breadcrumb report(s)", got, tc.want)
				}
			})
		})
	}
}

// TestGeneralCommissioningBumpsDataVersionWithTheBreadcrumb: a Breadcrumb
// that changes — written, or reset by the fail-safe timer's expiry —
// advances the cluster's DataVersion, so a DataVersionFilter of the
// version a controller holds does not hide it. Mirrors matter.js
// Datasource.ts:1672-1673 at 2fc8945be (`if (changes) {
// this.#internals.advanceVersion();`) and chip
// DefaultServerCluster.cpp:100-102 at 043d5633 (NotifyAttributeChanged →
// IncreaseDataVersion). An unchanged write
// keeps the version.
func TestGeneralCommissioningBumpsDataVersionWithTheBreadcrumb(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		v0 := gc.MatterDataVersion()
		if _, err := gc.MatterWrite(ctx, 0x0000, uint64(6)); err != nil {
			t.Fatal(err)
		}
		v1 := gc.MatterDataVersion()
		if v1 == v0 {
			t.Fatalf("DataVersion %d unchanged after the Breadcrumb moved 0 -> 6", v1)
		}
		if _, err := gc.MatterWrite(ctx, 0x0000, uint64(6)); err != nil {
			t.Fatal(err)
		}
		if v2 := gc.MatterDataVersion(); v2 != v1 {
			t.Fatalf("DataVersion %d -> %d on an unchanged Breadcrumb write", v1, v2)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fired := make(chan uint8, 1)
			gc := newGencomm(t, core.GeneralCommissioningConfig{
				Version:                     versiontest.Profile(),
				LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
				FailSafeExpiryLengthSeconds: 600,
				FailSafeContext:             core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) { fired <- uint8(idx) }),
			})
			ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
			if _, err := gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1, Breadcrumb: 7}); err != nil {
				t.Fatalf("ArmFailSafe: %v", err)
			}
			armed := gc.MatterDataVersion()
			awaitFailSafeExpiryHook(t, time.Second, fired)
			if v := gc.MatterDataVersion(); v == armed {
				t.Fatalf("DataVersion %d unchanged after the expiry reset the Breadcrumb 7 -> 0", v)
			}
		})
	})
}

// TestGeneralCommissioningExpiresWithoutHooks: a fail-safe armed on a
// server with no expiry hook wired still ends at its deadline — the
// Breadcrumb is reset and reported, another fabric may arm, and
// CommissioningComplete answers NoFailSafe — instead of the command paths
// seeing it armed for good.
func TestGeneralCommissioningExpiresWithoutHooks(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 600,
		Clock:                       clk,
	})
	reset := make(chan struct{}, 1)
	defer gc.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, 0x0000) {
			reset <- struct{}{}
		}
	})()
	fab1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if _, err := gc.MatterInvoke(fab1, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 1, Breadcrumb: 7}); err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	for range 1000 {
		if clk.Pending() >= 1 {
			break
		}
		clk.Yield()
	}
	if clk.Pending() < 1 {
		t.Fatal("no expiry watcher runs for a fail-safe armed without hooks")
	}
	clk.Advance(2 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // a bound on a missing reset, not a wait for time
	defer cancel()
	select {
	case <-reset:
	case <-ctx.Done():
		t.Fatal("the expiry did not reset the Breadcrumb")
	}
	if v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint64(0) {
		t.Fatalf("Breadcrumb after expiry = %v, want 0", v)
	}
	resp, err := gc.MatterInvoke(fab1, 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	if code := resp.(gencommdef.CommissioningCompleteResponse).ErrorCode; code != gencommdef.CommissioningErrorNoFailSafe {
		t.Fatalf("CommissioningComplete after expiry ErrorCode = %d, want NoFailSafe", code)
	}
	fab2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})
	resp, err = gc.MatterInvoke(fab2, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("ArmFailSafe(fabric 2): %v", err)
	}
	if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe from another fabric after expiry ErrorCode = %d, want OK", code)
	}
}
