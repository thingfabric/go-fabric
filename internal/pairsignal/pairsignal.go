// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package pairsignal carries the device side's diagnostic signals from
// where they happen — the bridge's PASE responder and invoke path, the
// root's GeneralCommissioning fail-safe, the Wi-Fi NetworkCommissioning
// server, the CASE responder, the subscription reporter, the fabric
// teardown and the operational advertisement — to the node's diagnostic
// recorders: the pairing recorder (node/diagreport.go) and the
// reachability recorder (node/diagreport_reach.go), which share one sink —
// and the OTA signals of both roles (cluster/core's provider and
// requestor, the controller's update manager) to the ota recorders
// (internal/diagrecord/ota.go). A producer holds a [Sink] (nil: none) and calls
// it inline: the sink only records and never blocks.
//
// The events carry the cause where a producer has it and the shared path
// after it drops it: the reason a commissioning window closed and the
// cause a fail-safe ended are known only at the caller (concept v14
// §D.2, notes/reads/2026-12-14-fact-pairing-report-node.md §1.1, §1.4).
// An event never carries a secret: no PASE or CASE payload, no
// credential, no verifier.
package pairsignal

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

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
	// (Code: NoSharedRoot 1, InvalidParam 2, Busy 4; DebugText our own
	// error, which names the reason).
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

	// The reachability signals (notes/reads/2026-12-14-fact-reachability-report.md
	// §1.1, §2.1).

	// Sigma1Resolved: the CASE responder resolved the Sigma1 from Peer to
	// FabricIndex (its destination identifier named that fabric); the
	// identifier itself is not carried.
	Sigma1Resolved Kind = "sigma1-resolved"
	// SubscriptionEstablished: a SubscribeResponse went out, or a former
	// subscription re-established after a restart reports again (Cause
	// "reestablished") (SubscriptionID, FabricIndex, PeerNodeID,
	// SessionID, MinInterval, MaxInterval the granted one, RequestedMax
	// the subscriber's ceiling, Duration the send interval).
	SubscriptionEstablished Kind = "subscription-established"
	// ReportDelivered: the subscriber acknowledged a report of
	// SubscriptionID.
	ReportDelivered Kind = "report-delivered"
	// SubscriptionEnding: the reporter ends SubscriptionID for Cause
	// ("report-unacknowledged" with Count the failed updates,
	// "peer-refused", "subject-reads-nothing"), just before it closes it.
	SubscriptionEnding Kind = "subscription-ending"
	// SubscriptionClosed, once per subscription: the subscription manager
	// closed SubscriptionID (Cause "terminated" when it closed it for good: the peer replaced
	// it, or its fabric went; "" for a close with its session).
	SubscriptionClosed Kind = "subscription-closed"
	// FabricClosing: the bridge is about to close FabricIndex's
	// subscriptions and sessions (Cause "removed" or "noc-updated").
	FabricClosing Kind = "fabric-closing"
	// DNSSD: the fabric's operational record (Instance) was published or
	// withdrawn (Cause "published", "withdrawn").
	DNSSD Kind = "dns-sd"

	// The composition and command signals (notes/reads/2026-12-14-fact-composition-command-report.md
	// §A.4, §B.1).

	// Interaction: an element of an Invoke or Write was answered (Op
	// [OpInvoke] or [OpWrite]; Endpoint, Cluster, Element the command or
	// attribute id; Status, ClusterCode; Origin the layer that created a
	// status other than Success, Duration the handler's run, HostError a
	// host's error of no status type and DebugText its text; FabricIndex,
	// PeerNodeID, SessionID; Timed a timed interaction; Payload the
	// request's summary, Answer the response's; Target the attribute the
	// element implies and its value before).
	Interaction Kind = "interaction"
	// InteractionRefused: a Write or Invoke was refused as a whole before
	// any element ran (Op, Status, Origin, Endpoints the concrete endpoints
	// it named, Duration how late a timed action came after its window).
	InteractionRefused Kind = "interaction-refused"
	// EndpointsNamed: a Read, Subscribe, Write or Invoke named Endpoints
	// concretely (Op, FabricIndex, PeerNodeID, SessionID).
	EndpointsNamed Kind = "endpoints-named"

	// The OTA signals (notes/reads/2026-12-14-fact-ota-camera-report.md
	// §A, §D.4), of both roles: the provider's answers with the reason
	// beside each status, the controller's update manager's reasons and
	// lookups, and the requestor's own steps. They never carry the update
	// token, only its length and fingerprint.

	// OTAQuery: a provider answered a QueryImage (FabricIndex, PeerNodeID
	// the requestor; Status the answer's StatusEnum, Seconds its
	// DelayedActionTime with HasDelay; Cause the reason; Version the
	// requestor's running version, TargetVersion the version offered; VendorID,
	// ProductID; URI the image URI, TokenID and TokenBytes the token's
	// fingerprint and length; CanConsent, Extended the answer's
	// UserConsentNeeded; Duration how long the answer took).
	OTAQuery Kind = "ota-query"
	// OTAApply: a provider answered an ApplyUpdateRequest (FabricIndex,
	// PeerNodeID; Version the requested version; Status the action
	// (0 Proceed, 1 AwaitNextAction, 2 Discontinue), Seconds the delay;
	// Cause the reason; TokenID).
	OTAApply Kind = "ota-apply"
	// OTANotify: a requestor's NotifyUpdateApplied arrived (FabricIndex,
	// PeerNodeID, Version).
	OTANotify Kind = "ota-notify"
	// OTAReason: the controller's update manager decided about a node's
	// update (FabricIndex, PeerNodeID; Cause the decision, one of the
	// OTA… causes; Version, TargetVersion where it names them).
	OTAReason Kind = "ota-reason"
	// OTALookup: the update manager checked a product (VendorID,
	// ProductID, Version the current version; Cause the outcome — the
	// diagreport Lookup… outcomes; TargetVersion the version found; Duration;
	// Code the ledger's HTTP status when it named one; DebugText the
	// error).
	OTALookup Kind = "ota-lookup"
	// OTAState: this node's requestor changed its UpdateState (From, To
	// the UpdateStateEnum values; Cause the ChangeReasonEnum's name;
	// TargetVersion the target version, 0 for none).
	OTAState Kind = "ota-state"
	// OTARequestorQuery: this node's query of a provider ended
	// (FabricIndex, PeerNodeID the provider; HasStatus with Status, the
	// answer's StatusEnum, and Seconds with HasDelay; Cause what the node
	// did with it; Version the node's running version, TargetVersion the offered
	// one; CanConsent; DebugText the error of a query without an answer).
	OTARequestorQuery Kind = "ota-requestor-query"
	// OTARequestorApply: this node's ApplyUpdateRequest ended (PeerNodeID,
	// Version; HasStatus with Status the action, Seconds; DebugText).
	OTARequestorApply Kind = "ota-requestor-apply"
	// OTADownload: one download attempt of this node's requestor ended
	// (Count the attempt; Cause [OTADownloadFinished] or beside it; Code and
	// HasStatus a BDX status the provider sent (General its general
	// status), Extended a status this node sent; Bytes, Length; Duration;
	// DebugText).
	OTADownload Kind = "ota-download"
	// OTARequestorEvent: this node's requestor reports Cause ([OTADownloadError] and
	// the constants beside it) with Version, Bytes, PlatformCode, DebugText.
	OTARequestorEvent Kind = "ota-requestor-event"
)

