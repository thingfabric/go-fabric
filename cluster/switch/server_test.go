// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package switchserver

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestNewRefusesWhatTheModelRefuses: the definition's feature conformance,
// "min 2" of NumberOfPositions and MultiPressMax, and a neutral position or
// a start position outside the positions.
func TestNewRefusesWhatTheModelRefuses(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]Config{
		"LS and MS":             {Version: versiontest.Profile(), Features: swdef.FeatureLatchingSwitch | swdef.FeatureMomentarySwitch},
		"neither LS nor MS":     {Version: versiontest.Profile()},
		"MSR with AS":           {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureActionSwitch | swdef.FeatureMomentarySwitchMultiPress},
		"one position":          {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch, NumberOfPositions: 1},
		"MultiPressMax 1":       {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchMultiPress, MultiPressMax: 1},
		"start out of range":    {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch, CurrentPosition: 2},
		"neutral out of range":  {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch, MomentaryNeutralPosition: 2},
		"AS without MSM (M/AS)": {Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureActionSwitch},
	} {
		if _, err := New(cfg); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: err = %v, want ErrConfig", name, err)
		}
	}
}

// TestDefaultsAreMatterJSs: the State defaults (SwitchServer.ts:14-15,
// :465-475) and the attributes they serve.
func TestDefaultsAreMatterJSs(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress})
	if err != nil {
		t.Fatal(err)
	}
	if s.longPressDelay != 2*time.Second || s.multiPressDelay != 300*time.Millisecond || s.debounceDelay != 0 {
		t.Errorf("delays = %v / %v / %v, want 2s / 300ms / none", s.longPressDelay, s.multiPressDelay, s.debounceDelay)
	}
	for id, want := range map[datatype.AttributeID]uint8{swdef.AttrNumberOfPositions: 2, swdef.AttrCurrentPosition: 0, swdef.AttrMultiPressMax: 2} {
		if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %d", id, v, ok, want)
		}
	}
	if fm, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(0x1E) {
		t.Errorf("FeatureMap = %v, want 0x1E", fm)
	}
	s.SetLongPressDelay(0)
	s.SetMultiPressDelay(0)
	if s.longPressDelay != DefaultLongPressDelay || s.multiPressDelay != DefaultMultiPressDelay {
		t.Error("a zero delay is not the default")
	}
	s.SetEndpoint(7)
	if s.Endpoint() != 7 {
		t.Errorf("Endpoint = %d, want 7", s.Endpoint())
	}
}

// TestServerMatchesTheGeneratedDefinition holds the server's lists to the
// definition for five feature selections: a latching switch, and momentary
// ones up to long press, multi-press and the action switch.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for _, f := range []swdef.Feature{
		swdef.FeatureLatchingSwitch,
		swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease,
		swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress,
		swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress,
		swdef.FeatureMomentarySwitch | swdef.FeatureActionSwitch | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress,
	} {
		s, err := New(Config{Version: versiontest.Profile(), Features: f})
		if err != nil {
			t.Fatal(err)
		}
		spectest.CheckServer(t, s, swdef.Definition(versiontest.Profile()), uint32(f))
	}
}

// TestWireWriteIsRefused: every Switch attribute is "R V"; a controller's
// write of CurrentPosition answers UNSUPPORTED_WRITE and changes nothing
// (matter.js answers it by limits.writable, before it reaches the state,
// AttributeWriteResponse.ts:238-241 at 2fc8945be).
func TestWireWriteIsRefused(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), swdef.AttrCurrentPosition, uint64(1))
	var st interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &st) || st.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Fatalf("write = %v, want UNSUPPORTED_WRITE", err)
	}
	if s.CurrentPosition() != 0 {
		t.Fatal("a refused write moved CurrentPosition")
	}
}

// emitted records the events a server emits, by id.
type emitted struct {
	ids      []datatype.EventID
	payloads []any
	eps      []datatype.EndpointNumber
}

func (e *emitted) MatterEmitEvent(_ context.Context, ep datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, data any, prio contract.EventPriority) {
	if prio != contract.EventPriorityInfo {
		panic("every Switch event is info")
	}
	e.ids = append(e.ids, id)
	e.payloads = append(e.payloads, data)
	e.eps = append(e.eps, ep)
}

