// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// Commissionee is the body of a pairing report recorded on the device
// side ([RoleDevice]): this node, commissioned by an ecosystem. One report
// covers one attempt — from a central's BLE connection or a
// PBKDFParamRequest to the end of the fail-safe that followed — or, when
// no attempt ended it, the commissioning window itself. Every field is
// what the node observed; what the commissioner decided is not visible to
// it, and the report says so rather than guess.
type Commissionee struct {
	// Window is the commissioning window the attempt ran in.
	Window Window `json:"window"`
	// Advertisement is what the node announced while the window was open.
	Advertisement Advertisement `json:"advertisement"`
	// Attempts are the window's PASE attempts up to this report, oldest
	// first; when the report covers one attempt, it is the last.
	Attempts []PASEAttempt `json:"attempts,omitempty"`
	// FailSafe is the fail-safe's arms, extensions and end, in order.
	FailSafe []FailSafeEvent `json:"fail_safe,omitempty"`
	// Commands are the commissioning commands the node answered, in order.
	Commands []Command `json:"commands,omitempty"`
	// Network are the Wi-Fi connect results, recorded when the driver
	// answered (the NetworkCommissioning attributes are cleared on a
	// rollback).
	Network []NetworkConnect `json:"network,omitempty"`
	// BLE are the BLE connection events at header level.
	BLE []BLEEvent `json:"ble,omitempty"`
	// WindowBLE are BLE connection events while the window was open that
	// belong to no BLE attempt — a central that connected or dropped while
	// an attempt ran over IP: evidence, never the attempt's radio state.
	WindowBLE []BLEEvent `json:"window_ble,omitempty"`
	// Handover is the BLE → IP handover, when the attempt ran on BLE.
	Handover *Handover `json:"handover,omitempty"`
	// PASEClosedByPeer is when the commissioner closed the PASE session
	// (CloseSession) while the attempt ran.
	PASEClosedByPeer time.Time `json:"pase_closed_by_peer,omitzero"`
	// Operational is CASE on the new fabric and the first subscription.
	Operational Operational `json:"operational"`
	// AdminVendorID is AddNOC's AdminVendorID, the one identification of
	// the commissioner the node has; Ecosystem is [EcosystemOf] it, and
	// "unknown" before AddNOC or for a vendor the module does not know.
	AdminVendorID *uint16 `json:"admin_vendor_id,omitempty" public:"keep"`
	Ecosystem     string  `json:"ecosystem" public:"keep"`
	// End is how the attempt ended: a fail-safe end cause ([FailSafeEvent]
	// Cause), a window close reason ([Window] CloseReason), or a PASE end
	// ("pase-failed").
	End string `json:"end,omitempty" public:"keep"`
}

// Window is a commissioning window.
type Window struct {
	// Kind is "basic" or "enhanced".
	Kind   string    `json:"kind" public:"keep"`
	Opened time.Time `json:"opened"`
	Closed time.Time `json:"closed,omitzero"`
	// CloseReason is why it closed: "timeout", "commissioned",
	// "failed-attempts", "revoked", "replaced", "host-closed", "blocked",
	// "shutdown".
	CloseReason string `json:"close_reason,omitempty" public:"keep"`
	TimeoutS    uint32 `json:"timeout_s,omitempty" public:"keep"`
	// Transports are "ip" and, when the window advertised on BLE, "ble".
	Transports []string `json:"transports,omitempty" public:"keep"`
	// OpenerFabric and OpenerVendorID name the administrator that opened
	// an administrator window; 0 for the node's own window.
	OpenerFabric   uint8  `json:"opener_fabric,omitempty" public:"keep"`
	OpenerVendorID uint16 `json:"opener_vendor_id,omitempty" public:"keep"`
	// Discriminator is an enhanced window's discriminator (the public
	// variant drops it); the verifier, salt and iterations are never kept.
	Discriminator *uint16 `json:"discriminator,omitempty" public:"drop"`
	// Failures is the number of failed attempts the window counted.
	Failures int `json:"failures,omitempty" public:"keep"`
}

