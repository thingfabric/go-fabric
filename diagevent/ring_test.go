// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagevent

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

func at(sec int) time.Time { return time.Date(2026, 8, 15, 12, 0, sec, 0, time.UTC) }

// TestTheRingKeepsTheNewestAndDropsTheOldest pins the property the
// whole thing exists for.
//
// A pairing attempt that fails produces its trace in the seconds around
// the failure. A buffer that fills up and then refuses new entries keeps
// the boot noise and drops exactly the part an operator opened the page
// to see.
func TestTheRingKeepsTheNewestAndDropsTheOldest(t *testing.T) {
	t.Parallel()

	r := NewRing(3)
	for i := range 5 {
		r.Record(context.Background(), Event{At: at(i), Kind: KindPairing, Message: string(rune('a' + i))})
	}

	got := r.Snapshot()
	if len(got) != 3 {
		t.Fatalf("ring holds %d events, want its capacity of 3", len(got))
	}
	// Newest first: an operator reads the top of the list.
	for i, want := range []string{"e", "d", "c"} {
		if got[i].Message != want {
			t.Errorf("entry %d = %q, want %q (newest first)", i, got[i].Message, want)
		}
	}
}

// TestAnUnwiredRingIsSilentRatherThanFatal keeps the diagnostic from
// becoming a liability.
//
// The ring is optional: a daemon built without it, or a test that never
// wires one, still runs the wire paths that record into it. Recording
// through a nil ring has to be a no-op, because the alternative is a
// panic on a Matter receive path taken for every packet.
func TestAnUnwiredRingIsSilentRatherThanFatal(t *testing.T) {
	t.Parallel()

	var r *Ring
	r.Record(context.Background(), Event{Kind: KindPairing, Message: "ignored"})
	if got := r.Snapshot(); len(got) != 0 {
		t.Errorf("a nil ring returned %d events", len(got))
	}
}

// TestRecordingIsSafeUnderConcurrentWireTraffic pins the property that
// makes it usable where it has to be used.
//
// The recording points sit on the receive path, which is concurrent by
// construction: several exchanges are decoded at once. A ring that needs
// the caller to serialise access would either be wired in the wrong
// places or corrupt under load.
func TestRecordingIsSafeUnderConcurrentWireTraffic(t *testing.T) {
	t.Parallel()

	r := NewRing(64)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r.Record(context.Background(), Event{At: at(i), Kind: KindSession, Message: "concurrent"})
			_ = r.Snapshot()
		}(i)
	}
	wg.Wait()

	if got := len(r.Snapshot()); got != 32 {
		t.Errorf("ring holds %d events after 32 concurrent records, want 32", got)
	}
}

// TestACapacityBelowOneStillProducesAUsableRing guards the wiring
// mistake that would otherwise disable the diagnostic silently: a
// zero-valued capacity from an unset config field.
func TestACapacityBelowOneStillProducesAUsableRing(t *testing.T) {
	t.Parallel()

	for _, capacity := range []int{0, -1} {
		r := NewRing(capacity)
		r.Record(context.Background(), Event{At: at(0), Kind: KindPairing, Message: "kept"})
		if got := r.Snapshot(); len(got) != 1 {
			t.Errorf("NewRing(%d) dropped the only event; a misconfigured capacity must not "+
				"silently switch the diagnostic off", capacity)
		}
	}
}

// TestSnapshotIsACopy keeps a reader from mutating the ring's own
// storage — the REST handler serialises what it gets while the receive
// path keeps recording into it.
func TestSnapshotIsACopy(t *testing.T) {
	t.Parallel()

	r := NewRing(4)
	r.Record(context.Background(), Event{At: at(0), Kind: KindPairing, Message: "original"})
	snap := r.Snapshot()
	snap[0].Message = "mutated"

	if again := r.Snapshot(); again[0].Message != "original" {
		t.Errorf("mutating a snapshot changed the ring: %q", again[0].Message)
	}
}

// TestSetClockStampsUnstampedEvents: an event recorded without At takes
// the ring's clock; one with At keeps it; nil restores the system clock
// and a nil ring ignores the call.
func TestSetClockStampsUnstampedEvents(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	r.SetClock(clocktest.New(at(7)))
	r.Record(context.Background(), Event{})
	r.Record(context.Background(), Event{At: at(1)})
	got := r.Snapshot()
	if len(got) != 2 || !slices.ContainsFunc(got, func(e Event) bool { return e.At.Equal(at(7)) }) || !slices.ContainsFunc(got, func(e Event) bool { return e.At.Equal(at(1)) }) {
		t.Fatalf("stamps %v", got)
	}
	r.SetClock(nil)
	r.Record(context.Background(), Event{})
	if !slices.ContainsFunc(r.Snapshot(), func(e Event) bool { return e.At.After(at(59)) }) {
		t.Fatal("SetClock(nil) did not restore the system clock")
	}
	var nilRing *Ring
	nilRing.SetClock(clocktest.New(at(0)))
}

