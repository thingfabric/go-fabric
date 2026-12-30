// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// failSafeLog is a GeneralCommissioning server with the terms feature whose
// every effect outside its lock lands in one log, in order: the recorder's
// signals, the reported attributes, the role's expiry and the session
// close.
type failSafeLog struct {
	gc *core.GeneralCommissioning
	mu sync.Mutex
	// log is what happened since the last take.
	log []string
}

const (
	rigFabric datatype.FabricIndex = 1
	rigPASE   datatype.SessionID   = 0x21
)

func newFailSafeLog(t *testing.T, cfg core.GeneralCommissioningConfig) *failSafeLog {
	t.Helper()
	r := &failSafeLog{}
	cfg.LocationCapability = gencommdef.RegulatoryLocationTypeIndoorOutdoor
	cfg.TermsAndConditions = &core.TermsAndConditionsConfig{RequiredVersion: 1, RequiredAcknowledgements: 1}
	cfg.Settings = newSettingsFake()
	r.gc = newGencomm(t, cfg)
	r.gc.SetOnFailSafeExpiryForTest(func(_ context.Context, e core.FailSafeExpiry) {
		r.add(fmt.Sprintf("rollback armed=%d added=%d pase=%t", e.ArmedFabric, e.AddedFabric, e.OverPASE))
	})
	r.gc.SetFailSafeSessionCloserForTest(func(context.Context) []datatype.SessionID {
		r.add("sessions closed")
		return []datatype.SessionID{rigPASE}
	})
	r.gc.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, gencommdef.AttrTcAcceptedVersion) {
			r.add("report terms")
			return
		}
		r.add(fmt.Sprintf("report %v", c.Attributes))
	})
	coreseam.ObserveFailSafe.(func(*core.GeneralCommissioning, pairsignal.Sink))(r.gc, func(e pairsignal.Event) {
		if e.Kind == pairsignal.FailSafeArmed {
			r.add(fmt.Sprintf("signal armed via=%s extended=%t fabric=%d", e.Cause, e.Extended, e.FabricIndex))
			return
		}
		r.add(fmt.Sprintf("signal %s fabric=%d", e.Cause, e.FabricIndex))
	})
	return r
}

func (r *failSafeLog) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, s)
}

func (r *failSafeLog) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.log
	r.log = nil
	return out
}

func (r *failSafeLog) breadcrumb(t *testing.T) uint64 {
	t.Helper()
	v, ok := r.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), gencommdef.AttrBreadcrumb)
	if !ok {
		t.Fatal("no Breadcrumb")
	}
	return v.(uint64)
}

func (r *failSafeLog) setBreadcrumb(t *testing.T, v uint64) {
	t.Helper()
	if _, err := r.gc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), gencommdef.AttrBreadcrumb, v); err != nil {
		t.Fatal(err)
	}
}

func rigCASE() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: rigFabric})
}

func rigPASECtx() context.Context {
	return core.WithInvokeSessionID(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), rigPASE)
}

// invokeArm sends ArmFailSafe and answers its error code.
func (r *failSafeLog) invokeArm(ctx context.Context, t *testing.T, seconds uint16, breadcrumb uint64) gencommdef.CommissioningErrorEnum {
	t.Helper()
	resp, err := r.gc.MatterInvoke(ctx, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds, Breadcrumb: breadcrumb})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	return resp.(gencommdef.ArmFailSafeResponse).ErrorCode
}

// failSafeEnd is one way a fail-safe ends.
type failSafeEnd struct {
	name string
	// pase: the end is of a fail-safe armed over PASE, else over CASE.
	pase bool
	end  func(t *testing.T, r *failSafeLog)
	// armed is what the end does with an armed fail-safe: a Breadcrumb of
	// 7, a tentative acceptance of the terms.
	armed []string
	// terms is whether the acceptance stays.
	terms bool
	// needsArmed: without an armed fail-safe this end does not exist.
	needsArmed bool
}

