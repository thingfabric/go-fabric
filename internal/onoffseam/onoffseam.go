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
// Direction of the edges: package device's On/Off port implements [Joiner],
// cluster/levelcontrol calls it and installs [RecallOn] from its init,
// cluster/onoff reads the call from its context ([Take]), cluster/core calls
// RecallOn.
package onoffseam

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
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
