// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestGeneralCommissioningWithoutARoleIsRefused: the fail-safe's role is
// a required constructor parameter — without it the constructor fails
// instead of building a server whose fail-safe rolls nothing back. With
// one, the role receives the fail-safe's control before the constructor
// returns, and the control reaches that server's fail-safe.
func TestGeneralCommissioningWithoutARoleIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation()}); err == nil {
		t.Fatal("NewGeneralCommissioning without a FailSafeContext succeeded")
	}
	if _, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), FailSafeContext: core.NewTestFailSafe()}); err == nil {
		t.Fatal("NewGeneralCommissioning without a BasicInformation succeeded")
	}
	role := core.NewTestFailSafe()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: role})
	if err != nil {
		t.Fatal(err)
	}
	ctl := role.Control()
	if ctl == nil {
		t.Fatal("the role was not handed the fail-safe's control")
	}
	if err := ctl.ArmFailSafeFor(context.Background(), 60, 3); err != nil {
		t.Fatal(err)
	}
	if fabric, armed := gc.FailSafeFabric(); !armed || fabric != 3 {
		t.Fatalf("the server's fail-safe after the control's arm: fabric %d, armed %v; want 3, true", fabric, armed)
	}
	var expired []core.FailSafeExpiry
	gc.SetOnFailSafeExpiryForTest(func(_ context.Context, e core.FailSafeExpiry) { expired = append(expired, e) })
	ctl.ExpireFailSafe(context.Background())
	if gc.FailSafeArmed() || len(expired) != 1 || expired[0].ArmedFabric != 3 {
		t.Fatalf("after the control's expiry: armed %v, the role's rollback saw %+v; want disarmed, one expiry of fabric 3", gc.FailSafeArmed(), expired)
	}
}

// TestCommissioningSessionsAreAttachedOnce: the session owner's port is
// attached once; the same port again is a no-op, another one is refused and
// the first stays — no later caller detaches the close of the commissioning
// channel's sessions.
func TestCommissioningSessionsAreAttachedOnce(t *testing.T) {
	t.Parallel()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: core.NewTestBasicInformation(), FailSafeContext: core.NewTestFailSafe()})
	if err != nil {
		t.Fatal(err)
	}
	if err := gc.AttachCommissioningSessions(nil); err == nil {
		t.Fatal("a nil port was attached")
	}
	var first, second closeCounter
	if err := gc.AttachCommissioningSessions(&first); err != nil {
		t.Fatal(err)
	}
	if err := gc.AttachCommissioningSessions(&first); err != nil {
		t.Fatalf("the same port again: %v, want nil", err)
	}
	if err := gc.AttachCommissioningSessions(&second); !errors.Is(err, contract.ErrCommissioningSessionsAttached) {
		t.Fatalf("another port: %v, want ErrCommissioningSessionsAttached", err)
	}
	ctx := context.Background()
	if err := gc.Ctl().ArmFailSafeFor(ctx, 60, 0); err != nil {
		t.Fatal(err)
	}
	gc.Ctl().ExpireFailSafe(ctx)
	if first.n != 1 || second.n != 0 {
		t.Fatalf("fail-safe session closes: first port %d, second %d; want 1, 0", first.n, second.n)
	}
}

// closeCounter is a CommissioningSessions port that counts the fail-safe
// session closes.
type closeCounter struct{ n int }

func (c *closeCounter) CloseFailSafeSessions(context.Context) []datatype.SessionID {
	c.n++
	return nil
}
func (*closeCounter) TrackFailSafeAttempt(context.Context, bool) {}
func (*closeCounter) EndCommissioning()                          {}
func (*closeCounter) CommissioningWindowOpen() bool              { return false }
func (*closeCounter) CloseCommissioningSessions()                {}
