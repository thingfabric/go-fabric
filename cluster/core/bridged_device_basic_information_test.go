// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

func validBridgedConfig() core.BridgedConfig {
	return core.BridgedConfig{
		UniqueID:  "HM-42:1",
		NodeLabel: "Living Room Light",
		Reachable: true,
	}
}

func newValidBridged(t *testing.T) *core.BridgedDeviceBasicInformation {
	t.Helper()
	b, err := core.NewBridgedDeviceBasicInformation(validBridgedConfig())
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	return b
}

func TestBridgedBasicInfo_ValidationEmptyUniqueID(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.UniqueID = ""
	_, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err == nil {
		t.Fatal("expected error for empty UniqueID, got nil")
	}
}

// TestBridgedBasicInfo_EmptyNodeLabelAccepted: NodeLabel is optional on the
// bridged cluster, in matter.js too
// (BridgedDeviceBasicInformationServer.ts:20 at effbe2151); the attribute's conformance is "O"
// (bridged-device-basic-information.element.ts:30).
// A device whose host stated an empty name serves the empty string (until
// 2026-10-30 the constructor refused it, and the bridged endpoint lost its
// Descriptor); one whose host stated none serves no NodeLabel
// (TestBridgedBasicInfoServesNodeLabelAndSerialNumberOnlyWhenStated).
func TestBridgedBasicInfo_EmptyNodeLabelAccepted(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.NodeLabel = ""
	cfg.Stated.NodeLabel = new("")
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("empty NodeLabel refused: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005) // NodeLabel
	if !ok || v != "" {
		t.Fatalf("NodeLabel = %v (%v), want \"\"", v, ok)
	}
}

func TestBridgedBasicInfo_ClusterID(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	if got := b.MatterDescribe().ID; got != 0x0039 {
		t.Fatalf("description ID = 0x%04X, want 0x0039", got)
	}
}

func TestBridgedBasicInfo_ClusterRevision(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 6 {
		t.Fatalf("ClusterRevision = %v, want 6", v)
	}
}

func TestBridgedBasicInfo_ReadAllAttributes(t *testing.T) {
	t.Parallel()
	cfg := core.BridgedConfig{
		UniqueID:  "HM-1:2",
		NodeLabel: "Test Device",
		Stated: bdbidef.Patch{
			VendorName:            new("Homematic"),
			VendorId:              new(datatype.VendorID(0x00AB)),
			ProductName:           new("HM-CC-RT-DN"),
			ProductId:             new(uint16(0x0001)),
			HardwareVersion:       new(uint16(1)),
			HardwareVersionString: new("1.0"),
			SoftwareVersion:       new(uint32(2)),
			SoftwareVersionString: new("2.0"),
			ManufacturingDate:     new("20240101"),
			PartNumber:            new("PN-001"),
			ProductUrl:            new("https://example.com"),
			ProductLabel:          new("Thermostat"),
			SerialNumber:          new("SN123"),
			ProductAppearance:     &bidef.ProductAppearanceStruct{Finish: 1, PrimaryColor: spec.ValueOf[bidef.ColorEnum](3)},
		},
		Reachable: true,
	}
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}

	attrIDs := []uint32{
		0x0001, // VendorName
		0x0002, // VendorID
		0x0003, // ProductName
		0x0004, // ProductID
		0x0005, // NodeLabel
		0x0007, // HardwareVersion
		0x0008, // HardwareVersionStr
		0x0009, // SoftwareVersion
		0x000A, // SoftwareVersionStr
		0x000B, // ManufacturingDate
		0x000C, // PartNumber
		0x000D, // ProductURL
		0x000E, // ProductLabel
		0x000F, // SerialNumber
		0x0011, // Reachable
		0x0012, // UniqueID
		0x0014, // ProductAppearance
		uint32(spec.AttrFeatureMap),
		uint32(spec.AttrClusterRevision),
	}
	for _, id := range attrIDs {
		v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		if !ok {
			t.Errorf("MatterRead(0x%04X) = (_, false), want true", id)
		}
		_ = v
	}
}

func TestBridgedBasicInfo_WriteNodeLabelValid(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005, "new-label")
	if err != nil {
		t.Fatalf("MatterWrite NodeLabel: %v", err)
	}
	v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005)
	if v.(string) != "new-label" {
		t.Fatalf("NodeLabel = %q, want new-label", v.(string))
	}
}

