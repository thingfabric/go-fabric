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
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// countingTLS provisions the endpoints of fabric 1 that count names and
// keeps their reference counts — chip's
// TestTLSClientManagementDelegateReportingCounts
// (TestPushAVStreamTransportCluster.cpp:525-550 at 043d5633).
type countingTLS struct {
	fakeTLS
	mu    sync.Mutex
	count map[uint16]int
	// held is each holder's share of count.
	held map[string]map[uint16]int
	// told, when set, is an observer of ProvisionedEndpoints.
	told func()
}

func newCountingTLS(count map[uint16]int) *countingTLS {
	return &countingTLS{count: count, held: map[string]map[uint16]int{}}
}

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

func (c *countingTLS) MutateEndpointReferenceCount(ctx context.Context, holder string, fabric datatype.FabricIndex, id uint16, delta int8) error {
	c.mu.Lock()
	if _, ok := c.count[id]; !ok || fabric != 1 {
		c.mu.Unlock()
		return errors.New("no endpoint")
	}
	c.moveLocked(holder, id, int(delta))
	c.mu.Unlock()
	if c.told != nil {
		hostcall.Tell(ctx, c.told)
	}
	return nil
}

func (c *countingTLS) moveLocked(holder string, id uint16, delta int) {
	if c.held[holder] == nil {
		c.held[holder] = map[uint16]int{}
	}
	c.held[holder][id] += delta
	c.count[id] += delta
}

func (c *countingTLS) HoldEndpoints(_ context.Context, holder string, uses []tcldef.EndpointUse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.count {
		n := 0
		for _, u := range uses {
			if u.EndpointID == id && u.FabricIndex == 1 {
				n += int(u.Count)
			}
		}
		c.moveLocked(holder, id, n-c.held[holder][id])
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

// TestRestoredTransportsAreCounted: a server states the transports it was
// built or restored with as its whole share, so an endpoint two cameras use
// counts both, and a camera built anew after a restart replaces what it held.
// chip's three UpgradeFromUncountedFirmware cases raise one stored number
// instead, which with two servers is the larger (PushAVStreamTransportLogic.cpp
// :327-384 at 043d5633).
func TestRestoredTransportsAreCounted(t *testing.T) {
	stored := make([]padef.TransportConfigurationStruct, 130)
	for i := range stored {
		o := motionOptions()
		stored[i] = padef.TransportConfigurationStruct{ConnectionId: uint16(i) + 1, TransportStatus: padef.TransportStatusInactive, TransportOptions: &o, FabricIndex: 1}
	}
	stored[0].TransportOptions.TlsEndpointId = 2
	tls := newCountingTLS(map[uint16]int{1: 0, 2: 0})
	camera1 := func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.TLSHolder, c.Connections = tls, "one", stored }
	newPush(t, camera1)
	second, _ := newPush(t, func(c *camera.PushTransportConfig) {
		c.TLSEndpoints, c.TLSHolder, c.Connections = tls, "two", stored[:3]
	})
	tls.want(t, "two cameras", map[uint16]int{1: 131, 2: 2})
	newPush(t, camera1)
	tls.want(t, "the first built anew", map[uint16]int{1: 131, 2: 2})
	restored := specbase.Values{padef.AttrCurrentConnections: spec.List[padef.TransportConfigurationStruct](stored[1:2])}
	if err := second.RestoreAttributes(context.Background(), restored); err != nil {
		t.Fatal(err)
	}
	tls.want(t, "the second restored to one", map[uint16]int{1: 130, 2: 1})
}

// TestAttachTLSStatesTheShareOnce: a server without TLS lookups of its own
// states its share when it gets them, once for the same ones, again under
// another node's; lookups the host set stay, and need a holder's name.
func TestAttachTLSStatesTheShareOnce(t *testing.T) {
	o := motionOptions()
	conns := []padef.TransportConfigurationStruct{{ConnectionId: 1, TransportStatus: padef.TransportStatusInactive, TransportOptions: &o, FabricIndex: 1}}
	first, other := newCountingTLS(map[uint16]int{1: 0}), newCountingTLS(map[uint16]int{1: 0})
	p, _ := newPush(t, func(c *camera.PushTransportConfig) {
		c.TLSEndpoints, c.TLSCertificates, c.Connections = nil, nil, conns
	})
	p.AttachTLS("cam", first, fakeCerts{})
	first.moveLocked("cam", 1, 1) // an allocation in flight, not in the table yet
	p.AttachTLS("cam", first, fakeCerts{})
	first.want(t, "attached twice", map[uint16]int{1: 2})
	p.AttachTLS("cam", other, fakeCerts{})
	other.want(t, "under another node", map[uint16]int{1: 1})

	own, _ := newPush(t, func(c *camera.PushTransportConfig) { c.TLSEndpoints, c.Connections = first, conns })
	own.AttachTLS("node", other, fakeCerts{})
	other.want(t, "a host's own lookup stays", map[uint16]int{1: 1})
	if _, err := camera.NewPushTransport(camera.PushTransportConfig{Version: versiontest.Profile(), Port: newMockPush(), TLSEndpoints: first}); !errors.Is(err, camera.ErrNoTLSHolder) {
		t.Errorf("TLSEndpoints without a holder: %v", err)
	}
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
