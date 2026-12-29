// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// PushAvStreamTransport rules beside the ported cases of
// pushtransport_chip_test.go, each against connectedhomeip's
// PushAVStreamTransportLogic.cpp; the stream and zone answers are the
// camera app's, push-av-stream-manager.cpp.
package camera_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func pushInvoke(p *camera.PushTransport, cmd datatype.CommandID, req any) (any, error) {
	return p.MatterInvoke(peer(1, 0x55), cmd, req)
}

func wantPushCluster(t *testing.T, what string, err error, code padef.StatusCodeEnum) {
	t.Helper()
	if got, ok := pushCluster(err); !ok || got != uint8(code) {
		t.Fatalf("%s: %v, want cluster status %d", what, err, code)
	}
}

func TestPushConfig(t *testing.T) {
	if _, err := camera.NewPushTransport(camera.PushTransportConfig{Version: versiontest.Profile()}); !errors.Is(err, camera.ErrNoPushTransportPort) {
		t.Fatal(err)
	}
}

// TestPushOptionRules holds chip's ValidateIncomingTransportOptions
// (PushAVStreamTransportLogic.cpp:571-847 at 043d5633).
func TestPushOptionRules(t *testing.T) {
	str := func(n int) string { return strings.Repeat("s", n) }
	cases := []struct {
		name     string
		features padef.Feature
		edit     func(*padef.TransportOptionsStruct)
		want     contract.Status
	}{
		{"usage", 1, func(o *padef.TransportOptionsStruct) { o.StreamUsage = 4 }, contract.StatusConstraintError},
		{"video name", 1, func(o *padef.TransportOptionsStruct) {
			o.VideoStreams = &[]padef.VideoStreamStruct{{VideoStreamName: str(17)}}
		}, contract.StatusConstraintError},
		{"audio name", 1, func(o *padef.TransportOptionsStruct) {
			o.AudioStreams = &[]padef.AudioStreamStruct{{AudioStreamName: ""}}
		}, contract.StatusConstraintError},
		{"TLS endpoint id", 1, func(o *padef.TransportOptionsStruct) { o.TlsEndpointId = 65535 }, contract.StatusConstraintError},
		{"short URL", 1, func(o *padef.TransportOptionsStruct) { o.Url = "https://a/" }, contract.StatusConstraintError},
		{"trigger type", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.TriggerType = 3 }, contract.StatusConstraintError},
		{"zone without sensitivity", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MotionZones.Value[0].Sensitivity = nil }, contract.StatusInvalidCommand},
		{"zone sensitivity 11", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MotionZones.Value[0].Sensitivity = u8(11) }, contract.StatusConstraintError},
		{"zone sensitivity without PERZONESENS", 0, func(o *padef.TransportOptionsStruct) {}, contract.StatusInvalidCommand},
		{"no time control", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MotionTimeControl = nil }, contract.StatusInvalidCommand},
		{"InitialDuration 0", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MotionTimeControl.InitialDuration = 0 }, contract.StatusConstraintError},
		{"MaxDuration 0", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MotionTimeControl.MaxDuration = 0 }, contract.StatusConstraintError},
		{"zones on a command trigger", 1, func(o *padef.TransportOptionsStruct) {
			o.TriggerOptions.TriggerType = padef.TransportTriggerTypeCommand
		}, contract.StatusInvalidCommand},
		{"time control on a command trigger", 1, func(o *padef.TransportOptionsStruct) {
			o.TriggerOptions.TriggerType, o.TriggerOptions.MotionZones = padef.TransportTriggerTypeCommand, nil
		}, contract.StatusInvalidCommand},
		{"no motion sensitivity without PERZONESENS", 0, func(o *padef.TransportOptionsStruct) { zonesNoSens(o) }, contract.StatusInvalidCommand},
		{"motion sensitivity 11", 0, func(o *padef.TransportOptionsStruct) {
			zonesNoSens(o)
			v := spec.ValueOf[uint8](11)
			o.TriggerOptions.MotionSensitivity = &v
		}, contract.StatusConstraintError},
		{"motion sensitivity with PERZONESENS", 1, func(o *padef.TransportOptionsStruct) {
			v := spec.ValueOf[uint8](3)
			o.TriggerOptions.MotionSensitivity = &v
		}, contract.StatusInvalidCommand},
		{"no pre-roll", 1, func(o *padef.TransportOptionsStruct) { o.TriggerOptions.MaxPreRollLen = nil }, contract.StatusInvalidCommand},
		{"pre-roll on a continuous trigger", 1, func(o *padef.TransportOptionsStruct) {
			o.TriggerOptions = padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous, MaxPreRollLen: u16(1)}
		}, contract.StatusInvalidCommand},
		{"ingest method", 1, func(o *padef.TransportOptionsStruct) { o.IngestMethod = 1 }, contract.StatusConstraintError},
		{"container type", 1, func(o *padef.TransportOptionsStruct) { o.ContainerOptions.ContainerType = 1 }, contract.StatusConstraintError},
		{"no CMAF options", 1, func(o *padef.TransportOptionsStruct) { o.ContainerOptions.CmafContainerOptions = nil }, contract.StatusInvalidCommand},
		{"CMAF interface", 1, func(o *padef.TransportOptionsStruct) { o.ContainerOptions.CmafContainerOptions.CmafInterface = 3 }, contract.StatusConstraintError},
		{"segment 65501", 1, func(o *padef.TransportOptionsStruct) { o.ContainerOptions.CmafContainerOptions.SegmentDuration = 65501 }, contract.StatusConstraintError},
		{"chunk above half", 1, func(o *padef.TransportOptionsStruct) { o.ContainerOptions.CmafContainerOptions.ChunkDuration = 501 }, contract.StatusConstraintError},
		{"metadata without METADATA", 1, func(o *padef.TransportOptionsStruct) {
			b := true
			o.ContainerOptions.CmafContainerOptions.MetadataEnabled = &b
		}, contract.StatusInvalidCommand},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := newPush(t, func(c *camera.PushTransportConfig) { c.Features = tc.features })
			o := motionOptions()
			tc.edit(&o)
			_, err := pushInvoke(p, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: o})
			wantCode(t, tc.name, statusOf(err), tc.want)
			_, err = pushInvoke(p, padef.CmdModifyPushTransport, padef.ModifyPushTransportRequest{ConnectionId: 1, TransportOptions: o})
			wantCode(t, tc.name+" (modify)", statusOf(err), tc.want)
		})
	}
}