func failSafeEnds() []failSafeEnd {
	const byCASE = "rollback armed=1 added=0 pase=false"
	const byPASE = "rollback armed=0 added=0 pase=true"
	control := func(fn func(ctx context.Context, c *core.FailSafeControl)) func(*testing.T, *failSafeLog) {
		return func(_ *testing.T, r *failSafeLog) { fn(context.Background(), r.gc.Ctl()) }
	}
	return []failSafeEnd{
		{
			name: "ArmFailSafe(0)",
			end: func(t *testing.T, r *failSafeLog) {
				t.Helper()
				if code := r.invokeArm(rigCASE(), t, 0, 9); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("ArmFailSafe(0): %v", code)
				}
			},
			armed: []string{"signal disarmed fabric=1", "report terms", byCASE, "sessions closed"},
		},
		{
			name:  "timer",
			end:   func(*testing.T, *failSafeLog) { time.Sleep(time.Minute); synctest.Wait() },
			armed: []string{"signal timer-expired fabric=1", "report terms", "report [0]", byCASE, "sessions closed"}, needsArmed: true,
		},
		{
			name: "CommissioningComplete",
			end: func(t *testing.T, r *failSafeLog) {
				t.Helper()
				if code := commissioningComplete(rigCASE(), t, r.gc); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("CommissioningComplete: %v", code)
				}
			},
			armed: []string{"signal commissioned fabric=1"}, terms: true, needsArmed: true,
		},
		{
			name:  "shutdown",
			end:   control(func(ctx context.Context, c *core.FailSafeControl) { c.ExpireFailSafe(ctx) }),
			armed: []string{"signal shutdown fabric=1", "report terms", "report [0]", byCASE, "sessions closed"},
		},
		{
			name:  "fabric removed",
			end:   control(func(ctx context.Context, c *core.FailSafeControl) { c.FabricRemoved(ctx, rigFabric) }),
			armed: []string{"signal fabric-removed fabric=1", "report terms", "report [0]", byCASE, "sessions closed"},
		},
		{
			name: "revoked", pase: true,
			end:   control(func(ctx context.Context, c *core.FailSafeControl) { c.ExpireFailSafeArmedOverPASE(ctx) }),
			armed: []string{"signal revoked fabric=0", "report terms", "report [0]", byPASE, "sessions closed"},
		},
		{
			name: "revoked with its PASE session", pase: true,
			end:   control(func(ctx context.Context, c *core.FailSafeControl) { c.ExpireFailSafeOfPASESession(ctx, rigPASE) }),
			armed: []string{"signal revoked fabric=0", "report terms", "report [0]", byPASE, "sessions closed"},
		},
		{
			name: "PASE session closed by the peer", pase: true,
			end:   control(func(ctx context.Context, c *core.FailSafeControl) { c.ExpireFailSafeOnPASEClosed(ctx) }),
			armed: []string{"signal session-closed fabric=0", "report terms", "report [0]", byPASE, "sessions closed"},
		},
	}
}

// TestFailSafeEndsMatrix holds what each end of the fail-safe does, armed
// and not: the reset of the Breadcrumb, the terms, the version, and the
// order of what follows once the lock is free.
func TestFailSafeEndsMatrix(t *testing.T) {
	t.Parallel()
	for _, e := range failSafeEnds() {
		t.Run(e.name+"/armed", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
				ctx := rigCASE()
				if e.pase {
					ctx = rigPASECtx()
				}
				if code := r.invokeArm(ctx, t, 60, 7); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("ArmFailSafe: %v", code)
				}
				if code := setTerms(ctx, t, r.gc, 1, 1); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("SetTCAcknowledgements: %v", code)
				}
				r.take()
				version := r.gc.MatterDataVersion()
				e.end(t, r)
				if got := r.take(); !slices.Equal(got, e.armed) {
					t.Errorf("the end did\n%q, want\n%q", got, e.armed)
				}
				if fabric, armed := r.gc.FailSafeFabric(); armed || fabric != 0 || r.gc.FailSafeArmed() {
					t.Errorf("fail-safe after its end: armed %t for fabric %d", armed, fabric)
				}
				if got := r.breadcrumb(t); got != 0 {
					t.Errorf("Breadcrumb %d, want 0", got)
				}
				if got := r.gc.MatterDataVersion(); got != version+1 {
					t.Errorf("DataVersion %d, want one step from %d", got, version)
				}
				if got := readUint16(t, r.gc, gencommdef.AttrTcAcceptedVersion) != 0; got != e.terms {
					t.Errorf("terms accepted after the end: %t, want %t", got, e.terms)
				}
				// The next arm starts from nothing: a fresh context, its
				// whole cumulative time ahead.
				time.Sleep(899 * time.Second)
				if code := r.invokeArm(rigPASECtx(), t, 60, 0); code != gencommdef.CommissioningErrorOk {
					t.Errorf("the next ArmFailSafe: %v", code)
				}
				if got := r.take(); !slices.Contains(got, "signal armed via=command extended=false fabric=0") {
					t.Errorf("the next arm did %q, want a fresh context", got)
				}
				_ = r.gc.Close(context.Background())
			})
		})
		if e.needsArmed {
			continue
		}
		t.Run(e.name+"/disarmed", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
				r.setBreadcrumb(t, 5)
				r.take()
				version := r.gc.MatterDataVersion()
				e.end(t, r)
				if got := r.take(); len(got) != 0 {
					t.Errorf("the end did %q, want nothing", got)
				}
				if got := r.breadcrumb(t); got != 5 {
					t.Errorf("Breadcrumb %d, want 5", got)
				}
				if got := r.gc.MatterDataVersion(); got != version {
					t.Errorf("DataVersion moved by %d", got-version)
				}
			})
		})
	}
}

