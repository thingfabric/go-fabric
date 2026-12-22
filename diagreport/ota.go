// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// The sides of an [OTARecord]: the role this module played in the update.
const (
	// OTASideProvider: this module offered and served the image — the
	// controller's update flow, or a node's own OTA provider.
	OTASideProvider = "provider"
	// OTASideRequestor: this node queried a provider and downloaded the
	// image.
	OTASideRequestor = "requestor"
)

// TriggerUpdateEnded is the trigger of an [OTARecord] cut when the update
// ended: on the provider side the queued update was done, failed or
// cancelled; on the requestor side the attempt went back to Idle after a
// download, an apply or a refusal.
const TriggerUpdateEnded = "update-ended"

// OTARecord is the body of a [KindOTA] report: one update attempt between
// a requestor and a provider, from the side this module played
// (notes/reads/2026-12-14-fact-ota-camera-report.md §A, §D.4). It
// records what the wire carries and, beside each status, the reason the
// deciding side had — the wire carries NotAvailable and Busy for several
// reasons alike (fact note §A.1).
type OTARecord struct {
	// Trigger is why the report was cut: [TriggerOnDemand] or
	// [TriggerUpdateEnded].
	Trigger string `json:"trigger"`
	// Side is [OTASideProvider] or [OTASideRequestor].
	Side string `json:"side"`
	// Peer is the other side's operational node id (16 hex digits): the
	// requestor's on the provider side, the provider's on the requestor
	// side; the public variant hashes it.
	Peer        string `json:"peer,omitempty"`
	FabricIndex uint8  `json:"fabric_index,omitempty"`
	// VendorID and ProductID are the requestor's, as its QueryImage or
	// its Basic Information named them.
	VendorID  *uint16 `json:"vendor_id,omitempty"`
	ProductID *uint16 `json:"product_id,omitempty"`
	// RunningVersion is the requestor's software version at its last
	// query; TargetVersion the version offered or queued.
	RunningVersion *uint32 `json:"running_version,omitempty"`
	TargetVersion  *uint32 `json:"target_version,omitempty"`
	// ImageURI is the offered image's URI; the public variant keeps its
	// scheme only (and, for https, the host's hash).
	ImageURI string `json:"image_uri,omitempty"`
	// Token is the update token's length and fingerprint, never its bytes:
	// it authorises ApplyUpdateRequest (fact note §C).
	Token *OTAToken `json:"token,omitempty"`
	// Consent is the consent state the provider decided with ("granted",
	// "obtaining", "denied", "unknown", "delegated"), "" when none was
	// needed or asked.
	Consent string `json:"consent,omitempty"`
	// PeerState is the requestor's UpdateState as this module last knew
	// it at the cut ("downloading", "idle", …): the controller's cache of
	// the node's attribute, or this node's own state; "" when unknown.
	PeerState string `json:"peer_state,omitempty"`
	// Subscribed reports, on the controller, whether it held an active
	// subscription to the node at the cut; nil when not known.
	Subscribed *bool `json:"subscribed,omitempty"`
	// Lookups are the ledger and store lookups of the requestor's product.
	Lookups []OTALookup `json:"lookups,omitempty"`
	// Queries are the QueryImage commands and their answers, oldest first.
	Queries []OTAQuery `json:"queries,omitempty"`
	// Transfers are the BDX transfers of the image, oldest first.
	Transfers []OTATransfer `json:"transfers,omitempty"`
	// Applies are the ApplyUpdateRequest commands and their answers.
	Applies []OTAApply `json:"applies,omitempty"`
	// States are the requestor's UpdateState transitions (this node's own
	// on the requestor side).
	States []OTAState `json:"states,omitempty"`
	// Events are the update's other events in order (the OTAEvent…
	// kinds).
	Events []OTAEvent `json:"events,omitempty"`
}

// OTAToken is an update token as a report keeps it: its length and a
// fingerprint (the first four bytes of its SHA-256, hex) that links a
// query to its apply; the public variant hashes the fingerprint again.
type OTAToken struct {
	Bytes int    `json:"bytes"`
	ID    string `json:"id,omitempty"`
}

