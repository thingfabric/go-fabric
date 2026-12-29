// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	actionsdef "thingfabric.dev/go-fabric/cluster/spec/actions"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	pscfgdef "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// listedGlobals hides the globals a server lists in its AttributeList
// itself (Descriptor does, for wildcard reads) from the conformance
// check, which judges the cluster's own attributes.
type listedGlobals struct {
	contract.ClusterServer
}

// MatterDescribe implements [contract.ClusterServer].
func (l listedGlobals) MatterDescribe() contract.ClusterDescription {
	d := l.ClusterServer.MatterDescribe()
	d.Attributes = slices.DeleteFunc(slices.Clone(d.Attributes), func(id datatype.AttributeID) bool {
		return id >= spec.AttrGeneratedCommandList
	})
	return d
}

// TestDescriptorMatchesTheGeneratedDefinition holds Descriptor against
// matter.js descriptor.element.ts for the selection it serves (no
// feature: TagList stays out).
func TestDescriptorMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	d, err := NewDescriptor(DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0100, Revision: 3}}, ServerList: []datatype.ClusterID{0x001D}})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, listedGlobals{d}, descdef.Definition(versiontest.Profile()), 0)
	spectest.RoundTrip(t, descdef.DeviceTypeStruct{DeviceType: 0x0100, Revision: 3}, spec.DecodeStruct[descdef.DeviceTypeStruct])
}

// TestIdentifyMatchesTheGeneratedDefinition holds Identify against
// matter.js identify.element.ts (cluster/spec/identify, ADR 0013), and
// pins that the generated IdentifyRequest the bridge decodes sets
// IdentifyTime.
func TestIdentifyMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	id := mustNew(NewIdentify(IdentifyConfig{Version: versiontest.Profile()}))
	defer id.Close()
	spectest.CheckServer(t, id, identifydef.Definition(versiontest.Profile()), 0)

	for _, fields := range []any{identifydef.IdentifyRequest{IdentifyTime: 30}, &identifydef.IdentifyRequest{IdentifyTime: 30}} {
		if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.CmdIdentify, fields); err != nil {
			t.Fatalf("%T: %v", fields, err)
		}
		if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.AttrIdentifyTime); v.(uint16) < 29 {
			t.Errorf("%T: IdentifyTime = %v, want 30", fields, v)
		}
	}
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.CmdIdentify, (*identifydef.IdentifyRequest)(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.CmdTriggerEffect, identifydef.TriggerEffectRequest{}); err != nil {
		t.Errorf("TriggerEffect: %v", err)
	}
}

// TestBasicInformationMatchesTheGeneratedDefinition holds BasicInformation
// against matter.js basic-information.element.ts, bare and with
// ManufacturingDate, PartNumber, ProductURL, ProductLabel and
// ProductAppearance set, and round-trips the structures and the payloads
// of StartUp, ShutDown and Leave through the generated codecs.
func TestBasicInformationMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	cfg := BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0x1234, ProductID: 0x5678, NodeLabel: "bridge", VendorName: "go-fabric", ProductName: "Bridge"}
	b, err := NewBasicInformation(cfg)
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, b, bidef.Definition(versiontest.Profile()), 0)
	cfg.ManufacturingDate, cfg.PartNumber, cfg.ProductURL, cfg.ProductLabel = "20260101", "PN", "https://example.org", "Label"
	cfg.ProductAppearance = &bidef.ProductAppearanceStruct{Finish: 1, PrimaryColor: spec.NullOf[bidef.ColorEnum]()}
	full, err := NewBasicInformation(cfg)
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, full, bidef.Definition(versiontest.Profile()), 0)

	v, _ := full.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bidef.AttrProductAppearance)
	pa, err := spec.DecodeStruct[bidef.ProductAppearanceStruct](spectest.Decode(t, spectest.Encode(t, v.(bidef.ProductAppearanceStruct))))
	if err != nil || pa.Finish != 1 || !pa.PrimaryColor.Null {
		t.Errorf("ProductAppearance decoded as %+v (%v)", pa, err)
	}
	v, _ = full.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bidef.AttrCapabilityMinima)
	cm, err := spec.DecodeStruct[bidef.CapabilityMinimaStruct](spectest.Decode(t, spectest.Encode(t, v.(CapabilityMinimaStruct))))
	if err != nil || cm.CaseSessionsPerFabric < 3 || cm.ReadPathsSupported == nil || *cm.ReadPathsSupported != 20 {
		t.Errorf("CapabilityMinima decoded as %+v (%v)", cm, err)
	}
	spectest.RoundTripEvent(t, bidef.Definition(versiontest.Profile()), bidef.EventStartUp, bidef.StartUpEvent{SoftwareVersion: 7})
	spectest.RoundTripEvent(t, bidef.Definition(versiontest.Profile()), bidef.EventShutDown, bidef.ShutDownEvent{})
	spectest.RoundTripEvent(t, bidef.Definition(versiontest.Profile()), bidef.EventLeave, bidef.LeaveEvent{FabricIndex: 2})
}