// TestFailSafeForcedExpiryBreadcrumbReport: whatever ends a fail-safe
// before its time without a command of this cluster reports the reset of
// the Breadcrumb, as the timer does, and only when there was one to reset.
// No invoke comparison sees that reset, so the server has to name it.
func TestFailSafeForcedExpiryBreadcrumbReport(t *testing.T) {
	t.Parallel()
	for _, e := range failSafeEnds() {
		switch e.name {
		case "ArmFailSafe(0)", "timer", "CommissioningComplete":
			continue
		}
		for _, breadcrumb := range []uint64{0, 7} {
			t.Run(fmt.Sprintf("%s/breadcrumb %d", e.name, breadcrumb), func(t *testing.T) {
				t.Parallel()
				r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
				ctx := rigCASE()
				if e.pase {
					ctx = rigPASECtx()
				}
				if code := r.invokeArm(ctx, t, 60, breadcrumb); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("ArmFailSafe: %v", code)
				}
				r.take()
				e.end(t, r)
				if got := r.take(); slices.Contains(got, "report [0]") != (breadcrumb != 0) {
					t.Errorf("the end of a fail-safe with a Breadcrumb of %d did %q", breadcrumb, got)
				}
			})
		}
	}
}

// TestArmFailSafeForRefusesZero: the role's arm has a length. A zero is an
// error, armed or not, and changes nothing: what ends the fail-safe is
// [core.FailSafeControl.ExpireFailSafe], with its rollback.
func TestArmFailSafeForRefusesZero(t *testing.T) {
	t.Parallel()
	for _, armed := range []bool{false, true} {
		r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
		if armed {
			if err := r.gc.Ctl().ArmFailSafeFor(context.Background(), 60, 0); err != nil {
				t.Fatal(err)
			}
		}
		r.setBreadcrumb(t, 5)
		r.take()
		version := r.gc.MatterDataVersion()
		if err := r.gc.Ctl().ArmFailSafeFor(context.Background(), 0, 0); err == nil {
			t.Errorf("armed %t: a length of 0 is taken", armed)
		}
		if got := r.breadcrumb(t); got != 5 {
			t.Errorf("armed %t: Breadcrumb %d, want 5", armed, got)
		}
		if got := r.take(); len(got) != 0 || r.gc.MatterDataVersion() != version || r.gc.FailSafeArmed() != armed {
			t.Errorf("armed %t: it did %q, the version moved by %d, armed %t", armed, got, r.gc.MatterDataVersion()-version, r.gc.FailSafeArmed())
		}
	}
}

// failSafeArm is one way the fail-safe is armed.
type failSafeArm struct {
	name string
	// arm arms for 60 s over PASE and answers "" or its refusal.
	arm func(ctx context.Context, t *testing.T, r *failSafeLog) string
	via string
	// breadcrumb is the value after an arm over a written 5.
	breadcrumb uint64
	// other is the answer while fabric 2 holds the fail-safe, closed the
	// one of a closed server.
	other, closed string
	// session is whether the arm names its PASE session.
	session bool
}