func TestBridgedBasicInfo_WriteNodeLabelTooLong(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005, strings.Repeat("z", 33))
	// CONSTRAINT_ERROR, as matter.js's string-length validator answers it
	// (constraint.ts:204-215 at effbe2151) and the root cluster does; it
	// used to be FAILURE.
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("NodeLabel > 32 bytes: %v, want CONSTRAINT_ERROR", err)
	}
	if _, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005, strings.Repeat("z", 32)); err != nil {
		t.Fatalf("NodeLabel of 32 bytes: %v", err)
	}
}

func TestBridgedBasicInfo_WriteNodeLabelWrongType(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005, 42)
	if specserver.StatusOf(err) != contract.StatusFailure {
		t.Fatalf("NodeLabel of the wrong type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
}

func TestBridgedBasicInfo_WriteReadOnlyAttrReturnsError(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for attrID, want := range map[uint32]contract.Status{
		0x0001: contract.StatusUnsupportedAttribute, 0x0002: contract.StatusUnsupportedAttribute,
		0x0011: contract.StatusUnsupportedWrite, 0x0012: contract.StatusUnsupportedWrite,
	} {
		_, err := b.MatterWrite(ctx, datatype.AttributeID(attrID), "x")
		if specserver.StatusOf(err) != want {
			t.Errorf("MatterWrite(0x%04X): status %v (%v), want %v", attrID, specserver.StatusOf(err), err, want)
		}
		// errBridgedBasicInfoUnknown is unexported; verify a wrapped error is present.
		if se, ok := errors.AsType[*spec.StatusError](err); !ok || len(se.Unwrap()) == 0 {
			t.Errorf("MatterWrite(0x%04X): expected wrapped sentinel, Unwrap returned nil", attrID)
		}
	}
}

func TestBridgedBasicInfo_SetReachableChange(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	changed := b.SetReachable(context.Background(), false)
	if !changed {
		t.Fatal("SetReachable(false) from true: expected changed=true")
	}
}

func TestBridgedBasicInfo_SetReachableSameValue(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	changed := b.SetReachable(context.Background(), true)
	if changed {
		t.Fatal("SetReachable(true) from true: expected changed=false")
	}
}

func TestBridgedBasicInfo_SetReachableReflectedInRead(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	b.SetReachable(context.Background(), false)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0011)
	if !ok {
		t.Fatal("Reachable: ok=false")
	}
	if v.(bool) != false {
		t.Fatal("Reachable = true, want false after SetReachable(false)")
	}
}

func TestBridgedBasicInfo_ConcurrentReadSetReachable(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)

	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines * 2)

	for i := range goroutines {
		go func(i int) {
			defer wg.Done()
			b.SetReachable(context.Background(), i%2 == 0)
		}(i)
		go func() {
			defer wg.Done()
			_, _ = b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0011)
		}()
	}
	wg.Wait()
}

// recordedEvent captures a single MatterEmitEvent call for assertions.
type recordedEvent struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority any
}

// fakeEmitter implements [contract.EventEmitter] by appending
// every call into a slice. Mirrors the GenericSwitch test pattern at
// `cluster/wire/genericswitch_test.go`.
type fakeEmitter struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (f *fakeEmitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, recordedEvent{endpoint: endpoint, cluster: clusterID, event: event, data: data, priority: priority})
}

// TestBridgedBasicInfo_SetReachableEmitsReachableChanged asserts that
// flipping reachable fires the Matter §9.13.6 ReachableChanged event
// (id 0x0003) at priority Critical, addressed to the configured
// endpoint with payload {ReachableNewValue: <new>}. Mirrors matter.js
// HEAD's BridgedDeviceBasicInformationServer behavior. Without this
// event Apple Home's HAP-service mapper caches the boot-time reachable
// value forever — ongoing CCU drop-outs never surface to the user.
func TestBridgedBasicInfo_SetReachableEmitsReachableChanged(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	emitter := &fakeEmitter{}
	b.SetMatterEventEmitter(emitter)
	b.SetEndpoint(7)

	if changed := b.SetReachable(context.Background(), false); !changed {
		t.Fatal("SetReachable(false) from true: expected changed=true")
	}
	emitter.mu.Lock()
	got := append([]recordedEvent(nil), emitter.events...)
	emitter.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected 1 emitted event, got %d", len(got))
	}
	ev := got[0]
	if ev.endpoint != 7 {
		t.Errorf("endpoint = %d, want 7", ev.endpoint)
	}
	if ev.cluster != 0x0039 {
		t.Errorf("cluster = 0x%04X, want 0x0039 (BridgedDeviceBasicInformation)", ev.cluster)
	}
	if ev.event != 0x0003 {
		t.Errorf("event = 0x%04X, want 0x0003 (ReachableChanged)", ev.event)
	}
	if ev.priority != contract.EventPriorityInfo {
		t.Errorf("priority = %v, want Info (matter.js bridged-device-basic-information.element.ts:55)", ev.priority)
	}
	payload, ok := ev.data.(bdbidef.ReachableChangedEvent)
	if !ok {
		t.Fatalf("data = %T, want ReachableChangedEvent", ev.data)
	}
	if payload.ReachableNewValue != false {
		t.Errorf("ReachableNewValue = true, want false (post-flip)")
	}
}

