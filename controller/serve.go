// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/camera"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/schema"
)

// The controller's own endpoints — what it serves to the nodes of its
// fabric under its one operational identity, RootNodeID.
//
// matter.js's controller is a ServerNode with the ControllerBehavior: the
// behavior and the peers on one node (ControllerBehavior.ts:43-50,
// Peers.ts:115,:554-557,:579-584 at 2fc8945be). matterjs-server composes its
// controller so, and adds the OTA provider and the camera controller with
// its WebRtcTransportRequestor as endpoints
// (packages/ws-controller/src/controller/ControllerNode.ts:33,:140-147 at
// 9df552b). Those endpoints are served by the node's
// InteractionServer on the same sessions the controller opens, and a
// camera that stores the invoker as its PeerNodeID calls the controller
// back on them. This module's controller composes the same tree from the
// layers below the roles (endpoint, cluster/core, cluster/camera) and
// installs it into the client stack's Interaction Model server
// (client/interaction, [interaction.NewServer]); the endpoints
// are bare ([endpoint.Endpoint.IsBare]), listed here by hand. There is no
// second node, no second socket and no second identity (ADR 0026
// principles 1, 2 and 12; concept of issue 410).

// CameraConfig turns on the controller side of Matter cameras: endpoint
// [CameraControllerEndpoint] with the Camera Controller device type and a
// WebRtcTransportRequestor the cameras of the fabric reach (matter.js
// packages/node/src/devices/camera-controller.ts:133 mandates the requestor; the entry that lets a
// camera reach it mirrors WebRtcTransportRequestorServer.ts:117-128 and :142-180). The
// stream management over it is the camera service (controller/camera).
type CameraConfig struct{}

// Endpoint numbers of the controller's tree. The root is 0; the camera
// controller sits at 1 and the OTA provider at 2, as matterjs-server adds
// them (packages/ws-controller/src/controller/ControllerNode.ts:140-147 at
// 9df552b: the provider first when enabled, the camera controller after
// it).
const (
	CameraControllerEndpoint datatype.EndpointNumber = 1
	OTAProviderEndpoint      datatype.EndpointNumber = 2
)

// CameraSignalKind names a signal the camera sent to the requestor.
type CameraSignalKind uint8

// The requestor's signals (WebRtcTransportRequestor's commands: Offer,
// Answer, ICECandidates, End), and the refusal of one.
const (
	CameraSignalOffer CameraSignalKind = iota + 1
	CameraSignalAnswer
	CameraSignalICECandidates
	CameraSignalEnd
	// CameraSignalRefused is a command the requestor answered NOT_FOUND,
	// because it holds no session of that id for the camera's fabric and
	// node; CameraSignal.Refused names the command, and the Session
	// carries the id, the fabric and the node only.
	CameraSignalRefused
)

// CameraSignal is one command a camera invoked on the controller's
// WebRtcTransportRequestor, with the session it names.
type CameraSignal struct {
	Kind    CameraSignalKind
	Session wrdef.WebRTCSessionStruct
	// SDP is the offer's or answer's SDP.
	SDP string
	// Offer carries the Offer command's remaining fields.
	Offer wrdef.OfferRequest
	// Candidates are the ICECandidates command's candidates.
	Candidates []wrdef.ICECandidateStruct
	// Reason is the End command's reason.
	Reason wrdef.WebRTCEndReasonEnum
	// Refused is the command of a CameraSignalRefused.
	Refused wrdef.Signal
}

// served is the controller's own endpoint tree and what it hangs on it.
type served struct {
	topology   *endpoint.Topology
	dispatcher *endpoint.TopologyDispatcher
	requestor  *CameraRequestor

	log     *slog.Logger
	signals observe.ContextListeners[CameraSignal]
}

// servesEndpoints reports whether cfg composes a tree at all.
func servesEndpoints(cfg Config) bool { return cfg.Camera != nil || cfg.OTA != nil }

// serveEndpoints composes the tree cfg asks for and installs it into the
// client stack's Interaction Model server; nothing is composed without
// [Config.Camera] and [Config.OTA].
func (c *Controller) serveEndpoints(cfg Config, log *slog.Logger) error {
	if !servesEndpoints(cfg) {
		return nil
	}
	return c.composeTree(cfg, log)
}

