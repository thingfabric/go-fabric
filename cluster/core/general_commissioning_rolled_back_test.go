// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestGencomm_FailSafeRolledBackHook pins the session owner's hook
// (the session closer, contract.CommissioningSessions'
// CloseFailSafeSessions, the bridge's; here one
// that names no session): it runs wherever the fail-safe
// expires without a CommissioningComplete — the timer, ArmFailSafe with
// expiry 0, ExpireFailSafe — after the host's hook and without one, and not
// when nothing was armed. matter.js runs
// the PASE close inside the same rollback
// (packages/protocol/src/common/FailsafeContext.ts:275-283 at 2fc8945be).
//
// Each case runs in a synctest bubble. The timer's hooks run on the
// watcher's goroutine, and what the case asserts — both hooks, in order,
// and no third — is true only once that goroutine has finished:
// synctest.Wait returns when it has, where a loop that left at the first
// recorded hook read the list between the two.
func TestGencomm_FailSafeRolledBackHook(t *testing.T) {
	t.Parallel()
	type rig struct {
		gc  *core.GeneralCommissioning
		clk *clocktest.Fake
		mu  sync.Mutex
		ran []string
	}
	newRig := func(t *testing.T, withHost bool) *rig {
		t.Helper()
		r := &rig{clk: clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))}
		r.gc = newGencomm(t, core.GeneralCommissioningConfig{
			Version:            versiontest.Profile(),
			LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 900, Clock: r.clk,
		})
		note := func(what string) {
			r.mu.Lock()
			r.ran = append(r.ran, what)
			r.mu.Unlock()
		}
		if withHost {
			r.gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { note("host") })
		}
		r.gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { note("owner") }))
		return r
	}
	hooks := func(r *rig) []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.ran)
	}
	arm := func(t *testing.T, r *rig, seconds uint16) {
		t.Helper()
		resp, err := r.gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
		if err != nil {
			t.Fatalf("ArmFailSafe(%d): %v", seconds, err)
		}
		if a := resp.(gencommdef.ArmFailSafeResponse); a.ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(%d) ErrorCode = %d, want OK", seconds, a.ErrorCode)
		}
	}
	expire := map[string]func(t *testing.T, r *rig){
		"the timer": func(_ *testing.T, r *rig) {
			r.clk.Advance(61 * time.Second)
		},
		"ArmFailSafe with expiry 0": func(t *testing.T, r *rig) {
			t.Helper()
			arm(t, r, 0)
		},
		"ExpireFailSafe": func(_ *testing.T, r *rig) { r.gc.Ctl().ExpireFailSafe(context.Background()) },
	}
	for name, run := range expire {
		for _, withHost := range []bool{true, false} {
			want := []string{"owner"}
			label := name + ", no host hook"
			if withHost {
				want = []string{"host", "owner"}
				label = name + ", after the host's hook"
			}
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, withHost)
					arm(t, r, 60)
					synctest.Wait()
					if got := hooks(r); len(got) != 0 {
						t.Fatalf("hooks ran on the arm: %v", got)
					}
					run(t, r)
					// Whatever the expiry started has run to its end.
					synctest.Wait()
					if got := hooks(r); !slices.Equal(got, want) {
						t.Fatalf("hooks ran %v, want %v", got, want)
					}
					if r.gc.FailSafeArmed() {
						t.Error("the fail-safe is still armed")
					}
				})
			})
		}
	}
	t.Run("not without an armed fail-safe", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, true)
			arm(t, r, 0)
			r.gc.Ctl().ExpireFailSafe(context.Background())
			synctest.Wait()
			if got := hooks(r); len(got) != 0 {
				t.Errorf("hooks ran %v with nothing armed", got)
			}
		})
	})
	t.Run("detached", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, true)
			r.gc.SetFailSafeSessionCloserForTest(closeNamingNone(nil))
			arm(t, r, 60)
			r.gc.Ctl().ExpireFailSafe(context.Background())
			synctest.Wait()
			if got := hooks(r); !slices.Equal(got, []string{"host"}) {
				t.Errorf("hooks ran %v, want the host's alone", got)
			}
		})
	})
}

// closeNamingNone is a session closer that closes the PASE sessions without
// naming them: fn runs and no session id is returned, so an arm on a
// named session is never refused by it, an unnamed one by every close.
func closeNamingNone(fn func(context.Context)) func(context.Context) []datatype.SessionID {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context) []datatype.SessionID {
		fn(ctx)
		return nil
	}
}