// The causes of [OTAReason]: the update manager's decisions, by the
// names of its log lines.
const (
	OTANoCandidate          = "no-candidate"
	OTAPeerMismatch         = "peer-details-mismatch"
	OTANoConsent            = "no-consent"
	OTAQueryBusy            = "transfer-running"
	OTAAnnounced            = "announced"
	OTAAnnounceUnanswered   = "announce-unanswered"
	OTAAnnounceFailed       = "announce-failed"
	OTAStalledReset         = "stalled-reset"
	OTAAppliedBelowStartUp  = "apply-failed-startup"
	OTAAppliedBelowResub    = "apply-failed-resubscribed"
	OTAAppliedBelowQuery    = "apply-failed-query"
	OTAUndeliverable        = "undeliverable"
	OTAUnknownTokenVersion0 = "unknown-token-version-zero"
)

// The causes of [OTARequestorEvent]: what the requestor reports of itself. Those of
// the second group say why it refused what a provider answered its last query.
const (
	OTADownloadError   = "download-error"
	OTAVersionApplied  = "version-applied"
	OTAImageInvalid    = "image-invalid"
	OTAStorageFailed   = "storage-failed"
	OTAConsentAsked    = "consent-asked"
	OTAConsentDenied   = "consent-denied"
	OTAVersionNotTaken = "apply-failed-startup" // the node starts below the version it applied

	OTARefusedProtocol     = "protocol-not-supported"
	OTARefusedIncomplete   = "response-incomplete"
	OTARefusedURINode      = "uri-node-mismatch"
	OTARefusedVersion      = "version-not-newer"
	OTARefusedNoConsent    = "consent-impossible"
	OTAProviderUnreachable = "provider-unreachable" // of [OTARequestorQuery]
)

