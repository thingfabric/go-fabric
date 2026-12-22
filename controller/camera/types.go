// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"strconv"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// The quirks of tested cameras that this package works around, each a named
// constant so the workaround is found by its name.
const (
	// keyFrameIntervalMS is the key frame interval of the reference camera
	// app, and the one value a camera took in tests with raw
	// VideoStreamAllocate requests: 2000, 3000, 3999, 5000 and 8000 got a
	// DynamicConstraintError.
	// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:22-26
	// at 0bd06f2. The limitation is docs/CAMERA_LIMITATIONS.md:91 of
	// matterjs-server ("key frame intervals other than 4000 ms").
	keyFrameIntervalMS = 4000

	// defaultMaxFrameRate caps the frame rate of a request without
	// max_frame_rate, since cameras also accept rates they cannot encode: in a
	// test, 640x480 at 90 fps gave a black picture.
	// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:28-32
	// at 0bd06f2. The limitation is docs/CAMERA_LIMITATIONS.md:88 of
	// matterjs-server.
	defaultMaxFrameRate = 30

	// currentSessionsStreamIDsTrusted is false: a tested camera reported
	// random stream ids for each WebRTC session in CurrentSessions, not the
	// streams the session uses, so a session's streams are the ids this
	// controller sent itself. The limitation is docs/CAMERA_LIMITATIONS.md:89
	// of matterjs-server at 0bd06f2.
	currentSessionsStreamIDsTrusted = false

	// answerDirectionsNarrowed is true: a tested camera answered a=sendrecv
	// to a section offered a=recvonly, which browsers reject, so every answer
	// is narrowed to the directions its offer allows
	// ([answerWithinOfferedDirections]) before it is passed on. The
	// limitation is docs/CAMERA_LIMITATIONS.md:90 of matterjs-server at
	// 0bd06f2.
	answerDirectionsNarrowed = true
)

// resolution is a frame size in pixels. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:14-17 at 0bd06f2.
type resolution struct {
	width, height int
}

// pixels is the frame's area, in int64: two uint16 sides overflow a
// 32-bit int (review II, R2-P6-bound-2251).
func (r resolution) pixels() int64 { return int64(r.width) * int64(r.height) }

// String is the "1920x1080" spelling an error-102 bound states. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:248-250
// at 0bd06f2.
func (r resolution) String() string {
	return strconv.Itoa(r.width) + "x" + strconv.Itoa(r.height)
}

// fitsUnder reports whether r fits under ceiling on each side.
func (r resolution) fitsUnder(ceiling resolution) bool {
	return r.width <= ceiling.width && r.height <= ceiling.height
}

// resolutionTarget is the size asked for, by width, height or both; 0 is a
// side not stated (the command boundary admits no 0).
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:19-20
// at 0bd06f2.
type resolutionTarget struct {
	width, height int
}

// overlayFlag is an overlay flag with three states: on, off, and unstated for
// a field that is absent.
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:9-13
// at 0bd06f2.
type overlayFlag uint8

// The three states of an overlay flag.
const (
	flagUnstated overlayFlag = iota
	flagOff
	flagOn
)

// flagOf states b.
func flagOf(b bool) overlayFlag {
	if b {
		return flagOn
	}
	return flagOff
}

// videoEnvelope is the shape VideoStreamAllocate takes; an unstated
// overlay flag is not sent (§11.2.8.4). Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:22-33 at 0bd06f2.
type videoEnvelope struct {
	overlays         overlayBounds
	codec            csdef.VideoCodecEnum
	minResolution    resolution
	maxResolution    resolution
	minFrameRate     int
	maxFrameRate     int
	minBitRate       int
	maxBitRate       int
	keyFrameInterval int
}

// videoBudgetNarrowing says what the request lost to the encoder budget: the
// ceilings its first window had before it was made smaller; a zero field gave
// up nothing.
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:35-39
// at 0bd06f2.
type videoBudgetNarrowing struct {
	maxFrameRate  int
	maxResolution resolution
}

// audioEnvelope is the shape AudioStreamAllocate takes. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:41-47 at
// 0bd06f2.
type audioEnvelope struct {
	codec        csdef.AudioCodecEnum
	channelCount int
	sampleRate   int
	bitRate      int
	bitDepth     int
}