// composeTree builds the tree and installs it.
func (c *Controller) composeTree(cfg Config, log *slog.Logger) error {
	s := &served{log: log}
	var endpoints []*endpoint.Endpoint
	parts := []datatype.EndpointNumber{}
	if cfg.Camera != nil {
		requestor, err := camera.NewRequestor(camera.RequestorConfig{
			Version: c.version,
			Port:    cameraPort{s: s, ring: c.diagRing}, Clock: cfg.Clock, Logger: log.With(slog.Int("endpoint", int(CameraControllerEndpoint))),
		})
		if err != nil {
			return err
		}
		s.requestor = requestor
		ep, err := bareEndpoint(c.version, CameraControllerEndpoint, datatype.DeviceTypeID(0x0147), requestor)
		if err != nil {
			return err
		}
		endpoints = append(endpoints, ep)
		parts = append(parts, CameraControllerEndpoint)
	}
	if c.otaProvider != nil {
		ep, err := bareEndpoint(c.version, OTAProviderEndpoint, datatype.DeviceTypeID(0x0014), c.otaProvider.server)
		if err != nil {
			return err
		}
		endpoints = append(endpoints, ep)
		parts = append(parts, OTAProviderEndpoint)
	}
	root, err := bareEndpoint(c.version, 0, datatype.DeviceTypeID(0x0016))
	if err != nil {
		return err
	}
	rootDescriptor(root).SetPartsList(parts)
	s.topology = &endpoint.Topology{Version: c.version, Endpoints: append([]*endpoint.Endpoint{root}, endpoints...), VendorID: c.fabric.RootVendorID}
	s.dispatcher = endpoint.NewTopologyDispatcher(s.topology)
	s.dispatcher.SetACLLister(servedACL{c: c, s: s, ota: c.otaProvider != nil})
	// The tree's server takes the protocol from the registry's report-only
	// handler (commissioner.New registered it) and hands the reports on.
	srv, err := interaction.NewServer(c.subs, interaction.ServerConfig{
		Dispatcher: s.dispatcher,
		// What the served clusters read of the session a command came on, as
		// the bridge stamps it on a node.
		RequestContext: func(ctx context.Context, s *exchange.Session) context.Context {
			return mattercore.WithInvokeSession(mattercore.WithInvokeSessionID(ctx, s.ID()), s)
		},
	})
	if err != nil {
		return fmt.Errorf("controller: serve: %w", err)
	}
	srv.Register(c.mgr)
	c.served = s
	attrs := []slog.Attr{slog.Int("endpoints", len(s.topology.Endpoints)), slog.Bool("camera", cfg.Camera != nil), slog.Bool("ota", cfg.OTA != nil)}
	if s.requestor != nil {
		attrs = append(attrs, slog.Int("camera_endpoint", int(CameraControllerEndpoint)))
	}
	if c.otaProvider != nil {
		attrs = append(attrs, slog.Int("ota_endpoint", int(OTAProviderEndpoint)))
	}
	log.LogAttrs(context.Background(), slog.LevelInfo, "controller.serve.endpoints", attrs...)
	return nil
}

// bareEndpoint lists one endpoint of the tree: its Descriptor (device
// type at the version's revision, the server list of what it serves) and
// the servers themselves, published as its attached set.
func bareEndpoint(version *schema.VersionProfile, id datatype.EndpointNumber, deviceType datatype.DeviceTypeID, servers ...contract.ClusterServer) (*endpoint.Endpoint, error) {
	rev, ok := version.DeviceTypeRevision(deviceType)
	if !ok {
		return nil, fmt.Errorf("controller: device type 0x%04X is not in the Matter version", uint32(deviceType))
	}
	serverList := []datatype.ClusterID{descdef.ClusterID}
	for _, srv := range servers {
		serverList = append(serverList, srv.MatterDescribe().ID)
	}
	desc, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: version, DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: deviceType, Revision: rev}}, ServerList: serverList})
	if err != nil {
		return nil, err
	}
	ep := &endpoint.Endpoint{ID: id, DeviceType: deviceType, Reachable: true, Version: version} //nolint:gosec // a device type id of the snapshot
	ep.PublishClusterServers(append([]contract.ClusterServer{desc}, servers...))
	return ep, nil
}

func rootDescriptor(root *endpoint.Endpoint) *mattercore.Descriptor {
	for _, srv := range root.AttachedClusterServers() {
		if d, ok := srv.(*mattercore.Descriptor); ok {
			return d
		}
	}
	return nil
}

// servedACL is the ACL the tree is served under: on our fabric, the
// administrator is RootNodeID — ourselves — and the nodes the registry holds
// may operate the requestor over CASE. The entry is the one matter.js's
// requestor adds for itself (WebRtcTransportRequestorServer.ts:167-176, acl:
// Operate, CASE, no subject, the requestor's endpoint and cluster) and node/
// adds on the device side (node/webrtc_requestor_acl.go), with the known nodes
// as its subjects: a node the host forgot or decommissioned has its
// certificate still (BD-Matter-Controller-ServedToKnownNodes). Another fabric
// holds nothing.
type servedACL struct {
	c *Controller
	s *served
	// ota is whether the tree serves the OTA provider, fixed when the tree
	// is built: ListACL runs on the receive path, which Close does not
	// wait for, while Close clears c.otaProvider.
	ota bool
}

