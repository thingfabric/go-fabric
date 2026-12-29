// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// The application cluster servers (cluster/alarm, cluster/fan,
// cluster/pump) over the real wire path: a bridge assembled from host
// devices, a CASE session into it, and every command, write and event
// those servers own crossing InvokeRequest / WriteRequest / ReadRequest
// encoding and decoding — commandFieldsReader, the attribute value
// reader, the dispatcher and the value writer — rather than a direct
// MatterInvoke call.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"

	matteralarm "thingfabric.dev/go-fabric/cluster/alarm"
	matterfan "thingfabric.dev/go-fabric/cluster/fan"
	matterpump "thingfabric.dev/go-fabric/cluster/pump"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// appDevice is a bridged host device: a device type and the long-lived
// cluster servers it returns on every call.
type appDevice struct {
	deviceType datatype.DeviceTypeID
	servers    []contract.ClusterServer
}

func (d appDevice) MatterDeviceType() datatype.DeviceTypeID        { return d.deviceType }
func (d appDevice) MatterClusterServers() []contract.ClusterServer { return d.servers }

// appHarness is a secure harness over a bridge of the given devices;
// endpoints maps each device type to the endpoint the assembler gave it.
type appHarness struct {
	*secureHarness
	endpoints map[uint16]uint16
}

func newAppHarness(t *testing.T, devices ...appDevice) *appHarness {
	t.Helper()
	h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatalf("endpoint.New: %v", err)
		}
		specs := make([]endpoint.Spec, len(devices))
		for i, d := range devices {
			specs[i] = endpoint.Spec{
				StableKey: endpoint.StringKey(fmt.Sprintf("dev-%d", i)), DeviceType: d.deviceType,
				FriendlyName: fmt.Sprintf("Device %d", i), Source: d,
			}
		}
		return func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "app", Endpoints: specs}})
		}, nil
	})
	h.allowAll()
	ah := &appHarness{secureHarness: h, endpoints: map[uint16]uint16{}}
	for _, ep := range h.bridge.Topology().Bridged() {
		ah.endpoints[uint16(ep.DeviceType)] = uint16(ep.ID)
	}
	if len(ah.endpoints) != len(devices) {
		t.Fatalf("assembled %d endpoints, want %d", len(ah.endpoints), len(devices))
	}
	return ah
}

// readAttribute reads one concrete attribute and returns its data node,
// or the status when the report carries one.
func (h *secureHarness) readAttribute(endpointID datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) (data tlvNode, status contract.Status, isStatus bool) {
	h.t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(0))
	enc.StartList(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(2), uint64(endpointID))
	enc.PutUint(tlv.ContextTag(3), uint64(cluster))
	enc.PutUint(tlv.ContextTag(4), uint64(attribute))
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	enc.PutBool(tlv.ContextTag(3), true)
	enc.PutUint(tlv.ContextTag(0xFF), 12)
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		h.t.Fatal(err)
	}
	op, payload, ok := h.exchange(im.OpcodeReadRequest, body)
	if !ok || op != im.OpcodeReportData {
		h.t.Fatalf("Read answered opcode 0x%02X (ok=%v)", op, ok)
	}
	reports := decodeTLVTree(h.t, payload).mustChild(h.t, 1).Children
	if len(reports) != 1 {
		h.t.Fatalf("ReportData carries %d attribute reports, want 1", len(reports))
	}
	if st, ok := reports[0].child(0); ok {
		return tlvNode{}, contract.Status(st.mustChild(h.t, 1).mustChild(h.t, 0).El.Uint), true
	}
	return reports[0].mustChild(h.t, 1).mustChild(h.t, 2), 0, false
}

