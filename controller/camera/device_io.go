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
// at 0bd06f2.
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
// is called under the manager's endpoint lock, so calling back into the
// manager for the same endpoint deadlocks. An allocation the camera accepts
// without naming a stream is a failure (unanswered): without the id the
// stream cannot be given back. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:468-498 at
// 0bd06f2.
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
	// establish sends the offer and answers with the camera's. registered
	// hears the session's id before the local requestor holds the session,
	// so before any End for it can be routed, and returns the identity it
	// registered under the id. Mirrors matterjs-server
	// packages/ws-controller/src/camera/CameraStreamManager.ts:481-496 at
	// 0bd06f2.
	establish(ctx context.Context, t target, o offer, registered func(sessionID uint16) *lifecycle) (offerAnswer, error)
	// endSession sends one EndSession and drops the local records once the
	// camera ended the session or knew none.
	endSession(ctx context.Context, t target, sessionID uint16, reason uint8) error
	// abandon gives up a session this controller failed to end: its
	// signalling stops, and the leftover sweep ends it at the node's next
	// report if the camera still lists it.
	abandon(t target, sessionID uint16)
}