// Advertisement is what the node announced for the window.
type Advertisement struct {
	// DNSSD reports the commissionable DNS-SD record; Instance is its
	// instance name and CommissioningMode its CM (1 basic, 2 enhanced).
	DNSSD             bool   `json:"dns_sd"`
	Instance          string `json:"instance,omitempty" public:"instance"`
	CommissioningMode uint8  `json:"commissioning_mode,omitempty" public:"keep"`
	// Discriminator is the advertised long discriminator; nil in the
	// Public variant (a 12-bit value a hash would not hide).
	Discriminator *uint16 `json:"discriminator,omitempty" public:"drop"`
	VendorID      uint16  `json:"vendor_id,omitempty" public:"keep"`
	ProductID     uint16  `json:"product_id,omitempty" public:"keep"`
	// BLE reports the BLE advertisement.
	BLE bool `json:"ble,omitempty"`
	// Queries is what the node's responder saw of queries for the
	// commissionable service: a hint, never a verdict (a query proves a
	// browser on the link, not that this commissioner looked for this
	// node); nil when the node's responder does not report queries.
	Queries *QueryHint `json:"queries,omitempty"`
}

// QueryHint counts the DNS-SD queries for the commissionable service the
// node's responder answered while the window was open.
type QueryHint struct {
	Count int       `json:"count" public:"keep"`
	First time.Time `json:"first,omitzero"`
	Last  time.Time `json:"last,omitzero"`
	// Classes are the address classes the queries came from.
	Classes []AddressClass `json:"classes,omitempty" public:"keep"`
}

// The PASE attempt results.
const (
	AttemptRunning     = "running"
	AttemptEstablished = "established"
	AttemptFailed      = "failed"
	AttemptRefused     = "refused"
	AttemptAbandoned   = "abandoned"
)

// PASEAttempt is one PASE handshake the node answered, or one BLE
// connection that did not reach PASE.
type PASEAttempt struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end,omitzero"`
	Peer      string    `json:"peer,omitempty" public:"peer"`
	Transport string    `json:"transport" public:"keep"`
	// LastSent and LastReceived name the last PASE messages each way.
	LastSent     string `json:"last_sent,omitempty" public:"keep"`
	LastReceived string `json:"last_received,omitempty" public:"keep"`
	// Result is AttemptRunning, AttemptEstablished, AttemptFailed,
	// AttemptRefused or AttemptAbandoned.
	Result string `json:"result" public:"keep"`
	// Reason is the sub-signal: "peer-rejected-confirmation" (the peer's
	// InvalidParam after our Pake2), "confirmation-mismatch" (a Pake3
	// that did not verify), "peer-cancelled", "timer", "malformed",
	// "invalid", "no-request"; for a refusal "window-closed", "busy",
	// "session-exists", "locked-out".
	Reason string `json:"reason,omitempty" public:"keep"`
	// PeerStatus is the StatusReport the peer sent into the handshake.
	PeerStatus *StatusReport `json:"peer_status,omitempty"`
	// FailSafeEnd is the cause of the fail-safe the established session
	// armed, when it ended without commissioning (the window counts it as
	// a failed attempt).
	FailSafeEnd string `json:"fail_safe_end,omitempty" public:"keep"`
}

// The fail-safe events.
const (
	FailSafeArmed    = "armed"
	FailSafeExtended = "extended"
	FailSafeEnded    = "ended"
)

// FailSafeEvent is one arm, extension or end of the fail-safe.
type FailSafeEvent struct {
	At    time.Time `json:"at"`
	Event string    `json:"event" public:"keep"`
	// Via is "pase" for the arm on the PASE session, "command" for
	// ArmFailSafe.
	Via     string `json:"via,omitempty" public:"keep"`
	Seconds uint32 `json:"seconds,omitempty" public:"keep"`
	// Cause is an end's: "timer-expired", "max-cumulative", "disarmed"
	// (ArmFailSafe(0)), "revoked", "shutdown", "restart",
	// "fabric-removed", "commissioned".
	Cause       string `json:"cause,omitempty" public:"keep"`
	FabricIndex uint8  `json:"fabric_index,omitempty" public:"keep"`
	// FabricAdded reports that AddNOC had added the fabric the end rolls
	// back.
	FabricAdded bool `json:"fabric_added,omitempty"`
	// RemainingMS and CumulativeRemainingMS are the two timers' rest at
	// an end that was not a timer's.
	RemainingMS           int64 `json:"remaining_ms,omitempty" public:"keep"`
	CumulativeRemainingMS int64 `json:"cumulative_remaining_ms,omitempty" public:"keep"`
}

