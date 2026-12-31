// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// The triggers of a camera report.
const (
	// TriggerSessionEnded: the session ended (its [CameraEnd] says how).
	TriggerSessionEnded = "session-ended"
	// TriggerStartFailed: the session's start failed ([CameraSession].Failure).
	TriggerStartFailed = "start-failed"
)

// CameraSession is the body of a [KindCamera] report: one WebRTC stream
// session the controller opened on a camera, from its start to its end.
// The peer connection — ICE and media — is the host's: a host reports
// it in a section ([Section]) with the attributes [CameraHostICEState]
// and [CameraHostMedia].
type CameraSession struct {
	Trigger string `json:"trigger" public:"keep"`
	// Node is the camera's operational node id (16 hex digits); the public
	// variant hashes it.
	Node     string `json:"node,omitempty" public:"node"`
	Endpoint uint16 `json:"endpoint" public:"keep"`
	// SessionID is the WebRTCSessionID the camera allocated, nil when the
	// start ended before.
	SessionID *uint16 `json:"session_id,omitempty" public:"keep"`
	// Mode is "provide-offer" or "solicit-offer".
	Mode    string        `json:"mode,omitempty" public:"keep"`
	Request CameraRequest `json:"request"`
	// Streams are the session's streams.
	Streams []CameraStream `json:"streams,omitempty"`
	// Failure is the start's typed failure, nil when it started.
	Failure *CameraFailure `json:"failure,omitempty"`
	// Signals are the camera's signals for the session in arrival order,
	// and the requestor's refusals of its signals.
	Signals []CameraSignal `json:"signals,omitempty"`
	// SignalTimeout is set when the Offer (SolicitOffer) or the Answer
	// (ProvideOffer) did not arrive within the recorder's bound after the
	// response.
	SignalTimeout *CameraTimeout `json:"signal_timeout,omitempty"`
	// End is how the session ended, nil while it runs.
	End *CameraEnd `json:"end,omitempty"`
}

// CameraRequest is what the start asked for: never the offer's body, the
// ICE servers' credentials or user names.
type CameraRequest struct {
	// Usage is the StreamUsageEnum.
	Usage uint8 `json:"usage" public:"keep"`
	// Video and Audio are "demanded", "declined" or "" (any).
	Video  string   `json:"video,omitempty" public:"keep"`
	Audio  string   `json:"audio,omitempty" public:"keep"`
	Codecs []string `json:"codecs,omitempty" public:"keep"`
	// Offer is the host's offer (ProvideOffer), nil for SolicitOffer.
	Offer      *SDPSummary `json:"offer,omitempty"`
	ICEServers []ICEServer `json:"ice_servers,omitempty"`
	// ICETransportPolicy is "all", "relay" or "".
	ICETransportPolicy string `json:"ice_transport_policy,omitempty" public:"keep"`
	Talkback           bool   `json:"talkback,omitempty"`
}

// ICEServer is an ICE server URL as a report keeps it: its scheme, host
// and port, and whether a user name and a credential were set (never
// their values). The public variant hashes the host and keeps the scheme
// and the port.
type ICEServer struct {
	Scheme        string `json:"scheme" public:"word"`
	Host          string `json:"host,omitempty" public:"host"`
	Port          string `json:"port,omitempty" public:"word"`
	HasUsername   bool   `json:"has_username,omitempty"`
	HasCredential bool   `json:"has_credential,omitempty"`
}

// SDPSummary is an SDP as a report keeps it: its length, media lines,
// codec names and directions, and whether it carried an ICE user
// fragment, password and DTLS fingerprint — never the body.
type SDPSummary struct {
	Length      int      `json:"length" public:"keep"`
	Media       []string `json:"media,omitempty" public:"word"`
	Codecs      []string `json:"codecs,omitempty" public:"word"`
	Directions  []string `json:"directions,omitempty" public:"word"`
	ICEUfrag    bool     `json:"ice_ufrag,omitempty"`
	ICEPwd      bool     `json:"ice_pwd,omitempty"`
	Fingerprint bool     `json:"fingerprint,omitempty"`
}