// zonesNoSens strips the per-zone sensitivities.
func zonesNoSens(o *padef.TransportOptionsStruct) {
	for i := range o.TriggerOptions.MotionZones.Value {
		o.TriggerOptions.MotionZones.Value[i].Sensitivity = nil
	}
}

// TestPushAllocateRules holds chip's HandleAllocatePushTransport
// (PushAVStreamTransportLogic.cpp:1064-1381 at 043d5633).
func TestPushAllocateRules(t *testing.T) {
	alloc := func(p *camera.PushTransport, o padef.TransportOptionsStruct) error {
		_, err := pushInvoke(p, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: o})
		return err
	}
	p, m := newPush(t)
	for range 4 {
		allocatePush(t, p, motionOptions())
	}
	wantCode(t, "capacity", statusOf(alloc(p, motionOptions())), contract.StatusResourceExhausted)
	if _, err := p.MatterInvoke(peer(2, 0x55), padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: motionOptions()}); err != nil {
		t.Fatalf("the capacity is per fabric: %v", err)
	}

	q, _ := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints = nil })
	wantPushCluster(t, "no TLS client management", alloc(q, motionOptions()), padef.StatusCodeInvalidTlsEndpoint)
	q, qm := newPush(t, func(c *camera.PushTransportConfig) { c.TLSCertificates = nil })
	if err := alloc(q, motionOptions()); err != nil || qm.credentials[0].RootCertificate != nil {
		t.Fatalf("without certificates: %v %+v", err, qm.credentials)
	}
	o := motionOptions()
	o.Url = "http://example.com/stream/"
	q, _ = newPush(t)
	wantPushCluster(t, "URL", alloc(q, o), padef.StatusCodeInvalidUrl)

	q, _ = newPush(t, func(c *camera.PushTransportConfig) { s := pushStreams(); s.supported = nil; c.Streams = s })
	wantPushCluster(t, "usage", alloc(q, motionOptions()), padef.StatusCodeInvalidStreamUsage)

	zones := func(z ...padef.TransportZoneOptionsStruct) padef.TransportOptionsStruct {
		o := motionOptions()
		v := spec.ValueOf(z)
		o.TriggerOptions.MotionZones = &v
		return o
	}
	zone := func(id uint16) padef.TransportZoneOptionsStruct {
		return padef.TransportZoneOptionsStruct{Zone: spec.ValueOf(id), Sensitivity: u8(3)}
	}
	null := padef.TransportZoneOptionsStruct{Zone: spec.NullOf[uint16](), Sensitivity: u8(3)}
	q, _ = newPush(t)
	wantCode(t, "zone twice", statusOf(alloc(q, zones(zone(1), zone(1)))), contract.StatusAlreadyExists)
	wantCode(t, "null zone twice", statusOf(alloc(q, zones(null, null))), contract.StatusAlreadyExists)
	many := make([]padef.TransportZoneOptionsStruct, 9)
	for i := range many {
		many[i] = zone(uint16(100 + i))
	}
	wantCode(t, "beyond MaxZones", statusOf(alloc(q, zones(many...))), contract.StatusDynamicConstraintError)
	wantPushCluster(t, "unknown zone", alloc(q, zones(zone(5))), padef.StatusCodeInvalidZone)
	r, _ := newPush(t, func(c *camera.PushTransportConfig) { c.Zones = nil })
	wantCode(t, "no zones server", statusOf(alloc(r, zones(zone(1)))), contract.StatusDynamicConstraintError)

	o = motionOptions()
	o.ContainerOptions.CmafContainerOptions.SegmentDuration = 1250
	o.ContainerOptions.CmafContainerOptions.ChunkDuration = 600
	wantPushCluster(t, "segment duration", alloc(q, o), padef.StatusCodeInvalidOptions)
	o = motionOptions()
	o.TriggerOptions.MaxPreRollLen = u16(300)
	wantPushCluster(t, "pre-roll", alloc(q, o), padef.StatusCodeInvalidPreRollLength)
	o.TriggerOptions.MaxPreRollLen = u16(0)
	if err := alloc(q, o); err != nil { // a zero pre-roll is not checked
		t.Fatal(err)
	}
	m.err = spec.Errorf(contract.StatusResourceExhausted, "no uploader")
	if err := alloc(p, motionOptions()); statusOf(err) != contract.StatusResourceExhausted { // capacity first
		t.Fatal(err)
	}
	s, sm := newPush(t)
	sm.err = errors.New("uploader down")
	wantCode(t, "port error", statusOf(alloc(s, motionOptions())), contract.StatusFailure)
	if len(s.Connections()) != 0 {
		t.Fatal("a refused transport was stored")
	}
}

