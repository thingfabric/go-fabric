// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/im"
)

// nodeLink reaches a camera's node over the wire.
type nodeLink interface {
	invoke(ctx context.Context, t target, req spec.RequestPayload, opts client.InvokeOptions) (client.Result, error)
	// readAVSM reads an attribute of the AVSM cluster; the client node's
	// image takes the value.
	readAVSM(ctx context.Context, t target, attr datatype.AttributeID) error
}

// cameraNodes are the client nodes of a controller's registry.
type cameraNodes struct{ ctrl *controller.Controller }

// node is the client node of a camera, nil when the registry holds none
// or the controller's Close has begun (its registry is then nil).
func (c cameraNodes) node(nodeID datatype.NodeID) *client.Node {
	reg := c.ctrl.Registry()
	if reg == nil {
		return nil
	}
	return reg.GetByAddress(client.PeerAddress{FabricIndex: c.ctrl.Fabric().FabricIndex, NodeID: nodeID})
}

func (c cameraNodes) invoke(ctx context.Context, t target, req spec.RequestPayload, opts client.InvokeOptions) (client.Result, error) {
	n := c.node(t.nodeID)
	if n == nil {
		return client.Result{}, unknownNode(t.nodeID)
	}
	return n.Invoke(ctx, t.endpointID, req, opts)
}

func (c cameraNodes) readAVSM(ctx context.Context, t target, attr datatype.AttributeID) error {
	n := c.node(t.nodeID)
	if n == nil {
		return unknownNode(t.nodeID)
	}
	var req client.ReadRequest
	req.Attributes = []im.ConcreteAttributePath{client.AttributeAt(t.endpointID, csdef.ClusterID, attr)}
	_, err := n.Read(ctx, req)
	return err
}

func unknownNode(nodeID datatype.NodeID) error {
	return stackError("node 0x%016X is not in the registry", nodeID)
}

// clientIO is the manager's deviceIO, the session layer's providerNodes
// and the watch's image over a controller's client nodes. Mirrors
// matterjs-server packages/ws-controller/src/camera/MatterCameraDeviceIo.ts:152-283
// at 9df552b.
type clientIO struct {
	cameraNodes
	link nodeLink
	// pushTime is the host's time push: Config.SyncTime, else hostTime; nil
	// for none.
	pushTime func(context.Context, *client.Node) error
	clk      clock.Clock
	floor    time.Time // the root certificate's NotBefore
	log      *slog.Logger
}

func newClientIO(ctrl *controller.Controller, pushTime func(context.Context, *client.Node) error, log *slog.Logger) *clientIO {
	nodes := cameraNodes{ctrl}
	if pushTime == nil {
		pushTime = hostTime(ctrl)
	}
	return &clientIO{cameraNodes: nodes, link: nodes, pushTime: pushTime, clk: ctrl.Clock(), floor: ctrl.Fabric().NotBefore(), log: log}
}

// cluster is a cluster of the camera's image, nil when absent.
func (io *clientIO) cluster(t target, id datatype.ClusterID) *client.Cluster {
	n := io.node(t.nodeID)
	if n == nil {
		return nil
	}
	ep := n.Endpoint(t.endpointID)
	if ep == nil {
		return nil
	}
	return ep.Cluster(id)
}

func (io *clientIO) readCameraState(_ context.Context, t target) (*cameraState, error) {
	c := io.cluster(t, csdef.ClusterID)
	if c == nil {
		return nil, nil
	}
	st, absent := csdef.StateFrom(c)
	return toCameraState(st, absent, csdef.Feature(c.FeatureMap())), nil
}

func (io *clientIO) missingCameraClusters(_ context.Context, t target) []datatype.ClusterID {
	var missing []datatype.ClusterID
	if io.cluster(t, csdef.ClusterID) == nil {
		missing = append(missing, csdef.ClusterID)
	}
	if io.cluster(t, wpdef.ClusterID) == nil {
		missing = append(missing, wpdef.ClusterID)
	}
	return missing
}

