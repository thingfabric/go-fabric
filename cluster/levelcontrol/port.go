// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
)

// The host port speaks the generated requests ([lvldef.LevelSource]); the
// server's engine drives the same requests through source, whose four
// WithOnOff methods take the plain request their payload shares
// (element level-control.element.ts:101-113). portSource carries a host's port over; the module's
// [NativeSource] implements both and is driven directly.

// sourceOf returns the source the server drives for src: the module's own
// source as it is, a host's port through portSource (keeping its change
// notification), nil for nil.
func sourceOf(src lvldef.LevelSource) source {
	switch s := src.(type) {
	case nil:
		return nil
	case interface{ drivenSource() source }:
		return s.drivenSource()
	case contract.ChangeNotifier:
		return notifyingPortSource{portSource{src}, s}
	default:
		return portSource{src}
	}
}

// portSource is a host's [lvldef.LevelSource] as the source the server drives.
type portSource struct{ p lvldef.LevelSource }

// notifyingPortSource is a portSource whose port notifies its changes.
type notifyingPortSource struct {
	portSource
	n contract.ChangeNotifier
}

var (
	_ source                  = portSource{}
	_ contract.ChangeNotifier = notifyingPortSource{}
)

// OnMatterValueChanged implements [contract.ChangeNotifier] through the
// port's own.
func (s notifyingPortSource) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	return s.n.OnMatterValueChanged(cb)
}

func (s portSource) CurrentLevel(ctx context.Context) (uint8, bool) { return s.p.CurrentLevel(ctx) }
func (s portSource) Options(ctx context.Context) uint8              { return uint8(s.p.Options(ctx)) }
func (s portSource) OnLevel(ctx context.Context) (uint8, bool)      { return s.p.OnLevel(ctx) }

func (s portSource) SetOptions(ctx context.Context, options uint8) error {
	return s.p.SetOptions(ctx, lvldef.OptionsBitmap(options))
}

func (s portSource) SetOnLevel(ctx context.Context, level *uint8) error {
	return s.p.SetOnLevel(ctx, level)
}

func (s portSource) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return s.p.MoveToLevel(ctx, req)
}

func (s portSource) Move(ctx context.Context, req lvldef.MoveRequest) error {
	return s.p.Move(ctx, req)
}

func (s portSource) Step(ctx context.Context, req lvldef.StepRequest) error {
	return s.p.Step(ctx, req)
}

func (s portSource) Stop(ctx context.Context, req lvldef.StopRequest) error {
	return s.p.Stop(ctx, req)
}

func (s portSource) MoveToLevelWithOnOff(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return s.p.MoveToLevelWithOnOff(ctx, lvldef.MoveToLevelWithOnOffRequest(req))
}

func (s portSource) MoveWithOnOff(ctx context.Context, req lvldef.MoveRequest) error {
	return s.p.MoveWithOnOff(ctx, lvldef.MoveWithOnOffRequest(req))
}

func (s portSource) StepWithOnOff(ctx context.Context, req lvldef.StepRequest) error {
	return s.p.StepWithOnOff(ctx, lvldef.StepWithOnOffRequest(req))
}

func (s portSource) StopWithOnOff(ctx context.Context, req lvldef.StopRequest) error {
	return s.p.StopWithOnOff(ctx, lvldef.StopWithOnOffRequest(req))
}

// pointerOf is a nullable field as the pointer [TransitionDuration]
// takes: nil for null.
func pointerOf[T any](n spec.Nullable[T]) *T {
	if n.Null {
		return nil
	}
	v := n.Value
	return &v
}

// nativeDriven is a [NativeSource] as the source the server drives.
type nativeDriven struct{ *NativeSource }

var _ source = nativeDriven{}

// drivenSource is the NativeSource the server drives directly.
func (n *NativeSource) drivenSource() source { return nativeDriven{n} }

func (w nativeDriven) Options(context.Context) uint8 { return w.optionsDriven() }

func (w nativeDriven) SetOptions(ctx context.Context, options uint8) error {
	return w.setOptionsDriven(ctx, options)
}

func (w nativeDriven) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return w.moveToLevelDriven(ctx, req)
}

func (w nativeDriven) Move(ctx context.Context, req lvldef.MoveRequest) error {
	return w.moveDriven(ctx, req)
}

func (w nativeDriven) Step(ctx context.Context, req lvldef.StepRequest) error {
	return w.stepDriven(ctx, req)
}

func (w nativeDriven) Stop(ctx context.Context, req lvldef.StopRequest) error {
	return w.stopDriven(ctx, req)
}

func (w nativeDriven) MoveToLevelWithOnOff(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return w.moveToLevelWithOnOffDriven(ctx, req)
}

func (w nativeDriven) MoveWithOnOff(ctx context.Context, req lvldef.MoveRequest) error {
	return w.moveWithOnOffDriven(ctx, req)
}

func (w nativeDriven) StepWithOnOff(ctx context.Context, req lvldef.StepRequest) error {
	return w.stepWithOnOffDriven(ctx, req)
}

func (w nativeDriven) StopWithOnOff(ctx context.Context, req lvldef.StopRequest) error {
	return w.stopWithOnOffDriven(ctx, req)
}

// Options implements [lvldef.LevelSource]: the stored OptionsBitmap.
func (n *NativeSource) Options(context.Context) lvldef.OptionsBitmap {
	return lvldef.OptionsBitmap(n.optionsDriven())
}

// SetOptions implements [lvldef.LevelSource]: the server has checked the bitmap.
func (n *NativeSource) SetOptions(ctx context.Context, options lvldef.OptionsBitmap) error {
	return n.setOptionsDriven(ctx, uint8(options))
}

// MoveToLevel implements [lvldef.LevelSource] (see moveToLevelDriven).
func (n *NativeSource) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return n.moveToLevelDriven(ctx, req)
}

// Move implements [lvldef.LevelSource].
func (n *NativeSource) Move(ctx context.Context, req lvldef.MoveRequest) error {
	return n.moveDriven(ctx, req)
}

// Step implements [lvldef.LevelSource].
func (n *NativeSource) Step(ctx context.Context, req lvldef.StepRequest) error {
	return n.stepDriven(ctx, req)
}

// Stop implements [lvldef.LevelSource].
func (n *NativeSource) Stop(ctx context.Context, req lvldef.StopRequest) error {
	return n.stopDriven(ctx, req)
}

// MoveToLevelWithOnOff implements [lvldef.LevelSource].
func (n *NativeSource) MoveToLevelWithOnOff(ctx context.Context, req lvldef.MoveToLevelWithOnOffRequest) error {
	return n.moveToLevelWithOnOffDriven(ctx, lvldef.MoveToLevelRequest(req))
}

// MoveWithOnOff implements [lvldef.LevelSource].
func (n *NativeSource) MoveWithOnOff(ctx context.Context, req lvldef.MoveWithOnOffRequest) error {
	return n.moveWithOnOffDriven(ctx, lvldef.MoveRequest(req))
}

// StepWithOnOff implements [lvldef.LevelSource].
func (n *NativeSource) StepWithOnOff(ctx context.Context, req lvldef.StepWithOnOffRequest) error {
	return n.stepWithOnOffDriven(ctx, lvldef.StepRequest(req))
}

// StopWithOnOff implements [lvldef.LevelSource].
func (n *NativeSource) StopWithOnOff(ctx context.Context, req lvldef.StopWithOnOffRequest) error {
	return n.stopWithOnOffDriven(ctx, lvldef.StopRequest(req))
}
