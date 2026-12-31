// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// Reachability is the body of a [KindReachability] report: one peer's
// rolling record up to the moment the report was cut. On the device side
// ([RoleDevice]) the peer is a fabric — the ecosystem that administers it
// and whatever controllers it runs — and the record is what this node saw
// of it; on the controller ([RoleController]) the peer is one
// commissioned node. Every field is an observation of the recording side:
// what the other side decided is not visible to it, and the diagnosis
// says so rather than guess.
type Reachability struct {
	// Trigger is why the report was cut: [TriggerOnDemand],
	// [TriggerOffline] or [TriggerFabricRemoved].
	Trigger string `json:"trigger" public:"keep"`
	// FabricIndex is the fabric the report concerns: on the device side
	// the fabric itself, on the controller the controller's fabric the
	// node was commissioned into.
	FabricIndex uint8 `json:"fabric_index,omitempty" public:"keep"`
	// NodeID is, on the device side, this node's operational node id on
	// the fabric; on the controller the peer's (16 hex digits). The public
	// variant hashes it.
	NodeID string `json:"node_id,omitempty" public:"node"`
	// Node is the controller's local id of the peer, "" on the device side.
	Node string `json:"node,omitempty" public:"keep"`
	// Instance is the operational DNS-SD instance name
	// (<compressed fabric id>-<node id>); the public variant hashes it as
	// a whole.
	Instance string `json:"instance,omitempty" public:"instance"`
	// FabricPresent reports, on the device side, that the fabric is in
	// this node's fabric table when the report is cut.
	FabricPresent bool `json:"fabric_present,omitempty"`
	// Reachable is the verdict at the cut: on the device side a live
	// subscription of the fabric, on the controller a connected node.
	Reachable bool `json:"reachable"`
	// Started is when the recording side started (its last restart).
	Started time.Time `json:"started,omitzero"`
	// State is the controller's connection state of the node at the cut
	// ("connected", "reconnecting", "waiting-for-discovery",
	// "disconnected"), "" on the device side.
	State string `json:"state,omitempty" public:"keep"`
	// ICD is the controller's view of an intermittently connected peer:
	// nil for a peer that is none.
	ICD *ReachICD `json:"icd,omitempty"`
	// QueriesObservable reports, on the device side, that this node's own
	// DNS-SD responder answers and so sees the queries for its records; a
	// host advertiser in front of it hides them, and the report then says
	// "not observable" rather than "no queries".
	QueriesObservable bool `json:"queries_observable,omitempty"`
	// Addresses are, on the controller, the node's operational addresses
	// the controller knows; on the device side the addresses this node
	// advertises.
	Addresses []Address `json:"addresses,omitempty"`
	// Subscriptions are the fabric's (device side) or the node's
	// (controller) subscriptions the record holds, oldest first.
	Subscriptions []ReachSubscription `json:"subscriptions,omitempty"`
	// Events are the record's events, oldest first: a bounded ring, so
	// the oldest may be gone ([Report].Truncated names the count).
	Events []ReachEvent `json:"events,omitempty"`
}

// The triggers of a reachability report.
const (
	// TriggerOnDemand: the host asked for the report.
	TriggerOnDemand = "on-demand"
	// TriggerOffline: the peer went offline — on the controller the node's
	// connection was lost and it waits for its operational record; on the
	// device side the fabric's subscriptions all ended and no Sigma1
	// followed within their maximum interval.
	TriggerOffline = "offline"
	// TriggerFabricRemoved: the fabric left this node's fabric table.
	TriggerFabricRemoved = "fabric-removed"
)

// ReachICD is the controller's view of an intermittently connected peer.
type ReachICD struct {
	// LIT reports a Long Idle Time ICD: it is never probed (matter.js
	// PeerAddressMonitor.ts:143-146 at 2fc8945be).
	LIT bool `json:"lit"`
	// Registered reports that the controller holds a Check-In
	// registration with the peer: without one no wake signal comes.
	Registered bool `json:"registered"`
	// LastCheckIn is the last Check-In the controller received.
	LastCheckIn time.Time `json:"last_check_in,omitzero"`
	// CheckInMissed reports that the controller expected a Check-In and
	// none came since.
	CheckInMissed bool `json:"check_in_missed,omitempty"`
}