// The outcomes of an [OTALookup].
const (
	LookupUpdate        = "update"
	LookupNone          = "none"
	LookupNotApplicable = "not-applicable"
	LookupTimeout       = "timeout"
	LookupError         = "error"
)

// OTALookup is one check of a product for an update: the stored images
// and the ledgers (DCL), as the update manager ran it.
type OTALookup struct {
	At        time.Time `json:"at"`
	VendorID  uint16    `json:"vendor_id"`
	ProductID uint16    `json:"product_id"`
	Current   uint32    `json:"current"`
	// Outcome is one of the Lookup… outcomes: an update found, none
	// published, versions published above Current of which none applies
	// (their applicable range, validity or URL), a request that timed out,
	// or another failure.
	Outcome string  `json:"outcome"`
	Version *uint32 `json:"version,omitempty"`
	// DurationMS is the check's duration; BoundMS the ledger client's
	// default bound per request (dcl.DefaultTimeout), which a host's own
	// client may change.
	DurationMS int64 `json:"duration_ms"`
	BoundMS    int64 `json:"bound_ms,omitempty"`
	// HTTPStatus is the ledger's error code, nil for none.
	HTTPStatus *int   `json:"http_status,omitempty"`
	Error      string `json:"error,omitempty"`
}

// The reasons of an [OTAQuery] and an [OTAApply]: why the deciding side
// answered as it did. The provider's are this module's own decisions;
// the requestor's are what this node did with the answer.
const (
	ReasonNoImage             = "no-image"
	ReasonNoCandidate         = "no-candidate"
	ReasonPeerMismatch        = "peer-details-mismatch"
	ReasonNoConsent           = "no-consent"
	ReasonTransferRunning     = "transfer-running"
	ReasonConsentObtaining    = "consent-obtaining"
	ReasonConsentDenied       = "consent-denied"
	ReasonConsentUnknown      = "consent-unknown"
	ReasonNoCommonProtocol    = "no-common-protocol"
	ReasonOfferRefused        = "offer-refused"
	ReasonBDXScopeBusy        = "bdx-scope-busy"
	ReasonAttemptEnded        = "attempt-ended"
	ReasonOffered             = "offered"
	ReasonConsentDelegated    = "consent-delegated"
	ReasonApplyRefused        = "refused"
	ReasonVersionNotOffered   = "version-not-offered"
	ReasonConsentRemoved      = "consent-removed"
	ReasonUnknownToken        = "unknown-token"
	ReasonApplyAllowed        = "allowed"
	ReasonProviderUnreachable = "provider-unreachable"
	ReasonResponseIncomplete  = "response-incomplete"
	ReasonURINodeMismatch     = "uri-node-mismatch"
	ReasonVersionNotNewer     = "version-not-newer"
	ReasonConsentImpossible   = "consent-impossible"
	ReasonProtocolRemoved     = "protocol-not-supported"
)

// OTAQuery is one QueryImage and its answer.
type OTAQuery struct {
	At time.Time `json:"at"`
	// Status is the QueryImageResponse status (0 UpdateAvailable, 1 Busy,
	// 2 NotAvailable, 3 DownloadProtocolNotSupported); nil when no answer
	// came (Error says why).
	Status     *uint8 `json:"status,omitempty"`
	StatusName string `json:"status_name,omitempty"`
	// DelayS is the DelayedActionTime in seconds.
	DelayS *uint32 `json:"delay_s,omitempty"`
	// Reason is the deciding side's reason (the Reason… constants); the
	// public variant keeps it.
	Reason string `json:"reason,omitempty"`
	// Version is the requestor's running version, Offered the version an
	// UpdateAvailable named.
	Version uint32  `json:"version"`
	Offered *uint32 `json:"offered,omitempty"`
	// CanConsent is the requestor's RequestorCanConsent; ConsentNeeded the
	// answer's UserConsentNeeded.
	CanConsent    bool `json:"can_consent,omitempty"`
	ConsentNeeded bool `json:"consent_needed,omitempty"`
	// Error is why the query failed without an answer (the requestor
	// side: the provider could not be reached or the command failed).
	Error string `json:"error,omitempty"`
}