// The causes of [OTADownload].
const (
	OTADownloadFinished = "finished"
	OTADownloadFailed   = "failed"
	OTADownloadTimeout  = "timeout"
)

// The operations of [Interaction], [InteractionRefused] and
// [EndpointsNamed].
const (
	OpInvoke    = "invoke"
	OpWrite     = "write"
	OpRead      = "read"
	OpSubscribe = "subscribe"
)

// Payload is the summary of a request's or a response's payload: never
// a value the model marks secret (matter.js isSecret, at any depth).
type Payload struct {
	// Fields are the top-level field names, an attribute's name for a
	// written value; nil when no model describes it.
	Fields []string
	// Size is the encoded size in bytes.
	Size int
	// Scrubbed is the encoded value with every secret replaced, for the
	// recorder's keyed hash; nil when no model describes it. (Secrets,
	// not fabric scope: the dispatcher's fabric-scope mask is another
	// matter, script/fabricscopecheck.)
	Scrubbed []byte
	// Value is the redacted value as untyped JSON (members keyed by field
	// id), "" when no model describes it.
	Value string
}

// Target is the attribute an element implies (a command's target state,
// a write's attribute) and its value before the element ran, as [Canon]
// renders it; Expect is the value the element implies, "" when unknown.
type Target struct {
	Cluster   uint32
	Attribute uint32
	Before    string
	Expect    string
}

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
	// Bound is the limit Duration ran against: an OTA lookup's timeout.
	Bound time.Duration
	// Versions, MTU, LinkMTU, Window and SegmentSize are a BTP event's.
	Versions    []int
	MTU         int
	LinkMTU     int
	Window      int
	SegmentSize int
	// PeerNodeID is the peer's operational node id: a command's subject
	// on a CASE session, a subscriber.
	PeerNodeID uint64
	// SubscriptionID, MinInterval, MaxInterval and RequestedMax are a
	// subscription's (intervals in seconds).
	SubscriptionID uint32
	MinInterval    uint16
	MaxInterval    uint16
	RequestedMax   uint16
	// Count is a count the kind names.
	Count int
	// Instance is a DNS-SD instance name.
	Instance string
	// Op, Endpoint, Element, Origin, HostError, Endpoints, Payloads and
	// Target are an [Interaction]'s, an [InteractionRefused]'s and an
	// [EndpointsNamed]'s.
	Op        string
	Endpoint  uint16
	Element   uint32
	Origin    Origin
	HostError bool
	Timed     bool
	Endpoints []uint16
	// Payloads builds the summaries of the request's and the response's
	// payload; the recorder calls it off the producer's goroutine, so the
	// encoding and the redaction cost the request nothing. nil without
	// one.
	Payloads func() (request, response *Payload)
	Target   *Target
	// Parts are, on a [ReportDelivered], the endpoints whose Descriptor
	// PartsList the report carried, Generated when its data was read; on a
	// [SubscriptionEstablished], the endpoints whose PartsList a concrete
	// path covers, AllParts that a path without an endpoint covers every
	// endpoint's. Wildcard, on a [SubscriptionEstablished], reports an
	// attribute path without an endpoint.
	Parts     []uint16
	Generated time.Time
	AllParts  bool
	Wildcard  bool
	// Version, TargetVersion, VendorID, ProductID, URI, TokenID, TokenBytes,
	// HasStatus, HasDelay, CanConsent, From, To, Bytes, Length and
	// PlatformCode are the OTA signals'.
	Version       uint32
	TargetVersion uint32
	VendorID      uint16
	ProductID     uint16
	URI           string
	TokenID       string
	TokenBytes    int
	HasStatus     bool
	HasDelay      bool
	CanConsent    bool
	From          uint8
	To            uint8
	Bytes         uint64
	Length        *uint64
	PlatformCode  *int64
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

// TokenID is an OTA update token's fingerprint: the first four bytes of
// its SHA-256, hex — enough to link a query to its apply, never enough to
// use the token, which authorises ApplyUpdateRequest; "" for none.
func TokenID(token []byte) string {
	if len(token) == 0 {
		return ""
	}
	sum := sha256.Sum256(token)
	return hex.EncodeToString(sum[:4])
}