// ReachSubscription is one subscription of a reachability record: the
// negotiated intervals, when its last report was acknowledged, and its
// end with the reason.
type ReachSubscription struct {
	ID uint32 `json:"id" public:"keep"`
	// Peer is the subscriber's (device side) or the publisher's
	// (controller) node id; the public variant hashes it.
	Peer string `json:"peer,omitempty" public:"node"`
	// Session is the secure session it reported on last.
	Session uint16 `json:"session,omitempty" public:"keep"`
	// MinIntervalS is the floor, MaxIntervalS the granted maximum
	// interval and RequestedMaxS the subscriber's ceiling, in seconds.
	MinIntervalS  uint16 `json:"min_interval_s" public:"keep"`
	MaxIntervalS  uint16 `json:"max_interval_s" public:"keep"`
	RequestedMaxS uint16 `json:"requested_max_s,omitempty" public:"keep"`
	// SendIntervalMS is how often the publisher reports without a change.
	SendIntervalMS int64     `json:"send_interval_ms,omitempty" public:"keep"`
	Established    time.Time `json:"established"`
	// LastReport is when a report of it was last acknowledged (device
	// side) or received (controller); zero for none yet. With a 60-minute
	// interval "nothing observed yet" is the honest verdict for up to an
	// hour.
	LastReport time.Time `json:"last_report,omitzero"`
	Ended      time.Time `json:"ended,omitzero"`
	// EndReason is why it ended: one of the [EndReportUnacknowledged] …
	// constants; "" while it lives.
	EndReason string `json:"end_reason,omitempty" public:"keep"`
	// Failures is the number of consecutive reports that were not
	// acknowledged when it ended unacknowledged.
	Failures int `json:"failures,omitempty" public:"keep"`
}

// AddressChange is the direction of a [ReachAddressChange] event, its Reason.
type AddressChange string

// The directions.
const (
	// ChangeGained: the interface holds an address its last announcement
	// did not carry.
	ChangeGained AddressChange = "gained"
	// ChangeLost: it only lost addresses.
	ChangeLost AddressChange = "lost"
)

// SendReach is how far a DNS-SD send reached on an interface: the reach the
// responder states (mdns.Reach), in a report's vocabulary.
type SendReach string

// The reaches of a send.
const (
	// SendReachedAll: it left on every address family it was sent on.
	SendReachedAll SendReach = "all"
	// SendReachedSome: it left on some of them.
	SendReachedSome SendReach = "some"
	// SendFailed: every family it was tried on refused it.
	SendFailed SendReach = "failed"
	// SendUntried: the interface has no address of a family in use.
	SendUntried SendReach = "none"
)

// Left reports whether the send left on any address family.
func (r SendReach) Left() bool { return r == SendReachedAll || r == SendReachedSome }

// The end reasons of a subscription.
const (
	// EndPeerCancel: the subscriber replaced it (a new Subscribe with
	// KeepSubscriptions false, on any of its sessions or on the same
	// one; matter.js InteractionServer.ts:657-669 at 2fc8945be).
	EndPeerCancel = "peer-cancel"
	// EndPeerRefused: the subscriber answered a report with an error
	// status (InvalidSubscription, Failure).
	EndPeerRefused = "peer-refused"
	// EndReportUnacknowledged: its reports went unacknowledged until the
	// publisher gave up.
	EndReportUnacknowledged = "report-unacknowledged"
	// EndSessionClosed: its session closed (the session's own close
	// reason is in the events).
	EndSessionClosed = "session-closed"
	// EndFabricRemoved: its fabric was removed.
	EndFabricRemoved = "fabric-removed"
	// EndNOCUpdated: an UpdateNOC closed its fabric's sessions.
	EndNOCUpdated = "noc-updated"
	// EndSubscriptionLimit: this device ended it for good while its
	// session lived, without the subscriber asking: a new subscription of
	// the fabric took its place at the fabric's subscription limit.
	EndSubscriptionLimit = "subscription-limit"
	// EndSubjectReadsNothing: the subscriber may read none of its paths
	// any more (an ACL change; the module's own rule).
	EndSubjectReadsNothing = "subject-reads-nothing"
	// EndShutdown: this side shut down.
	EndShutdown = "shutdown"
)