func failSafeArms() []failSafeArm {
	refusal := func(err error) string {
		if err != nil {
			return "error"
		}
		return ""
	}
	return []failSafeArm{
		{
			name: "ArmFailSafe", via: "command", breadcrumb: 9, session: true,
			arm: func(ctx context.Context, _ *testing.T, r *failSafeLog) string {
				resp, err := r.gc.MatterInvoke(ctx, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 9})
				if err != nil {
					return "error"
				}
				if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
					return fmt.Sprintf("code %d", code)
				}
				return ""
			},
			other: fmt.Sprintf("code %d", gencommdef.CommissioningErrorBusyWithOtherAdmin), closed: "error",
		},
		{
			name: "ArmOnPaseSession", via: "pase", breadcrumb: 5, session: true,
			arm: func(ctx context.Context, _ *testing.T, r *failSafeLog) string {
				return refusal(r.gc.Ctl().ArmOnPaseSession(ctx, rigPASE))
			},
			closed: "error",
		},
		{
			name: "ArmFailSafeFor", via: "internal", breadcrumb: 5,
			arm: func(ctx context.Context, _ *testing.T, r *failSafeLog) string {
				return refusal(r.gc.Ctl().ArmFailSafeFor(ctx, 60, 0))
			},
			other: "error", closed: "error",
		},
	}
}

// TestFailSafeArmsMatrix holds what the three arms share and where they
// differ: the Breadcrumb, the start and the bound of the cumulative time,
// the PASE session they stand for, their refusals and their signal.
func TestFailSafeArmsMatrix(t *testing.T) {
	t.Parallel()
	for _, a := range failSafeArms() {
		t.Run(a.name+"/fresh", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
				r.setBreadcrumb(t, 5)
				r.take()
				version := r.gc.MatterDataVersion()
				if got := a.arm(rigPASECtx(), t, r); got != "" {
					t.Fatalf("refused: %s", got)
				}
				if got, want := r.take(), []string{"signal armed via=" + a.via + " extended=false fabric=0"}; !slices.Equal(got, want) {
					t.Errorf("the arm did %q, want %q", got, want)
				}
				if got := r.breadcrumb(t); got != a.breadcrumb {
					t.Errorf("Breadcrumb %d, want %d", got, a.breadcrumb)
				}
				moved := version // the armed fail-safe is no attribute
				if a.breadcrumb != 5 {
					moved++
				}
				if got := r.gc.MatterDataVersion(); got != moved {
					t.Errorf("DataVersion moved by %d, want %d", got-version, moved-version)
				}
				// An extension keeps the context's start: the cumulative
				// 900 s run from the first arm and end the fail-safe.
				for range 16 {
					time.Sleep(55 * time.Second)
					if got := a.arm(rigPASECtx(), t, r); got != "" {
						t.Fatalf("extension refused: %s", got)
					}
				}
				for _, s := range r.take() {
					if s != "signal armed via="+a.via+" extended=true fabric=0" {
						t.Errorf("an extension did %q", s)
					}
				}
				time.Sleep(20*time.Second - time.Nanosecond)
				synctest.Wait()
				if !r.gc.FailSafeArmed() {
					t.Error("ended before the cumulative limit")
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				if got, want := r.take(), "signal max-cumulative fabric=0"; len(got) == 0 || got[0] != want {
					t.Errorf("at the cumulative limit %q, want %q first", got, want)
				}
			})
		})
		t.Run(a.name+"/over PASE", func(t *testing.T) {
			t.Parallel()
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			if got := a.arm(rigPASECtx(), t, r); got != "" {
				t.Fatalf("refused: %s", got)
			}
			r.gc.Ctl().ExpireFailSafeOfPASESession(context.Background(), rigPASE)
			if got := !r.gc.FailSafeArmed(); got != a.session {
				t.Errorf("ended with its PASE session: %t, want %t", got, a.session)
			}
			r.gc.Ctl().ExpireFailSafeArmedOverPASE(context.Background())
			if r.gc.FailSafeArmed() {
				t.Error("an arm over PASE is not ended as one")
			}
		})
		t.Run(a.name+"/another fabric's", func(t *testing.T) {
			t.Parallel()
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			if err := r.gc.Ctl().ArmFailSafeFor(context.Background(), 60, 2); err != nil {
				t.Fatal(err)
			}
			r.take()
			version := r.gc.MatterDataVersion()
			if got := a.arm(rigPASECtx(), t, r); got != a.other {
				t.Errorf("answered %q, want %q", got, a.other)
			}
			if fabric, armed := r.gc.FailSafeFabric(); !armed || fabric != 2 {
				t.Errorf("armed %t for fabric %d, want fabric 2's fail-safe as it was", armed, fabric)
			}
			if got := r.take(); len(got) != 0 || r.gc.MatterDataVersion() != version {
				t.Errorf("the refused arm did %q and moved the version by %d", got, r.gc.MatterDataVersion()-version)
			}
		})
		t.Run(a.name+"/closed", func(t *testing.T) {
			t.Parallel()
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			if err := r.gc.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := a.arm(rigPASECtx(), t, r); got != a.closed || r.gc.FailSafeArmed() {
				t.Errorf("a closed server answered %q, armed %t", got, r.gc.FailSafeArmed())
			}
		})
	}
	// An open window reserves the fail-safe for the PASE commissioner; only
	// the command knows a requester to hold to that.
	t.Run("a CASE administrator while a window is open", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			arm  func(r *failSafeLog) bool
			want bool
		}{
			"ArmFailSafe": {func(r *failSafeLog) bool {
				return r.invokeArm(rigCASE(), t, 60, 0) == gencommdef.CommissioningErrorOk
			}, false},
			"ArmFailSafeFor": {func(r *failSafeLog) bool {
				return r.gc.Ctl().ArmFailSafeFor(context.Background(), 60, rigFabric) == nil
			}, true},
		} {
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			r.gc.SetIsCommissioningWindowOpenForTest(func() bool { return true })
			if got := tc.arm(r); got != tc.want || r.gc.FailSafeArmed() != tc.want {
				t.Errorf("%s: armed %t, want %t", name, got, tc.want)
			}
		}
	})
}