// TestBridgedDeviceBasicInformationMatchesTheGeneratedDefinition holds
// the bridged server against bridged-device-basic-information.element.ts,
// bare and with the optional attributes of Stated set;
// ConfigurationVersion is not among them.
func TestBridgedDeviceBasicInformationMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	bare, err := NewBridgedDeviceBasicInformation(BridgedConfig{Version: versiontest.Profile(), NodeLabel: "Lamp", UniqueID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, bare, bdbidef.Definition(versiontest.Profile()), 0)
	full, err := NewBridgedDeviceBasicInformation(BridgedConfig{
		Version:   versiontest.Profile(),
		NodeLabel: "Lamp", UniqueID: "u1", Stated: bdbidef.Patch{
			VendorName: new("V"), VendorId: new(datatype.VendorID(0x1234)), ProductName: new("P"), ProductId: new(uint16(1)),
			HardwareVersion: new(uint16(1)), HardwareVersionString: new("1"), SoftwareVersion: new(uint32(1)), SoftwareVersionString: new("1"),
			ManufacturingDate: new("20260101"), PartNumber: new("PN"), ProductUrl: new("https://example.org"), ProductLabel: new("L"),
			SerialNumber: new("S"), ProductAppearance: &bidef.ProductAppearanceStruct{Finish: 2, PrimaryColor: spec.ValueOf[bidef.ColorEnum](3)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, full, bdbidef.Definition(versiontest.Profile()), 0)
	spectest.RoundTripEvent(t, bdbidef.Definition(versiontest.Profile()), bdbidef.EventReachableChanged, bdbidef.ReachableChangedEvent{ReachableNewValue: true})
}

// TestGeneralDiagnosticsMatchesTheGeneratedDefinition holds
// GeneralDiagnostics against general-diagnostics.element.ts (DMTEST), and
// drives PayloadTestRequest and TimeSnapshot with the generated request
// and response payloads the bridge decodes and encodes.
func TestGeneralDiagnosticsMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	key := []byte("0123456789abcdef")
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{
		Version:    versiontest.Profile(),
		BootReason: gendiagdef.BootReasonPowerOnReboot, TestEnableKey: key, TestEventTriggers: acceptTriggers{},
	}))
	spectest.CheckServer(t, g, gendiagdef.Definition(versiontest.Profile()), uint32(gendiagdef.FeatureDataModelTest))

	resp, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.CmdPayloadTestRequest,
		gendiagdef.PayloadTestRequestRequest{EnableKey: key, Value: 0xAB, Count: 3})
	if err != nil {
		t.Fatal(err)
	}
	spectest.RoundTripCommand(t, gendiagdef.Definition(versiontest.Profile()), gendiagdef.CmdPayloadTestResponse, spec.Response, resp.(gendiagdef.PayloadTestResponse))
	if _, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.CmdTestEventTrigger,
		gendiagdef.TestEventTriggerRequest{EnableKey: key, EventTrigger: 1}); err != nil {
		t.Errorf("TestEventTrigger: %v", err)
	}
	resp, err = g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.CmdTimeSnapshot, gendiagdef.TimeSnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	ts, err := gendiagdef.Definition(versiontest.Profile()).Command(gendiagdef.CmdTimeSnapshotResponse, spec.Response).Decode(spectest.Decode(t, spectest.Encode(t, resp.(TimeSnapshotResponse))))
	if r, _ := ts.(gendiagdef.TimeSnapshotResponse); err != nil || !r.PosixTimeMs.Null {
		t.Errorf("TimeSnapshotResponse decoded as %+v (%v), want a null PosixTimeMs without a UTC clock", ts, err)
	}
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.AttrNetworkInterfaces); v != nil {
		if _, err := gendiagdef.Definition(versiontest.Profile()).Attribute(gendiagdef.AttrNetworkInterfaces).Decode(spectest.Decode(t, spectest.Encode(t, v.(spec.List[gendiagdef.NetworkInterface])))); err != nil {
			t.Errorf("NetworkInterfaces do not decode: %v", err)
		}
	}
	spectest.RoundTripEvent(t, gendiagdef.Definition(versiontest.Profile()), gendiagdef.EventBootReason, gendiagdef.BootReasonEvent{BootReason: 1})
}

