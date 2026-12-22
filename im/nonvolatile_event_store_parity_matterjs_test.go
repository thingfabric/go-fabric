// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

// A port of matter.js packages/protocol/test/events/NonvolatileEventStoreTest.ts
// at effbe2151: an event store that persists its events. The Go EventLog
// persists only its numbering (the ceiling), so the cases about persisted
// events stay missing; a case whose assertion is the numbering runs on
// the log as VolatileEventStoreTest's port does (esStart).

import "testing"

// TestNonvolatileEventStoreClear ports the numbering case of the "clear"
// group (NonvolatileEventStoreTest.ts:133-143).
func TestNonvolatileEventStoreClear(t *testing.T) {
	t.Parallel()
	t.Run("continues numbering across a restart after events were persisted again", func(t *testing.T) {
		t.Parallel()
		s := &esStorage{}
		l := esStart(s, 0)
		l.AppendRecord(esOccurrence())
		l.DropBuffered()
		last := l.AppendRecord(esOccurrence()).Number
		if n := esStart(s, 0).AppendRecord(esOccurrence()).Number; n <= last {
			t.Fatalf("after a restart %d, want > %d", n, last)
		}
	})
}
