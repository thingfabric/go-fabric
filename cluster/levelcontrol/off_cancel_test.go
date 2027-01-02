// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The reaction to an Off no level command made (matter.js
// LevelControlServer.ts #reactToOnOffChange :279-282, handleOnOffChange
// :770-773, :786-789 at 2fc8945be: every Off outside the command's own
// transaction stops the transition) — the order of that cancel against
// the commands and the steps around it.

// blockOnceDevice is a device whose next host write of a step, once
// armed, signals entered and waits for release.
type blockOnceDevice struct {
	*device
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (d *blockOnceDevice) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if d.armed.CompareAndSwap(true, false) {
		d.entered <- struct{}{}
		<-d.release
	}
	return d.device.MoveToLevel(ctx, req)
}

// TestOffDuringAStepThenACommandKeepsTheCommandsTransition: an Off told
// while a step's host write runs is carried out after that step; a level
// command that the host sends right after the Off ("off, then fade up")
// and that reaches the engine first keeps its transition — the delayed
// cancel ends only what ran when the Off arrived. The interleaving is the
// scheduler's, so the case runs it 50 times; TestCancelAllAt in
// cluster/transition holds the mechanism deterministically.
func TestOffDuringAStepThenACommandKeepsTheCommandsTransition(t *testing.T) {
	const runs = 50
	lost := 0
	for range runs {
		o := &notifyingOnOff{on: true}
		d := &blockOnceDevice{device: newDevice(10, true), entered: make(chan struct{}), release: make(chan struct{})}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o, StepInterval: 5 * time.Millisecond},
		}))
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		d.armed.Store(true)
		<-d.entered // a step's host write runs
		_ = o.SetOnOff(context.Background(), false)
		done := make(chan error, 1)
		go func() {
			done <- invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 250, TransitionTime: nullable(u16(100))})
		}()
		time.Sleep(2 * time.Millisecond)
		close(d.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if remaining(t, srv) == 0 {
			lost++
		}
		_ = srv.MatterClose(context.Background())
	}
	if lost > 0 {
		t.Errorf("the later command's transition was cancelled by the delayed Off in %d of %d runs", lost, runs)
	}
}

// queuedOnOff is an On/Off cluster that tells its changes while it holds
// its command queue, as onoff.Server tells them under its op.
type queuedOnOff struct {
	queue     sync.Mutex
	on        atomic.Bool
	listeners []func(context.Context, contract.Change)
}

func (o *queuedOnOff) OnOff() bool { return o.on.Load() }

func (o *queuedOnOff) SetOnOff(ctx context.Context, on bool) error {
	o.queue.Lock()
	defer o.queue.Unlock()
	o.setLocked(ctx, on)
	return nil
}

// setLocked changes the state and tells it; the caller holds queue.
func (o *queuedOnOff) setLocked(ctx context.Context, on bool) {
	if o.on.Swap(on) != on {
		for _, cb := range o.listeners {
			cb(ctx, contract.Change{Origin: contract.OriginCommand})
		}
	}
}

func (o *queuedOnOff) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	o.listeners = append(o.listeners, cb)
	return func() {}
}

// queueCT is a colour temperature coupling that, once armed, signals
// entered and then waits for the On/Off cluster's queue: a callback under
// the engine's operation that needs that queue, as a step's switch-off
// through the On/Off command does.
type queueCT struct {
	onOff   *queuedOnOff
	armed   atomic.Bool
	entered chan struct{}
}

func (c *queueCT) SyncColorTemperatureWithLevel(context.Context, uint8) error {
	if c.armed.CompareAndSwap(true, false) {
		c.entered <- struct{}{}
		c.onOff.queue.Lock()
		c.onOff.queue.Unlock() //nolint:staticcheck,gocritic // only the wait for the queue matters
	}
	return nil
}

func (*queueCT) ReportColorTemperatureNow() {}

type offKey struct{}