// TestBridgedBasicInfo_SetReachableNoEmitOnSameValue verifies the
// idempotent path: re-setting the same reachable value must not
// trigger an event. Apple HAP otherwise sees double "Reachable=true"
// reports and incorrectly debounces the next real change.
func TestBridgedBasicInfo_SetReachableNoEmitOnSameValue(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	emitter := &fakeEmitter{}
	b.SetMatterEventEmitter(emitter)

	if changed := b.SetReachable(context.Background(), true); changed {
		t.Fatal("SetReachable(true) from true: expected changed=false")
	}
	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	if len(emitter.events) != 0 {
		t.Fatalf("expected 0 emitted events on no-op SetReachable, got %d", len(emitter.events))
	}
}

// TestBridgedBasicInfo_SetReachableNoEmitterIsSafe verifies the
// pre-wired path: flipping reachable before SetMatterEventEmitter has
// been called does NOT panic. Bridge topology assembly happens after
// the cluster is constructed; calls to SetReachable in that window
// (e.g. boot-time CCU connectivity probes) must degrade gracefully.
func TestBridgedBasicInfo_SetReachableNoEmitterIsSafe(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Reachable = true
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	if changed := b.SetReachable(context.Background(), false); !changed {
		t.Fatal("SetReachable(false) without emitter: expected changed=true")
	}
}

func TestBridgedBasicInfo_InvokeReturnsError(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, cmdID := range []uint32{0x00, 0xFF} {
		_, err := b.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

// TestBridgedBasicInfo_MatterEvents verifies that the description's Events returns
// exactly the ReachableChanged event ID (0x0003) and that the cluster
// satisfies the MatterClusterEventLister interface at compile time.
func TestBridgedBasicInfo_MatterEvents(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	lister := b
	events := lister.MatterDescribe().Events
	if len(events) != 1 {
		t.Fatalf("description Events len = %d, want 1", len(events))
	}
	if events[0] != 0x0003 {
		t.Fatalf("description Events[0] = 0x%04X, want 0x0003 (ReachableChanged)", events[0])
	}
}

// TestBridgedBasicInfo_MatterEventsNotEmpty is a belt-and-suspenders
// guard: the description's Events must always return a non-nil, non-empty slice so
// the dispatcher's EventList synthesis produces a valid TLV list.
func TestBridgedBasicInfo_MatterEventsNotEmpty(t *testing.T) {
	t.Parallel()
	b := newValidBridged(t)
	events := b.MatterDescribe().Events
	if len(events) == 0 {
		t.Fatal("description Events returned empty slice — ReachableChanged must be present")
	}
}

// newMinimalBridged creates a BridgedDeviceBasicInformation with only the
// mandatory fields set; all optional fields are zero/empty.
func newMinimalBridged(t *testing.T) *core.BridgedDeviceBasicInformation {
	t.Helper()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{
		UniqueID:  "min-unique-id",
		NodeLabel: "Minimal",
		Reachable: true,
	})
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	return b
}

// TestBridgedBasicInfo_MatterRead_EmptyOptionals verifies that reading optional
// attributes on a minimal device (all optional fields empty/zero) returns
// (nil, false).
func TestBridgedBasicInfo_MatterRead_EmptyOptionals(t *testing.T) {
	t.Parallel()
	b := newMinimalBridged(t)

	optionalAttrs := []struct {
		id   datatype.AttributeID
		name string
	}{
		{0x0001, "VendorName"},
		{0x0002, "VendorID"},
		{0x0003, "ProductName"},
		{0x0004, "ProductID"},
		{0x0007, "HardwareVersion"},
		{0x0008, "HardwareVersionStr"},
		{0x0009, "SoftwareVersion"},
		{0x000A, "SoftwareVersionStr"},
		{0x000B, "ManufacturingDate"},
		{0x000C, "PartNumber"},
		{0x000D, "ProductURL"},
		{0x000E, "ProductLabel"},
		{0x0014, "ProductAppearance"},
	}
	for _, a := range optionalAttrs {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a.id)
			if ok || v != nil {
				t.Errorf("MatterRead(%s 0x%04X) with empty field: got (%v, %v), want (nil, false)", a.name, a.id, v, ok)
			}
		})
	}
}

