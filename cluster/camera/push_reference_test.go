// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package camera_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// countingTLS provisions the endpoints of fabric 1 that count names and
// keeps their reference counts — chip's CountingTLSClientManagementDelegate
// (TestPushAVStreamTransportCluster.cpp at 043d5633).
type countingTLS struct {
	fakeTLS
	mu    sync.Mutex
	count map[uint16]int
	// told, when set, is an observer of ProvisionedEndpoints.
	told func()
}

func newCountingTLS(count map[uint16]int) *countingTLS { return &countingTLS{count: count} }

func (c *countingTLS) ProvisionedEndpoint(fabric datatype.FabricIndex, id uint16) (tcldef.TLSEndpointStruct, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.count[id]
	if !ok || fabric != 1 {
		return tcldef.TLSEndpointStruct{}, false
	}
	ep, _ := c.fakeTLS.ProvisionedEndpoint(fabric, id)
	ep.ReferenceCount = uint8(n)
	return ep, true
}

func (c *countingTLS) MutateEndpointReferenceCount(ctx context.Context, fabric datatype.FabricIndex, id uint16, delta int8) error {
	c.mu.Lock()
	if _, ok := c.count[id]; !ok || fabric != 1 {
		c.mu.Unlock()
		return errors.New("no endpoint")
	}
	c.count[id] += int(delta)
	c.mu.Unlock()
	if c.told != nil {
		hostcall.Tell(ctx, c.told)
	}
	return nil
}

func (c *countingTLS) want(t *testing.T, when string, want map[uint16]int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !maps.Equal(c.count, want) {
		t.Errorf("%s: reference counts %v, want %v", when, c.count, want)
	}
}

func modifyPush(p *camera.PushTransport, id uint16, o padef.TransportOptionsStruct) error {
	_, err := p.MatterInvoke(peer(1, 0x55), padef.CmdModifyPushTransport, padef.ModifyPushTransportRequest{ConnectionId: id, TransportOptions: o})
	return err
}

// TestTransportsHoldAReferenceOnTheirTLSEndpoint is
// TransportsHoldReferenceOnTLSEndpoint, ExpiredTransportReleasesTLSEndpointReference
// and FailedStoreOfNewTransportReleasesTLSEndpointReference of chip's
// TestPushAVStreamTransportCluster.cpp at 043d5633.
func TestTransportsHoldAReferenceOnTheirTLSEndpoint(t *testing.T) {
	tls := newCountingTLS(map[uint16]int{1: 0, 2: 0})
	clk := clocktest.New(time.Unix(1_000_000, 0))
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.Clock = tls, clk })
	a, b := allocatePush(t, p, motionOptions()), allocatePush(t, p, motionOptions())
	tls.want(t, "two transports", map[uint16]int{1: 2, 2: 0})

	moved := motionOptions()
	moved.TlsEndpointId = 2
	wantCode(t, "ModifyPushTransport", statusOf(modifyPush(p, a.ConnectionId, moved)), contract.StatusSuccess)
	tls.want(t, "one moved", map[uint16]int{1: 1, 2: 1})
	if n := len(m.modified); n != 1 || m.modified[0].Endpoint.EndpointId != 2 || string(m.modified[0].ClientCertificate) != "client" {
		t.Errorf("the port was handed %+v", m.modified)
	}
	moved.TlsEndpointId = 9
	wantPushCluster(t, "an endpoint not provisioned", modifyPush(p, a.ConnectionId, moved), padef.StatusCodeInvalidTlsEndpoint)
	if n := len(m.modified); n != 1 {
		t.Errorf("the refused modification reached the port")
	}

	_, err := p.MatterInvoke(peer(1, 0x55), padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: b.ConnectionId})
	wantCode(t, "DeallocatePushTransport", statusOf(err), contract.StatusSuccess)
	tls.want(t, "one deallocated", map[uint16]int{1: 0, 2: 1})

	refused := motionOptions()
	track := strings.Repeat("v", 17) // CurrentConnections refuses the entry
	refused.ContainerOptions.CmafContainerOptions.TrackName = &track
	_, err = p.MatterInvoke(peer(1, 0x55), padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: refused})
	wantCode(t, "an allocation the server cannot keep", statusOf(err), contract.StatusFailure)
	tls.want(t, "a refused allocation", map[uint16]int{1: 0, 2: 1})

	expiring := motionOptions()
	seconds := uint32(5)
	expiring.ExpiryTime = &seconds
	allocatePush(t, p, expiring)
	tls.want(t, "a transport that expires", map[uint16]int{1: 1, 2: 1})
	clk.Advance(5 * time.Second)

	p.Close()
	_, _ = p.MatterInvoke(peer(1, 0x55), padef.CmdFindTransport, padef.FindTransportRequest{}) // behind the expiry on op
	tls.want(t, "the transport expired", map[uint16]int{1: 0, 2: 1})

	// A removed fabric's endpoints leave with it: nothing is counted down.
	if err := p.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	tls.want(t, "the fabric removed", map[uint16]int{1: 0, 2: 1})
	if m.statuses[a.ConnectionId] != padef.TransportStatusInactive {
		t.Error("the removed fabric's transport was not set inactive before it was deallocated")
	}
}