// ReachEvent is one event of a reachability record. The fields a kind
// does not name are zero.
type ReachEvent struct {
	At time.Time `json:"at"`
	// Kind is one of the Reach… event kinds.
	Kind string `json:"kind" public:"keep"`
	// FabricIndex is the fabric the event concerns, 0 for one no fabric
	// can be named for (a Sigma1 before its destination is matched).
	FabricIndex uint8 `json:"fabric_index,omitempty" public:"keep"`
	// AccessingFabric is the fabric a command came over: for a
	// RemoveFabric the remover.
	AccessingFabric uint8  `json:"accessing_fabric,omitempty" public:"keep"`
	Session         uint16 `json:"session,omitempty" public:"keep"`
	Subscription    uint32 `json:"subscription,omitempty" public:"keep"`
	// Reason is the kind's sub-signal: a close reason, an end reason, a
	// probe's reason, a connection state.
	Reason string `json:"reason,omitempty" public:"keep"`
	// Peer is an address ("[ip]:port"); the public variant keeps its
	// class and port and hashes the rest.
	Peer string `json:"peer,omitempty" public:"peer"`
	// NodeID is a node id the event names (the remover's subject, a
	// subscriber); the public variant hashes it.
	NodeID string `json:"node_id,omitempty" public:"node"`
	// VendorID is a vendor the event names (AddNOC's AdminVendorID, the
	// remover's fabric's vendor).
	VendorID *uint16 `json:"vendor_id,omitempty" public:"keep"`
	// Status is a Secure Channel StatusReport sent or received.
	Status *StatusReport `json:"status,omitempty"`
	// Interface is a network interface's name; Reach a DNS-SD send's
	// reach on it.
	Interface string    `json:"interface,omitempty" public:"iface"`
	Reach     SendReach `json:"reach,omitempty" public:"keep"`
	// Instance is a DNS-SD instance or query name; the public variant
	// hashes it as a whole.
	Instance string `json:"instance,omitempty" public:"instance"`
	// Count is a count the kind names (failed reports, records sent).
	Count int `json:"count,omitempty" public:"keep"`
	// OK is a probe's or an attempt's result.
	OK bool `json:"ok,omitempty"`
	// Text is the recording side's own error text (why our CASE responder
	// rejected a Sigma), secrets removed.
	Text string `json:"text,omitempty" public:"text"`
}