// TestObserve: an observer sees every event recorded after it registered,
// stamped as the ring stores it and in registration order; it may read
// and record into the ring (it runs outside the lock); its copy of
// Detail is its own; unsubscribe stops it; a nil ring never calls it.
func TestObserve(t *testing.T) {
	r := NewRing(4)
	r.Record(context.Background(), Event{Message: "before"})
	var order []string
	var seen []Event
	stopFirst := r.Observe(func(_ context.Context, e Event) {
		order = append(order, "first")
		seen = append(seen, e)
		if len(r.Snapshot()) == 0 {
			t.Error("the observer reads an empty ring")
		}
		if e.Detail != nil {
			e.Detail["changed"] = "yes"
		}
		if e.Message == "trigger" {
			r.Record(context.Background(), Event{Message: "nested"})
		}
	})
	r.Observe(func(context.Context, Event) { order = append(order, "second") })
	r.Record(context.Background(), Event{Message: "trigger", Detail: map[string]string{"k": "v"}})
	if len(seen) != 2 || seen[0].Message != "trigger" || seen[1].Message != "nested" {
		t.Fatalf("seen %+v", seen)
	}
	if seen[0].At.IsZero() || seen[0].Severity != SeverityInfo {
		t.Errorf("the observer's event is not stamped: %+v", seen[0])
	}
	if got := r.Snapshot()[1].Detail; got["changed"] != "" {
		t.Errorf("the observer changed the ring's Detail: %v", got)
	}
	if len(order) < 2 || order[0] != "first" {
		t.Errorf("order %v", order)
	}
	stopFirst()
	r.Record(context.Background(), Event{Message: "after"})
	if len(seen) != 2 {
		t.Errorf("an unsubscribed observer saw %d events", len(seen))
	}
	var nilRing *Ring
	nilRing.Observe(func(context.Context, Event) { t.Error("a nil ring called its observer") })()
	r.Observe(nil)()
}

// TestRecordKeepsItsOwnDetail: the ring's entry does not share the
// caller's Detail map (review II, W2-conc-13). Before, Record stored the
// map by reference, so a caller that reused or changed it after the call
// rewrote the recorded event — and raced a reader of Snapshot.
func TestRecordKeepsItsOwnDetail(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	detail := map[string]string{"peer": "fd11::1", "session_id": "7"}
	r.Record(context.Background(), Event{At: at(1), Kind: KindSession, Message: "opened", Detail: detail})
	detail["peer"] = "changed after Record"
	delete(detail, "session_id")
	detail["added"] = "after Record"

	got := r.Snapshot()
	if len(got) != 1 {
		t.Fatalf("Snapshot holds %d events, want 1", len(got))
	}
	want := map[string]string{"peer": "fd11::1", "session_id": "7"}
	if len(got[0].Detail) != len(want) || got[0].Detail["peer"] != want["peer"] || got[0].Detail["session_id"] != want["session_id"] {
		t.Errorf("recorded Detail = %v after the caller changed its map, want %v", got[0].Detail, want)
	}
}

// TestSnapshotDetailIsACopy: a snapshot's Detail maps are the caller's —
// changing one leaves the ring's entry, and every later snapshot, as it
// was recorded. Record and the observers already hand out copies; the
// snapshot handed out the ring's own maps.
func TestSnapshotDetailIsACopy(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	r.Record(context.Background(), Event{Kind: "session.closed", Message: "closed", Detail: map[string]string{"session_id": "7"}})
	r.Record(context.Background(), Event{Kind: "plain", Message: "no detail"})

	first := r.Snapshot()
	if len(first) != 2 {
		t.Fatalf("snapshot holds %d events, want 2", len(first))
	}
	first[1].Detail["session_id"] = "changed"
	first[1].Detail["added"] = "by the caller"

	second := r.Snapshot()
	if got := second[1].Detail; len(got) != 1 || got["session_id"] != "7" {
		t.Fatalf("the ring's entry changed with the caller's snapshot: %v", got)
	}
	if second[0].Detail != nil {
		t.Fatalf("an event recorded without Detail has %v", second[0].Detail)
	}
}

