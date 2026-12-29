// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// refusingSettings is a settings store whose writes fail while fail is set.
type refusingSettings struct {
	store.Settings
	fail bool
	vals map[string]string
}

func (s *refusingSettings) GetSetting(_ context.Context, k store.SettingKey) (value string, found bool, err error) {
	value, found = s.vals[k.Name()]
	return value, found, nil
}

func (s *refusingSettings) SetSetting(_ context.Context, k store.SettingKey, v string) error {
	if s.fail {
		return errors.New("store down")
	}
	s.vals[k.Name()] = v
	return nil
}

// TestSetDSTOffsetEmptyStoreFailureIsConstraintError: SetDSTOffset with an
// empty list whose store write fails answers CONSTRAINT_ERROR, as its
// non-empty branch does, and reports nothing; the list is emptied in
// memory before the store, as chip's ClearDSTOffset (by_design
// BD-chip-TimeSync-StateBeforePersist).
func TestSetDSTOffsetEmptyStoreFailureIsConstraintError(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	st := &refusingSettings{vals: map[string]string{}}
	srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	var changes [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c.Attributes) })
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}}}); err != nil {
		t.Fatal(err)
	}
	changes = nil
	st.fail = true
	_, err = srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{})
	if got := specserver.StatusOf(err); got != contract.StatusConstraintError {
		t.Errorf("SetDSTOffset([]) with the store down = %v (status %v), want CONSTRAINT_ERROR", err, got)
	}
	if len(changes) != 0 {
		t.Errorf("SetDSTOffset([]) with the store down reported %v", changes)
	}
	st.fail = false
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{}); err != nil {
		t.Errorf("SetDSTOffset([]) with the store up = %v, want SUCCESS", err)
	}
}