// readEvents reads every event of one cluster on one endpoint and
// returns (event id, data node) in event-number order.
func (h *secureHarness) readEvents(endpointID datatype.EndpointNumber, cluster datatype.ClusterID) []struct {
	id   uint64
	data tlvNode
} {
	h.t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(1)) // EventRequests
	enc.StartList(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(1), uint64(endpointID))
	enc.PutUint(tlv.ContextTag(2), uint64(cluster))
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	enc.PutBool(tlv.ContextTag(3), false)
	enc.PutUint(tlv.ContextTag(0xFF), 12)
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		h.t.Fatal(err)
	}
	op, payload, ok := h.exchange(im.OpcodeReadRequest, body)
	if !ok || op != im.OpcodeReportData {
		h.t.Fatalf("event Read answered opcode 0x%02X (ok=%v)", op, ok)
	}
	report := decodeTLVTree(h.t, payload)
	events, ok := report.child(2)
	if !ok {
		return nil
	}
	var out []struct {
		id   uint64
		data tlvNode
	}
	for _, ev := range events.Children {
		data := ev.mustChild(h.t, 1)
		path := data.mustChild(h.t, 0)
		out = append(out, struct {
			id   uint64
			data tlvNode
		}{path.mustChild(h.t, 3).El.Uint, data.mustChild(h.t, 7)})
	}
	return out
}

// smokeDevice is a host smoke/CO alarm.
type smokeDevice struct {
	mu        sync.Mutex
	st        smokedef.State
	selfTests int
}

func (d *smokeDevice) SmokeCOState(context.Context) smokedef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func (d *smokeDevice) SelfTest(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.selfTests++
	d.st.TestInProgress = true
	return nil
}

func (d *smokeDevice) SetSmokeSensitivityLevel(_ context.Context, level smokedef.SensitivityEnum) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.st.SmokeSensitivityLevel = level
	return nil
}

func TestSmokeCoAlarmOverTheWire(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		dev := &smokeDevice{st: smokedef.State{SmokeSensitivityLevel: smokedef.SensitivityStandard}}
		srv, err := matteralarm.New(matteralarm.Config{
			Version:    versiontest.Profile(),
			Source:     dev,
			Features:   smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm,
			Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel},
		})
		if err != nil {
			t.Fatal(err)
		}
		h := newAppHarness(t, appDevice{deviceType: matteralarm.DeviceTypeSmokeCoAlarm, servers: []contract.ClusterServer{srv}})
		ep := h.endpoints[uint16(matteralarm.DeviceTypeSmokeCoAlarm)]

		// SelfTestRequest: accepted, reaches the device, then Testing.
		if _, _, status, isStatus := invokeResult(t, h.invoke(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.CmdSelfTestRequest, nil)); !isStatus || status != contract.StatusSuccess {
			t.Fatalf("SelfTestRequest = %v (status=%v)", status, isStatus)
		}
		if dev.selfTests != 1 {
			t.Fatalf("device saw %d self-tests, want 1", dev.selfTests)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.AttrExpressedState); data.El.Uint != uint64(smokedef.ExpressedStateTesting) {
			t.Errorf("ExpressedState over the wire = %d, want Testing", data.El.Uint)
		}
		// A second request while testing: Busy.
		if _, _, status, _ := invokeResult(t, h.invoke(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.CmdSelfTestRequest, nil)); status != contract.StatusBusy {
			t.Errorf("SelfTestRequest while testing = %v, want Busy", status)
		}

		// SmokeSensitivityLevel: a write lands, an out-of-enum one does not.
		if st := h.writeAttribute(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.AttrSmokeSensitivityLevel, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, uint64(smokedef.SensitivityHigh))
		}); st != 0 {
			t.Fatalf("SmokeSensitivityLevel write status 0x%02X", st)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.AttrSmokeSensitivityLevel); data.El.Uint != uint64(smokedef.SensitivityHigh) {
			t.Errorf("SmokeSensitivityLevel read back %d", data.El.Uint)
		}
		if st := h.writeAttribute(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.AttrSmokeSensitivityLevel, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, 7)
		}); st != uint64(contract.StatusConstraintError) {
			t.Errorf("out-of-enum write status 0x%02X, want ConstraintError", st)
		}
		if st := h.writeAttribute(datatype.EndpointNumber(ep), smokedef.ClusterID, smokedef.AttrExpressedState, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, 0)
		}); st != uint64(contract.StatusUnsupportedWrite) {
			t.Errorf("ExpressedState write status 0x%02X, want UnsupportedWrite", st)
		}

		// Events: the test ends and smoke is detected; the bridge's emitter
		// was wired into the host's instance at reassembly.
		dev.mu.Lock()
		dev.st.TestInProgress = false
		dev.st.SmokeState = smokedef.AlarmStateCritical
		dev.mu.Unlock()
		srv.Refresh(context.Background())
		events := h.readEvents(datatype.EndpointNumber(ep), smokedef.ClusterID)
		var gotSmoke, gotComplete bool
		for _, ev := range events {
			switch datatype.EventID(ev.id) {
			case smokedef.EventSmokeAlarm:
				gotSmoke = true
				if ev.data.El.Type != tlv.TypeStructure || ev.data.mustChild(t, 0).El.Uint != uint64(smokedef.AlarmStateCritical) {
					t.Errorf("SmokeAlarm data = %+v, want {0: Critical}", ev.data)
				}
			case smokedef.EventSelfTestComplete:
				gotComplete = true
				if ev.data.El.Type != tlv.TypeStructure || len(ev.data.Children) != 0 {
					t.Errorf("SelfTestComplete data = %+v, want an empty structure", ev.data)
				}
			}
		}
		if !gotSmoke || !gotComplete {
			t.Errorf("events read back %+v, want SmokeAlarm and SelfTestComplete", events)
		}
	})
}

