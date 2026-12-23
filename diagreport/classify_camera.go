// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"strings"
)

// The wire values the camera classifier reads.
const (
	// Interaction Model statuses (Matter Core §8.10.1).
	imInvalidInState    = 0xcb
	imResourceExhausted = 0x89
	// WebRTCEndReasonEnum (cluster/spec/webrtctransportrequestor).
	endIceFailed      = 0
	endIceTimeout     = 1
	endOutOfResources = 8
	endPrivacyMode    = 11
	// The module's end causes (controller/camera EndCause).
	causePeer           = "peer"
	causeCameraDropped  = "camera_dropped"
	causeCameraRestart  = "camera_restarted"
	causeSignalOverflow = "signal_overflow"
)

// cameraClassifier reads [KindCamera] reports: a pure mapping from the
// module's typed start failures and end causes (fact note §E: every
// failure class the reference distinguishes has a typed counterpart),
// the recorder's own signalling timer, and the host's section for ICE and
// media, which the module does not see (§B.4).
type cameraClassifier struct{}

func (cameraClassifier) Kind() Kind { return KindCamera }

func (cameraClassifier) Classify(r *Report) Diagnosis {
	b := r.Camera
	if b == nil {
		d := Describe(CodeInternal)
		d.Evidence = []string{"The camera report has no body."}
		return d
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	code := cameraFailureCode(b, note)
	if code == "" {
		code = cameraSessionCode(r, b, note)
	}
	if code == "" {
		switch r.Outcome {
		case OutcomeCancelled:
			code = CodeCancelled
		case OutcomeFailed:
			note("The session failed with no signal this release classifies.")
			code = CodeInternal
		default:
			if len(ev) == 0 {
				return Diagnosis{}
			}
			return Diagnosis{Evidence: ev}
		}
	}
	d := Describe(code)
	d.Evidence = ev
	return d
}

// cameraFailureCode maps a start's typed failure.
func cameraFailureCode(b *CameraSession, note func(string, ...any)) Code {
	f := b.Failure
	if f == nil {
		return ""
	}
	status := ""
	if f.Status != nil {
		status = fmt.Sprintf(" (the camera's status 0x%02X)", *f.Status)
	}
	switch f.Class {
	case CameraPrivacy:
		note("The camera refused the start%s, and its privacy switches read after the refusal were on: %s.", status, strings.Join(f.Modes, ", "))
		return CodeCameraPrivacyMode
	case CameraIncompatible:
		note("The start was refused as incompatible: reason %s%s%s%s.", f.Reason, prefixed(" track ", f.Track), prefixed(" feature ", f.Feature), prefixed(" bound ", f.Bound))
		if f.Status == nil {
			note("The module decided this before or after asking the camera; with no device status it decided it alone.")
		} else {
			note("The camera's answer%s led to it.", status)
		}
		return CodeCameraStreamUnsupported
	case CameraExhausted:
		note("The camera had no capacity for the stream%s.", status)
		return CodeCameraOutOfResources
	case CameraInUse:
		note("A stream the start had to release was in use by another session.")
		return CodeCameraStreamInUse
	case CameraNotSupported:
		note("The endpoint lacks the clusters %s.", clusterList(f.Missing))
		return CodeCameraNotSupported
	case CameraStack:
		note("The start failed: %s.", nonEmpty(f.Text, "the camera answered out of protocol"))
		return CodeCameraProtocolViolation
	case CameraTCP:
		note("The start could not get a session for large messages (TCP) to the camera: %s.", nonEmpty(f.Text, "no TCP"))
		note("A camera without TCP and a firewall look alike here.")
		return CodeCameraTCPUnavailable
	case CameraInvalidArgument:
		note("The start request failed its validation before the camera was asked.")
		return CodeCameraInvalidRequest
	case CameraCancelled:
		return CodeCancelled
	case CameraStatus:
		if f.Status != nil && *f.Status == imInvalidInState {
			secure := false
			for _, s := range b.Request.ICEServers {
				if s.Scheme == "turns" || s.Scheme == "stuns" {
					secure = true
				}
			}
			// Both verdicts below are Likely ([cameraLikely]): a failed read of
			// the switches keeps the camera's refusal unchanged
			// (controller/camera privacyFailure), so it cannot be told apart.
			note("The camera answered INVALID_IN_STATE, and the privacy switches read after it showed none on (a failed read looks the same).")
			if secure {
				note("The start sent a turns:/stuns: ICE server URL, which a camera refuses while its UTC time is not set; the module pushed its clock and retried once before. Other causes answer INVALID_IN_STATE too, so this is an inference.")
				return CodeCameraTimeNotSet
			}
			// connectedhomeip CameraAVStreamManagementCluster.cpp:2230-2235,
			// WebRTCTransportProviderCluster.cpp:576-581 at 043d5633.
			note("A connectedhomeip camera answers INVALID_IN_STATE also for an allocation whose stream usage is not in its StreamUsagePriorities and for an automatic stream with nothing allocated.")
			return CodeCameraStreamUsageUnsupported
		}
		if f.Status != nil && *f.Status == imResourceExhausted {
			note("The camera answered RESOURCE_EXHAUSTED: it has no room for another session or stream.")
			return CodeCameraOutOfResources
		}
		note("The camera refused the start%s.", status)
		return CodeInternal
	default:
		note("The start failed: %s.", nonEmpty(f.Text, f.Class))
		return CodeInternal
	}
}

// cameraSessionCode reads a started session: its end, the host's
// section, the signalling timer and the refusals.
func cameraSessionCode(r *Report, b *CameraSession, note func(string, ...any)) Code {
	ice, media := cameraHostState(r)
	if e := b.End; e != nil {
		switch e.Cause {
		case causeSignalOverflow:
			note("At %s the module ended the session: the application did not read its signals while the camera kept signalling.", at(e.At))
			return CodeCameraHostNotReading
		case causeCameraRestart:
			note("At %s the camera restarted (its StartUp, or the session's id given to a new session).", at(e.At))
			return CodeCameraRestarted
		case causePeer:
			if e.Reason != nil {
				switch *e.Reason {
				case endIceFailed, endIceTimeout:
					note("At %s the camera ended the session with reason %d (ICE failed or timed out).", at(e.At), *e.Reason)
					return CodeCameraICEFailed
				case endPrivacyMode:
					note("At %s the camera ended the session with reason PrivacyMode.", at(e.At))
					return CodeCameraPrivacyMode
				case endOutOfResources:
					note("At %s the camera ended the session with reason OutOfResources.", at(e.At))
					return CodeCameraOutOfResources
				}
			}
		}
	}
	switch ice {
	case "failed":
		note("The application reports the peer connection's ICE state failed.")
		return CodeCameraICEFailed
	case "connected", "completed":
		if media == "no" {
			note("The application reports the peer connection connected and no media received.")
			return CodeCameraNoMedia
		}
	}
	if t := b.SignalTimeout; t != nil {
		note("The camera accepted the session at %s, and its %s did not arrive within %d ms.", at(t.Since), t.Expected, t.BoundMS)
		note("The signal does not say why: the camera may not reach this controller's requestor, or be in standby.")
		return CodeCameraSignallingTimeout
	}
	if e := b.End; e != nil && e.Cause == causeCameraDropped {
		note("At %s the session was gone from the camera's CurrentSessions without an End.", at(e.At))
		note("On connectedhomeip's camera app a closed peer connection ends so; one that reports no state within 30 s is cleaned up with a log line only, and its leaving CurrentSessions is inferred. An ICE failure is consistent with it, not proven.")
		if ice == "" {
			note("The application supplied no peer connection state.")
		}
		return CodeCameraSessionDropped
	}
	for i := range b.Signals {
		if b.Signals[i].Kind == "refused" {
			note("At %s this controller refused the camera's %s, whose session it does not know.", at(b.Signals[i].At), b.Signals[i].Refused)
			return CodeCameraSignalRefused
		}
	}
	if ice == "" && b.End != nil {
		note("The application supplied no peer connection state; ICE and media are not visible to the module.")
	}
	return ""
}

// cameraHostState is what the host's sections state for the peer
// connection: the last value of each attribute.
func cameraHostState(r *Report) (ice, media string) {
	for i := range r.Sections {
		for _, a := range r.Sections[i].Attrs {
			switch a.Key {
			case CameraHostICEState:
				ice = strings.ToLower(a.Value)
			case CameraHostMedia:
				media = strings.ToLower(a.Value)
			}
		}
	}
	return ice, media
}

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

func clusterList(ids []uint32) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("0x%04X", id)
	}
	return strings.Join(parts, ", ")
}
