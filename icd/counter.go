// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/icd/IcdCounter.ts (matter.js) — pin lifts are followed function by function.

package icd

import (
	"crypto/rand"
	"encoding/binary"
	"sync"
)

// BootBump is the counter advance applied on every boot: a counter value,
// and with it its AES-CCM nonce, is reused after a crash only if more than
// this many increments were lost unpersisted (Core §4.6.3). Mirrors
// matter.js IcdCounter.ts:16 (BOOT_BUMP).
const BootBump = 1000

// Counter is the device's Check-In counter, the ICDCounter attribute
// (quality "N C"). Its owner constructs it from the persisted value,
// persists [Counter.Value] once, then persists every value its change
// callback reports (Core §9.16.6.5, §4.6.3). Values wrap at 2^32: a client
// measures offsets modulo 2^32 and refreshes its key before 2^31.
//
// Mirrors matter.js protocol/src/icd/IcdCounter.ts:32-85 (IcdCounter).
type Counter struct {
	// mu guards value and changed.
	mu      sync.Mutex
	value   uint32
	changed func(uint32)
}

// RandomInitialValue draws the first counter of a new or reset device from 1
// to 2^28, far from the wrap (Core §4.6.1.1, §4.6.3). Mirrors matter.js
// IcdCounter.ts:46-48 (randomInitialValue).
func RandomInitialValue() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return binary.LittleEndian.Uint32(b[:])>>4 + 1
}

// NewCounter returns the counter of persistedValue advanced by [BootBump],
// wrapping at 2^32 (IcdCounter.ts:50-52).
func NewCounter(persistedValue uint32) *Counter {
	return &Counter{value: persistedValue + BootBump}
}

// OnChange sets the callback that receives the new value after every
// [Counter.Increment] and [Counter.Advance] — the owner's persistence
// (IcdCounter.ts:36, changed). It runs on the caller's goroutine, after
// the counter's lock is released; nil removes it. Two advances racing
// each other may report out of order, so the owner advances from one
// goroutine at a time (the ICD Management server's Check-In pass and
// its command queue).
func (c *Counter) OnChange(fn func(uint32)) {
	c.mu.Lock()
	c.changed = fn
	c.mu.Unlock()
}

// Value is the current counter value (IcdCounter.ts:55-57).
func (c *Counter) Value() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.value
}

// Increment advances the counter by one and returns the new value
// (IcdCounter.ts:64-66).
func (c *Counter) Increment() uint32 {
	return c.Advance(1)
}

// Advance lets a test event trigger jump ahead, by up to 2^32-1, to see how a
// client takes a counter it did not expect. The change callback runs as for
// [Counter.Increment]. Mirrors matter.js IcdCounter.ts:77-84 (advance), whose
// check of the range is by's type here.
func (c *Counter) Advance(by uint32) uint32 {
	c.mu.Lock()
	c.value += by
	v, fn := c.value, c.changed
	c.mu.Unlock()
	if fn != nil {
		fn(v)
	}
	return v
}

// Reserve takes the next n values for the caller, n at least 1, and returns
// the first of them. Unlike [Counter.Advance] it reports nothing: the caller
// stores the counter before it uses a value.
func (c *Counter) Reserve(n uint32) (first uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	first = c.value + 1
	c.value += n
	return first
}