// TestGesturesEmitAndMoveTheCurrentPosition: the gesture input emits the
// narrated event, gated by the feature selection, and moves CurrentPosition
// to the pressed position and back to the neutral one.
func TestGesturesEmitAndMoveTheCurrentPosition(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease, Endpoint: 4})
	if err != nil {
		t.Fatal(err)
	}
	var changed [][]datatype.AttributeID
	s.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})
	e := &emitted{}
	s.SetMatterEventEmitter(e)

	if err := s.FireInitialPress(context.Background(), 1); err != nil {
		t.Fatalf("FireInitialPress: %v", err)
	}
	if s.CurrentPosition() != 1 {
		t.Fatalf("CurrentPosition after InitialPress = %d, want 1", s.CurrentPosition())
	}
	// No MSL: dropped, and said so; the release still moves CurrentPosition
	// back.
	if err := s.FireLongPress(context.Background(), 1); !errors.Is(err, ErrEventNotServed) {
		t.Errorf("FireLongPress without MSL = %v, want ErrEventNotServed", err)
	}
	if err := s.FireLongRelease(context.Background(), 1); !errors.Is(err, ErrEventNotServed) {
		t.Errorf("FireLongRelease without MSL = %v, want ErrEventNotServed", err)
	}
	if err := s.FireInitialPress(context.Background(), 1); err != nil {
		t.Fatalf("FireInitialPress: %v", err)
	}
	if err := s.FireShortRelease(context.Background(), 1); err != nil {
		t.Fatalf("FireShortRelease: %v", err)
	}
	if s.CurrentPosition() != 0 {
		t.Fatalf("CurrentPosition after the release = %d, want 0", s.CurrentPosition())
	}
	want := []datatype.EventID{swdef.EventInitialPress, swdef.EventInitialPress, swdef.EventShortRelease}
	if !slices.Equal(e.ids, want) {
		t.Fatalf("events %v, want %v", e.ids, want)
	}
	if e.eps[0] != 4 || e.payloads[0] != (swdef.InitialPressEvent{NewPosition: 1}) {
		t.Errorf("first event %v on %d", e.payloads[0], e.eps[0])
	}
	if len(changed) != 4 {
		t.Errorf("%d CurrentPosition changes reported, want 4 (1, 0, 1, 0)", len(changed))
	}
	// A position input continues from the gestures' position.
	if err := s.SetCurrentPosition(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if e.ids[len(e.ids)-1] != swdef.EventInitialPress {
		t.Error("a press after the gestures reported no InitialPress")
	}
	// A gesture position outside the range emits but does not move.
	if err := s.FireInitialPress(context.Background(), 9); err != nil {
		t.Fatalf("FireInitialPress(9): %v", err)
	}
	if s.CurrentPosition() != 1 {
		t.Error("an out-of-range gesture moved CurrentPosition")
	}
}

// TestTimersRunOnTheSystemClock: with no Clock the timers are the system's.
func TestTimersRunOnTheSystemClock(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress, LongPressDelay: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan uint32, 4)
	s.SetMatterEventEmitter(emitFunc(func(id uint32) { got <- id }))
	s.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	if err := s.SetCurrentPosition(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	for _, want := range []datatype.EventID{swdef.EventInitialPress, swdef.EventLongPress} {
		select {
		case id := <-got:
			if datatype.EventID(id) != want {
				t.Fatalf("event 0x%02X, want 0x%02X", id, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no event 0x%02X", want)
		}
	}
}

type emitFunc func(id uint32)

func (f emitFunc) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, _ any, _ contract.EventPriority) {
	f(uint32(id))
}

// TestStaleTimerRunDoesNothing: a timer run that began before its timer was
// stopped finds a newer generation and returns.
func TestStaleTimerRunDoesNothing(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(0, 0))
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	s.mu.Lock()
	s.startTimer(context.Background(), &s.longPressTimer, time.Second, func(context.Context) { ran = true })
	s.longPressTimer.gen++ // stopped after its run began
	s.mu.Unlock()
	clk.Advance(time.Second)
	if ran {
		t.Fatal("a stale timer run went ahead")
	}
}

// TestInputsWhileADeliveryRuns: an input on another goroutine does not wait
// for the delivery that is running; its events follow that delivery's, in
// the order the inputs were decided, on the goroutine that delivers.
func TestInputsWhileADeliveryRuns(t *testing.T) {
	d := newDevice(t, swdef.FeatureLatchingSwitch)
	d.s.setNumberOfPositions(3)
	events := d.catch()
	d.during(latched(1), func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.set(2)
			d.set(0)
		}()
		<-done // returned while this delivery still runs
		d.expectState(t, "currentPosition", 0)
	})
	d.set(1)
	events.expect(t, latched(1), cur(0, 1), latched(2), cur(1, 2), latched(0), cur(2, 0))
}

// TestConcurrentInputs: positions, gestures, resets and timers of many
// goroutines leave the server with its positions agreed (the race detector
// judges the rest).
func TestConcurrentInputs(t *testing.T) {
	clk := clocktest.New(time.Unix(0, 0))
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress, Clock: clk, DebounceDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 100 {
				switch (g + i) % 4 {
				case 0:
					_ = s.SetRawPosition(t.Context(), uint8(i%2))
				case 1:
					_ = s.SetCurrentPosition(t.Context(), uint8(i%2))
				case 2:
					_ = s.FireInitialPress(t.Context(), 1)
				default:
					clk.Advance(time.Millisecond)
				}
			}
			s.ResetState(t.Context())
		})
	}
	wg.Wait()
	s.ResetState(t.Context())
	if v, _ := s.Value(swdef.AttrCurrentPosition); v != s.CurrentPosition() || s.RawPosition() != s.CurrentPosition() {
		t.Fatalf("reported %v, current %d, raw %d", v, s.CurrentPosition(), s.RawPosition())
	}
}

// TestAPanickingEmitterLeavesTheRest: the panic reaches the input's caller;
// what the input still had to tell goes out with the next one, in order.
func TestAPanickingEmitterLeavesTheRest(t *testing.T) {
	t.Parallel()
	d := newDevice(t, swdef.FeatureLatchingSwitch)
	events := d.catch()
	events.during, events.actor = cur(0, 1), func() { panic("listener") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		d.set(1)
	}()
	d.set(0)
	first := slices.Clone(events.events)
	if n := len(first); n == 0 || !slices.Contains(first, latched(1)) || !slices.Contains(first, latched(0)) ||
		slices.Index(first, latched(1)) > slices.Index(first, latched(0)) {
		t.Fatalf("events %q, want both latches in order", first)
	}
}
