// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package switchserver

// GenericSwitchSource is the model-side surface a host button source
// (the per-channel press group, or a lone Button / Action DP) exposes.
// The cluster server reads `NumberOfPositions` once at construction
// and supports long-press recognition opt-in via `SupportsLongPress`.
type GenericSwitchSource interface {
	// MatterSwitchPositions returns the static NumberOfPositions
	// (Matter §1.13.5.1). Typical: 2 for a single button (idle +
	// pressed). 0 → cluster falls back to 2.
	MatterSwitchPositions() uint8
	// MatterSwitchSupportsLongPress reports whether the source can
	// distinguish long press from short press. When true, the
	// FeatureMap exposes MSL and the cluster forwards LongPress /
	// LongRelease events when the source fires them.
	MatterSwitchSupportsLongPress() bool
}

// GenericSwitchPositionSource is the optional source capability for a
// live CurrentPosition (Matter §1.13.5.2). Sources that run a press-
// cycle state machine report 1 (pressed) while a hold is open and 0
// (idle) otherwise, mirroring matter.js
// packages/node/src/behaviors/switch/SwitchServer.ts, where
// `state.currentPosition` moves to the pressed position for the
// duration of the press and returns to `momentaryNeutralPosition`
// (default 0) on release. Sources without the capability read as the
// constant neutral position.
type GenericSwitchPositionSource interface {
	MatterSwitchCurrentPosition() uint8
}

// GenericSwitchMultiPressSource is the optional source capability for
// multi-press recognition: MatterSwitchMultiPressMax returns the
// MultiPressMax attribute (Matter §1.13.5.3, "min 2"). A value of 2 or more
// makes the materialised server advertise MSM and count presses up to it
// (matter.js SwitchServer.ts:328-340); 0 (or 1) is no MSM.
type GenericSwitchMultiPressSource interface {
	MatterSwitchMultiPressMax() uint8
}

// GenericSwitchActionSource is the optional source capability for an
// action switch (AS): true makes the materialised server advertise AS
// instead of MSR — one press reported per press cycle, with no short
// release and no count while the sequence runs (matter.js
// SwitchServer.ts:248-251, :337-339) — and MSM, which AS makes mandatory
// (switch.element.ts conformance "AS, [MS & MSR]").
type GenericSwitchActionSource interface {
	MatterSwitchActionSwitch() bool
}
