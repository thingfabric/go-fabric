// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package onoffseam joins a level command that also switches the device to
// one call of the host. A device that ramps by itself
// (levelcontroldef.NativeRamp) takes "on at this level" as one write; told
// through the OnOff server's Sink first and the ramp afterwards, it comes on
// at its last or full brightness and then moves. So the ramp takes the Sink's
// place: the OnOff server runs its logic, and asks the ramp where it would
// have asked the Sink.
//
// It also carries what LevelControl's reaction to OnOff needs and a change
// listener does not have: each change's value and author ([Follower]).
//
// A level command that switches the device on and has its level refused leaves
// both clusters as they were: [Then] has the OnOff server ask for the level
// before it stores the On.
//
// Direction of the edges: package device's On/Off port implements [Joiner] and
// [Follower], cluster/levelcontrol calls them and installs [RecallOn] from its
// init, cluster/onoff installs [Follow] from its own,
// cluster/onoff reads the call from its context ([Take], [TakeThen]),
// cluster/core calls RecallOn.
package onoffseam

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
)

// Joiner is an On/Off port that can switch without the host's Sink:
// SwitchJoined runs the On or Off logic with device in the Sink's place. nil
// is a device that switched already. An error of device refuses the switch,
// changes nothing and is returned.
type Joiner interface {
	SwitchJoined(ctx context.Context, on bool, device func(ctx context.Context) error) error
}

// RecallOn recalls a scene that switches the endpoint of srv, its
// LevelControl server, on at level at once: by one call of the device, the
// OnOff server's logic with it. joined is false, and nothing done, where the
// two cannot be one call — the device does not ramp by itself, takes both
// apart, or is on already.
var RecallOn func(ctx context.Context, srv contract.ClusterServer, level uint8) (joined bool, err error)

// Switched is one change of OnOff, as it was stored. By is who made it
// ([WithAuthor]), nil for anybody.
type Switched struct {
	On     bool
	Origin contract.Origin
	By     any
}

// Follower is an On/Off port whose every change of OnOff can be followed in
// the order stored, with the value of each: a change listener is told that
// OnOff changed, and by the time it reads it may have changed again.
// FollowOnOff is false for a server that cannot be followed so.
type Follower interface {
	FollowOnOff(stored func(Switched) (tell func(ctx context.Context))) bool
}

// Follow is [Follower] for srv, an OnOff server; package onoff installs it.
// stored runs while the change is stored, under the server's lock, so it must
// not call the server nor wait; tell, where it returns one, runs with the
// change's telling, before the change listeners, in the order stored.
var Follow func(srv any, stored func(Switched) (tell func(ctx context.Context))) bool

// authorKey is the context key of who switches.
type authorKey struct{}

// ModuleRequestKey marks authorKey as a module-owned context key.
func (authorKey) ModuleRequestKey() {}

// WithAuthor is ctx for a switch author makes, which its changes name. The
// server does not make such a switch wait until its change is told, as it does a
// peer's command: the author may hold what a listener waits for.
func WithAuthor(ctx context.Context, author any) context.Context {
	return context.WithValue(ctx, authorKey{}, author)
}

// AuthorOf is the author of ctx's switch, nil for none.
func AuthorOf(ctx context.Context) any { return ctx.Value(authorKey{}) }

// deviceKey is the context key of the call in the Sink's place.
type deviceKey struct{}

// ModuleRequestKey marks deviceKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (deviceKey) ModuleRequestKey() {}

// Device is the call in the Sink's place.
type Device struct {
	Call func(ctx context.Context) error
}

// With is ctx for one switch of an OnOff server that asks device instead of
// the host's Sink.
func With(ctx context.Context, device func(ctx context.Context) error) context.Context {
	return context.WithValue(ctx, deviceKey{}, &Device{Call: device})
}

// Take returns what [With] put on ctx, nil for nothing, and ctx without it:
// it holds for the one switch, not for what follows from it.
func Take(ctx context.Context) (context.Context, *Device) {
	d, _ := ctx.Value(deviceKey{}).(*Device)
	if d == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, deviceKey{}, (*Device)(nil)), d
}

// thenKey is the context key of what a switch is asked with.
type thenKey struct{}

// ModuleRequestKey marks thenKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (thenKey) ModuleRequestKey() {}

// Then is a second question to the host on which a switch depends: the OnOff
// server asks it once the device took the switch and before OnOff is stored. Its
// error refuses the switch: the device is switched back and nothing is stored.
type Then struct {
	ask   func(ctx context.Context) error
	asked atomic.Bool
}

// WithThen is ctx for one switch of an OnOff server that asks ask as well. A server
// that does not know [Then] leaves it unasked ([Then.Asked]).
func WithThen(ctx context.Context, ask func(ctx context.Context) error) (context.Context, *Then) {
	t := &Then{ask: ask}
	return context.WithValue(ctx, thenKey{}, t), t
}

// Ask asks.
func (t *Then) Ask(ctx context.Context) error {
	t.asked.Store(true)
	return t.ask(ctx)
}

// Asked reports whether a server asked, whatever the answer; false for nil.
func (t *Then) Asked() bool { return t != nil && t.asked.Load() }

// ThenOf is what [WithThen] put on ctx, nil for nothing.
func ThenOf(ctx context.Context) *Then {
	t, _ := ctx.Value(thenKey{}).(*Then)
	return t
}

// TakeThen is [ThenOf], and ctx without it: it holds for the one switch.
func TakeThen(ctx context.Context) (context.Context, *Then) {
	t := ThenOf(ctx)
	if t == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, thenKey{}, (*Then)(nil)), t
}

// TakeBackLimit is how long the host may take to switch a device off again whose level
// was refused. The command's own context does not end that call, for the device is to be
// as it was also where the command was given up.
const TakeBackLimit = 5 * time.Second

// TakeBack runs off, which takes a switch back, for [TakeBackLimit] on clk at most, with
// the values of ctx alone. A call that gives up then, as one that panics
// ([observe.Caught]), has not taken the switch back.
func TakeBack(ctx context.Context, clk clock.Clock, off func(ctx context.Context) error) error {
	ctx, cancel := clock.WithTimeout(context.WithoutCancel(ctx), clk, TakeBackLimit)
	defer cancel()
	return observe.Caught(func() error { return off(ctx) })
}

// Stays is the answer of a switch that was refused and that the device kept, for back:
// the refusal's status and text, with back's text. A panic of either goes on with it
// ([observe.Raise]).
func Stays(refusal, back error) error {
	if observe.Panicked(back) && !observe.Panicked(refusal) {
		return fmt.Errorf("onoffseam: %s; the device stays switched: %w", refusal.Error(), back)
	}
	return fmt.Errorf("%w; the device stays switched: %s", refusal, back.Error())
}
