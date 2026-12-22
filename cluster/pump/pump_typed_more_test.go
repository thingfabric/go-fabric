// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"context"
	"errors"
	"testing"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// TestPumpSetChecksBeforeRefusing: SetAttributes checks every value
// against the attribute's type first — a value of the wrong type is
// ErrInvalidValue, an unserved attribute ErrNotServed — and only a valid
// value is refused as not held.
func TestPumpSetChecksBeforeRefusing(t *testing.T) {
	t.Parallel()
	srv := newFull(t, &device{st: pumpdef.State{OperationMode: pumpdef.OperationModeNormal}})
	if err := srv.SetAttributes(context.Background(), specbase.Values{pumpdef.AttrOperationMode: "normal"}); !errors.Is(err, specserver.ErrInvalidValue) || errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("a string OperationMode: %v, want ErrInvalidValue", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7FFF: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v, want ErrNotServed", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{pumpdef.AttrOperationMode: uint8(pumpdef.OperationModeMaximum)}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("a valid OperationMode: %v, want ErrNotHeld", err)
	}
}

// TestPumpSupportedModes: the operation and control modes the feature
// selection offers (SPD, PRSCONST, AUTO and LOCAL in newFull).
func TestPumpSupportedModes(t *testing.T) {
	t.Parallel()
	srv := newFull(t, &device{})
	for m, want := range map[pumpdef.OperationModeEnum]bool{
		pumpdef.OperationModeNormal: true, pumpdef.OperationModeMinimum: true, pumpdef.OperationModeMaximum: true, pumpdef.OperationModeLocal: true,
	} {
		if got := srv.SupportsOperationMode(m); got != want {
			t.Errorf("SupportsOperationMode(%v) = %t, want %t", m, got, want)
		}
	}
	for m, want := range map[pumpdef.ControlModeEnum]bool{
		pumpdef.ControlModeConstantSpeed: true, pumpdef.ControlModeConstantPressure: true, pumpdef.ControlModeAutomatic: true,
		pumpdef.ControlModeConstantFlow: false, pumpdef.ControlModeConstantTemperature: false, pumpdef.ControlModeProportionalPressure: false,
	} {
		if got := srv.SupportsControlMode(m); got != want {
			t.Errorf("SupportsControlMode(%v) = %t, want %t", m, got, want)
		}
	}
}