func (a servedACL) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if fabricIndex != a.c.fabricIndex() {
		return nil, nil
	}
	entries := []contract.ACLEntry{{
		FabricIndex: fabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{uint64(a.c.fabric.RootNodeID)},
	}}
	known := a.c.knownNodes(fabricIndex)
	operate := func(cluster datatype.ClusterID, ep datatype.EndpointNumber) {
		if len(known) == 0 {
			return // an entry without a subject admits every node
		}
		entries = append(entries, contract.ACLEntry{
			FabricIndex: fabricIndex, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE,
			Subjects: known,
			Targets:  []contract.ACLTarget{{Cluster: &cluster, Endpoint: &ep}},
		})
	}
	if a.s.requestor != nil {
		operate(wrdef.ClusterID, CameraControllerEndpoint)
	}
	if a.ota {
		// The provider's entry is that of node/ (node/ota_provider.go:
		// Operate, CASE, the provider's endpoint and cluster), for the
		// known nodes.
		operate(provdef.ClusterID, OTAProviderEndpoint)
	}
	return entries, nil
}

// knownNodes are the node ids of the registry's nodes on fabricIndex, one
// whose record did not load included.
func (c *Controller) knownNodes(fabricIndex datatype.FabricIndex) []uint64 {
	reg := c.registry.Load()
	if reg == nil {
		return nil
	}
	var ids []uint64
	for _, n := range reg.Nodes() {
		if a, ok := n.PeerAddress(); ok && a.FabricIndex == fabricIndex && a.NodeID.IsOperational() {
			ids = append(ids, uint64(a.NodeID))
		}
	}
	return ids
}

// cameraPort is the requestor's port: every signal, and every refusal,
// fans out to the listeners of [Controller.OnCameraSignal].
type cameraPort struct {
	s *served
	// ring is the controller's diagnostic trace a refusal enters; nil
	// records nothing.
	ring *diagevent.Ring
}

func (p cameraPort) Offer(ctx context.Context, session wrdef.WebRTCSessionStruct, req wrdef.OfferRequest) {
	p.s.emit(ctx, CameraSignal{Kind: CameraSignalOffer, Session: session, SDP: req.Sdp, Offer: req})
}

func (p cameraPort) Answer(ctx context.Context, session wrdef.WebRTCSessionStruct, sdp string) {
	p.s.emit(ctx, CameraSignal{Kind: CameraSignalAnswer, Session: session, SDP: sdp})
}

func (p cameraPort) IceCandidates(ctx context.Context, session wrdef.WebRTCSessionStruct, candidates []wrdef.ICECandidateStruct) {
	p.s.emit(ctx, CameraSignal{Kind: CameraSignalICECandidates, Session: session, Candidates: candidates})
}

func (p cameraPort) End(ctx context.Context, session wrdef.WebRTCSessionStruct, reason wrdef.WebRTCEndReasonEnum) {
	p.s.emit(ctx, CameraSignal{Kind: CameraSignalEnd, Session: session, Reason: reason})
}

// Refused is the requestor's refusal observer: a command naming a session
// unknown to it is logged and fans out as [CameraSignalRefused] — matter.js's
// refused event
// (packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:327-334
// and :454 at 2fc8945be). A refused Answer is otherwise invisible on this
// side, and the camera only logs it (issue 464); the ws-controller of the
// reference server leaves the event unobserved. A refused Offer or Answer is a
// failed establishment and logs a warning; a refused ICECandidates or End is
// routine after this side ended the session and logs at info.
func (p cameraPort) Refused(ctx context.Context, signal wrdef.Signal, id uint16, fabricIndex datatype.FabricIndex, node datatype.NodeID) {
	if p.s.log != nil {
		level := slog.LevelInfo
		if signal == wrdef.SignalOffer || signal == wrdef.SignalAnswer {
			level = slog.LevelWarn
		}
		p.s.log.Log(ctx, level, "camera.requestor.refused", slog.String("kind", string(signal)), slog.Int("webrtc_session_id", int(id)),
			slog.Int("fabric_index", int(fabricIndex)), slog.Uint64("node_id", uint64(node)), slog.Int("endpoint", int(CameraControllerEndpoint)))
	}
	severity := diagevent.SeverityInfo
	if signal == wrdef.SignalOffer || signal == wrdef.SignalAnswer {
		severity = diagevent.SeverityWarning
	}
	p.ring.Record(ctx, DiagnosticEvent{
		Kind: diagevent.KindCamera, Severity: severity,
		Message: fmt.Sprintf("The controller refused node %s's WebRTC %s for session %d: no such session.", nodeHex(node), signal, id),
		Detail:  map[string]string{"node_id": nodeHex(node), "fabric_index": strconv.Itoa(int(fabricIndex)), "webrtc_session_id": strconv.Itoa(int(id)), "kind": string(signal)},
	})
	p.s.emit(ctx, CameraSignal{Kind: CameraSignalRefused, Session: wrdef.WebRTCSessionStruct{Id: id, PeerNodeId: node, FabricIndex: fabricIndex}, Refused: signal})
}

