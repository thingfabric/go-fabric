// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "context"

// SwitchEventEmitter is the press-event sink of the Matter §1.13
// GenericSwitch cluster (0x003B), as seen from the model side. The
// bridge's `cluster/switch.Server` implements the four Fire*
// methods; the host's button calls them while narrating one physical
// press as the ordered Matter gesture sequence
// (InitialPress → ShortRelease, or InitialPress → LongPress →
// LongRelease).
//
// It lives here rather than on either side because both sides have to
// name the SAME interface type: Go interface satisfaction requires
// identical parameter types, so a private copy on the bridge side
// could never be satisfied by the host's [SwitchGestureSource] method
// set. The bridge's type assertion would then silently never
// match and no press would ever reach a commissioner — a failure with
// no compile error and no runtime error, only silence.
//
// Mirrors matter.js packages/node/src/behaviors/switch/SwitchServer.ts,
// which derives the same sequence from one currentPosition stream per
// switch.
//
// Each method returns an error when the server did not record the event —
// an event its features do not serve (not in its EventList) — so a host
// that narrates a gesture the server's selection cannot carry learns it
// instead of the press vanishing; the position change that goes with the
// gesture is applied either way.
//
// Each method is a host call that changes the server's state: ctx is the
// host's, first. The server enters it as the module's host-call entry does
// — its cancellation and deadline stripped, every module request value
// masked — and the change's observers and the event's emitter see that
// context. A call is not abortable: a cancelled ctx changes nothing.
type SwitchEventEmitter interface {
	// FireInitialPress reports the switch leaving its idle position.
	FireInitialPress(ctx context.Context, newPosition uint8) error

	// FireShortRelease closes a short-press gesture.
	FireShortRelease(ctx context.Context, previousPosition uint8) error

	// FireLongPress reports the hold threshold being crossed.
	FireLongPress(ctx context.Context, newPosition uint8) error

	// FireLongRelease closes a long-press gesture.
	FireLongRelease(ctx context.Context, previousPosition uint8) error
}

// SwitchPositionSink is the position input of the Matter §1.13 Switch
// cluster (0x003B), as seen from the model side: a source that knows its
// switch's position — rather than the gestures a press makes — reports
// each position, and the server derives every event from that stream.
// The bridge's `cluster/switch.Server` implements it and hands it to a
// [SwitchPositionSource] at every reassembly, the way it hands a
// [SwitchGestureSource] its [SwitchEventEmitter].
//
// Mirrors matter.js packages/node/src/behaviors/switch/SwitchServer.ts at
// 2fc8945be: SetRawPosition is the `rawPosition` state (debounced by the
// server's debounce delay, :128-151), SetCurrentPosition a write of
// `currentPosition` by an application that debounced the position itself
// (:177-190). Report positions through one of the two, not both (:63-64).
// A position outside 0..NumberOfPositions-1 is refused with an error that
// answers CONSTRAINT_ERROR (:122-126).
//
// Each method is a host call that changes the server's state: ctx is the
// host's, first. The server enters it as the module's host-call entry does
// — its cancellation and deadline stripped, every module request value
// masked — and the change's observers and the event's emitter see that
// context. A call is not abortable: a cancelled ctx changes nothing.
type SwitchPositionSink interface {
	// SetRawPosition reports a raw, not yet debounced position.
	SetRawPosition(ctx context.Context, position uint8) error

	// SetCurrentPosition reports a debounced position.
	SetCurrentPosition(ctx context.Context, position uint8) error
}

// SwitchGestureSource is the capability of a host's switch source that
// knows the gestures a press makes: the bridge asserts it on the
// measurement source of a GenericSwitch endpoint at every reassembly and
// hands it the Switch server's [SwitchEventEmitter]. The source calls the
// emitter for each press; the returned func detaches it. The bridge calls it
// once the next topology is served, after it handed the source that one's
// emitter: a source that keeps both for that time reports each press to both,
// and one of them records it.
type SwitchGestureSource interface {
	WireMatterSwitchHandler(emitter SwitchEventEmitter) (detach func())
}

// SwitchPositionSource is the capability of a host's switch source that
// knows its switch's position rather than the gestures: the bridge asserts
// it on the measurement source of a GenericSwitch endpoint at every
// reassembly and hands it the Switch server's [SwitchPositionSink]. The
// returned func detaches it, as [SwitchGestureSource]'s does.
type SwitchPositionSource interface {
	WireMatterSwitchPositions(sink SwitchPositionSink) (detach func())
}