// Command is one commissioning command the node answered: its name, the
// session it came over, and the answer. Of the request only scalars that
// are no secret are kept.
type Command struct {
	At   time.Time `json:"at"`
	Name string    `json:"name" public:"keep"`
	PASE bool      `json:"pase,omitempty"`
	// IMStatus is the Interaction Model status of a status answer (0 for
	// a command answered with its response).
	IMStatus uint8 `json:"im_status" public:"keep"`
	// Code is the answer's cluster code: a status answer's cluster status,
	// or the response's ErrorCode, StatusCode or NetworkingStatus.
	Code *uint8 `json:"code,omitempty" public:"keep"`
	// ErrorValue and DebugText are a NetworkCommissioning response's.
	ErrorValue *int32 `json:"error_value,omitempty" public:"keep"`
	DebugText  string `json:"debug_text,omitempty" public:"text"`
	// ExpirySeconds is ArmFailSafe's ExpiryLengthSeconds.
	ExpirySeconds *uint16 `json:"expiry_seconds,omitempty" public:"keep"`
	// AdminVendorID, ICAC and NOCBytes are AddNOC's: the vendor, whether
	// an ICAC came with it, and the NOC's length.
	AdminVendorID *uint16 `json:"admin_vendor_id,omitempty" public:"keep"`
	ICAC          *bool   `json:"icac,omitempty"`
	NOCBytes      int     `json:"noc_bytes,omitempty" public:"keep"`
	// SSID and CredentialBytes are AddOrUpdateWiFiNetwork's: the network
	// name (hashed in the public variant) and the credential's length (0
	// open, 64 a raw PSK) — never the credential.
	SSID            string `json:"ssid,omitempty" public:"ssid"`
	CredentialBytes *int   `json:"credential_bytes,omitempty" public:"keep"`
	// FabricIndex is the accessing fabric (0 over PASE before AddNOC).
	FabricIndex uint8 `json:"fabric_index,omitempty" public:"keep"`
}

// OK reports a command answered with success: no IM status and a zero
// cluster code.
func (c *Command) OK() bool {
	return c.IMStatus == 0 && (c.Code == nil || *c.Code == 0)
}

// NetworkConnect is one Wi-Fi connect result, as the driver answered it.
type NetworkConnect struct {
	At time.Time `json:"at"`
	// Status is the NetworkingStatus; ErrorValue the driver's error value
	// (wpa_supplicant's IEEE 802.11 disconnect reason, negative when
	// locally generated).
	Status     uint8  `json:"status" public:"keep"`
	ErrorValue *int32 `json:"error_value,omitempty" public:"keep"`
	DebugText  string `json:"debug_text,omitempty" public:"text"`
	DurationMS int64  `json:"duration_ms" public:"keep"`
}

// BLEEvent is one BLE connection event at header level: never a
// characteristic's payload.
type BLEEvent struct {
	At time.Time `json:"at"`
	// Kind is "connected", "handshake-request", "session" or "closed".
	Kind string `json:"kind" public:"keep"`
	// Peer is the central's address (hashed in the public variant).
	Peer        string `json:"peer,omitempty" public:"peer"`
	Versions    []int  `json:"versions,omitempty" public:"keep"`
	RequestMTU  int    `json:"request_mtu,omitempty" public:"keep"`
	LinkMTU     int    `json:"link_mtu,omitempty" public:"keep"`
	Window      int    `json:"window,omitempty" public:"keep"`
	SegmentSize int    `json:"segment_size,omitempty" public:"keep"`
	// Reason is a close's, as connectedhomeip types it.
	Reason string `json:"reason,omitempty" public:"keep"`
}

// BTP close reasons that are no transport failure: the central ended the
// connection, or the node did.
const (
	bleCentralUnsubscribed = "central-unsubscribed"
	bleAppClosed           = "app-closed-connection"
)

// Handover is the BLE → IP handover's timeline.
type Handover struct {
	// Shape is "concurrent" (BLE stays up while the node joins) or
	// "non-concurrent".
	Shape            string    `json:"shape" public:"keep"`
	ConnectNetworkAt time.Time `json:"connect_network_at,omitzero"`
	// AddressAt is when the host first had an IPv6 address after the join, on
	// an interface that is up and can do multicast.
	AddressAt      time.Time `json:"address_at,omitzero"`
	BLEClosedAt    time.Time `json:"ble_closed_at,omitzero"`
	BLECloseReason string    `json:"ble_close_reason,omitempty" public:"keep"`
	Sigma1At       time.Time `json:"sigma1_at,omitzero"`
}

// Operational is CASE on the new fabric and the first subscription.
type Operational struct {
	Sigma1At time.Time `json:"sigma1_at,omitzero"`
	// CASEAt is when a CASE session on the new fabric was established.
	CASEAt time.Time `json:"case_at,omitzero"`
	// CASEFailure is the StatusReport the node's CASE responder answered
	// with.
	CASEFailure *StatusReport `json:"case_failure,omitempty"`
	// SubscriptionAt is the first subscription on the new fabric, waited
	// for a bounded time after CommissioningComplete.
	SubscriptionAt time.Time `json:"subscription_at,omitzero"`
}