// TestDetailKeysAreTheirNames pins the session-event detail keys: a host
// reading the ring matches them as text, so a renamed constant is a
// break, not a refactor.
func TestDetailKeysAreTheirNames(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		DetailPeer:        "peer",
		DetailSessionID:   "session_id",
		DetailFabricIndex: "fabric_index",
	} {
		if got != want {
			t.Errorf("detail key %q, want %q", got, want)
		}
	}
}

// TestForgetFabricRemovesOnlyThatIndex (R3-sec-3403, decision 578): the
// removed fabric's index leaves every held event that names it; the
// events stay, with their other details, and another fabric's index and
// an event without one are untouched. Index 0 and a nil ring change
// nothing.
func TestForgetFabricRemovesOnlyThatIndex(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	r.Record(context.Background(), Event{Message: "a", Detail: map[string]string{DetailFabricIndex: "2", DetailPeer: "p-a"}})
	r.Record(context.Background(), Event{Message: "c", Detail: map[string]string{DetailFabricIndex: "3", DetailPeer: "p-c"}})
	r.Record(context.Background(), Event{Message: "none", Detail: map[string]string{DetailPeer: "p-pase"}})
	r.Record(context.Background(), Event{Message: "a2", Detail: map[string]string{DetailFabricIndex: "2"}})
	before := r.Snapshot()

	r.ForgetFabric(0)
	(*Ring)(nil).ForgetFabric(2)
	if got := r.Snapshot(); !reflect.DeepEqual(got, before) {
		t.Fatalf("ForgetFabric(0) changed the ring: %v", got)
	}

	r.ForgetFabric(2)
	got := map[string]map[string]string{}
	for _, e := range r.Snapshot() {
		got[e.Message] = e.Detail
	}
	want := map[string]map[string]string{
		"a":    {DetailPeer: "p-a"},
		"c":    {DetailFabricIndex: "3", DetailPeer: "p-c"},
		"none": {DetailPeer: "p-pase"},
		"a2":   {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after ForgetFabric(2): %v, want %v", got, want)
	}
	// A snapshot taken before keeps what it was handed.
	for _, e := range before {
		if e.Message == "a" && e.Detail[DetailFabricIndex] != "2" {
			t.Fatal("ForgetFabric changed a snapshot handed out before it")
		}
	}
}

// TestForgetFabricUnderConcurrentRecording runs ForgetFabric beside
// Record and Snapshot; -race holds it. An observer is registered, so
// Record hands its event over outside the ring's lock while ForgetFabric
// strips the key: an in-place delete on the entry's map would be a
// concurrent map clone and write — a runtime fatal, -race or not.
func TestForgetFabricUnderConcurrentRecording(t *testing.T) {
	t.Parallel()
	r := NewRing(8)
	r.Observe(func(_ context.Context, e Event) { _ = e.Detail[DetailFabricIndex] })
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 200 {
				switch (g + i) % 3 {
				case 0:
					r.Record(context.Background(), Event{Message: "x", Detail: map[string]string{DetailFabricIndex: "2"}})
				case 1:
					for _, e := range r.Snapshot() {
						_ = e.Detail[DetailFabricIndex]
					}
				default:
					r.ForgetFabric(2)
				}
			}
		})
	}
	wg.Wait()
	// After the race, a last ForgetFabric must still strip every entry
	// and keep the events themselves: the ring is full (8 of ~267
	// records) and no entry may carry the forgotten index.
	r.ForgetFabric(2)
	snap := r.Snapshot()
	if len(snap) != 8 {
		t.Fatalf("Snapshot holds %d events, want the ring's 8", len(snap))
	}
	for i, e := range snap {
		if e.Message != "x" {
			t.Errorf("event %d message %q, want %q", i, e.Message, "x")
		}
		if v, ok := e.Detail[DetailFabricIndex]; ok {
			t.Errorf("event %d still carries %s=%q after ForgetFabric(2)", i, DetailFabricIndex, v)
		}
	}
}

// TestRecordWithANilContextStillNotifies: an optional call site that has
// no context records anyway; its observers get a non-nil context with no
// values and no cancellation.
func TestRecordWithANilContextStillNotifies(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	var got context.Context
	r.Observe(func(ctx context.Context, _ Event) { got = ctx })
	r.Record(nil, Event{At: at(1), Kind: KindPairing}) //nolint:staticcheck // the nil ctx is the case under test
	if got == nil {
		t.Fatal("the observer got a nil context")
	}
	if got.Done() != nil {
		t.Fatal("the observer's context is cancellable")
	}
}
