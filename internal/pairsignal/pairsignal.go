// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package pairsignal carries the commissionee side's pairing signals from
// where they happen — the bridge's PASE responder and invoke path, the
// root's GeneralCommissioning fail-safe, the Wi-Fi NetworkCommissioning
// server, the CASE responder — to the node's diagnostic recorder
// (node/diagreport.go). A producer holds a [Sink] (nil: none) and calls
// it inline: the sink only records and never blocks.
//
// The events carry the cause where a producer has it and the shared path
// after it drops it: the reason a commissioning window closed and the
// cause a fail-safe ended are known only at the caller (concept v14
// §D.2, notes/reads/2026-12-14-fact-pairing-report-node.md §1.1, §1.4).
// An event never carries a secret: no PASE or CASE payload, no
// credential, no verifier.
package pairsignal

import "time"

// Kind names an event.
type Kind string

// The events.
const (
	// PASEReceived: a PASE message arrived (Stage the message, Peer its
	// source, Transport "ip" or "ble").
	PASEReceived Kind = "pase-received"
	// PASEReplied: the responder answered Stage (Opcode the reply's
	// Secure Channel opcode; a StatusReport Success after Pake3 is the
	// established session).
	PASEReplied Kind = "pase-replied"
	// PASEFailed: the responder refused Stage's message with InvalidParam
	// (Cause "malformed" for the PBKDFParamRequest, "confirmation" for a
	// Pake3 whose cA did not verify, "invalid" otherwise).
	PASEFailed Kind = "pase-failed"
	// PASERefused: a PBKDFParamRequest met a closed window ("window-closed",
	// answered InvalidParam), another pairing ("busy"), an existing PASE
	// session ("session-exists") or the lockout ("locked-out").
	PASERefused Kind = "pase-refused"
	// PASEPeerStatus: the peer sent an error StatusReport into our PASE
	// handshake (General, Code).
	PASEPeerStatus Kind = "pase-peer-status"
	// PASEClaimExpired: a PASE handshake held the slot past its bound.
	PASEClaimExpired Kind = "pase-claim-expired"
	// PeerClosedSession: the peer closed a session with CloseSession
	// (PASE true for a PASE session).
	PeerClosedSession Kind = "peer-closed-session"
	// Sigma1Received: a CASE Sigma1 arrived (Peer, Transport).
	Sigma1Received Kind = "sigma1-received"
	// CASEFailed: the CASE responder answered with an error StatusReport
	// (Code: NoSharedRoot 1, InvalidParam 2, Busy 4).
	CASEFailed Kind = "case-failed"
	// Command: a command of the root's commissioning clusters was
	// answered (Cluster, Command, Status, Code, ErrorValue, DebugText,
	// Fields; PASE over a PASE session).
	Command Kind = "command"
	// FailSafeArmed: the fail-safe was armed or extended (Cause "pase"
	// for the arm on a PASE session, "command" for ArmFailSafe; Extended
	// for an extension; Seconds, Expires, Cumulative, FabricIndex).
	FailSafeArmed Kind = "fail-safe-armed"
	// FailSafeEnded: the fail-safe ended (Cause one of the FailSafe…
	// causes; FabricIndex, FabricAdded, Expires, Cumulative).
	FailSafeEnded Kind = "fail-safe-ended"
	// WiFiConnect: the Wi-Fi driver answered a ConnectNetwork (Code the
	// NetworkingStatus, ErrorValue, DebugText, Duration).
	WiFiConnect Kind = "wifi-connect"
	// Secret: a request carries a secret value (Secret), handed over
	// before the request is handled, so the capture scrubs it from every
	// log line the handling writes (the Wi-Fi credentials of
	// AddOrUpdateWiFiNetwork).
	Secret Kind = "secret"
	// BTP: a BLE connection event (Stage the transport/btp EventKind:
	// "connected", "handshake-request", "session", "closed"; Cause the
	// close reason; Peer the central; Versions, MTU, LinkMTU, Window,
	// SegmentSize).
	BTP Kind = "btp"
)

// The causes a fail-safe ends with (concept v14 §D.2; the entry points of
// the fact note §1.4). FailSafeFabricRemoved is this module's own cause:
// connectedhomeip leaves the fail-safe alone when a fabric is removed.
// FailSafeSessionClosed is the peer's CloseSession on the PASE session the
// fail-safe was armed over, which also arrives as [PeerClosedSession]
// just before.
const (
	FailSafeTimer         = "timer-expired"
	FailSafeCumulative    = "max-cumulative"
	FailSafeDisarmed      = "disarmed"
	FailSafeRevoked       = "revoked"
	FailSafeShutdown      = "shutdown"
	FailSafeFabricRemoved = "fabric-removed"
	FailSafeCommissioned  = "commissioned"
	FailSafeSessionClosed = "session-closed"
)

// Event is one signal. The fields a kind does not name are zero.
type Event struct {
	At    time.Time
	Kind  Kind
	Cause string
	// Stage is the PASE message: "pbkdf_param_req", "pake1", "pake3".
	Stage     string
	Peer      string
	Transport string
	Opcode    uint8
	General   uint16
	Code      uint16
	// Status is an Interaction Model status, ClusterCode a command's own
	// code (ErrorCode, StatusCode, NetworkingStatus) when it has one.
	Status      uint8
	ClusterCode *uint8
	ErrorValue  *int32
	DebugText   string
	Cluster     uint32
	Command     uint32
	// Fields are a command's decoded request fields, for the recorder to
	// read the few it keeps (an ArmFailSafe's expiry, AddNOC's
	// AdminVendorID); never recorded whole.
	Fields any
	// Secret is a [Secret] event's value.
	Secret []byte
	// Response is the command's response struct, for the recorder to read
	// the scalars it keeps.
	Response    any
	PASE        bool
	Extended    bool
	FabricAdded bool
	FabricIndex uint8
	SessionID   uint16
	Seconds     uint32
	Expires     time.Time
	Cumulative  time.Time
	Duration    time.Duration
	// Versions, MTU, LinkMTU, Window and SegmentSize are a BTP event's.
	Versions    []int
	MTU         int
	LinkMTU     int
	Window      int
	SegmentSize int
}

// Sink receives the events. It runs inline on the producer's goroutine,
// outside the producer's locks unless the producer documents otherwise,
// and must not block.
type Sink func(Event)

// Emit calls s with e when s is set.
func (s Sink) Emit(e Event) {
	if s != nil {
		s(e)
	}
}