// The event kinds of a reachability record. The device side records the
// first group, the controller the second; both record the shared ones.
const (
	// ReachSessionOpened: a CASE session of the peer was established
	// (Reason "resumed" for a resumption).
	ReachSessionOpened = "session-opened"
	// ReachSessionClosed: a CASE session of the peer closed (Reason the
	// close reason: [CloseByPeer], [CloseEvictedPerPeer],
	// [CloseEvictedTableFull], [CloseIdle], [CloseFabricRemoved],
	// [CloseNOCUpdated], [CloseShutdown], "" when this side did not learn
	// it).
	ReachSessionClosed = "session-closed"
	// ReachPeerLost: an exchange this side opened went unanswered and the
	// peer's sessions were given up (MRP give-up).
	ReachPeerLost = "peer-lost"
	// ReachSubscriptionEstablished and ReachSubscriptionEnded: a
	// subscription began ("reestablished" for a former subscription the
	// device re-established after its restart) or ended (Reason the end
	// reason).
	ReachSubscriptionEstablished = "subscription-established"
	ReachSubscriptionEnded       = "subscription-ended"
	// ReachCASEFailed: a CASE handshake failed with a StatusReport —
	// sent by us on the device side (Text our reason; FabricIndex the
	// fabric whose Sigma1 the responder resolved before the failure, 0
	// when it named none, as for a NoSharedTrustRoots), received from
	// the peer on the controller.
	ReachCASEFailed = "case-failed"

	// ReachStarted: this node started.
	ReachStarted = "started"
	// ReachSigma1: a Sigma1 arrived. FabricIndex is the fabric the CASE
	// responder resolved its destination identifier to, 0 for one it
	// resolved to none (Peer the sender's address).
	ReachSigma1 = "sigma1-received"
	// ReachFabricAdded, ReachNOCUpdated, ReachFabricRemoved: the fabric
	// lifecycle (AccessingFabric the command's fabric, NodeID its subject,
	// VendorID AddNOC's or the remover's vendor; a removal without a
	// RemoveFabric command has Reason "local" — the host or a reset).
	ReachFabricAdded   = "fabric-added"
	ReachNOCUpdated    = "noc-updated"
	ReachFabricRemoved = "fabric-removed"
	// ReachFabricRolledBack: a fabric added under a fail-safe was removed
	// by its expiry (pairing never completed).
	ReachFabricRolledBack = "fabric-rolled-back"
	// ReachDNSSDPublished and ReachDNSSDWithdrawn: the fabric's
	// operational record was published or withdrawn.
	ReachDNSSDPublished = "dns-sd-published"
	ReachDNSSDWithdrawn = "dns-sd-withdrawn"
	// ReachDNSSDAnnounce and ReachDNSSDGoodbye: an announcement or a
	// goodbye left on Interface with Reach.
	ReachDNSSDAnnounce = "dns-sd-announce"
	ReachDNSSDGoodbye  = "dns-sd-goodbye"
	// ReachDNSSDQuery: a query naming the fabric's instance was answered
	// (Peer its source, Instance the name).
	ReachDNSSDQuery = "dns-sd-query"
	// ReachAddressChange: this host's interface addresses changed
	// (Interface the interface, Reason [ChangeGained] when it holds an
	// address its last announcement did not carry, [ChangeLost] when it
	// only lost addresses).
	ReachAddressChange = "address-change"

	// ReachState: the controller's connection state of the node changed
	// (Reason the state).
	ReachState = "state"
	// ReachCASEUnresponsive: a CASE attempt got no answer within the MRP
	// budget.
	ReachCASEUnresponsive = "case-unresponsive"
	// ReachPeerClosedSession: the peer sent CloseSession.
	ReachPeerClosedSession = "peer-closed-session"
	// ReachContact: an operational contact attempt on Peer.
	ReachContact = "contact-attempt"
	// ReachProbe: a run of the controller's address monitor (Reason
	// [ProbeAddressChange], [ProbeUnacknowledged] or "session-suspect", Peer
	// the address that answered, OK whether one did).
	ReachProbe = "probe"
	// ReachRecordAppeared and ReachRecordDisappeared: the node's
	// operational record entered or left the DNS-SD cache.
	ReachRecordAppeared    = "record-appeared"
	ReachRecordDisappeared = "record-disappeared"
	// ReachPeerEvent: a BasicInformation event of the node (Reason
	// "startup", "shutdown", "leave"; OK whether it came on a live
	// subscription rather than in priming data).
	ReachPeerEvent = "peer-event"
	// ReachCheckIn and ReachCheckInMissed: an ICD Check-In, and one
	// expected that did not come.
	ReachCheckIn       = "icd-check-in"
	ReachCheckInMissed = "icd-check-in-missed"
	// ReachSubscriptionState: the controller's subscription became active
	// (OK) or inactive.
	ReachSubscriptionState = "subscription-state"
)

// The session close reasons of [ReachSessionClosed].
const (
	CloseByPeer           = "peer-closed"
	CloseEvictedPerPeer   = "evicted-per-peer"
	CloseEvictedTableFull = "evicted-table-full"
	CloseIdle             = "idle"
	CloseFabricRemoved    = "fabric-removed"
	CloseNOCUpdated       = "noc-updated"
	CloseShutdown         = "shutdown"
)