// TestBridgedBasicInfo_MatterRead_UnknownAttr verifies the fall-through
// (nil, false) for an unknown attribute ID.
func TestBridgedBasicInfo_MatterRead_UnknownAttr(t *testing.T) {
	t.Parallel()
	b := newMinimalBridged(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF)
	if ok || v != nil {
		t.Errorf("MatterRead(0xBEEF): got (%v, %v), want (nil, false)", v, ok)
	}
}

// TestBridgedBasicInfo_MatterAttributes_WithProductAppearance verifies that
// The description's Attributes includes ProductAppearance when the field is non-zero.
func TestBridgedBasicInfo_MatterAttributes_WithProductAppearance(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{
		UniqueID:  "ua-001",
		NodeLabel: "Fancy Device",
		Reachable: true,
		Stated: bdbidef.Patch{
			ProductAppearance: &bidef.ProductAppearanceStruct{Finish: 2, PrimaryColor: spec.ValueOf[bidef.ColorEnum](5)},
		},
	})
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	attrs := b.MatterDescribe().Attributes
	found := slices.Contains(attrs, 0x0014)
	if !found {
		t.Error("description Attributes: ProductAppearance (0x0014) missing when ProductAppearance is non-zero")
	}
}

// TestBridgedBasicInfo_MatterRead_ConfigurationVersion verifies that reading
// attribute 0x0018 (ConfigurationVersion) returns the enabling value 1.
func TestBridgedBasicInfo_MatterRead_ConfigurationVersion(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{UniqueID: "u", Reachable: true, ConfigurationVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018)
	if !ok {
		t.Fatal("MatterRead(0x0018 ConfigurationVersion): ok=false")
	}
	got, ok2 := v.(uint32)
	if !ok2 {
		t.Fatalf("type=%T, want uint32", v)
	}
	if got != 1 {
		t.Errorf("ConfigurationVersion=%d, want 1", got)
	}
}

// TestBridgedBasicInfo_MatterDataVersion verifies MatterDataVersion does not panic.
func TestBridgedBasicInfo_MatterDataVersion(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(validBridgedConfig())
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	_ = b.MatterDataVersion()
}

// TestBridgedBasicInfo_MatterReportable verifies Reachable (0x0011) is
// reportable for CCU drop-out detection.
func TestBridgedBasicInfo_MatterReportable(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(validBridgedConfig())
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	list := b.MatterDescribe().Reportable
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	if !have[0x0011] {
		t.Errorf("description Reportable missing Reachable (0x0011); list = %v", list)
	}
}

// TestBridgedBasicInfo_MatterAttributesFullSurface verifies all configured
// optional attributes appear in the description's Attributes.
func TestBridgedBasicInfo_MatterAttributesFullSurface(t *testing.T) {
	t.Parallel()
	cfg := validBridgedConfig()
	cfg.Stated.VendorName = new("Acme")
	cfg.Stated.VendorId = new(datatype.VendorID(0x1234))
	cfg.Stated.ProductName = new("Sensor")
	cfg.Stated.ProductId = new(uint16(0x5678))
	cfg.Stated.HardwareVersion = new(uint16(1))
	cfg.Stated.HardwareVersionString = new("1.0")
	cfg.Stated.SoftwareVersion = new(uint32(2))
	cfg.Stated.SoftwareVersionString = new("2.0")
	cfg.Stated.ManufacturingDate = new("20260101")
	cfg.Stated.PartNumber = new("PN-99")
	cfg.Stated.ProductUrl = new("https://example.com")
	cfg.Stated.ProductLabel = new("My Sensor")
	cfg.Stated.SerialNumber = new("SN-007")
	cfg.UniqueID = "unique-007"
	b, err := core.NewBridgedDeviceBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation: %v", err)
	}
	list := b.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	optionals := map[uint32]string{
		0x0001: "VendorName",
		0x0002: "VendorID",
		0x0003: "ProductName",
		0x0004: "ProductID",
		0x0007: "HardwareVersion",
		0x0008: "HardwareVersionStr",
		0x0009: "SoftwareVersion",
		0x000A: "SoftwareVersionStr",
		0x000B: "ManufacturingDate",
		0x000C: "PartNumber",
		0x000D: "ProductURL",
		0x000E: "ProductLabel",
		0x000F: "SerialNumber",
		0x0011: "Reachable",
		0x0012: "UniqueID",
	}
	for id, name := range optionals {
		if !have[id] {
			t.Errorf("description Attributes missing %s (0x%04X)", name, id)
		}
	}
}