// The results of an [OTATransfer].
const (
	TransferRunning   = "running"
	TransferFinished  = "finished"
	TransferCancelled = "cancelled"
	TransferFailed    = "failed"
)

// OTATransfer is one BDX transfer of the image.
type OTATransfer struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end,omitzero"`
	// Attempt is the requestor's attempt number (1…3), 0 on the provider
	// side.
	Attempt int `json:"attempt,omitempty"`
	// BlockSize and Drive are the negotiated parameters ("receiver" or
	// "sender" drive).
	BlockSize uint16 `json:"block_size,omitempty"`
	Drive     string `json:"drive,omitempty"`
	// Bytes, Length and Blocks are what moved: the bytes, the announced
	// length (nil when unknown) and the blocks sent or received.
	Bytes  uint64  `json:"bytes"`
	Length *uint64 `json:"length,omitempty"`
	Blocks int     `json:"blocks"`
	// LastBlock is the last block's time; zero before the first.
	LastBlock time.Time `json:"last_block,omitzero"`
	// IdleBoundMS is the transfer's idle bound: no awaited message for
	// that long fails it.
	IdleBoundMS int64  `json:"idle_bound_ms,omitempty"`
	Result      string `json:"result"`
	// Status is the BDX status code of a StatusReport that ended the
	// transfer, StatusBy who sent it ("peer" or "own").
	Status   *uint16 `json:"status,omitempty"`
	StatusBy string  `json:"status_by,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// The actions of an [OTAApply].
const (
	ApplyProceed         = "proceed"
	ApplyAwaitNextAction = "await-next-action"
	ApplyDiscontinue     = "discontinue"
)

// OTAApply is one ApplyUpdateRequest and its answer.
type OTAApply struct {
	At      time.Time `json:"at"`
	Version uint32    `json:"version"`
	// Action is one of the Apply… actions, "" when no answer came.
	Action string  `json:"action,omitempty"`
	DelayS *uint32 `json:"delay_s,omitempty"`
	// Reason is the provider's (Reason… constants).
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// OTAState is one UpdateState transition of the requestor.
type OTAState struct {
	At       time.Time `json:"at"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Reason   string    `json:"reason,omitempty"`
	Target   *uint32   `json:"target,omitempty"`
	Progress *uint8    `json:"progress,omitempty"`
}

// The kinds of an [OTAEvent].
const (
	OTAEventQueued              = "queued"
	OTAEventTransferStarted     = "transfer-started"
	OTAEventApplying            = "applying"
	OTAEventDone                = "done"
	OTAEventFailed              = "failed"
	OTAEventCancelled           = "cancelled"
	OTAEventAnnounced           = "announced"
	OTAEventAnnounceUnanswered  = "announce-unanswered"
	OTAEventAnnounceFailed      = "announce-failed"
	OTAEventStalledReset        = "stalled-reset"
	OTAEventAppliedBelowStartUp = "apply-failed-startup"
	OTAEventAppliedBelowResub   = "apply-failed-resubscribed"
	OTAEventAppliedBelowQuery   = "apply-failed-query"
	OTAEventUndeliverable       = "undeliverable"
	OTAEventNotifyApplied       = "notify-applied"
	OTAEventConsentChanged      = "consent-changed"
	OTAEventDownloadError       = "download-error"
	OTAEventVersionApplied      = "version-applied"
	OTAEventImageInvalid        = "image-invalid"
	OTAEventStorageFailed       = "storage-failed"
	OTAEventConsentAsked        = "consent-asked"
	OTAEventStatus              = "status"
	OTAEventApplyUnknownToken   = "apply-unknown-token"
)

// OTAEvent is one event of an update beside its commands, transfers and
// states. Version is the version the event concerns, Bytes a byte count
// it carries (a DownloadError's bytesDownloaded), Text a detail.
type OTAEvent struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Version uint32    `json:"version,omitempty"`
	Bytes   *uint64   `json:"bytes,omitempty"`
	Code    *int64    `json:"code,omitempty"`
	Text    string    `json:"text,omitempty"`
}