// allocatedVideoStream is a video stream the camera reports. Its overlays
// are not defaulted: a re-allocation sends them as they are, and an absent
// flag stays absent (§11.2.6.11). Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:49-63 at 0bd06f2.
type allocatedVideoStream struct {
	overlays         overlayBounds
	videoStreamID    uint16
	streamUsage      csdef.StreamUsageEnum
	videoCodec       csdef.VideoCodecEnum
	minResolution    resolution
	maxResolution    resolution
	minFrameRate     int
	maxFrameRate     int
	minBitRate       int
	maxBitRate       int
	keyFrameInterval int
	referenceCount   int
}

// allocatedAudioStream is an audio stream the camera reports. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:65-74 at
// 0bd06f2.
type allocatedAudioStream struct {
	audioStreamID  uint16
	streamUsage    csdef.StreamUsageEnum
	audioCodec     csdef.AudioCodecEnum
	channelCount   int
	sampleRate     int
	bitRate        int
	bitDepth       int
	referenceCount int
}

// allocatedSnapshotStream is a snapshot stream the camera reports. Its frames
// can have other overlays than overlays says: without a hardware encoder a
// camera may give them those of the video stream they are taken from
// (§11.2.8.8.6).
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:76-94
// at 0bd06f2.
type allocatedSnapshotStream struct {
	overlays         overlayBounds
	snapshotStreamID uint16
	imageCodec       csdef.ImageCodecEnum
	minResolution    resolution
	maxResolution    resolution
	quality          int
	referenceCount   int
	// frameRate is the frames per second the encoded-pixel budget is charged
	// with for this stream (§11.2.6.13.3).
	frameRate int
	// encodedPixels: the stream takes a share of the camera's encoded pixel
	// rate (§11.2.6.13.8).
	encodedPixels bool
	// hardwareEncoder: the stream occupies an encoder, of which the camera has
	// MaxConcurrentEncoders (§11.2.6.13.9).
	hardwareEncoder bool
}

// sessionEndCause says why a tracked session ended. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:134-135 at 0bd06f2, whose
// wire causes are packages/ws-client/src/models/model.ts:816-836 of
// matterjs-server at 0bd06f2.
type sessionEndCause string

// The causes: the five a client hears, released, which it never does, and
// signalOverflow, the module's own.
const (
	// endPeer: the camera sent End.
	endPeer sessionEndCause = "peer"
	// endOtherConnection: another connection ended the session.
	endOtherConnection sessionEndCause = "other_connection"
	// endCameraRestarted: the camera restarted, or a newer session has the id.
	endCameraRestarted sessionEndCause = "camera_restarted"
	// endCameraDropped: the session is gone from CurrentSessions without
	// an End.
	endCameraDropped sessionEndCause = "camera_dropped"
	// endNodeRemoved: the controller removed the camera's node.
	endNodeRemoved sessionEndCause = "node_removed"
	// endReleased: the controller ended the session itself, when its owner
	// closed or at shutdown.
	endReleased sessionEndCause = "released"
	// endSignalOverflow: this controller ended it because its host let the
	// session's signals pile up past the mailbox's bounds (review II,
	// R2-P1-cam-b-06); the module's own, matterjs-server has no such end.
	endSignalOverflow sessionEndCause = "signal_overflow"
)

// sessionEnd is how a tracked session ended. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:137-144 at 0bd06f2.
type sessionEnd struct {
	cause sessionEndCause
	// reason is the camera's WebRTCEndReasonEnum (§11.4.5.2), for endPeer
	// only and only when hasReason.
	reason    uint8
	hasReason bool
	// requestedBy is the connection whose stop ended the session, for
	// endOtherConnection only.
	requestedBy string
}

// cameraSessionEnded announces the end of a session. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:146-157
// at 0bd06f2.
type cameraSessionEnded struct {
	sessionEnd
	sessionKey
	// sessionOwner is who established the session; the zero owner for a
	// session with no recorded one, which every camera-aware connection
	// hears of.
	sessionOwner
	// life is the ended session; nil for an id no registration named.
	life *lifecycle
}
