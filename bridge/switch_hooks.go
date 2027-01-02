// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// switchHooks are the hooks one assembly registered with the host's switch
// sources. The next assembly registers its own before these are taken off, so a
// press is never without one, and for that time a source holds both: only the
// hooks of the topology served count ([changeWiring.serves]), and one press is
// one sequence of events.
type switchHooks struct {
	wiring *changeWiring
	unsubs []func()
}

// gestures is the emitter handed to a gesture source for the Switch server to.
func (h *switchHooks) gestures(to contract.SwitchEventEmitter) contract.SwitchEventEmitter {
	return servedGestures{hooks: h, to: to}
}

// positions is the position input handed to a position source for the Switch
// server to. It is one assembly's own, so a source that detaches the input it
// was given, by comparing it, leaves the next one's; a position needs no more:
// the endpoint keeps its server across assemblies, and a position told twice is
// no second move.
func (h *switchHooks) positions(to contract.SwitchPositionSink) contract.SwitchPositionSink {
	return servedPositions{SwitchPositionSink: to, hooks: h}
}

type servedPositions struct {
	contract.SwitchPositionSink
	hooks *switchHooks
}

// servedGestures hands a gesture on while its hooks are the served topology's.
// Any other time the gesture is told through the served one's, so it answers as
// a recorded one.
type servedGestures struct {
	hooks *switchHooks
	to    contract.SwitchEventEmitter
}

func (g servedGestures) FireInitialPress(ctx context.Context, newPosition uint8) error {
	if !g.hooks.wiring.serves(g.hooks) {
		return nil
	}
	return g.to.FireInitialPress(ctx, newPosition)
}

func (g servedGestures) FireShortRelease(ctx context.Context, previousPosition uint8) error {
	if !g.hooks.wiring.serves(g.hooks) {
		return nil
	}
	return g.to.FireShortRelease(ctx, previousPosition)
}

func (g servedGestures) FireLongPress(ctx context.Context, newPosition uint8) error {
	if !g.hooks.wiring.serves(g.hooks) {
		return nil
	}
	return g.to.FireLongPress(ctx, newPosition)
}

func (g servedGestures) FireLongRelease(ctx context.Context, previousPosition uint8) error {
	if !g.hooks.wiring.serves(g.hooks) {
		return nil
	}
	return g.to.FireLongRelease(ctx, previousPosition)
}