// readWebRTCSessions accepts both forms a provider may list streams in,
// revision 1's single id and the lists since (§11.4.5.5).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/MatterCameraDeviceIo.ts:173-187
// at 9df552b.
func (io *clientIO) readWebRTCSessions(_ context.Context, t target) ([]DeviceSession, bool) {
	c := io.cluster(t, wpdef.ClusterID)
	if c == nil {
		return nil, false
	}
	st, _ := wpdef.StateFrom(c)
	local := io.ctrl.Fabric().RootNodeID
	out := []DeviceSession{}
	for _, s := range st.CurrentSessions {
		video := offeredStreams{s.VideoStreams, s.VideoStreamId}.resolve(nil)
		audio := offeredStreams{s.AudioStreams, s.AudioStreamId}.resolve(nil)
		if video == nil {
			video = []uint16{}
		}
		if audio == nil {
			audio = []uint16{}
		}
		out = append(out, DeviceSession{ID: s.Id, PeerNodeID: s.PeerNodeId, PeerEndpoint: s.PeerEndpointId, StreamUsage: uint8(s.StreamUsage), VideoStreams: video, AudioStreams: audio, EstablishedByUs: s.PeerNodeId == local})
	}
	return out, true
}

func (io *clientIO) allocateVideo(ctx context.Context, t target, req csdef.VideoStreamAllocateRequest) (uint16, error) {
	r, err := allocate[csdef.VideoStreamAllocateResponse](ctx, io, t, req, allocation{"VideoStream", csdef.CmdVideoStreamAllocateResponse, csdef.AttrAllocatedVideoStreams})
	return r.VideoStreamId, err
}

func (io *clientIO) allocateAudio(ctx context.Context, t target, req csdef.AudioStreamAllocateRequest) (uint16, error) {
	r, err := allocate[csdef.AudioStreamAllocateResponse](ctx, io, t, req, allocation{"AudioStream", csdef.CmdAudioStreamAllocateResponse, csdef.AttrAllocatedAudioStreams})
	return r.AudioStreamId, err
}

func (io *clientIO) allocateSnapshot(ctx context.Context, t target, req csdef.SnapshotStreamAllocateRequest) (uint16, error) {
	r, err := allocate[csdef.SnapshotStreamAllocateResponse](ctx, io, t, req, allocation{"SnapshotStream", csdef.CmdSnapshotStreamAllocateResponse, csdef.AttrAllocatedSnapshotStreams})
	return r.SnapshotStreamId, err
}

// allocation is what differs between the three allocate commands: the
// stream's name in the command and its id, the response and the list the
// command changes.
type allocation struct {
	stream   string
	response datatype.CommandID
	list     datatype.AttributeID
}

// allocate sends an allocation and reads the stream list it changed: the
// camera answers before it reports the changed list. Mirrors
// matterjs-server
// packages/ws-controller/src/camera/MatterCameraDeviceIo.ts:24-31, :240-249
// at 9df552b.
func allocate[R any, P decoder[R]](ctx context.Context, io *clientIO, t target, req spec.RequestPayload, a allocation) (R, error) {
	var none R
	res, err := io.link.invoke(ctx, t, req, client.InvokeOptions{})
	if err != nil {
		return none, err
	}
	r, err := responseOf[R, P](res, a.response)
	if err != nil {
		return none, err
	}
	io.refreshStreamList(ctx, t, a.list)
	if r == nil {
		return none, unanswered("%sAllocate returned no %sID", a.stream, a.stream)
	}
	return *r, nil
}

// deallocate frees one stream and reads its kind's list, as allocate does.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:441-450 at
// 9df552b.
func (io *clientIO) deallocate(ctx context.Context, t target, kind StreamKind, id uint16) error {
	var req spec.RequestPayload
	var list datatype.AttributeID
	switch kind {
	case StreamVideo:
		req, list = csdef.VideoStreamDeallocateRequest{VideoStreamId: id}, csdef.AttrAllocatedVideoStreams
	case StreamAudio:
		req, list = csdef.AudioStreamDeallocateRequest{AudioStreamId: id}, csdef.AttrAllocatedAudioStreams
	default:
		req, list = csdef.SnapshotStreamDeallocateRequest{SnapshotStreamId: id}, csdef.AttrAllocatedSnapshotStreams
	}
	if err := io.command(ctx, t, req); err != nil {
		return err
	}
	io.refreshStreamList(ctx, t, list)
	return nil
}

