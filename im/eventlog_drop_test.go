// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestEventLog_DropBufferedKeepsNumbering: going offline loses the
// buffered events of a volatile log but never restarts its numbering
// (matter.js EventsBehavior, #4594).
func TestEventLog_DropBufferedKeepsNumbering(t *testing.T) {
	t.Parallel()
	l := NewEventLog(versiontest.Profile())
	l.AppendRecord(EventRecord{Priority: EventPriorityCritical, Endpoint: 0, Cluster: 0x28, EventID: 1})
	last := appended(l, EventRecord{Priority: EventPriorityInfo, Endpoint: 0, Cluster: 0x28, EventID: 2}).Number
	l.DropBuffered()
	if got := l.Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0); len(got) != 0 {
		t.Fatalf("after DropBuffered the log still answers %d records", len(got))
	}
	if next := appended(l, EventRecord{Priority: EventPriorityInfo, Cluster: 0x28}).Number; next != last+1 {
		t.Fatalf("next event number = %d, want %d — numbering must continue", next, last+1)
	}
}