// TestApplicationValueWriterEncodesEventPayloads pins the two event
// payload shapes the value writer carries for the application clusters.
func TestApplicationValueWriterEncodesEventPayloads(t *testing.T) {
	t.Parallel()
	encode := func(v any) tlvNode {
		enc := tlv.NewEncoder()
		defaultAttributeValueWriter(enc, tlv.AnonymousTag(), im.AttributeValue{Value: v})
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return decodeTLVTree(t, b)
	}
	n := encode(smokedef.HardwareFaultEvent{})
	if n.El.Type != tlv.TypeStructure || len(n.Children) != 0 {
		t.Errorf("HardwareFaultEvent = %+v, want an empty structure", n)
	}
	n = encode(smokedef.SmokeAlarmEvent{AlarmSeverityLevel: smokedef.AlarmStateWarning})
	if n.El.Type != tlv.TypeStructure || len(n.Children) != 1 || n.mustChild(t, 0).El.Uint != 1 {
		t.Errorf("AlarmSeverityEvent = %+v, want {0: 1}", n)
	}
}

// fanDevice is a host fan with a 0..4 speed range.
type fanDevice struct {
	mu      sync.Mutex
	st      fandef.State
	applied []fandef.Patch
}

func (d *fanDevice) FanState(context.Context) fandef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func (d *fanDevice) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.applied = append(d.applied, p)
	if p.FanMode != nil {
		d.st.FanMode = *p.FanMode
	}
	switch {
	case p.PercentSetting == nil:
	case p.PercentSetting.Null:
		d.st.PercentSetting = nil
	default:
		v := p.PercentSetting.Value
		d.st.PercentSetting = &v
	}
	switch {
	case p.SpeedSetting == nil:
	case p.SpeedSetting.Null:
		d.st.SpeedSetting = nil
	default:
		v := p.SpeedSetting.Value
		d.st.SpeedSetting = &v
	}
	return nil
}

