// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// typedEcoDir is a directory with one device.
type typedEcoDir struct{}

func (typedEcoDir) EcosystemDevices(context.Context) []ecodef.EcosystemDeviceStruct {
	return []ecodef.EcosystemDeviceStruct{{
		BridgedEndpoint: new(datatype.EndpointNumber(2)), OriginalEndpoint: new(datatype.EndpointNumber(3)), DeviceTypes: []ecodef.DeviceTypeStruct{{DeviceType: 0x0100, Revision: 1}},
		UniqueLocationIds: []string{}, UniqueLocationIdsLastEdit: 1, FabricIndex: 1,
	}}
}

func (typedEcoDir) EcosystemLocations(context.Context) []ecodef.EcosystemLocationStruct { return nil }

// TestTypedEcosystemInformationServer drives core.EcosystemInformation
// through its optional interfaces: both lists are the directory's (Set
// refuses them as not held), the directory's change reaches OnChanged, and
// a handler and an event are refused (the cluster has neither).
func TestTypedEcosystemInformationServer(t *testing.T) {
	t.Parallel()
	e := mustNew(core.NewEcosystemInformation(core.EcosystemInformationConfig{Version: versiontest.Profile(), Directory: typedEcoDir{}}))
	s := wrapseam.Wrap[ecodef.Server](e)

	if err := e.SetAttributes(context.Background(), specbase.Values{ecodef.AttrDeviceDirectory: []ecodef.EcosystemDeviceStruct{}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set DeviceDirectory: %v, want ErrNotHeld", err)
	}
	if err := s.Set(context.Background(), ecodef.Patch{}); err != nil {
		t.Errorf("an empty patch: %v", err)
	}
	var changed [][]datatype.AttributeID
	unsubscribe := s.OnChanged(func(_ context.Context, _ ecodef.State, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})
	defer unsubscribe()
	e.DirectoryChanged(context.Background())
	if len(changed) != 1 || len(changed[0]) != 2 {
		t.Errorf("OnChanged %v", changed)
	}
	if err := e.Handle(0x00, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle: %v, want ErrNotAccepted", err)
	}
	if err := e.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("EmitEvent: %v, want ErrNotEmitted", err)
	}
	if err := s.OnWrite(func(context.Context, ecodef.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Errorf("OnWrite: %v", err)
	}
}
