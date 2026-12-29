// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

type tlsKeys struct{}

func (tlsKeys) GenerateCSR(context.Context, datatype.FabricIndex, uint16, bool, []byte) (csr, sig []byte, err error) {
	return []byte{1}, []byte{2}, nil
}
func (tlsKeys) CertificateValid(context.Context, []byte) bool { return true }
func (tlsKeys) ClientKeyMatches(context.Context, datatype.FabricIndex, uint16, []byte) bool {
	return true
}
func (tlsKeys) RemoveClientKey(context.Context, datatype.FabricIndex, uint16) {}

type pushPort struct{}

func (pushPort) AllocatePushTransport(context.Context, uint16, datatype.FabricIndex, padef.TransportOptionsStruct, padef.TLSCredentials) error {
	return nil
}
func (pushPort) DeallocatePushTransport(context.Context, uint16) error { return nil }
func (pushPort) ModifyPushTransport(context.Context, uint16, padef.TransportOptionsStruct, padef.TLSCredentials) error {
	return nil
}

func (pushPort) SetTransportStatus(context.Context, []uint16, padef.TransportStatusEnum) error {
	return nil
}

func (pushPort) ManuallyTriggerTransport(context.Context, uint16, padef.TriggerActivationReasonEnum, *padef.TransportMotionTriggerTimeControlStruct) error {
	return nil
}
func (pushPort) TransportBusy(context.Context, uint16) bool { return false }
func (pushPort) ValidateBandwidthLimit(context.Context, padef.StreamUsageEnum, *uint16, *uint16) error {
	return nil
}
func (pushPort) CMAFSessionNumber(context.Context, uint16) (uint64, bool) { return 0, false }

// serverOn returns the cluster's server on ep.
func serverOn(ep *endpoint.Endpoint, clusterID datatype.ClusterID) contract.ClusterServer {
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv.MatterDescribe().ID == clusterID {
			return srv
		}
	}
	return nil
}

func invokeOn(t *testing.T, srv contract.ClusterServer, cmd datatype.CommandID, req any) (any, error) {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})
	return srv.MatterInvoke(ctx, cmd, req)
}