func TestFanControlOverTheWire(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		dev := &fanDevice{}
		srv, err := matterfan.New(matterfan.Config{
			Version:  versiontest.Profile(),
			Source:   dev,
			Features: fandef.FeatureMultiSpeed | fandef.FeatureAuto | fandef.FeatureStep,
			Sequence: fandef.FanModeSequenceOffLowMedHighAuto, SpeedMax: 4,
			DeviceType: matterfan.DeviceTypeFan,
		})
		if err != nil {
			t.Fatal(err)
		}
		h := newAppHarness(t, appDevice{deviceType: matterfan.DeviceTypeFan, servers: []contract.ClusterServer{srv}})
		ep := h.endpoints[uint16(matterfan.DeviceTypeFan)]

		// PercentSetting 50 → SpeedSetting ceil(4 × 0.5) = 2, read back.
		if st := h.writeAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrPercentSetting, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, 50)
		}); st != 0 {
			t.Fatalf("PercentSetting write status 0x%02X", st)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrSpeedSetting); data.El.Uint != 2 {
			t.Errorf("SpeedSetting after PercentSetting 50 = %d, want 2", data.El.Uint)
		}
		// A null PercentSetting write succeeds and changes nothing.
		n := len(dev.applied)
		if st := h.writeAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrPercentSetting, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutNull(tag)
		}); st != 0 || len(dev.applied) != n {
			t.Errorf("null PercentSetting write status 0x%02X, applied %d → %d", st, n, len(dev.applied))
		}
		// FanMode Auto → both settings null on the wire.
		if st := h.writeAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrFanMode, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, uint64(fandef.FanModeAuto))
		}); st != 0 {
			t.Fatalf("FanMode write status 0x%02X", st)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrPercentSetting); !data.El.IsNull {
			t.Errorf("PercentSetting in Auto = %+v, want null", data.El)
		}
		// Out-of-range writes.
		if st := h.writeAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrSpeedSetting, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, 5)
		}); st != uint64(contract.StatusConstraintError) {
			t.Errorf("SpeedSetting 5 > SpeedMax status 0x%02X", st)
		}
		if st := h.writeAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrSpeedMax, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, 3)
		}); st != uint64(contract.StatusUnsupportedWrite) {
			t.Errorf("SpeedMax write status 0x%02X, want UnsupportedWrite", st)
		}

		// Step crosses the wire with its fields decoded: Decrease from speed
		// 0 with Wrap and LowestOff wraps to SpeedMax.
		dev.mu.Lock()
		dev.st.SpeedSetting = new(uint8)
		dev.mu.Unlock()
		if _, _, status, isStatus := invokeResult(t, h.invoke(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.CmdStep, func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(0), uint64(fandef.StepDirectionDecrease))
			enc.PutBool(tlv.ContextTag(1), true)
		})); !isStatus || status != contract.StatusSuccess {
			t.Fatalf("Step = %v", status)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.AttrSpeedSetting); data.El.Uint != 4 {
			t.Errorf("SpeedSetting after a wrapping Step down = %d, want 4", data.El.Uint)
		}
		// A Step without its mandatory Direction: InvalidCommand.
		if _, _, status, _ := invokeResult(t, h.invoke(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.CmdStep, func(enc *tlv.Encoder) {
			enc.PutBool(tlv.ContextTag(1), true)
		})); status != contract.StatusInvalidCommand {
			t.Errorf("Step without Direction = %v, want InvalidCommand", status)
		}
		// An undefined Direction: ConstraintError.
		if _, _, status, _ := invokeResult(t, h.invoke(datatype.EndpointNumber(ep), fandef.ClusterID, fandef.CmdStep, func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(0), 2)
		})); status != contract.StatusConstraintError {
			t.Errorf("Step Direction 2 = %v, want ConstraintError", status)
		}
	})
}

// TestFanStepDecoderRejectsMalformedFields covers the decoder's own
// rejections, which a controller can reach with any payload.
func TestFanStepDecoderRejectsMalformedFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields func(enc *tlv.Encoder)
		want   contract.Status
	}{
		{"direction not an integer", func(enc *tlv.Encoder) { enc.PutUTF8(tlv.ContextTag(0), "up") }, contract.StatusInvalidCommand},
		{"direction wider than enum8", func(enc *tlv.Encoder) { enc.PutUint16(tlv.ContextTag(0), 0x100) }, contract.StatusConstraintError},
		{"wrap not a bool", func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(0), 0)
			enc.PutUint(tlv.ContextTag(1), 1)
		}, contract.StatusInvalidCommand},
		{"lowestOff a struct", func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(0), 0)
			enc.StartStruct(tlv.ContextTag(2))
			_ = enc.EndContainer()
		}, contract.StatusInvalidCommand},
	}
	for _, tc := range cases {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		tc.fields(enc)
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		dec := tlv.NewDecoder(b)
		open, _ := dec.Next()
		_, err = commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(im.WildcardCommandPath{Cluster: fandef.ClusterID, Command: fandef.CmdStep}, dec, open)
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != tc.want {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	// Unknown context and non-context fields are skipped.
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 1)
	enc.StartArray(tlv.ContextTag(9))
	_ = enc.EndContainer()
	enc.PutUint(tlv.FullyQualifiedTag(0xFFF1, 1, 1), 3)
	_ = enc.EndContainer()
	b, _ := enc.Bytes()
	dec := tlv.NewDecoder(b)
	open, _ := dec.Next()
	got, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(im.WildcardCommandPath{Cluster: fandef.ClusterID, Command: fandef.CmdStep}, dec, open)
	if req, ok := got.(fandef.StepRequest); err != nil || !ok || req.Direction != 1 || req.Wrap != nil || req.LowestOff != nil {
		t.Errorf("Step with extra fields = %+v, %v", got, err)
	}
}

