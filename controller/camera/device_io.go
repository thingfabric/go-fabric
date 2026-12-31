// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// target is one camera endpoint: the camera's operational node id and the
// endpoint that serves its AVSM and WebRTC provider clusters.
type target struct {
	nodeID     datatype.NodeID
	endpointID datatype.EndpointNumber
}

// DeviceSession is one entry of a camera's CurrentSessions (§11.5.5.1),
// its stream ids from the revision-2 lists or the deprecated revision-1
// fields. EstablishedByUs: PeerNodeID is this controller's RootNodeID, so
// only this controller can end the session (§11.5.6.7.3). Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:166-180
// at 9df552b.
type DeviceSession struct {
	ID              uint16
	PeerNodeID      datatype.NodeID
	PeerEndpoint    datatype.EndpointNumber
	StreamUsage     uint8
	VideoStreams    []uint16
	AudioStreams    []uint16
	EstablishedByUs bool
}

// deviceIO is what the manager needs from the cameras' stream management:
// reads of the controller's image and the commands of the AVSM cluster. It
// is called under the manager's endpoint lock: a call into the manager
// with the same target would wait for itself. An allocation the camera accepts
// without naming a stream is a failure (unanswered), since nothing could
// free the stream. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:484-514 at
// 9df552b.
type deviceIO interface {
	// readCameraState is nil when the endpoint has no AVSM.
	readCameraState(ctx context.Context, t target) (*cameraState, error)
	// missingCameraClusters are the camera clusters the endpoint lacks.
	missingCameraClusters(ctx context.Context, t target) []datatype.ClusterID
	// readWebRTCSessions is the provider's CurrentSessions; ok false
	// without a provider.
	readWebRTCSessions(ctx context.Context, t target) (sessions []DeviceSession, ok bool)

	allocateVideo(ctx context.Context, t target, req csdef.VideoStreamAllocateRequest) (id uint16, err error)
	allocateAudio(ctx context.Context, t target, req csdef.AudioStreamAllocateRequest) (id uint16, err error)
	allocateSnapshot(ctx context.Context, t target, req csdef.SnapshotStreamAllocateRequest) (id uint16, err error)
	deallocate(ctx context.Context, t target, kind StreamKind, id uint16) error
	// captureSnapshot is the camera's frame; the zero response when it
	// accepts the command without one.
	captureSnapshot(ctx context.Context, t target, req csdef.CaptureSnapshotRequest) (csdef.CaptureSnapshotResponse, error)
}

// sessionLayer is what the manager needs of the WebRTC sessions this
// controller holds with cameras (providerSessions).
type sessionLayer interface {
	// establish opens a session with the offer. registered is called in
	// between, when the id is known and nobody else has it: what it returns is
	// stored under the id with the local requestor.
	//
	// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:497-512
	// at 9df552b.
	establish(ctx context.Context, t target, o offer, registered func(sessionID uint16) *lifecycle) (offerAnswer, error)
	// endSession sends one EndSession and drops the local records once the
	// camera ended the session or knew none.
	endSession(ctx context.Context, k sessionKey, reason uint8) error
	// abandon forgets a session whose EndSession failed: no signal of it
	// is routed any more, and the sweep after the node's next report ends
	// what the camera still lists.
	abandon(k sessionKey)
	// sweepAgain has the sweep look at the endpoint again after the node's
	// next report.
	sweepAgain(t target)
}
