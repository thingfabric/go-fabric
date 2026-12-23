// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"

	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/node"
)

// TestICDEndToEnd is the bundle's end-to-end proof: a LIT device of this
// module (node.Config.ICD, idle 30 s, a DSLS device put into LIT before
// commissioning as IcdClientTest's litOperatingPair) and this module's
// controller on a fabrictest site on the fake clock. The controller
// commissions it with its sustained default subscription and auto-registers
// on the LIT peer; the device goes through three idle cycles and the
// subscription survives them; registered anew for a subject without a
// subscription, the sleeping peer's read parks and completes on its Check-In;
// Unregister ends the registration on both sides.
func TestICDEndToEnd(t *testing.T) {
	const idle = 30 * time.Second
	p := newICDPair(t, icdPairOptions{cfg: node.ICDConfig{
		Mode: node.ICDModeLIT, ActiveModeThreshold: 5 * time.Second, IdleModeDuration: idle,
		ActiveModeDuration: time.Second, MaximumCheckInBackoff: idle,
		UserActiveModeTrigger: &node.ICDUserActiveModeTrigger{Hint: icddef.UserActiveModeTriggerPowerCycle},
		DynamicSITLIT:         true,
	}, forceLIT: true})
	dev := p.device().ICD()
	if dev.Mode() != node.ICDModeLIT {
		t.Fatalf("device operating mode %v", dev.Mode())
	}

	// The client auto-registers on the LIT peer (IcdClient.ts LIT auto-registration).
	p.settleAutoRegistration(t)
	if regs := p.deviceServerRegistrations(t); len(regs) != 1 {
		t.Fatalf("device registrations %+v", regs)
	}

	// Three idle cycles of 30 s; the subscription stands throughout.
	var mu sync.Mutex
	wakes := 0
	defer dev.OnModeChange(func(_ context.Context, e node.ICDModeEvent) {
		if e == node.ICDActiveModeEntered {
			mu.Lock()
			wakes++
			mu.Unlock()
		}
	})()
	subID := func() uint32 {
		active := fabrictestseam.ControllerOf(p.pair.Controller).Subscriptions().Active()
		if len(active) != 1 {
			t.Fatalf("%d active subscriptions", len(active))
		}
		return active[0].ID()
	}
	// The auto-registration moves the sustained subscription onto a new
	// underlying one; between the two its id is NoSubscription
	// (ClientSubscription.ts:34, :104), so the id to hold through the
	// cycles is read once the peer granted it (#306, coverage job). The
	// move runs on the subscription's goroutine after the registration fed
	// the peer, so until it tore the old one down the old id reads as
	// granted too: the id is read once the new one holds the peer's
	// wakefulness, which hides the Check-In deadline (NextCheckInDue) the
	// feed's seed of activity set.
	p.eventually(t, "the subscription granted", func() bool {
		active := fabrictestseam.ControllerOf(p.pair.Controller).Subscriptions().Active()
		if len(active) != 1 || active[0].ID() == interaction.NoSubscription {
			return false
		}
		w := p.icd().Wakefulness()
		if w == nil || !w.RequiresAwait() {
			return false
		}
		_, due := w.NextCheckInDue()
		return !due
	})
	before := subID()
	for cycle := 1; cycle <= 3; cycle++ {
		// The device's mode never cycles on its own (icd.ModeState,
		// IcdMode.ts): the host puts it to sleep and wakes it.
		dev.EnterIdleMode()
		p.advance(t, idle)
		dev.RequestActiveMode()
		if err := p.site.Settle(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		if !p.node.SubscriptionActive() {
			t.Fatalf("cycle %d: the subscription is not active", cycle)
		}
		if id := subID(); id != before {
			t.Fatalf("cycle %d: subscription %d replaced by %d", cycle, before, id)
		}
	}
	mu.Lock()
	n := wakes
	mu.Unlock()
	if n < 3 {
		t.Fatalf("%d wakes in three idle cycles", n)
	}

	// For a subject without a subscription the device sends Check-Ins, and
	// the controller has a sleeping peer to wait for.
	if err := p.do(t, func(ctx context.Context) error { return p.icd().Unregister(ctx) }); err != nil {
		t.Fatal(err)
	}
	if err := p.do(t, func(ctx context.Context) error {
		if err := p.icd().Register(ctx, uncovered); err != nil && !errors.Is(err, client.ErrICDOperation) {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p.eventually(t, "registered", p.icd().Registered)
	p.eventually(t, "the peer asleep", func() bool { w := p.wakefulness(t); return w != nil && w.RequiresAwait() && !w.Awake() })
	got := &checkIns{}
	p.icd().OnCheckIn(got.record)
	read := p.readAsync(parityCtx(t), descriptorRead)
	p.settle(t)
	select {
	case err := <-read:
		t.Fatalf("the read went out to a sleeping peer: %v", err)
	default:
	}
	p.wakeDevice(t)
	var err error
	p.eventually(t, "the parked read", func() bool {
		select {
		case err = <-read:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.n() == 0 {
		t.Fatal("the read completed without a Check-In")
	}

	// Unregister ends it: no registration on either side, a read passes.
	if err := p.do(t, func(ctx context.Context) error { return p.icd().Unregister(ctx) }); err != nil {
		t.Fatal(err)
	}
	if p.icd().Registered() || p.wakefulness(t) != nil {
		t.Fatal("still registered on the controller")
	}
	if regs := p.deviceServerRegistrations(t); len(regs) != 0 {
		t.Fatalf("device registrations %+v", regs)
	}
	if err := p.do(t, func(ctx context.Context) error { _, err := p.node.Read(ctx, descriptorRead); return err }); err != nil {
		t.Fatal(err)
	}
}