// TestCommissioningCompleteCheckOrder holds which refusal answers when more
// than one check fails: the session first, then the armed fail-safe, then
// the fabric it is armed for, then the terms.
func TestCommissioningCompleteCheckOrder(t *testing.T) {
	t.Parallel()
	const (
		badAuth    = gencommdef.CommissioningErrorInvalidAuthentication
		noFailSafe = gencommdef.CommissioningErrorNoFailSafe
		noTerms    = gencommdef.CommissioningErrorTcAcknowledgementsNotReceived
	)
	other := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})
	adopted := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: rigFabric})
	for _, tc := range []struct {
		name  string
		ctx   context.Context
		armed bool
		terms bool
		want  gencommdef.CommissioningErrorEnum
	}{
		{"PASE, no fail-safe", rigPASECtx(), false, false, badAuth},
		{"PASE on the fabric, armed, no terms", adopted, true, false, badAuth},
		{"PASE on the fabric, armed, terms", adopted, true, true, badAuth},
		{"another fabric, no fail-safe", other, false, false, noFailSafe},
		{"the fabric, no fail-safe, no terms", rigCASE(), false, false, noFailSafe},
		{"another fabric, armed, no terms", other, true, false, badAuth},
		{"the fabric, armed, no terms", rigCASE(), true, false, noTerms},
		{"the fabric, armed, terms", rigCASE(), true, true, gencommdef.CommissioningErrorOk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			if tc.armed {
				if code := r.invokeArm(rigCASE(), t, 60, 0); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("ArmFailSafe: %v", code)
				}
			}
			if tc.terms {
				if code := setTerms(rigCASE(), t, r.gc, 1, 1); code != gencommdef.CommissioningErrorOk {
					t.Fatalf("SetTCAcknowledgements: %v", code)
				}
			}
			if got := commissioningComplete(tc.ctx, t, r.gc); got != tc.want {
				t.Errorf("CommissioningComplete answered %v, want %v", got, tc.want)
			}
			if got, want := r.gc.FailSafeArmed(), tc.armed && tc.want != gencommdef.CommissioningErrorOk; got != want {
				t.Errorf("armed afterwards: %t, want %t", got, want)
			}
		})
	}
}
