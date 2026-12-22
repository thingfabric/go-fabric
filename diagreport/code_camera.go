// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package diagreport

// The camera codes (notes/reads/2026-12-14-fact-ota-camera-report.md §B.5,
// §D.5, §E): why a stream session did not start or ended.
const (
	CodeCameraPrivacyMode            Code = "camera-privacy-mode"
	CodeCameraTimeNotSet             Code = "camera-time-not-set"
	CodeCameraStreamUnsupported      Code = "camera-stream-unsupported"
	CodeCameraOutOfResources         Code = "camera-out-of-resources"
	CodeCameraStreamUsageUnsupported Code = "camera-stream-usage-unsupported"
	CodeCameraSignallingTimeout      Code = "camera-signalling-timeout"
	CodeCameraSignalRefused          Code = "camera-signal-refused"
	CodeCameraICEFailed              Code = "camera-ice-failed"
	CodeCameraNoMedia                Code = "camera-no-media"
	CodeCameraSessionDropped         Code = "camera-session-dropped"
	CodeCameraRestarted              Code = "camera-restarted"
	CodeCameraTCPUnavailable         Code = "camera-tcp-unavailable"
	CodeCameraHostNotReading         Code = "camera-host-not-reading"
	CodeCameraNotSupported           Code = "camera-not-supported"
	CodeCameraStreamInUse            Code = "camera-stream-in-use"
	CodeCameraProtocolViolation      Code = "camera-protocol-violation"
	CodeCameraInvalidRequest         Code = "camera-invalid-request"
)

// The camera report's guided steps.
var (
	hintCamPrivacy     = StepHint{"camera-privacy", "Turn off the camera's privacy mode, then start the stream again."}
	hintCamTime        = StepHint{"camera-time", "Let the camera synchronise its time, or use turn:/stun: ICE server URLs in place of turns:/stuns:."}
	hintCamCodec       = StepHint{"camera-codec", "Ask for another codec or resolution, or fix the offer: the report names what did not fit."}
	hintCamViewers     = StepHint{"camera-viewers", "Close other viewers of the camera, then start the stream again."}
	hintCamUsage       = StepHint{"camera-usage", "Use another stream usage (live view, recording) that the camera supports."}
	hintCamReach       = StepHint{"camera-reach", "Check that the camera reaches this controller and is not in standby; see the camera's reachability report."}
	hintCamRetry       = StepHint{"camera-retry", "Start the stream again; if it repeats, report it with this report."}
	hintCamNetwork     = StepHint{"camera-network", "Put the viewer and the camera on the same network, or configure a TURN server."}
	hintCamCodecMedia  = StepHint{"camera-media", "The connection stood but no media arrived: check the codecs the offer and the answer agreed on."}
	hintCamWait        = StepHint{"camera-wait", "Wait until the camera is back, then start the stream again."}
	hintCamTCP         = StepHint{"camera-tcp", "Allow outgoing TCP from this host to the camera: the stream commands need a session for large messages."}
	hintCamHost        = StepHint{"camera-host", "The application did not read the session's signals: report it to the application's project."}
	hintCamEndpoint    = StepHint{"camera-endpoint", "This endpoint is not a streaming camera: pick the camera's streaming endpoint."}
	hintCamOtherViewer = StepHint{"camera-other-viewer", "Stop the other viewer that uses the stream first."}
	hintCamRequest     = StepHint{"camera-request", "The application's start request was invalid before the camera was asked: report it to the application's project."}
	hintCamVendor      = StepHint{"camera-vendor", "The camera answered out of protocol: retry; if it repeats, report it to the manufacturer with this report."}
)

// cameraLikely are the camera verdicts stated as likely: the time-not-set
// inference from a raw InvalidInState (fact note §E) and the usage read
// from a status without the camera's StreamUsagePriorities.
var cameraLikely = map[Code]bool{CodeCameraTimeNotSet: true, CodeCameraStreamUsageUnsupported: true}