// TestPushStreamRules holds chip's ValidateStreamParameters
// (PushAVStreamTransportLogic.cpp:849-1061 at 043d5633).
func TestPushStreamRules(t *testing.T) {
	alloc := func(o padef.TransportOptionsStruct) error {
		p, _ := newPush(t)
		_, err := pushInvoke(p, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: o})
		return err
	}
	withLists := func(v []padef.VideoStreamStruct, a []padef.AudioStreamStruct) padef.TransportOptionsStruct {
		o := motionOptions()
		o.VideoStreamId, o.AudioStreamId = nil, nil
		if v != nil {
			o.VideoStreams = &v
		}
		if a != nil {
			o.AudioStreams = &a
		}
		return o
	}
	o := motionOptions()
	o.VideoStreams = &[]padef.VideoStreamStruct{{VideoStreamName: "v", VideoStreamId: 1}}
	wantCode(t, "both", statusOf(alloc(o)), contract.StatusInvalidCommand)
	wantCode(t, "neither", statusOf(alloc(withLists(nil, nil))), contract.StatusInvalidCommand)
	wantPushCluster(t, "duplicate video", alloc(withLists([]padef.VideoStreamStruct{{VideoStreamName: "v", VideoStreamId: 1}, {VideoStreamName: "v", VideoStreamId: 11}}, nil)), padef.StatusCodeDuplicateStreamValues)
	wantPushCluster(t, "duplicate audio", alloc(withLists(nil, []padef.AudioStreamStruct{{AudioStreamName: "a", AudioStreamId: 2}, {AudioStreamName: "b", AudioStreamId: 2}})), padef.StatusCodeDuplicateStreamValues)
	wantPushCluster(t, "audio named as video", alloc(withLists([]padef.VideoStreamStruct{{VideoStreamName: "x", VideoStreamId: 1}}, []padef.AudioStreamStruct{{AudioStreamName: "x", AudioStreamId: 2}})), padef.StatusCodeInvalidStream)
	wantCode(t, "unknown listed video", statusOf(alloc(withLists([]padef.VideoStreamStruct{{VideoStreamName: "v", VideoStreamId: 5}}, nil))), contract.StatusInvalidCommand)
	wantCode(t, "unknown listed audio", statusOf(alloc(withLists(nil, []padef.AudioStreamStruct{{AudioStreamName: "a", AudioStreamId: 5}}))), contract.StatusInvalidCommand)
	o = motionOptions()
	o.VideoStreamId = nv(5)
	wantPushCluster(t, "unknown video id", alloc(o), padef.StatusCodeInvalidStream)
	o = motionOptions()
	o.AudioStreamId = nv(5)
	wantPushCluster(t, "unknown audio id", alloc(o), padef.StatusCodeInvalidStream)
	o = motionOptions()
	o.StreamUsage = padef.StreamUsageRecording
	o.VideoStreamId = nnull()
	wantCode(t, "no stream of the usage", statusOf(alloc(o)), contract.StatusInvalidInState)
	o = motionOptions()
	o.VideoStreamId, o.AudioStreamId = nnull(), nnull()
	p, m := newPush(t)
	conn := allocatePush(t, p, o)
	if got := conn.TransportOptions; got.VideoStreamId.Value != 1 || (*got.VideoStreams)[0].VideoStreamName != "video" || (*got.AudioStreams)[0].AudioStreamId != 2 {
		t.Fatalf("selected %+v", got)
	}
	// The lists' first ids become the deprecated ids
	// (PushAVStreamTransportLogic.cpp:1273-1294).
	p2, _ := newPush(t)
	conn = allocatePush(t, p2, withLists([]padef.VideoStreamStruct{{VideoStreamName: "main", VideoStreamId: 11}}, []padef.AudioStreamStruct{{AudioStreamName: "mic", AudioStreamId: 22}}))
	if got := conn.TransportOptions; got.VideoStreamId.Value != 11 || got.AudioStreamId.Value != 22 {
		t.Fatalf("first ids %+v", got)
	}
	_ = m
}