// TestNodeServesTheTLSServers: node.Config.TLS mounts TlsCertificateManagement
// and TlsClientManagement on endpoint 0, and a camera's
// PushAvStreamTransport, declared without TLS lookups, validates its
// TLSEndpointID against them.
func TestNodeServesTheTLSServers(t *testing.T) {
	cam, err := device.NewCamera(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("cam"), Name: "cam"},
		padef.Declare{PushTransportPort: pushPort{}}, cameraRequired())
	if err != nil {
		t.Fatal(err)
	}
	site := quietSite(t)
	d := site.AddDevice(fabrictest.Topology{
		Bridged:   []node.Endpoint{cam},
		Configure: func(cfg *node.Config) { cfg.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}} },
	})
	// Fabric 1, whose tables outlast the reassembly below.
	if _, err := site.AddController(fabrictest.ControllerOptions{}).Commission(parityCtx(t), d, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	var root *endpoint.Endpoint
	for _, ep := range fabrictestseam.DeviceOf(d).Endpoints() {
		if ep.IsRoot() {
			root = ep
		}
	}
	if root == nil || root.ID != 0 {
		t.Fatal("no root endpoint")
	}
	certs, ok := serverOn(root, tcmdef.ClusterID).(*tls.CertificateManagement)
	if !ok {
		t.Fatal("TlsCertificateManagement is not on endpoint 0")
	}
	client, ok := serverOn(root, tcldef.ClusterID).(*tls.ClientManagement)
	if !ok {
		t.Fatal("TlsClientManagement is not on endpoint 0")
	}
	if d.Node().Root().TLSCertificateManagement != certs || d.Node().Root().TLSClientManagement != client {
		t.Fatal("RootClusters does not name the mounted servers")
	}

	resp, err := invokeOn(t, certs, tcmdef.CmdProvisionRootCertificate, tcmdef.ProvisionRootCertificateRequest{Certificate: []byte("root"), Caid: spec.NullOf[uint16]()})
	if err != nil {
		t.Fatal(err)
	}
	caid := resp.(tcmdef.ProvisionRootCertificateResponse).Caid
	resp, err = invokeOn(t, certs, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.NullOf[uint16]()})
	if err != nil {
		t.Fatal(err)
	}
	ccdid := resp.(tcmdef.ClientCsrResponse).Ccdid
	if _, err = invokeOn(t, certs, tcmdef.CmdProvisionClientCertificate, tcmdef.ProvisionClientCertificateRequest{Ccdid: ccdid, ClientCertificate: []byte("client")}); err != nil {
		t.Fatal(err)
	}
	resp, err = invokeOn(t, client, tcldef.CmdProvisionEndpoint, tcldef.ProvisionEndpointRequest{
		Hostname: []byte("upload.example"), Port: 443, Caid: caid, Ccdid: spec.ValueOf(ccdid), EndpointId: spec.NullOf[uint16](),
	})
	if err != nil {
		t.Fatal(err)
	}
	tlsEndpoint := resp.(tcldef.ProvisionEndpointResponse).EndpointId

	num, ok := d.EndpointOf("cam")
	if !ok {
		t.Fatal("the camera is not served")
	}
	var push *camera.PushTransport
	for _, ep := range fabrictestseam.DeviceOf(d).Endpoints() {
		if ep.ID == num {
			push, _ = serverOn(ep, padef.ClusterID).(*camera.PushTransport)
		}
	}
	if push == nil {
		t.Fatal("the camera serves no kit PushAvStreamTransport")
	}
	opts := padef.TransportOptionsStruct{
		StreamUsage: padef.StreamUsageLiveView, TlsEndpointId: tlsEndpoint + 1, Url: "https://upload.example/cam/",
		TriggerOptions:   padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous},
		ContainerOptions: padef.ContainerOptionsStruct{CmafContainerOptions: &padef.CMAFContainerOptionsStruct{SegmentDuration: 1000}},
	}
	_, err = invokeOn(t, push, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: opts})
	var cs im.MatterClusterStatusError
	if !errors.As(err, &cs) || func() bool {
		c, ok := cs.MatterClusterStatus()
		return !ok || c != uint8(padef.StatusCodeInvalidTlsEndpoint)
	}() {
		t.Fatalf("an unprovisioned TLS endpoint: %v", err)
	}
	// The node's endpoint is valid: the check moves on to the stream usage,
	// which the camera without streams does not support.
	opts.TlsEndpointId = tlsEndpoint
	_, err = invokeOn(t, push, padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: opts})
	if !errors.As(err, &cs) || func() bool {
		c, ok := cs.MatterClusterStatus()
		return !ok || c != uint8(padef.StatusCodeInvalidStreamUsage)
	}() {
		t.Fatalf("the node's TLS endpoint: %v", err)
	}

	// A transport holds the endpoint while its camera is away, and until it
	// is forgotten.
	conn := padef.TransportConfigurationStruct{ConnectionId: 1, TransportStatus: padef.TransportStatusInactive, TransportOptions: &opts, FabricIndex: 1}
	if err := push.RestoreAttributes(context.Background(), specbase.Values{padef.AttrCurrentConnections: []padef.TransportConfigurationStruct{conn}}); err != nil {
		t.Fatal(err)
	}
	remove := func() error {
		_, err := invokeOn(t, client, tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: tlsEndpoint})
		return err
	}
	if err := remove(); specserver.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("RemoveEndpoint under a transport: %v, want INVALID_IN_STATE", err)
	}
	if err := d.Act(func(n *node.Node) error {
		return n.Aggregator().Remove(context.Background(), endpoint.StringKey("cam"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := remove(); specserver.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("RemoveEndpoint while the camera is away: %v, want INVALID_IN_STATE", err)
	}
	if err := d.Act(func(n *node.Node) error {
		return n.Aggregator().Forget(context.Background(), endpoint.StringKey("cam"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Errorf("RemoveEndpoint once the camera is forgotten: %v", err)
	}
}
