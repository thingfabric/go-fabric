// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2024 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type ecoDir struct {
	devices   []ecodef.EcosystemDeviceStruct
	locations []ecodef.EcosystemLocationStruct
}

func (d *ecoDir) EcosystemDevices(context.Context) []ecodef.EcosystemDeviceStruct { return d.devices }

func (d *ecoDir) EcosystemLocations(context.Context) []ecodef.EcosystemLocationStruct {
	return d.locations
}

func ecoPtr[T any](v T) *T { return &v }

func ecoDevice(name string, fabric datatype.FabricIndex) ecodef.EcosystemDeviceStruct {
	return ecodef.EcosystemDeviceStruct{
		DeviceName:        ecoPtr(name),
		OriginalEndpoint:  new(datatype.EndpointNumber(3)),
		BridgedEndpoint:   new(datatype.EndpointNumber(5)),
		DeviceTypes:       []ecodef.DeviceTypeStruct{{DeviceType: 0x0100, Revision: 3}},
		UniqueLocationIds: []string{"kitchen"},
		FabricIndex:       fabric,
	}
}

func ecoLocation(id, name string, fabric datatype.FabricIndex) ecodef.EcosystemLocationStruct {
	return ecodef.EcosystemLocationStruct{
		UniqueLocationId: id,
		LocationDescriptor: ecodef.Locationdesc{
			LocationName: name,
			FloorNumber:  spec.Nullable[int16]{Null: true},
			AreaType:     spec.Nullable[uint8]{Null: true},
		},
		FabricIndex: fabric,
	}
}

// ecoRead reads attrID through MatterRead with ctx, or as a local read
// (the internal subject) for a nil ctx.
func ecoRead(t *testing.T, e *EcosystemInformation, ctx context.Context, attrID datatype.AttributeID) spec.List[spec.Encodable] { //nolint:revive // t first
	t.Helper()
	var (
		v  any
		ok bool
	)
	if ctx == nil {
		v, ok = e.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	} else {
		v, ok = e.MatterRead(ctx, attrID)
	}
	l, isList := v.(spec.List[spec.Encodable])
	if !ok || !isList {
		t.Fatalf("read = %#v (%v)", v, ok)
	}
	return l
}

// TestEcosystemInformationFiltersByFabric: a filtered read sees the
// reading fabric's entries alone (AttributeValueEncoder.h:97-107), an
// unfiltered one and a local one every fabric's. The server returns the
// entries whole; the dispatcher withholds the fabric-sensitive fields of
// another fabric's entry.
func TestEcosystemInformationFiltersByFabric(t *testing.T) {
	t.Parallel()
	dir := &ecoDir{
		devices:   []ecodef.EcosystemDeviceStruct{ecoDevice("Lamp", 1), ecoDevice("Plug", 2)},
		locations: []ecodef.EcosystemLocationStruct{ecoLocation("kitchen", "Kitchen", 2), ecoLocation("hall", "Hall", 1)},
	}
	e := mustNew(NewEcosystemInformation(EcosystemInformationConfig{Version: versiontest.Profile(), Directory: dir}))

	filtered := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	devs := ecoRead(t, e, filtered, ecodef.AttrDeviceDirectory)
	if len(devs) != 1 || *devs[0].(ecodef.EcosystemDeviceStruct).DeviceName != "Lamp" {
		t.Errorf("filtered DeviceDirectory = %#v", devs)
	}
	locs := ecoRead(t, e, filtered, ecodef.AttrLocationDirectory)
	if len(locs) != 1 || locs[0].(ecodef.EcosystemLocationStruct).UniqueLocationId != "hall" {
		t.Errorf("filtered LocationDirectory = %#v", locs)
	}

	unfiltered := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	devs = ecoRead(t, e, unfiltered, ecodef.AttrDeviceDirectory)
	if len(devs) != 2 {
		t.Fatalf("unfiltered DeviceDirectory = %#v", devs)
	}
	// Every entry whole: the dispatcher scopes the fields
	// (endpoint.TopologyDispatcher, im.MaskFabricScoped).
	for _, d := range devs {
		if _, whole := d.(ecodef.EcosystemDeviceStruct); !whole {
			t.Errorf("unfiltered entry = %#v, want it whole", d)
		}
	}

	// A session without a fabric reads nothing filtered.
	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true})
	if devs := ecoRead(t, e, pase, ecodef.AttrDeviceDirectory); len(devs) != 0 {
		t.Errorf("fabric-0 filtered read = %#v", devs)
	}

	local := ecoRead(t, e, contract.WithSubject(context.Background(), contract.InternalSubject()), ecodef.AttrLocationDirectory)
	if len(local) != 2 || local[0].(ecodef.EcosystemLocationStruct).UniqueLocationId != "hall" {
		t.Errorf("local LocationDirectory = %#v, want both, ordered by UniqueLocationId", local)
	}
}

