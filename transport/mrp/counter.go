// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mrp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
)

// ErrCounterExhausted is returned by [Counter.NextNoRollover] when the
// 32-bit space is used up. A secure session whose counter is exhausted
// must be replaced, never wrapped — reusing a counter value under the
// same key reuses an AES-CCM nonce. matter.js schedules the
// session's close 100,000 messages before the rollover
// (NodeSession.ts:132, :469-483, MessageCounter.ts:13, :71-76 at
// effbe2151).
var ErrCounterExhausted = errors.New("mrp: message counter exhausted")

// Counter is a Matter MRP message counter — a 32-bit monotonic value.
// Per Core Spec §4.6.1.1 the counter is initialised to a random value at
// session creation so a peer cannot trivially infer how many messages
// a node has sent.
//
// The zero value is *not* usable — use [NewCounter] or
// [NewCounterFromSeed].
type Counter struct {
	v atomic.Uint32
}

// NewCounter returns a counter seeded from crypto/rand. The seed is a
// 28-bit random plus 1 (range [1..2^28]) — matter.js
// MessageCounter.ts:60 `(crypto.randomUint32 >>> 4) + 1` — so a fresh
// counter never starts near the 32-bit ceiling; a full-width random
// seed could begin within a handful of messages of exhaustion.
func NewCounter() (*Counter, error) {
	var seed [4]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	c := &Counter{}
	c.v.Store((binary.LittleEndian.Uint32(seed[:]) >> 4) + 1)
	return c, nil
}

// NewCounterFromSeed returns a counter primed with `seed`. Used in
// tests so the counter trajectory is deterministic.
func NewCounterFromSeed(seed datatype.MessageCounter) *Counter {
	c := &Counter{}
	c.v.Store(uint32(seed))
	return c
}

// Next returns the current value and advances by 1. Wrap-around is
// well-defined for unsigned 32-bit overflow. Only the UNENCRYPTED
// (session-0) counter may use this; secure sessions use
// [Counter.NextNoRollover]. matter.js names rollover as allowed for the
// global unencrypted and the group counters
// (packages/protocol/src/protocol/MessageCounter.ts:16-32), but its
// unencrypted one, made without a rollover callback, throws at the end
// (:65-70, packages/protocol/src/session/SessionManager.ts:307).
// BD-chip-UnencryptedCounterWraps.
func (c *Counter) Next() datatype.MessageCounter {
	// atomic.Add returns the *new* value, so subtract 1 to retrieve
	// the value that should appear on the wire.
	return datatype.MessageCounter(c.v.Add(1) - 1)
}

// NextNoRollover returns the current value and advances by 1, refusing
// to wrap: once the counter has reached 0xFFFFFFFF every further call
// returns [ErrCounterExhausted]. Secure sessions must use this variant
// — a wrapped counter reuses an AES-CCM nonce under the same session
// key (Matter §4.6.6 forbids rollover for encrypted sessions).
// matter.js ends the session ahead of the rollover instead
// (NodeSession.ts:132, MessageCounter.ts:71-76 at effbe2151).
func (c *Counter) NextNoRollover() (datatype.MessageCounter, error) {
	for {
		cur := c.v.Load()
		if cur == 0xFFFFFFFF {
			return 0, ErrCounterExhausted
		}
		if c.v.CompareAndSwap(cur, cur+1) {
			return datatype.MessageCounter(cur), nil
		}
	}
}

// Peek returns the next-issued value without advancing.
func (c *Counter) Peek() datatype.MessageCounter { return datatype.MessageCounter(c.v.Load()) }