// TestModificationTheServerCannotKeepIsUndone is
// FailedStoreOfModifiedTransportRestoresDelegateOptions: the port gets the
// previous options with their endpoint's certificates, and the transport
// stays counted on that endpoint.
func TestModificationTheServerCannotKeepIsUndone(t *testing.T) {
	tls := newCountingTLS(map[uint16]int{1: 0, 2: 0})
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints = tls })
	conn := allocatePush(t, p, motionOptions())
	o := motionOptions()
	track := strings.Repeat("v", 17)
	o.TlsEndpointId, o.ContainerOptions.CmafContainerOptions.TrackName = 2, &track
	wantCode(t, "ModifyPushTransport", statusOf(modifyPush(p, conn.ConnectionId, o)), contract.StatusFailure)
	tls.want(t, "the refused modification", map[uint16]int{1: 1, 2: 0})
	if n := len(m.modified); n != 2 || m.modified[1].Endpoint.EndpointId != 1 || m.allocated[conn.ConnectionId].TlsEndpointId != 1 {
		t.Errorf("the port holds %+v after %d modifications", m.allocated[conn.ConnectionId], n)
	}
}

// TestRestoredTransportsAreCounted: each server adds the transports it was
// built or restored with, so an endpoint two cameras use counts both; TLS
// servers attached later are told then, once. chip's three
// UpgradeFromUncountedFirmware cases raise a stored count instead, which with
// two servers is the larger number (PushAVStreamTransportLogic.cpp:327-384 at
// 043d5633).
func TestRestoredTransportsAreCounted(t *testing.T) {
	stored := make([]padef.TransportConfigurationStruct, 130)
	for i := range stored {
		o := motionOptions()
		stored[i] = padef.TransportConfigurationStruct{ConnectionId: uint16(i) + 1, TransportStatus: padef.TransportStatusInactive, TransportOptions: &o, FabricIndex: 1}
	}
	stored[0].TransportOptions.TlsEndpointId = 2
	two := newCountingTLS(map[uint16]int{1: 0, 2: 0})
	newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.Connections = two, stored })
	second, _ := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.Connections = two, stored[:3] })
	two.want(t, "two cameras", map[uint16]int{1: 131, 2: 2})
	restored := specbase.Values{padef.AttrCurrentConnections: spec.List[padef.TransportConfigurationStruct](stored[1:2])}
	if err := second.RestoreAttributes(context.Background(), restored); err != nil {
		t.Fatal(err)
	}
	two.want(t, "the second restored to one", map[uint16]int{1: 130, 2: 1})
	second.ReleaseTLS()
	second.ReleaseTLS()
	two.want(t, "the second left", map[uint16]int{1: 129, 2: 1})
	second.AttachTLS(two, fakeCerts{})
	two.want(t, "the second is back", map[uint16]int{1: 130, 2: 1})

	tls := newCountingTLS(map[uint16]int{1: 0, 2: 0})
	p, _ := newPush(t, func(c *camera.PushTransportConfig) {
		c.TLSEndpoints, c.TLSCertificates, c.Connections = nil, nil, stored
	})
	p.AttachTLS(tls, fakeCerts{})
	p.AttachTLS(tls, fakeCerts{})
	tls.want(t, "attached twice", map[uint16]int{1: 129, 2: 1})
}

// TestTheTLSServersObserverMayCallTheCameraBack: what counting an endpoint
// tells the TLS server's observers is told once the command released the
// camera, so an observer may invoke it.
func TestTheTLSServersObserverMayCallTheCameraBack(t *testing.T) {
	tls := newCountingTLS(map[uint16]int{1: 0})
	p, _ := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints = tls })
	told := 0
	tls.told = func() {
		told++
		_, _ = p.MatterInvoke(peer(1, 0x55), padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: 999})
	}
	allocatePush(t, p, motionOptions())
	if told != 1 {
		t.Errorf("told %d times", told)
	}
}

// TestPushEventsOfAConnectionThatLeft is
// NotifyTransportEventsReportResolvedSessionAndActivationReasonConformance
// and NotifyTransportStoppedAfterDeallocationEmitsSuppliedCMAFSessionNumber.
func TestPushEventsOfAConnectionThatLeft(t *testing.T) {
	p, _ := newPush(t)
	log := &eventLog{}
	p.SetMatterEventEmitter(log)
	p.SetEndpoint(3)
	conn := allocatePush(t, p, motionOptions())
	ctx, reason := context.Background(), padef.TriggerActivationReasonAutomation
	if err := p.TransportStarted(ctx, conn.ConnectionId, padef.TransportTriggerTypeCommand, nil, nil); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("a command trigger without a reason: %v", err)
	}
	if err := p.TransportStarted(ctx, conn.ConnectionId, padef.TransportTriggerTypeMotion, &reason, nil); err != nil {
		t.Fatal(err)
	}
	_, err := p.MatterInvoke(peer(1, 0x55), padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: conn.ConnectionId})
	wantCode(t, "DeallocatePushTransport", statusOf(err), contract.StatusSuccess)
	if err := p.TransportStopped(ctx, conn.ConnectionId, new(uint64(77))); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 2 {
		t.Fatalf("events %+v", log.events)
	}
	if begin := log.events[0].(padef.PushTransportBeginEvent); begin.ActivationReason != nil {
		t.Errorf("a motion trigger's begin carries the reason %v", *begin.ActivationReason)
	}
	if end := log.events[1].(padef.PushTransportEndEvent); end.CmafSessionNumber == nil || *end.CmafSessionNumber != 77 || *end.ContainerType != padef.ContainerFormatCmaf {
		t.Errorf("end %+v", end)
	}
}