// TestPushConnectionRules holds chip's commands on an allocated transport,
// HandleDeallocatePushTransport to HandleManuallyTriggerTransport
// (PushAVStreamTransportLogic.cpp:1383-1765 at 043d5633).
func TestPushConnectionRules(t *testing.T) {
	p, m := newPush(t)
	conn := allocatePush(t, p, motionOptions())
	id := conn.ConnectionId
	if id != 1 { // GenerateConnectionID starts after 0
		t.Fatalf("first connection id %d", id)
	}
	other := peer(2, 0x55)
	_, err := p.MatterInvoke(other, padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: id})
	wantCode(t, "dealloc other fabric", statusOf(err), contract.StatusNotFound)
	_, err = p.MatterInvoke(other, padef.CmdModifyPushTransport, padef.ModifyPushTransportRequest{ConnectionId: id, TransportOptions: motionOptions()})
	wantCode(t, "modify other fabric", statusOf(err), contract.StatusNotFound)
	_, err = p.MatterInvoke(other, padef.CmdSetTransportStatus, padef.SetTransportStatusRequest{ConnectionId: spec.ValueOf(id), TransportStatus: padef.TransportStatusActive})
	wantCode(t, "status other fabric", statusOf(err), contract.StatusNotFound)
	_, err = pushInvoke(p, padef.CmdSetTransportStatus, padef.SetTransportStatusRequest{ConnectionId: spec.ValueOf(id), TransportStatus: 2})
	wantCode(t, "status 2", statusOf(err), contract.StatusConstraintError)
	_, err = p.MatterInvoke(other, padef.CmdFindTransport, padef.FindTransportRequest{ConnectionId: spec.NullOf[uint16]()})
	wantCode(t, "find none", statusOf(err), contract.StatusNotFound)
	_, err = pushInvoke(p, padef.CmdFindTransport, padef.FindTransportRequest{ConnectionId: spec.ValueOf[uint16](77)})
	wantCode(t, "find unknown", statusOf(err), contract.StatusNotFound)
	if v, _ := p.MatterRead(other, padef.AttrCurrentConnections); len(v.(spec.List[padef.TransportConfigurationStruct])) != 0 {
		t.Fatal("another fabric reads the connection")
	}

	trig := func(req padef.ManuallyTriggerTransportRequest) error {
		_, err := pushInvoke(p, padef.CmdManuallyTriggerTransport, req)
		return err
	}
	base := padef.ManuallyTriggerTransportRequest{ConnectionId: id, ActivationReason: padef.TriggerActivationReasonUserInitiated}
	r := base
	r.ActivationReason = 4
	wantCode(t, "reason", statusOf(trig(r)), contract.StatusConstraintError)
	r = base
	r.TimeControl = &padef.TransportMotionTriggerTimeControlStruct{MaxDuration: 1}
	wantCode(t, "InitialDuration 0", statusOf(trig(r)), contract.StatusConstraintError)
	r.TimeControl = &padef.TransportMotionTriggerTimeControlStruct{InitialDuration: 1}
	wantCode(t, "MaxDuration 0", statusOf(trig(r)), contract.StatusConstraintError)
	r = base
	r.ConnectionId = 77
	wantCode(t, "trigger unknown", statusOf(trig(r)), contract.StatusNotFound)
	wantPushCluster(t, "inactive", trig(base), padef.StatusCodeInvalidTransportStatus)
	// SetTransportStatus with a null id sets every connection of the fabric.
	allocatePush(t, p, motionOptions())
	_, err = pushInvoke(p, padef.CmdSetTransportStatus, padef.SetTransportStatusRequest{ConnectionId: spec.NullOf[uint16](), TransportStatus: padef.TransportStatusActive})
	wantCode(t, "status all", statusOf(err), contract.StatusSuccess)
	for _, c := range p.Connections() {
		if c.TransportStatus != padef.TransportStatusActive {
			t.Fatalf("connection %d inactive", c.ConnectionId)
		}
	}
	wantCode(t, "trigger", statusOf(trig(base)), contract.StatusSuccess)
	wantCode(t, "trigger busy", statusOf(trig(base)), contract.StatusBusy)
	_, err = pushInvoke(p, padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: id})
	wantCode(t, "dealloc busy", statusOf(err), contract.StatusBusy)
	_, err = pushInvoke(p, padef.CmdModifyPushTransport, padef.ModifyPushTransportRequest{ConnectionId: id, TransportOptions: motionOptions()})
	wantCode(t, "modify busy", statusOf(err), contract.StatusBusy)
	_ = m
}

