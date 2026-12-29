// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

type nopEmitter struct{ n int }

func (e *nopEmitter) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	e.n++
}

func lightingServer(t *testing.T, sink onoff.Sink) *onoff.Server {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink, TimeSource: newFakeClock()})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestTypedOnOffServer is the typed server's one shape over onoff.Server:
// Set stores and reports without the sink, a host handler replaces the
// command (the server's state does not move, the sink is not told) and nil
// hands it back, OnOff defines no event, OnWrite vetoes a controller's
// write before it is stored.
func TestTypedOnOffServer(t *testing.T) {
	t.Parallel()
	sink := &recSink{}
	srv := lightingServer(t, sink)
	s := wrapseam.Wrap[onoffdef.Server](srv)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var changed [][]datatype.AttributeID
	defer s.OnChanged(func(_ context.Context, _ onoffdef.State, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})()
	on := true
	if err := s.Set(context.Background(), onoffdef.Patch{OnOff: &on, OnTime: new(uint16(5))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); !st.OnOff || st.OnTime != 5 {
		t.Errorf("state %+v", st)
	}
	if len(changed) != 1 || !slices.Contains(changed[0], onoffdef.AttrOnOff) || len(sink.calls) != 0 {
		t.Errorf("changes %v, sink %v", changed, sink.calls)
	}
	if err := s.Set(context.Background(), onoffdef.Patch{OffWaitTime: new(uint16(1)), StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffEnum(9)))}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("an out-of-range StartUpOnOff: %v", err)
	}
	if st := s.Get(context.Background()); st.OffWaitTime != 0 {
		t.Errorf("a refused patch stored OffWaitTime %d", st.OffWaitTime)
	}

	toggled := 0
	if err := s.HandleToggle(func(context.Context, onoffdef.ToggleRequest) (struct{}, error) { toggled++; return struct{}{}, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdToggle, nil); err != nil {
		t.Fatal(err)
	}
	if toggled != 1 || !s.Get(context.Background()).OnOff || len(sink.calls) != 0 {
		t.Errorf("host Toggle: called %d, OnOff %t, sink %v", toggled, s.Get(context.Background()).OnOff, sink.calls)
	}
	if err := s.HandleToggle(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdToggle, nil); err != nil {
		t.Fatal(err)
	}
	if s.Get(context.Background()).OnOff {
		t.Error("the server's own Toggle did not run after nil")
	}

	em := &nopEmitter{}
	srv.SetMatterEventEmitter(em)
	if err := srv.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) || em.n != 0 {
		t.Errorf("EmitEvent: %v, emitted %d", err, em.n)
	}

	refusal := errors.New("not now")
	if err := s.OnWrite(func(_ context.Context, next onoffdef.State, attrID datatype.AttributeID) error {
		if attrID == onoffdef.AttrOnTime && next.OnTime > 100 {
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := s.Get(context.Background()).OnTime
	if _, err := srv.MatterWrite(ctx, onoffdef.AttrOnTime, uint64(200)); !errors.Is(err, refusal) {
		t.Errorf("vetoed write: %v", err)
	}
	if s.Get(context.Background()).OnTime != before {
		t.Errorf("a vetoed write stored OnTime %d", s.Get(context.Background()).OnTime)
	}
}

// TestHandleRefusesAnUnacceptedCommand: Toggle with OFFONLY is not
// accepted, so its handler is refused at registration.
func TestHandleRefusesAnUnacceptedCommand(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureOffOnly})
	if err != nil {
		t.Fatal(err)
	}
	if err := wrapseam.Wrap[onoffdef.Server](srv).HandleToggle(func(context.Context, onoffdef.ToggleRequest) (struct{}, error) { return struct{}{}, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Toggle with OFFONLY: %v", err)
	}
}

// TestOnWithTimedOffTakesAPointer: the generated request by pointer is the
// request; a nil pointer is INVALID_COMMAND.
func TestOnWithTimedOffTakesAPointer(t *testing.T) {
	t.Parallel()
	srv := lightingServer(t, nil)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, &onoffdef.OnWithTimedOffRequest{OnTime: 3}); err != nil {
		t.Fatal(err)
	}
	if !srv.OnOff() {
		t.Error("OnWithTimedOff by pointer left the light off")
	}
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, (*onoffdef.OnWithTimedOffRequest)(nil)); err == nil {
		t.Error("a nil request accepted")
	}
}