// cameraCatalogue holds the camera codes' responsibility, sentence and
// steps.
var cameraCatalogue = map[Code]entry{
	CodeCameraPrivacyMode: {
		responsibility: ResponsibilityUser, summary: "The camera's privacy mode refused the stream.",
		steps: []StepHint{hintCamPrivacy},
	},
	CodeCameraTimeNotSet: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityUser,
		summary: "Likely: the camera has no time set and refused the secure ICE server URL (turns:/stuns:).",
		steps:   []StepHint{hintCamTime},
	},
	CodeCameraStreamUnsupported: {
		responsibility: ResponsibilityUser, shared: ResponsibilityDevice,
		summary: "The camera cannot serve the stream asked for (codec, resolution, feature or offer).",
		steps:   []StepHint{hintCamCodec},
	},
	CodeCameraOutOfResources: {
		responsibility: ResponsibilityDevice, summary: "The camera has no capacity for another stream.",
		steps: []StepHint{hintCamViewers},
	},
	CodeCameraStreamUsageUnsupported: {
		responsibility: ResponsibilityUser,
		summary:        "Likely: the camera refused the stream usage in its current state.",
		steps:          []StepHint{hintCamUsage},
	},
	CodeCameraSignallingTimeout: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityDevice,
		summary: "The camera accepted the session but did not send its offer or answer in time.",
		steps:   []StepHint{hintCamReach},
	},
	CodeCameraSignalRefused: {
		responsibility: ResponsibilityOpen, summary: "This controller does not know the session of a signal the camera sent, and refused it.",
		steps: []StepHint{hintCamRetry},
	},
	CodeCameraICEFailed: {
		responsibility: ResponsibilityEnvironment, summary: "The peer connection could not be established (ICE failed).",
		steps: []StepHint{hintCamNetwork},
	},
	CodeCameraNoMedia: {
		responsibility: ResponsibilityOpen, summary: "The peer connection was established, but no media arrived.",
		steps: []StepHint{hintCamCodecMedia},
	},
	CodeCameraSessionDropped: {
		responsibility: ResponsibilityOpen, summary: "The camera dropped the session without ending it.",
		steps: []StepHint{hintCamRetry, hintCamNetwork},
	},
	CodeCameraRestarted: {
		responsibility: ResponsibilityDevice, summary: "The camera restarted during the session.",
		steps: []StepHint{hintCamWait},
	},
	CodeCameraTCPUnavailable: {
		responsibility: ResponsibilityEnvironment, summary: "The session needs a TCP connection to the camera, and none could be had.",
		steps: []StepHint{hintCamTCP},
	},
	CodeCameraHostNotReading: {
		responsibility: ResponsibilityHost, summary: "The application stopped reading the session's signals, so the session was ended.",
		steps: []StepHint{hintCamHost},
	},
	CodeCameraNotSupported: {
		responsibility: ResponsibilityUser, summary: "The endpoint lacks a cluster camera streaming needs.",
		steps: []StepHint{hintCamEndpoint},
	},
	CodeCameraStreamInUse: {
		responsibility: ResponsibilityUser, summary: "The stream is in use by another session and could not be released.",
		steps: []StepHint{hintCamOtherViewer},
	},
	CodeCameraProtocolViolation: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityVendor,
		summary: "The camera answered in a way the protocol does not allow, or gave the session up while it was being set up.",
		steps:   []StepHint{hintCamVendor},
	},
	CodeCameraInvalidRequest: {
		responsibility: ResponsibilityHost, summary: "The application's start request was invalid; the camera was not asked.",
		steps: []StepHint{hintCamRequest},
	},
}

// CameraCodes are the codes the camera classifier returns.
func CameraCodes() []Code {
	return []Code{
		CodeCameraPrivacyMode, CodeCameraTimeNotSet, CodeCameraStreamUnsupported, CodeCameraOutOfResources,
		CodeCameraStreamUsageUnsupported, CodeCameraSignallingTimeout, CodeCameraSignalRefused, CodeCameraICEFailed,
		CodeCameraNoMedia, CodeCameraSessionDropped, CodeCameraRestarted, CodeCameraTCPUnavailable,
		CodeCameraHostNotReading, CodeCameraNotSupported, CodeCameraStreamInUse, CodeCameraProtocolViolation,
		CodeCameraInvalidRequest,
	}
}