// TestOffUnderTheOnOffQueueDoesNotWaitForTheEngine: an Off the On/Off
// cluster tells while it holds its queue, while a step holds the engine
// and waits for that queue, does not wait for the engine — a synchronous
// cancel would deadlock, the two locks taken in opposite orders. The
// cancel runs after the step and reports RemainingTime 0 under the Off's
// own context.
func TestOffUnderTheOnOffQueueDoesNotWaitForTheEngine(t *testing.T) {
	o := &queuedOnOff{}
	o.on.Store(true)
	ct := &queueCT{onOff: o, entered: make(chan struct{})}
	d := newDevice(10, true)
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
		Version: versiontest.Profile(),
		Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
		Transitions: &levelcontrol.Transitions{OnOff: o, ColorTemperature: ct, StepInterval: 5 * time.Millisecond},
	}))
	defer func() { _ = srv.MatterClose(context.Background()) }()
	var (
		mu     sync.Mutex
		offCtx []any
	)
	srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, lvldef.AttrRemainingTime) {
			mu.Lock()
			offCtx = append(offCtx, ctx.Value(offKey{}))
			mu.Unlock()
		}
	})
	couple := lvldef.OptionsBitmap(levelcontrol.OptionCoupleColorTempToLevel)
	if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
		Level: 200, TransitionTime: nullable(u16(100)), OptionsMask: couple, OptionsOverride: couple,
	}); err != nil {
		t.Fatal(err)
	}
	o.queue.Lock()
	ct.armed.Store(true)
	<-ct.entered // a step holds the engine and waits for the queue
	told := make(chan struct{})
	go func() {
		o.setLocked(context.WithValue(context.Background(), offKey{}, "off"), false)
		close(told)
	}()
	select {
	case <-told:
	case <-time.After(2 * time.Second):
		o.queue.Unlock()
		<-told
		t.Fatal("the Off reaction waited for the engine while the On/Off queue was held")
	}
	o.queue.Unlock()
	// The cancel tells its report after it ended the transition, so RemainingTime reads 0
	// before the report is there: the report is what the test waits for.
	last := func() any {
		mu.Lock()
		defer mu.Unlock()
		if len(offCtx) == 0 {
			return nil
		}
		return offCtx[len(offCtx)-1]
	}
	deadline := time.Now().Add(10 * time.Second)
	for last() != "off" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := last(); got != "off" {
		t.Errorf("the last RemainingTime report carried %v, want the Off's context", got)
	}
	if r := remaining(t, srv); r != 0 {
		t.Errorf("RemainingTime %d after the Off, want 0", r)
	}
}

// switchBackOnOff is a notifyingOnOff whose switch off by the level
// command is followed, before the call returns, by a change back on that
// the command did not make (the device's own feedback).
type switchBackOnOff struct {
	*notifyingOnOff
	fired bool
}

func (o *switchBackOnOff) SetOnOff(ctx context.Context, on bool) error {
	if err := o.notifyingOnOff.SetOnOff(ctx, on); err != nil {
		return err
	}
	if !on && !o.fired {
		o.fired = true
		return o.notifyingOnOff.SetOnOff(ctx, true)
	}
	return nil
}

// TestOnlyTheCommandsOwnSwitchIsSkipped: while a "with On/Off" command
// switches the device off at the minimum, a change back on that it did
// not make is followed — a held server applies OnLevel. A skip of every
// change while a switch runs would lose it.
func TestOnlyTheCommandsOwnSwitchIsSkipped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &switchBackOnOff{notifyingOnOff: &notifyingOnOff{on: true}}
		lvl := uint8(100)
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version:  versiontest.Profile(),
			Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: &lvl, OnLevel: u8(200),
			ManageTransitions: true, OnOff: o,
		}))
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(10))}); err != nil {
			t.Fatal(err)
		}
		sleep(2 * time.Second)
		if !o.fired {
			t.Fatal("the transition did not switch the device off")
		}
		if l := level(t, srv); l != 200 || !o.OnOff() {
			t.Errorf("level %d on %v, want OnLevel 200 and on: the change back on was not the command's", l, o.OnOff())
		}
	})
}