func (io *clientIO) captureSnapshot(ctx context.Context, t target, req csdef.CaptureSnapshotRequest) (csdef.CaptureSnapshotResponse, error) {
	res, err := io.link.invoke(ctx, t, req, client.InvokeOptions{})
	if err != nil {
		return csdef.CaptureSnapshotResponse{}, err
	}
	r, err := responseOf[csdef.CaptureSnapshotResponse](res, csdef.CmdCaptureSnapshotResponse)
	if r == nil {
		return csdef.CaptureSnapshotResponse{}, err
	}
	return *r, nil
}

// command sends a command whose answer is a status.
func (io *clientIO) command(ctx context.Context, t target, req spec.RequestPayload) error {
	_, err := io.link.invoke(ctx, t, req, client.InvokeOptions{})
	return err
}

// refreshStreamList reads a stream list now, fabric-filtered like the
// subscription; a failure is logged, the subscription catches up. Mirrors
// matterjs-server packages/ws-controller/src/camera/MatterCameraDeviceIo.ts:189-213
// at 9df552b.
func (io *clientIO) refreshStreamList(ctx context.Context, t target, attr datatype.AttributeID) {
	if err := io.link.readAVSM(ctx, t, attr); err != nil {
		io.log.WarnContext(ctx, "camera.read.stream_list_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Any("err", err))
	}
}

// providerRevision is the provider's ClusterRevision; an endpoint without
// the cluster is an argument error.
func (io *clientIO) providerRevision(t target) (revision uint16, known bool, err error) {
	c := io.cluster(t, wpdef.ClusterID)
	if c == nil {
		return 0, false, invalidArguments("node 0x%016X endpoint %d has no WebRTC Transport Provider", t.nodeID, t.endpointID)
	}
	if !c.Ready() {
		return 0, false, nil
	}
	return c.Revision(), true, nil
}

// sendOffer hands arrived each InvokeResponse's answer at its arrival
// (client.InvokeOptions.ResponseArrived), decoded as the call's result is.
func (io *clientIO) sendOffer(ctx context.Context, t target, o offer, arrived func(offerAnswer)) (*offerAnswer, error) {
	var opts client.InvokeOptions
	if arrived != nil {
		opts.ResponseArrived = func(_ context.Context, r client.Result) {
			if a, err := offerAnswerOf(r); err == nil && a != nil {
				arrived(*a)
			}
		}
	}
	res, err := io.link.invoke(ctx, t, o.request(), opts)
	if err != nil {
		return nil, err
	}
	return offerAnswerOf(res)
}

func (io *clientIO) sendEndSession(ctx context.Context, k sessionKey, reason uint8) error {
	return io.command(ctx, k.target, wpdef.EndSessionRequest{WebRtcSessionId: k.id, Reason: reason})
}

// syncTime pushes this controller's time to the node: the push the service was
// built with, else UTC alone by the controller's clock. The camera asked for
// the time, so that needs no controller.Config.Time.
func (io *clientIO) syncTime(ctx context.Context, nodeID datatype.NodeID) error {
	if io.pushTime != nil {
		n := io.node(nodeID)
		if n == nil {
			return unknownNode(nodeID)
		}
		return io.pushTime(ctx, n)
	}
	return timeTaken(timesync.Push(ctx, cameraInvoker{io, nodeID}, timesync.Target{}, timesync.Source{Clock: io.clk, Floor: io.floor}))
}

// hostTime is the push of a controller that has a time for its nodes
// ([controller.Controller.Time]), nil without one.
func hostTime(ctrl *controller.Controller) func(context.Context, *client.Node) error {
	t := ctrl.Time()
	if t == nil {
		return nil
	}
	return func(ctx context.Context, n *client.Node) error { return timeTaken(t.Sync(ctx, n)) }
}

// timeTaken is the error of a push to a camera that waits for the time: one
// that declined it has not got it. A time zone that failed does not matter to
// a certificate check.
func timeTaken(res controller.TimeResult, err error) error {
	if err == nil && res.Declined {
		return errTimeDeclined
	}
	return err
}

var errTimeDeclined = errors.New("camera: the camera declined the time")

// cameraInvoker sends a push's commands to a camera.
type cameraInvoker struct {
	io     *clientIO
	nodeID datatype.NodeID
}

func (i cameraInvoker) Invoke(ctx context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, opts client.InvokeOptions) (client.Result, error) {
	return i.io.link.invoke(ctx, target{nodeID: i.nodeID, endpointID: ep}, req, opts)
}

// decoder is a pointer to a generated response.
type decoder[R any] interface {
	*R
	DecodeTLV(spec.Node) error
}

// responseOf decodes the response command want; nil when the camera
// answered with a status or another command.
func responseOf[R any, P decoder[R]](res client.Result, want datatype.CommandID) (*R, error) {
	if !res.HasFields || res.Command != want {
		return nil, nil
	}
	r := new(R)
	if err := P(r).DecodeTLV(res.Fields); err != nil {
		return nil, err
	}
	return r, nil
}

// offerAnswerOf is the answer to either offer command, nil when the camera
// named no session.
func offerAnswerOf(res client.Result) (*offerAnswer, error) {
	if res.Command == wpdef.CmdSolicitOfferResponse {
		r, err := responseOf[wpdef.SolicitOfferResponse](res, wpdef.CmdSolicitOfferResponse)
		if r == nil {
			return nil, err
		}
		return &offerAnswer{sessionID: r.WebRtcSessionId, videoID: r.VideoStreamId, audioID: r.AudioStreamId, deferred: r.DeferredOffer}, nil
	}
	r, err := responseOf[wpdef.ProvideOfferResponse](res, wpdef.CmdProvideOfferResponse)
	if r == nil {
		return nil, err
	}
	return &offerAnswer{sessionID: r.WebRtcSessionId, videoID: r.VideoStreamId, audioID: r.AudioStreamId}, nil
}

// requestor is the requestorTable over the controller's requestor.
type requestor struct {
	r *camera.Requestor
}

func (r requestor) endpointID() datatype.EndpointNumber   { return controller.CameraControllerEndpoint }
func (r requestor) sessions() []wrdef.WebRTCSessionStruct { return r.r.Sessions() }
func (r requestor) upsert(ctx context.Context, s wrdef.WebRTCSessionStruct) error {
	return r.r.UpsertSession(ctx, s)
}
func (r requestor) remove(ctx context.Context, k wrdef.SessionKey) { r.r.RemoveSession(ctx, k) }
func (r requestor) holdUnknown(fabric datatype.FabricIndex, node datatype.NodeID) (release func()) {
	return r.r.HoldUnknownSignals(fabric, node)
}

// The image reads of the watch.

func (io *clientIO) providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber {
	n := io.node(nodeID)
	if n == nil {
		return nil
	}
	var out []datatype.EndpointNumber
	for _, ep := range n.Endpoints() {
		if ep.Cluster(wpdef.ClusterID) != nil {
			out = append(out, ep.Number())
		}
	}
	slices.Sort(out)
	return out
}

func (io *clientIO) currentSessions(t target) ([]sessionPeer, bool) {
	c := io.cluster(t, wpdef.ClusterID)
	if c == nil {
		return nil, false
	}
	st, _ := wpdef.StateFrom(c)
	out := make([]sessionPeer, len(st.CurrentSessions))
	for i, s := range st.CurrentSessions {
		out[i] = sessionPeer{id: s.Id, peerNodeID: s.PeerNodeId}
	}
	return out, true
}
