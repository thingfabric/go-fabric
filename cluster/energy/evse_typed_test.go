// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTypedEvseServer drives the self-held EnergyEvse server through its
// typed server: Set stores the host's attributes (the charge limit recomputed),
// the state machine's attributes are refused, a host handler replaces
// Disable, an event outside the selection is refused, and OnWrite vetoes
// a controller's write.
func TestTypedEvseServer(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEvse(t, evsedef.FeatureChargingPreferences|evsedef.FeatureSoCReporting)
	basicFunctionality(t, srv)
	s := wrapseam.Wrap[evsedef.Server](srv)
	changes := 0
	defer s.OnChanged(func(context.Context, evsedef.State, contract.Change) { changes++ })()

	if err := s.Set(context.Background(), evsedef.Patch{CircuitCapacity: typedPtr(int64(16000)), StateOfCharge: typedPtr(spec.ValueOf(uint8(40)))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.CircuitCapacity != 16000 || st.StateOfCharge == nil || *st.StateOfCharge != 40 || changes == 0 {
		t.Errorf("state %+v, %d changes", st, changes)
	}
	if err := s.Set(context.Background(), evsedef.Patch{MaximumChargeCurrent: typedPtr(int64(1))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("MaximumChargeCurrent: %v", err)
	}

	disabled := 0
	if err := s.HandleDisable(func(context.Context, evsedef.DisableRequest) (struct{}, error) {
		disabled++
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), evsedef.CmdDisable, nil); err != nil || disabled != 1 {
		t.Errorf("host Disable: %v, %d", err, disabled)
	}
	if err := s.RecordRfid(context.Background(), evsedef.RfidEvent{Uid: []byte{1}}); err == nil {
		t.Error("an Rfid event without the RFID feature went out")
	}

	refusal := errors.New("not now")
	if err := s.OnWrite(func(context.Context, evsedef.State, datatype.AttributeID) error { return refusal }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), evsedef.AttrUserMaximumChargeCurrent, int64(8000)); !errors.Is(err, refusal) {
		t.Errorf("a vetoed write: %v", err)
	}
}