// CameraStream is one stream of the session.
type CameraStream struct {
	Kind     string `json:"kind" public:"keep"`
	ID       uint16 `json:"id" public:"keep"`
	Codec    string `json:"codec,omitempty" public:"keep"`
	Degraded bool   `json:"degraded,omitempty"`
}

// The classes of a [CameraFailure]: the module's typed errors
// (controller/camera errors.go) and the conditions around them.
const (
	CameraIncompatible    = "incompatible"
	CameraExhausted       = "exhausted"
	CameraInUse           = "in-use"
	CameraNotSupported    = "not-supported"
	CameraPrivacy         = "privacy"
	CameraStack           = "stack"
	CameraInvalidArgument = "invalid-argument"
	CameraTCP             = "tcp"
	CameraStatus          = "status"
	CameraCancelled       = "cancelled"
	CameraOther           = "other"
)

// CameraFailure is a start's typed failure.
type CameraFailure struct {
	// Class is one of the Camera… classes.
	Class string `json:"class" public:"keep"`
	// Reason, Track, Feature and Bound are an incompatible stream's
	// (codec, bounds, feature, capability, offer, no_media, level).
	Reason  string `json:"reason,omitempty" public:"keep"`
	Track   string `json:"track,omitempty" public:"keep"`
	Feature string `json:"feature,omitempty" public:"keep"`
	Bound   string `json:"bound,omitempty" public:"keep"`
	// Status and ClusterStatus are the camera's status behind the failure,
	// nil for a refusal the module decided alone.
	Status        *uint8 `json:"status,omitempty" public:"keep"`
	ClusterStatus *uint8 `json:"cluster_status,omitempty" public:"keep"`
	// Modes are the privacy switches that were on.
	Modes []string `json:"modes,omitempty" public:"keep"`
	// Missing are the clusters an endpoint lacked.
	Missing []uint32 `json:"missing,omitempty" public:"keep"`
	Text    string   `json:"text,omitempty" public:"drop"`
}

// CameraSignal is one signal of the session: "offer", "answer",
// "ice-candidates", "end", or "refused" — a command of the camera the
// requestor answered NOT_FOUND.
type CameraSignal struct {
	At         time.Time      `json:"at"`
	Kind       string         `json:"kind" public:"keep"`
	SDP        *SDPSummary    `json:"sdp,omitempty"`
	Candidates []ICECandidate `json:"candidates,omitempty"`
	// Reason is an End's WebRTCEndReasonEnum.
	Reason *uint8 `json:"reason,omitempty" public:"keep"`
	// Refused names the refused command.
	Refused string `json:"refused,omitempty" public:"keep"`
}

// ICECandidate is a candidate line as a report keeps it: its type (host,
// srflx, prflx, relay), transport, address class and, in the full
// variant only, its address; mDNS marks a ".local" name in place of an
// address.
type ICECandidate struct {
	Type      string       `json:"type,omitempty" public:"word"`
	Transport string       `json:"transport,omitempty" public:"word"`
	Class     AddressClass `json:"class,omitempty" public:"keep"`
	Address   string       `json:"address,omitempty" public:"candidate"`
	MDNS      bool         `json:"mdns,omitempty"`
}

// CameraTimeout is a signalling timeout: Expected ("offer" or "answer")
// did not arrive within BoundMS of the response at Since.
type CameraTimeout struct {
	Since    time.Time `json:"since"`
	Expected string    `json:"expected" public:"keep"`
	BoundMS  int64     `json:"bound_ms" public:"keep"`
}

// CameraEnd is how a session ended: the module's end cause (peer,
// other_connection, camera_restarted, camera_dropped, node_removed,
// released, signal_overflow) and, for the camera's End, its reason.
type CameraEnd struct {
	At     time.Time `json:"at"`
	Cause  string    `json:"cause" public:"keep"`
	Reason *uint8    `json:"reason,omitempty" public:"keep"`
}

// The attributes a host's camera section ([Section]) states for the peer
// connection, which the module does not see: the ICE connection state
// ("new", "checking", "connected", "completed", "failed",
// "disconnected", "closed") and whether media arrived ("yes", "no").
const (
	CameraHostICEState = "ice_state"
	CameraHostMedia    = "media_received"
)
