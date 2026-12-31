// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

// A port of three of the five cases of matter.js
// packages/protocol/test/common/FailsafeTimerTest.ts at 2fc8945be: the
// fail-safe's expiry on a re-arm with 0, on the cumulative limit and its
// absence after completion. "Expiry callback is called when failsafe
// expires" (FailsafeTimerTest.ts:17-24) and "Expiry callback is called
// when failsafe expires after being rearmed (extended)"
// (FailsafeTimerTest.ts:26-42) are not ported here.
//
// matter.js tests the FailsafeTimer class; the Go fail-safe lives in the
// General Commissioning server, so the cases drive it through ArmFailSafe
// and CommissioningComplete and observe the fail-safe role's expiry hook.
// The fixture runs with a cumulative limit of 900 s, the server's default,
// so the matter.js millisecond vector is scaled where its limit is lower.

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// failsafeTimerFixture is a General Commissioning server on a fake clock
// whose expiry hook reports on a channel.
type failsafeTimerFixture struct {
	clk     *clocktest.Fake
	gc      *core.GeneralCommissioning
	expired chan uint8
}

func newFailsafeTimerFixture(t *testing.T, maxSeconds, cumulativeSeconds uint16) *failsafeTimerFixture {
	t.Helper()
	f := &failsafeTimerFixture{
		clk:     clocktest.New(time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)),
		expired: make(chan uint8, 4),
	}
	f.gc = newGencomm(t, core.GeneralCommissioningConfig{
		Version:                      versiontest.Profile(),
		LocationCapability:           gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds:  maxSeconds,
		MaxCumulativeFailsafeSeconds: cumulativeSeconds,
		Clock:                        f.clk,
		FailSafeContext:              core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) { f.expired <- uint8(idx) }),
	})
	return f
}

// arm sends ArmFailSafe on ctx and waits until the expiry watcher it
// starts has armed its timer, so a following Advance reaches it.
func (f *failsafeTimerFixture) arm(ctx context.Context, t *testing.T, seconds uint16, watchers int) {
	t.Helper()
	resp, err := f.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
	if err != nil {
		t.Fatalf("ArmFailSafe(%d): %v", seconds, err)
	}
	if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe(%d) ErrorCode = %d, want OK", seconds, code)
	}
	for range 1000 {
		if f.clk.Pending() >= watchers {
			return
		}
		f.clk.Yield()
	}
	t.Fatalf("expiry watcher not armed: %d pending, want %d", f.clk.Pending(), watchers)
}

func (f *failsafeTimerFixture) wantNotExpired(t *testing.T) {
	t.Helper()
	f.clk.Yield()
	select {
	case <-f.expired:
		t.Fatal("expiry callback called")
	default:
	}
}

func (f *failsafeTimerFixture) wantExpired(t *testing.T) {
	t.Helper()
	select {
	case <-f.expired:
	case <-time.After(5 * time.Second): // a bound on a missing callback, not a wait for time
		t.Fatal("expiry callback not called")
	}
}

func TestFailsafeTimerVerifyExpiryHandling(t *testing.T) {
	t.Parallel()

	t.Run("Expiry callback is called directly when failsafe expires after being rearmed (with 0)", func(t *testing.T) {
		t.Parallel()
		// The case "Expiry callback is called directly when failsafe expires
		// after being rearmed (with 0)" (FailsafeTimerTest.ts:44-54): armed for 3 s, re-armed with 0 after 1.5 s.
		f := newFailsafeTimerFixture(t, 900, 900)
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
		f.arm(ctx, t, 3, 1)
		f.clk.Advance(1500 * time.Millisecond)
		f.wantNotExpired(t)
		resp, err := f.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 0})
		if err != nil {
			t.Fatalf("ArmFailSafe(0): %v", err)
		}
		if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(0) ErrorCode = %d, want OK", code)
		}
		// Directly: the callback ran before the invoke returned.
		select {
		case <-f.expired:
		default:
			t.Fatal("expiry callback not called by the re-arm with 0")
		}
	})

	t.Run("Expiry callback is called when max cumulative failsafe expires", func(t *testing.T) {
		t.Parallel()
		// "Expiry callback is called when max cumulative failsafe expires"
		// (FailsafeTimerTest.ts:56-68; 3 s window, 2 s cumulative; re-arm for
		// 1 s at 1.5 s; expired 0.5 s later) scaled by 450 so the cumulative
		// limit is the fixture's 900 s: the re-arm at 675 s for 450 s
		// would run to 1125 s, the cumulative limit expires it at 900 s. The
		// first window is armed for 900 s: the cumulative limit would end
		// the scaled 1350 s there as well.
		f := newFailsafeTimerFixture(t, 900, 900)
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
		f.arm(ctx, t, 900, 1)
		f.clk.Advance(675 * time.Second)
		f.wantNotExpired(t)
		f.arm(ctx, t, 450, 1) // the re-arm replaces the watcher, it does not add one
		f.wantNotExpired(t)
		f.clk.Advance(225*time.Second - time.Nanosecond)
		f.wantNotExpired(t)
		f.clk.Advance(time.Nanosecond)
		f.wantExpired(t)
	})

	t.Run("Expiry callback is not called when failsafe was completed", func(t *testing.T) {
		t.Parallel()
		// "Expiry callback is not called when failsafe was completed"
		// (FailsafeTimerTest.ts:70-82): completed 1.5 s into a 3 s window; the
		// expiry 1.5 s later does not call back. Completion is
		// CommissioningComplete over the CASE session of the arming fabric.
		f := newFailsafeTimerFixture(t, 900, 900)
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
		f.arm(ctx, t, 3, 1)
		f.clk.Advance(1500 * time.Millisecond)
		f.wantNotExpired(t)
		resp, err := f.gc.MatterInvoke(ctx, 0x04, nil)
		if err != nil {
			t.Fatalf("CommissioningComplete: %v", err)
		}
		if code := resp.(gencommdef.CommissioningCompleteResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
			t.Fatalf("CommissioningComplete ErrorCode = %d, want OK", code)
		}
		f.wantNotExpired(t)
		f.clk.Advance(1500 * time.Millisecond)
		f.wantNotExpired(t)
	})
}

// TestFailsafeTimerContainsAPanicOfTheRole: the expiry runs on a goroutine
// of the server's own; a role whose rollback panics there ends that
// rollback, not the process, and the fail-safe arms again.
func TestFailsafeTimerContainsAPanicOfTheRole(t *testing.T) {
	t.Parallel()
	f := &failsafeTimerFixture{clk: clocktest.New(time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)), expired: make(chan uint8, 4)}
	first := true
	f.gc = newGencomm(t, core.GeneralCommissioningConfig{
		Version: versiontest.Profile(), LocationCapability: gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900, Clock: f.clk,
		FailSafeContext: core.ExpiringFailSafe(func(_ context.Context, idx datatype.FabricIndex) {
			defer func() { f.expired <- uint8(idx) }()
			if first {
				first = false
				panic("role")
			}
		}),
	})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	for range 2 {
		f.arm(ctx, t, 10, 1)
		f.clk.Advance(11 * time.Second)
		f.wantExpired(t)
	}
}