// TestPushTriggerKinds holds chip's HandleManuallyTriggerTransport
// (PushAVStreamTransportLogic.cpp:1665-1765 at 043d5633).
func TestPushTriggerKinds(t *testing.T) {
	p, _ := newPush(t)
	cont := motionOptions()
	cont.TriggerOptions = padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous}
	c1 := allocatePush(t, p, cont)
	cmd := motionOptions()
	cmd.TriggerOptions = padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeCommand, MaxPreRollLen: u16(1000)}
	c2 := allocatePush(t, p, cmd)
	_, err := pushInvoke(p, padef.CmdSetTransportStatus, padef.SetTransportStatusRequest{ConnectionId: spec.NullOf[uint16](), TransportStatus: padef.TransportStatusActive})
	wantCode(t, "activate", statusOf(err), contract.StatusSuccess)
	_, err = pushInvoke(p, padef.CmdManuallyTriggerTransport, padef.ManuallyTriggerTransportRequest{ConnectionId: c1.ConnectionId})
	wantPushCluster(t, "continuous", err, padef.StatusCodeInvalidTriggerType)
	_, err = pushInvoke(p, padef.CmdManuallyTriggerTransport, padef.ManuallyTriggerTransportRequest{ConnectionId: c2.ConnectionId})
	wantCode(t, "command without time control", statusOf(err), contract.StatusDynamicConstraintError)

	f := pushStreams()
	f.softRec = true
	q, _ := newPush(t, func(c *camera.PushTransportConfig) { c.Streams = f })
	o := motionOptions()
	o.StreamUsage = padef.StreamUsageAnalysis
	conn := allocatePush(t, q, o)
	_, err = pushInvoke(q, padef.CmdManuallyTriggerTransport, padef.ManuallyTriggerTransportRequest{ConnectionId: conn.ConnectionId})
	wantCode(t, "privacy", statusOf(err), contract.StatusInvalidInState)
}