// TestEcosystemInformationAppliesChipBuilderRules leaves out the entries
// connectedhomeip's builders and AddLocationInfo
// (ecosystem-information-server.cpp:271-288) refuse and applies Encode's
// name rule.
func TestEcosystemInformationAppliesChipBuilderRules(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 65)
	noOrig := ecoDevice("a", 1)
	noOrig.OriginalEndpoint = nil
	invalidOrig := ecoDevice("a", 1)
	invalidOrig.OriginalEndpoint = new(datatype.EndpointNumber(0xFFFF))
	noTypes := ecoDevice("a", 1)
	noTypes.DeviceTypes = nil
	longName := ecoDevice(long, 1)
	badFabric := ecoDevice("a", 0)
	tooManyIDs := ecoDevice("a", 1)
	tooManyIDs.UniqueLocationIds = make([]string, 65)
	longID := ecoDevice("a", 1)
	longID.UniqueLocationIds = []string{long}
	unnamed := ecoDevice("", 1)
	unnamed.DeviceNameLastEdit = ecoPtr(uint64(7))
	named := ecoDevice("ok", 1)

	dir := &ecoDir{
		devices: []ecodef.EcosystemDeviceStruct{noOrig, invalidOrig, noTypes, longName, badFabric, tooManyIDs, longID, unnamed, named},
		locations: []ecodef.EcosystemLocationStruct{
			ecoLocation("", "Empty id", 1),
			ecoLocation(long, "Long id", 1),
			ecoLocation("a", "", 1),
			ecoLocation("b", strings.Repeat("n", 129), 1),
			ecoLocation("c", "Bad fabric", 255),
			ecoLocation("d", "First", 1),
			ecoLocation("d", "Duplicate", 1),
			ecoLocation("d", "Other fabric", 2),
		},
	}
	e := mustNew(NewEcosystemInformation(EcosystemInformationConfig{Version: versiontest.Profile(), Directory: dir}))
	devs := ecoRead(t, e, nil, ecodef.AttrDeviceDirectory)
	if len(devs) != 2 {
		t.Fatalf("DeviceDirectory = %#v, want the two valid entries", devs)
	}
	if d := devs[0].(ecodef.EcosystemDeviceStruct); d.DeviceName != nil || d.DeviceNameLastEdit != nil {
		t.Errorf("unnamed device sent a name or its edit time: %#v", d)
	}
	if d := devs[1].(ecodef.EcosystemDeviceStruct); d.DeviceNameLastEdit == nil || *d.DeviceNameLastEdit != 0 {
		t.Errorf("named device's DeviceNameLastEdit = %v, want 0", d.DeviceNameLastEdit)
	}
	locs := ecoRead(t, e, nil, ecodef.AttrLocationDirectory)
	if len(locs) != 2 || locs[0].(ecodef.EcosystemLocationStruct).LocationDescriptor.LocationName != "First" ||
		locs[1].(ecodef.EcosystemLocationStruct).FabricIndex != 2 {
		t.Errorf("LocationDirectory = %#v", locs)
	}
	// Every valid entry encodes and decodes through the generated codec.
	if _, err := ecodef.Definition(versiontest.Profile()).Attribute(ecodef.AttrDeviceDirectory).Decode(spectest.Decode(t, spectest.Encode(t, devs))); err != nil {
		t.Errorf("DeviceDirectory does not decode: %v", err)
	}
	if _, err := ecodef.Definition(versiontest.Profile()).Attribute(ecodef.AttrLocationDirectory).Decode(spectest.Decode(t, spectest.Encode(t, locs))); err != nil {
		t.Errorf("LocationDirectory does not decode: %v", err)
	}
}

func TestEcosystemInformationDirectoryChanged(t *testing.T) {
	t.Parallel()
	e := mustNew(NewEcosystemInformation(EcosystemInformationConfig{Version: versiontest.Profile(), Directory: &ecoDir{}}))
	var got []datatype.AttributeID
	e.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; got = append(got, ids...) })
	before := e.MatterDataVersion()
	e.DirectoryChanged(context.Background())
	if e.MatterDataVersion() == before {
		t.Error("data version did not move")
	}
	if len(got) != 2 {
		t.Errorf("changed attributes = %v", got)
	}
	if _, err := e.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ecodef.AttrDeviceDirectory, nil); err == nil {
		t.Error("write accepted")
	}
}
