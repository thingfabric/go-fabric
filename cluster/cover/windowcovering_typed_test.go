// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cover_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/spec"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func ptrOf[T any](v T) *T { return &v }

// typedCovering is the self-held WindowCovering server (a position-aware
// lift at 50 %, no Mover) under its typed server.
func typedCovering(t *testing.T) *wcdef.Server {
	t.Helper()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: cover.ServedFeatures, InitialPositionPercent100ths: 5000})
	if err != nil {
		t.Fatal(err)
	}
	return wrapseam.Wrap[wcdef.Server](srv)
}

func TestWindowCoveringTypedSetGetOnChanged(t *testing.T) {
	t.Parallel()
	s := typedCovering(t)
	var changes [][]datatype.AttributeID
	unsubscribe := s.OnChanged(func(_ context.Context, _ wcdef.State, change contract.Change) {
		changed := change.Attributes
		changes = append(changes, changed)
	})
	defer unsubscribe()

	if err := s.Set(context.Background(), wcdef.Patch{
		CurrentPositionLiftPercent100ths: ptrOf(spec.ValueOf(uint16(2500))),
		TargetPositionLiftPercent100ths:  ptrOf(spec.ValueOf(uint16(2500))),
		OperationalStatus:                ptrOf(wcdef.OperationalStatusBitmap(0)),
	}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if st.CurrentPositionLiftPercent100ths == nil || *st.CurrentPositionLiftPercent100ths != 2500 ||
		st.TargetPositionLiftPercent100ths == nil || *st.TargetPositionLiftPercent100ths != 2500 ||
		st.CurrentPositionLiftPercentage == nil || *st.CurrentPositionLiftPercentage != 25 {
		t.Errorf("state %+v", st)
	}
	want := []datatype.AttributeID{wcdef.AttrCurrentPositionLiftPercentage, wcdef.AttrTargetPositionLiftPercent100ths, wcdef.AttrCurrentPositionLiftPercent100ths}
	if len(changes) != 1 || !slices.Equal(changes[0], want) {
		t.Errorf("changes %v, want [%v]", changes, want)
	}

	// Mode is stored as given and ConfigStatus follows it.
	if err := s.Set(context.Background(), wcdef.Patch{Mode: ptrOf(wcdef.ModeMaintenanceMode)}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()); got.Mode != wcdef.ModeMaintenanceMode || got.ConfigStatus&wcdef.ConfigStatusOperational != 0 {
		t.Errorf("after MaintenanceMode: %+v", got)
	}
	if last := changes[len(changes)-1]; !slices.Equal(last, []datatype.AttributeID{wcdef.AttrConfigStatus, wcdef.AttrMode}) {
		t.Errorf("the Mode change reported %v", last)
	}

	for name, p := range map[string]wcdef.Patch{
		"ConfigStatus (derived)": {ConfigStatus: ptrOf(wcdef.ConfigStatusBitmap(0))},
		"Percentage (derived)":   {CurrentPositionLiftPercentage: ptrOf(spec.ValueOf(uint8(10)))},
		"another Type":           {Type: ptrOf(wcdef.TypeShutter)},
	} {
		if err := s.Set(context.Background(), p); !errors.Is(err, specserver.ErrNotHeld) && !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := s.Get(context.Background()); *got.CurrentPositionLiftPercent100ths != 2500 {
		t.Errorf("a refused patch moved the lift to %d", *got.CurrentPositionLiftPercent100ths)
	}
}

func TestWindowCoveringTypedHandleReplacesTheCommand(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedCovering(t)
	var got []wcdef.GoToLiftPercentageRequest
	if err := s.HandleGoToLiftPercentage(func(_ context.Context, req wcdef.GoToLiftPercentageRequest) (struct{}, error) {
		got = append(got, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	req := wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 1000}
	if _, err := s.Underlying().MatterInvoke(ctx, wcdef.CmdGoToLiftPercentage, req); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != req || *s.Get(context.Background()).CurrentPositionLiftPercent100ths != 5000 {
		t.Errorf("the host's handler saw %v; lift %d", got, *s.Get(context.Background()).CurrentPositionLiftPercent100ths)
	}
	if err := s.HandleGoToLiftPercentage(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterInvoke(ctx, wcdef.CmdGoToLiftPercentage, &req); err != nil {
		t.Fatal(err)
	}
	if lift := *s.Get(context.Background()).CurrentPositionLiftPercent100ths; lift != 1000 || len(got) != 1 {
		t.Errorf("after nil: lift %d, host calls %d", lift, len(got))
	}
	if err := s.HandleGoToTiltPercentage(func(context.Context, wcdef.GoToTiltPercentageRequest) (struct{}, error) {
		return struct{}{}, nil
	}); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a tilt command on a lift: %v", err)
	}
}

func TestWindowCoveringTypedEmitAndOnWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedCovering(t)
	if err := s.Underlying().(specserver.EventEmitting).EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event of a cluster without events: %v", err)
	}
	refusal := errors.New("the installer locked the mode")
	var seen []wcdef.ModeBitmap
	if err := s.OnWrite(func(_ context.Context, next wcdef.State, attrID datatype.AttributeID) error {
		seen = append(seen, next.Mode)
		return refusal
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterWrite(ctx, wcdef.AttrMode, uint64(wcdef.ModeMaintenanceMode)); !errors.Is(err, refusal) {
		t.Fatalf("a vetoed write: %v", err)
	}
	if len(seen) != 1 || seen[0] != wcdef.ModeMaintenanceMode || s.Get(context.Background()).Mode != 0 {
		t.Errorf("the veto saw %v; Mode %v", seen, s.Get(context.Background()).Mode)
	}
}
