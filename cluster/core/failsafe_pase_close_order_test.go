// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestPASESessionsCloseBeforeTheParticipants: once a role rolled the credentials
// back, the PASE sessions are closed, before it goes on with what else it reverts, a
// network driver's work among it; the close runs once, so a session opened
// meanwhile stays. A role that never got there has them closed at its end, one that
// panics too.
func TestPASESessionsCloseBeforeTheParticipants(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		role   func(ctx context.Context, ctl *core.FailSafeControl, note func(string))
		want   []string
		panics bool
	}{
		{name: "credentials, then a participant", role: func(ctx context.Context, ctl *core.FailSafeControl, note func(string)) {
			ctl.RollBackCredentials(ctx, 1)
			note("participant")
		}, want: []string{"closed", "participant"}},
		{name: "no credentials", role: func(_ context.Context, _ *core.FailSafeControl, note func(string)) {
			note("participant")
		}, want: []string{"participant", "closed"}},
		{name: "a panic before the credentials", role: func(context.Context, *core.FailSafeControl, func(string)) {
			panic("host")
		}, want: []string{"closed"}, panics: true},
		{name: "a panic of a participant", role: func(ctx context.Context, ctl *core.FailSafeControl, _ func(string)) {
			ctl.RollBackCredentials(ctx, 1)
			panic("host")
		}, want: []string{"closed"}, panics: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gc := newArmedGencomm(t)
			var got []string
			note := func(s string) { got = append(got, s) }
			gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { note("closed") }))
			gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, _ datatype.FabricIndex) { c.role(ctx, gc.Ctl(), note) })
			func() {
				defer func() {
					if r := recover(); (r != nil) != c.panics {
						t.Errorf("the expiry panicked with %v", r)
					}
				}()
				gc.Ctl().ExpireFailSafe(t.Context())
			}()
			if !slices.Equal(got, c.want) {
				t.Errorf("the expiry ran %q, want %q", got, c.want)
			}
		})
	}
}

// TestCommandOfASessionOpenedDuringTheRollback: the rollback closes the PASE
// sessions early and names them, so the commissioner that comes back while a
// participant still reverts its network has a session that stays, and its
// ArmFailSafe is answered OK once the rollback is over. The session that was
// closed gets the FAILURE of an arm for nobody.
func TestCommandOfASessionOpenedDuringTheRollback(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		session datatype.SessionID
		want    bool
	}{
		{"opened during the rollback", 9, true},
		{"closed by it", 7, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gc := newArmedGencomm(t)
				closes := 0
				gc.SetFailSafeSessionCloserForTest(func(context.Context) []datatype.SessionID {
					closes++
					return []datatype.SessionID{7}
				})
				reverted := make(chan struct{})
				gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, _ datatype.FabricIndex) {
					gc.Ctl().RollBackCredentials(ctx, 1)
					<-reverted
				})
				go gc.Ctl().ExpireFailSafe(t.Context())
				synctest.Wait()

				var answer any
				var commandErr, armErr error
				go func() {
					ctx := core.WithInvokeSessionID(overPASE(t.Context()), c.session)
					answer, commandErr = gc.MatterInvoke(ctx, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
				}()
				go func() { armErr = gc.Ctl().ArmOnPaseSession(t.Context(), c.session) }()
				synctest.Wait()
				close(reverted)
				synctest.Wait()

				r, _ := answer.(gencommdef.ArmFailSafeResponse)
				if ok := commandErr == nil && answer != nil && r.ErrorCode == gencommdef.CommissioningErrorOk; ok != c.want {
					t.Errorf("the command was answered %+v, %v; want OK: %v", answer, commandErr, c.want)
				}
				if (armErr == nil) != c.want {
					t.Errorf("the arm of the session answered %v, want it armed: %v", armErr, c.want)
				}
				if closes != 1 {
					t.Errorf("the sessions were closed %d times, want once", closes)
				}
			})
		})
	}
}

// TestAPanickingSignalDoesNotLoseTheRollback: the rollback runs although the
// recorder of the fail-safe's end panics, and does not stay counted as running,
// which would leave every window Busy and every later arm waiting.
func TestAPanickingSignalDoesNotLoseTheRollback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gc := newArmedGencomm(t)
		rolledBack := false
		gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { rolledBack = true })
		observe := coreseam.ObserveFailSafe.(func(*core.GeneralCommissioning, pairsignal.Sink))
		observe(gc, func(e pairsignal.Event) {
			if e.Kind == pairsignal.FailSafeEnded {
				panic("recorder")
			}
		})
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the panic of the recorder was swallowed")
				}
			}()
			gc.Ctl().ExpireFailSafe(t.Context())
		}()
		if !rolledBack {
			t.Error("the rollback did not run")
		}
		if gc.Ctl().FailSafeArmed() {
			t.Fatal("the fail-safe still counts as armed")
		}
		observe(gc, nil)
		if err := gc.Ctl().ArmFailSafeFor(t.Context(), 60, 1); err != nil {
			t.Errorf("a later arm: %v", err)
		}
	})
}