// eventLog records the emitted events.
type eventLog struct {
	mu     sync.Mutex
	events []any
}

func (l *eventLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	l.mu.Lock()
	l.events = append(l.events, data)
	l.mu.Unlock()
}

// TestPushEventsAndExpiry holds chip's NotifyTransportStarted and
// NotifyTransportStopped (PushAVStreamTransportLogic.cpp:2197-2264 at
// 043d5633).
func TestPushEventsAndExpiry(t *testing.T) {
	clk := clocktest.New(time.Unix(1_000_000, 0))
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
	log := &eventLog{}
	p.SetMatterEventEmitter(log)
	p.SetEndpoint(3)
	o := motionOptions()
	expiry := uint32(30)
	o.ExpiryTime = &expiry
	conn := allocatePush(t, p, o)
	reason := padef.TriggerActivationReasonUserInitiated
	if err := p.TransportStarted(context.Background(), conn.ConnectionId, padef.TransportTriggerTypeCommand, &reason, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.TransportStopped(context.Background(), conn.ConnectionId, nil); err != nil {
		t.Fatal(err)
	}
	if statusOf(p.TransportStarted(context.Background(), 99, padef.TransportTriggerTypeMotion, nil, nil)) != contract.StatusNotFound || statusOf(p.TransportStopped(context.Background(), 99, nil)) != contract.StatusNotFound {
		t.Fatal("an unknown connection's event")
	}
	if len(log.events) != 2 {
		t.Fatalf("events %+v", log.events)
	}
	begin := log.events[0].(padef.PushTransportBeginEvent)
	end := log.events[1].(padef.PushTransportEndEvent)
	if *begin.CmafSessionNumber != uint64(conn.ConnectionId)+2000 || *begin.ContainerType != padef.ContainerFormatCmaf || *end.CmafSessionNumber != uint64(conn.ConnectionId)+2000 {
		t.Fatalf("events %+v %+v", begin, end)
	}
	// ExpiryTime is the seconds until the deallocation (chip
	// PushAVStreamTransportLogic.cpp:1369).
	clk.Advance(29 * time.Second)
	if len(p.Connections()) != 1 {
		t.Fatal("expired early")
	}
	clk.Advance(time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for len(p.Connections()) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(p.Connections()) != 0 || len(m.deallocated) != 1 {
		t.Fatalf("not expired: %+v", p.Connections())
	}
	var _ padef.Host = p
}

func TestPushAttachTLS(t *testing.T) {
	p, _ := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.TLSCertificates = nil, nil })
	_, err := pushInvoke(p, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: motionOptions()})
	wantPushCluster(t, "before AttachTLS", err, padef.StatusCodeInvalidTlsEndpoint)
	p.AttachTLS("cam", fakeTLS{}, fakeCerts{})
	allocatePush(t, p, motionOptions())
	// Another node's lookup takes the place of the one before, the
	// configuration's stays.
	p.AttachTLS("cam", fakeTLS{nullCCDID: true}, nil)
	_, err = pushInvoke(p, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: motionOptions()})
	wantPushCluster(t, "under the other lookup", err, padef.StatusCodeInvalidTlsEndpoint)
	own, _ := newPush(t)
	own.AttachTLS("cam", fakeTLS{nullCCDID: true}, nil)
	allocatePush(t, own, motionOptions())
}