// pumpDevice is a host pump.
type pumpDevice struct {
	mu sync.Mutex
	st pumpdef.State
}

func (d *pumpDevice) PumpState(context.Context) pumpdef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func (d *pumpDevice) SetOperationMode(_ context.Context, m pumpdef.OperationModeEnum) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.st.OperationMode = m
	return nil
}

// hostOnOff is the OnOff server the Pump device type mandates; OnOff
// servers are host-side in this module.
type hostOnOff struct{}

func (hostOnOff) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return false, attrID == 0
}

func (hostOnOff) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (hostOnOff) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) { return nil, nil }

// MatterDescribe implements [contract.ClusterServer].
func (h hostOnOff) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006, []datatype.AttributeID{0}...)
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func TestPumpOverTheWire(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		dev := &pumpDevice{}
		srv, err := matterpump.New(matterpump.Config{
			Version:  versiontest.Profile(),
			Source:   dev,
			Features: pumpdef.FeatureConstantSpeed,
			Limits:   matterpump.Limits{MaxSpeed: new(uint16)},
			Events:   []datatype.EventID{pumpdef.EventDryRunning},
		})
		if err != nil {
			t.Fatal(err)
		}
		h := newAppHarness(t, appDevice{deviceType: matterpump.DeviceTypePump, servers: []contract.ClusterServer{hostOnOff{}, srv}})
		ep := h.endpoints[uint16(matterpump.DeviceTypePump)]

		// OperationMode Maximum (SPD) lands; Local (no LOCAL) does not.
		if st := h.writeAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrOperationMode, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, uint64(pumpdef.OperationModeMaximum))
		}); st != 0 {
			t.Fatalf("OperationMode write status 0x%02X", st)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrOperationMode); data.El.Uint != uint64(pumpdef.OperationModeMaximum) {
			t.Errorf("OperationMode read back %d", data.El.Uint)
		}
		if st := h.writeAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrOperationMode, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, uint64(pumpdef.OperationModeLocal))
		}); st != uint64(contract.StatusConstraintError) {
			t.Errorf("OperationMode Local status 0x%02X, want ConstraintError", st)
		}
		// Capacity unknown: null on the wire. MaxSpeed 0 at the smallest
		// width, as matter.js's TlvUInt16 encodes it (TlvNumber.ts).
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrCapacity); !data.El.IsNull {
			t.Errorf("Capacity = %+v, want null", data.El)
		}
		if data, _, _ := h.readAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrMaxSpeed); data.El.Type != tlv.TypeUnsignedInt1 || data.El.Uint != 0 {
			t.Errorf("MaxSpeed TLV type 0x%02X value %d, want a one-byte unsigned 0", data.El.Type, data.El.Uint)
		}
		// The host raises DryRunning; it reads back as an empty structure.
		if err := srv.EmitEvent(context.Background(), pumpdef.EventDryRunning, nil); err != nil {
			t.Fatal(err)
		}
		events := h.readEvents(datatype.EndpointNumber(ep), pumpdef.ClusterID)
		if len(events) != 1 || events[0].id != uint64(pumpdef.EventDryRunning) ||
			events[0].data.El.Type != tlv.TypeStructure || len(events[0].data.Children) != 0 {
			t.Errorf("events = %+v, want one DryRunning with an empty structure", events)
		}

		// OperationMode is "RW VM": an Operate-only subject is refused.
		if err := h.store.ReplaceACL(context.Background(), h.fabric, []store.ACLEntry{{
			FabricIndex: h.fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE,
			Subjects: []uint64{uint64(harnessControllerNodeID)},
		}}); err != nil {
			t.Fatal(err)
		}
		if st := h.writeAttribute(datatype.EndpointNumber(ep), pumpdef.ClusterID, pumpdef.AttrOperationMode, func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.PutUint(tag, uint64(pumpdef.OperationModeNormal))
		}); st != uint64(contract.StatusUnsupportedAccess) {
			t.Errorf("Operate-only OperationMode write status 0x%02X, want UnsupportedAccess", st)
		}
	})
}
