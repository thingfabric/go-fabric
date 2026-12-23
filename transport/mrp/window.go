// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp

import (
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// windowSize is the Matter-mandated count of recently-received
// counters tracked for duplicate detection. Per Core Spec §4.6.5.1 a
// 32-entry sliding window is tracked, plus the highest-seen counter
// itself (kept separately). Mirrors matter.js
// packages/protocol/src/protocol/MessageReceptionState.ts
// MSG_COUNTER_WINDOW_SIZE.
const windowSize = 32

// maxCounter32 is the largest 32-bit message counter. The rollover
// variant folds distances around it, so a counter on the far side of the
// wrap is measured by its short modular distance rather than its
// numeric one. Mirrors matter.js MAX_COUNTER_VALUE_32BIT.
const maxCounter32 = int64(0xFFFFFFFF)

// Window is the sliding-window duplicate detector for inbound message
// counters. It tracks the highest counter seen (max) separately and a
// 32-bit bitmap where bit i records whether counter (max-(i+1)) has
// been received — so the full window covers max-1 .. max-32.
//
// Two variants exist, mirroring matter.js MessageReceptionState:
//
//   - [NewWindow] — the rollover variant used for unsecured sessions,
//     mirroring matter.js MessageReceptionStateUnencryptedWithRollover.
//     Only the 32 counters directly below max count as "behind";
//     everything further back is a restarted free-running counter and
//     rolls the window forward onto it. See [Window.diff].
//   - [NewWindowNoRolloverAt] — the
//     no-rollover variant, mirroring matter.js
//     MessageReceptionStateEncryptedWithoutRollover. Diffs are plain
//     subtraction: a counter that appears to roll over is rejected as a
//     duplicate, because a secure session must re-establish before its
//     counter wraps rather than reuse a nonce. A secure unicast session
//     uses [NewWindowNoRolloverAt] with counter 0, as matter.js
//     constructs it (packages/protocol/src/session/NodeSession.ts:133
//     `new MessageReceptionStateEncryptedWithoutRollover(0)`).
//
// The variants also seed the bitmap differently when they anchor on
// their first counter — see [Window.initialBitmap].
//
// Concurrency: Window is safe for concurrent use; lookups and updates
// are serialised through an internal mutex.
type Window struct {
	// mu guards bitmap, max and primed.
	mu sync.Mutex
	// initialBitmap is what the window takes for received below its first
	// counter: everything (all ones) on encrypted messages, or a recorded one
	// could be replayed (Core Spec §4.6.5.4); nothing (0) on unencrypted ones,
	// which anybody can make up anyway, so that a message overtaken by the
	// first is accepted. Mirrors matter.js MessageReceptionState.ts
	// initialBitmap.
	initialBitmap uint32
	max           uint32 // highest counter seen (tracked separately from the bitmap)
	bitmap        uint32 // bit i set ⇒ counter (max-(i+1)) was received
	primed        bool   // false until the first counter is recorded
	rollover      bool   // true ⇒ fold distances at ±windowSize; false ⇒ plain subtraction
	// encRollover selects the encrypted-with-rollover fold (±2^31) of
	// [NewWindowEncryptedRollover]; it takes precedence over rollover.
	encRollover bool
}

// NewWindow returns a fresh rollover duplicate-detection window for
// unsecured sessions. The bitmap starts empty, mirroring matter.js
// MessageReceptionStateUnencryptedWithRollover.
func NewWindow() *Window { return &Window{rollover: true, initialBitmap: 0} }

// NewWindowNoRolloverAt returns a no-rollover window already anchored at
// counter with the full bitmap — matter.js
// MessageReceptionStateEncryptedWithoutRollover constructed with a
// counter. A secure unicast session starts it at 0, as both references
// do (matter.js packages/protocol/src/session/NodeSession.ts:133;
// connectedhomeip src/protocols/secure_channel/PairingSession.cpp:50,
// `SetCounter(Transport::PeerMessageCounter::kInitialSyncValue)`): the
// peer's first counter, drawn well above 32, then clears the bitmap, so
// the up to 32 counters below it stay acceptable once and a message
// overtaken at the start of the session is still delivered. Counter 0 —
// the anchor — is a duplicate.
func NewWindowNoRolloverAt(counter datatype.MessageCounter) *Window {
	return &Window{rollover: false, initialBitmap: ^uint32(0), max: uint32(counter), bitmap: ^uint32(0), primed: true}
}

// NewWindowEncryptedRollover returns a fresh window for group messages:
// encrypted, so the bitmap anchors full and nothing below the first
// counter seen is accepted, but free-running with rollover, so a counter
// up to 2^31 ahead of the maximum (modulo 2^32) is new and anything further
// is behind. Mirrors matter.js MessageReceptionStateEncryptedWithRollover
// (packages/protocol/src/protocol/MessageReceptionState.ts), the state
// MessagingState.receptionStateFor keeps per operational group key and
// source node (packages/protocol/src/groups/MessagingState.ts).
func NewWindowEncryptedRollover() *Window {
	return &Window{encRollover: true, initialBitmap: ^uint32(0)}
}

// maxCounterIncrease2pow31 is matter.js MAX_COUNTER_INCREASE_2POW31, the
// half-range that splits "ahead" from "behind" for a rolling counter.
const maxCounterIncrease2pow31 = int64(1) << 31

// diff computes the signed distance between counter c and the current
// max.
//
// For the no-rollover variant it is plain subtraction (matter.js
// MessageReceptionStateEncryptedWithoutRollover.calculateDiff).
//
// For the rollover variant it folds at ±[windowSize], mirroring matter.js
// MessageReceptionStateUnencryptedWithRollover.calculateDiff. Only the 32
// counters immediately below max are read as "behind"; anything further
// back is reported as a large forward distance so [Window.Accept] rolls
// the window onto it. A free-running unsecured counter restarts whenever
// its peer reboots, and treating that restart as a 4-billion-message
// replay would blank the peer until it climbed back over the old maximum.
// The symmetric case — a counter just below max but on the far side of
// the 2^32 wrap — folds back into the window instead of reading as a
// forward jump.
func (w *Window) diff(c uint32) int64 {
	d := int64(c) - int64(w.max)
	if w.encRollover {
		// MessageReceptionStateEncryptedWithRollover.calculateDiff.
		switch {
		case d > 0 && d >= maxCounterIncrease2pow31:
			d -= maxCounter32 + 1
		case d < 0 && d < -maxCounterIncrease2pow31:
			d += maxCounter32 + 1
		}
		return d
	}
	if !w.rollover {
		return d
	}
	switch {
	case d > 0 && maxCounter32-d < windowSize:
		d -= maxCounter32 + 1 // pre-wrap counter: just behind max, not far ahead
	case d < -windowSize:
		d += maxCounter32 + 1 // peer restarted its counter: roll the window forward onto c
	}
	return d
}

// Accept records a received counter and reports whether it is fresh
// (returns true) or a duplicate / out-of-window (returns false — the
// caller drops the message). Mirrors matter.js
// MessageReceptionState.updateMessageCounter.
func (w *Window) Accept(counter datatype.MessageCounter) bool {
	c := uint32(counter)
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.primed {
		w.max = c
		w.bitmap = w.initialBitmap
		w.primed = true
		return true
	}
	if c == w.max {
		return false // equals the maximum ⇒ duplicate
	}

	d := w.diff(c)
	if d < 0 {
		// Numerically (or modularly) behind the maximum. -d-1 ∈ [0, 31].
		if d < -windowSize {
			return false // beyond the window ⇒ duplicate
		}
		bit := uint32(1) << (-d - 1)
		if w.bitmap&bit != 0 {
			return false // already seen within the window ⇒ duplicate
		}
		w.bitmap |= bit
		return true
	}

	// Ahead of the maximum: advance the window and record the old max.
	// d ∈ [1, windowSize] here; d-1 ∈ [0, 31].
	if d <= windowSize {
		var shifted uint32
		if d < windowSize {
			shifted = w.bitmap << d
		}
		w.bitmap = shifted | (uint32(1) << (d - 1))
	} else {
		w.bitmap = 0 // jump larger than the window: no prior counters known
	}
	w.max = c
	return true
}