// TestPushEmptyStreamListIsStoredAbsent: an empty VideoStreams or
// AudioStreams list is stored absent — in the allocate response, in
// CurrentConnections and after a modify — beside a deprecated stream id as
// beside the other list. Mirrors connectedhomeip
// src/app/clusters/push-av-stream-transport-server/push-av-stream-transport-storage.h:430-457
// at 043d5633 (TransportOptionsStorage copies the request's lists stream by
// stream) and push-av-stream-transport-storage.h:495-506, push-av-stream-transport-storage.h:539-550 (a list with no stream is cleared, not set
// empty).
func TestPushEmptyStreamListIsStoredAbsent(t *testing.T) {
	p, _ := newPush(t)
	read := func(id uint16) padef.TransportOptionsStruct {
		t.Helper()
		v, _ := p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), padef.AttrCurrentConnections)
		var conns []padef.TransportConfigurationStruct
		if !spec.Assign(&conns, v) {
			t.Fatalf("CurrentConnections %v", v)
		}
		for _, c := range conns {
			if c.ConnectionId == id {
				return *c.TransportOptions
			}
		}
		t.Fatalf("connection %d is not in CurrentConnections %v", id, v)
		return padef.TransportOptionsStruct{}
	}
	absent := func(what string, o padef.TransportOptionsStruct, video bool) {
		t.Helper()
		if video && o.VideoStreams != nil {
			t.Errorf("%s: VideoStreams %v, want absent", what, *o.VideoStreams)
		}
		if !video && o.AudioStreams != nil {
			t.Errorf("%s: AudioStreams %v, want absent", what, *o.AudioStreams)
		}
	}

	o := motionOptions()
	o.AudioStreamId = nil
	o.AudioStreams = &[]padef.AudioStreamStruct{}
	conn := allocatePush(t, p, o)
	absent("beside the deprecated video id, the response", *conn.TransportOptions, false)
	absent("beside the deprecated video id, CurrentConnections", read(conn.ConnectionId), false)

	o = motionOptions()
	o.VideoStreamId, o.AudioStreamId = nil, nil
	o.VideoStreams = &[]padef.VideoStreamStruct{{VideoStreamName: "main", VideoStreamId: 1}}
	o.AudioStreams = &[]padef.AudioStreamStruct{}
	conn = allocatePush(t, p, o)
	absent("beside a video list, the response", *conn.TransportOptions, false)
	absent("beside a video list, CurrentConnections", read(conn.ConnectionId), false)

	o = motionOptions()
	o.VideoStreamId = nil
	o.VideoStreams = &[]padef.VideoStreamStruct{}
	_, err := pushInvoke(p, padef.CmdModifyPushTransport, padef.ModifyPushTransportRequest{ConnectionId: conn.ConnectionId, TransportOptions: o})
	wantCode(t, "ModifyPushTransport", statusOf(err), contract.StatusSuccess)
	absent("a modify beside the deprecated audio id, CurrentConnections", read(conn.ConnectionId), true)
}