var _ wrdef.RequestorRefusals = cameraPort{}

// emit fans sig out to the listeners under the command's ctx: the command
// is served when they run.
func (s *served) emit(ctx context.Context, sig CameraSignal) {
	s.signals.Emit(ctx, s.log, "matter.controller.camera_signal.observer_panic", "camera_signal", sig)
}

// CameraRequestor is the WebRtcTransportRequestor the controller serves
// at [CameraControllerEndpoint], nil without [Config.Camera] and once
// Close has begun.
func (c *Controller) CameraRequestor() *CameraRequestor {
	if _, ok := c.open(); !ok || c.served == nil {
		return nil
	}
	return c.served.requestor
}

// OnCameraSignal calls fn for every command a camera invokes on the
// requestor, on the serving goroutine; the camera service subscribes
// here. Several callbacks run in the order they were registered; a panic
// in one is logged and the others still run. The returned function unsubscribes. Without [Config.Camera], and
// once Close has begun, fn is never called. ctx is the context of the
// command the camera invoked, without its cancellation: the handler base
// ([Config].HandlerContext) with the request's values.
func (c *Controller) OnCameraSignal(fn func(ctx context.Context, sig CameraSignal)) (unsubscribe func()) {
	s := c.served
	if _, ok := c.open(); !ok || s == nil || fn == nil {
		return func() {}
	}
	return s.signals.Add(fn)
}

// advertiseOperational publishes the operational record of RootNodeID
// (`_matter._tcp`, Matter §4.3.1), so that a node of the fabric finds the
// controller when no session of ours is alive. Every controller needs that,
// whether or not it serves endpoints: a long-idle-time device that restarted
// resolves the record to send its Check-In, and without it the device never
// says that it is there again; a device re-establishes a subscription it kept
// the same way; and chip's camera-app falls back to it
// (OperationalSessionSetup.cpp:119,:138-142 at 043d5633). matter.js's
// controller is online with its fabric and advertises it for that reason alone
// (packages/node/src/behavior/system/commissioning/CommissioningServer.ts:244-263,
// :325-330 at 2fc8945be). The record is the bridge's (bridge.AnnounceFabric)
// with the controller's port, TCP roles and session intervals.
func (c *Controller) advertiseOperational(ctx context.Context, cfg Config) error {
	adv := c.openAdvertiser(cfg.Advertiser)
	f, ok := c.fabric.Lookup(c.fabric.AddressOf(c.fabric.RootNodeID))
	if !ok || f.Identity == nil {
		return errors.New("controller: the fabric's identity is not loaded")
	}
	opCfg := mdns.OperationalServiceConfig{
		Logger:             c.log,
		CompressedFabricID: f.Identity.CompressedFabricID,
		NodeID:             c.fabric.RootNodeID,
		Port:               uint16(c.udp.LocalAddr().Port), //nolint:gosec // G115: a UDP port
		TCPClient:          cfg.TCP.Outgoing,
		TCPServer:          cfg.TCP.Incoming,
	}
	if s := cfg.Sessions; s != nil {
		opCfg.SessionIdleInterval = uint32(s.Idle.Milliseconds())               //nolint:gosec // G115: validated by Intervals.Validate
		opCfg.SessionActiveInterval = uint32(s.Active.Milliseconds())           //nolint:gosec // G115: validated by Intervals.Validate
		opCfg.SessionActiveThreshold = uint32(s.ActiveThreshold.Milliseconds()) //nolint:gosec // G115: validated by Intervals.Validate
	}
	svc := mdns.BuildOperationalService(opCfg)
	if err := adv.Publish(ctx, svc, mdns.EventStartup); err != nil {
		return fmt.Errorf("controller: operational advertisement: %w", err)
	}
	c.unadvertiseOperational = func(ctx context.Context) error {
		return adv.Withdraw(ctx, svc.InstanceName, mdns.ServiceTypeOperational)
	}
	c.log.InfoContext(ctx, "controller.serve.advertised", slog.String("instance", svc.InstanceName), slog.Int("port", int(opCfg.Port)))
	return nil
}