// TestGeneralCommissioningMatchesTheGeneratedDefinition holds
// GeneralCommissioning against general-commissioning.element.ts for the
// selection it serves (no TC).
func TestGeneralCommissioningMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	g, err := NewGeneralCommissioning(GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: NewTestBasicInformation(), FailSafeContext: NewTestFailSafe()})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, g, gencommdef.Definition(versiontest.Profile()), 0)
}

// TestSmallSystemServersMatchTheGeneratedDefinitions holds TimeSynchronization,
// Binding, ICDManagement, NetworkCommissioning (Ethernet) and
// DiagnosticLogs against their matter.js elements, and round-trips the
// RetrieveLogsResponse the bridge encodes through the generated codec.
func TestSmallSystemServersMatchTheGeneratedDefinitions(t *testing.T) {
	t.Parallel()
	spectest.CheckServer(t, mustNew(NewTimeSynchronization(TimeSynchronizationConfig{Version: versiontest.Profile()})), timesyncdef.Definition(versiontest.Profile()), 0)
	spectest.CheckServer(t, mustNew(NewBinding(BindingConfig{Version: versiontest.Profile()})), bindingdef.Definition(versiontest.Profile()), 0)
	spectest.CheckServer(t, mustICD(t, ICDManagementConfig{Version: versiontest.Profile()}), icddef.Definition(versiontest.Profile()), uint32(icddef.FeatureCheckInProtocolSupport))
	spectest.CheckServer(t, mustNew(NewNetworkCommissioning(NetworkCommissioningConfig{Version: versiontest.Profile()})), netcommdef.Definition(versiontest.Profile()), NetworkCommFeatureEthernet)
	d := mustNew(NewDiagnosticLogs(DiagnosticLogsConfig{Version: versiontest.Profile()}))
	spectest.CheckServer(t, d, diaglogsdef.Definition(versiontest.Profile()), 0)

	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), diaglogsdef.CmdRetrieveLogsRequest,
		diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentCrashLogs})
	if err != nil {
		t.Fatal(err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	got, err := diaglogsdef.Definition(versiontest.Profile()).Command(diaglogsdef.CmdRetrieveLogsResponse, spec.Response).Decode(spectest.Decode(t, spectest.Encode(t, r)))
	// NoLogs is a failure: the status alone, no timestamps (chip
	// DiagnosticLogsCluster.cpp:44-49, :107-110 at 043d5633, ADR 0021).
	if g, _ := got.(diaglogsdef.RetrieveLogsResponse); err != nil || g.Status != diaglogsdef.StatusNoLogs || g.UtcTimeStamp != nil || g.TimeSinceBoot != nil {
		t.Errorf("RetrieveLogsResponse decoded as %+v (%v)", got, err)
	}
	if c, id := r.ResponseCommand(); c != diaglogsdef.ClusterID || id != diaglogsdef.CmdRetrieveLogsResponse {
		t.Errorf("RetrieveLogsResponse names 0x%04X/0x%02X", c, id)
	}
}

// TestOTARequestorMatchesTheGeneratedDefinition holds the OTA requestor
// against ota-software-update-requestor.element.ts: the four attributes,
// AnnounceOTAProvider, and the three mandatory events.
func TestOTARequestorMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	r, err := NewOTASoftwareUpdateRequestor(OTARequestorConfig{
		Version:         versiontest.Profile(),
		NodeInformation: func() OTANodeInformation { return OTANodeInformation{} },
		DownloadDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, r, otadef.Definition(versiontest.Profile()), 0)
}

// The three node clusters hold their generated definitions (matter.js
// power-source-configuration.element.ts,
// ecosystem-information.element.ts, actions.element.ts); each matter.js
// server is an empty subclass of its behavior.

func TestPowerSourceConfigurationMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	p, err := NewPowerSourceConfiguration(PowerSourceConfigurationConfig{Version: versiontest.Profile(), Sources: []datatype.EndpointNumber{3}})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, p, pscfgdef.Definition(versiontest.Profile()), 0)
}

func TestEcosystemInformationMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	e := mustNew(NewEcosystemInformation(EcosystemInformationConfig{Version: versiontest.Profile(), Directory: &ecoDir{}}))
	spectest.CheckServer(t, e, ecodef.Definition(versiontest.Profile()), 0)
	// Both lists need Manage to read ("R F M").
	for _, id := range []datatype.AttributeID{ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory} {
		if got := max(datatype.PrivilegeView, e.MatterDescribe().ReadPrivilege[id]); got != 4 {
			t.Errorf("MinReadPrivilege(0x%04X) = %d, want Manage (4)", id, got)
		}
	}
	if _, err := e.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, nil); err == nil {
		t.Error("invoke accepted")
	}
	if _, ok := e.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005); ok {
		t.Error("unknown attribute read succeeded")
	}
	if v, ok := e.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); !ok || v != ecodef.Definition(versiontest.Profile()).Revision {
		t.Errorf("ClusterRevision = %v", v)
	}
}

func TestActionsMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	url := "https://example.com/setup"
	a, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: newActionsStub(), SetupURL: &url})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, a, actionsdef.Definition(versiontest.Profile()), 0)
	// All twelve commands are accepted, as connectedhomeip lists them
	// (ActionsCluster.cpp AcceptedCommands :231-252).
	if got := a.MatterDescribe().AcceptedCommands; len(got) != 12 {
		t.Errorf("AcceptedCommandList = %v, want all twelve", got)
	}
	if v, ok := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), actionsdef.AttrSetupUrl); !ok || v != url {
		t.Errorf("SetupURL = %v (%v)", v, ok)
	}
	bare, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: newActionsStub()})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range bare.MatterDescribe().Attributes {
		if id == actionsdef.AttrSetupUrl {
			t.Error("SetupURL served without a URL")
		}
	}
	if _, err := NewActions(ActionsConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("NewActions accepted no host")
	}
	long := string(make([]byte, 513))
	if _, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: newActionsStub(), SetupURL: &long}); err == nil {
		t.Error("NewActions accepted a SetupURL over 512")
	}
}

// acceptTriggers takes every test event trigger.
type acceptTriggers struct{}

func (acceptTriggers) HandleTestEventTrigger(context.Context, uint64) error { return nil }
