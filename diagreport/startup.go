// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// Startup is the body of a [KindStartup] report: one start of a node or a
// controller, or a self-test the host asked for. Its steps are the
// report's [Report].Steps (store, attestation, network, fabrics, …), each
// with its outcome and duration; the body holds what the steps found
// beyond an error — the degradations the references only log: no IPv6, a
// refused multicast join, an mDNS publication that failed, a fabric that
// did not load, the test attestation chain, the clock. A start that fails
// leaves the report on the error ([ReportOf]); one that starts — degraded
// or not — is kept like every report.
type Startup struct {
	// Trigger is [TriggerStart] or [TriggerSelfTest].
	Trigger string `json:"trigger" public:"keep"`
	// Store is the database the role opened, nil before it was reached.
	Store *StartStore `json:"store,omitempty"`
	// Listen is the operational socket, nil before it was bound.
	Listen *StartListen `json:"listen,omitempty"`
	// MDNS is the own DNS-SD responder's start, nil for a host's
	// advertiser or none.
	MDNS *StartMDNS `json:"mdns,omitempty"`
	// Fabrics is the device side's load of its stored fabrics.
	Fabrics *StartFabrics `json:"fabrics,omitempty"`
	// Attestation is the device side's attestation material:
	// [AttestationConfigured], [AttestationTestChain],
	// [AttestationFromProvider] or [AttestationInvalid]; "" on the
	// controller.
	Attestation string `json:"attestation,omitempty" public:"keep"`
	// Clock is the clock check against the floor.
	Clock *StartClock `json:"clock,omitempty"`
}

// The triggers of a startup report.
const (
	// TriggerStart: the role's start ([Report].Steps from New to the end
	// of Start).
	TriggerStart = "start"
	// TriggerSelfTest: the host asked for a self-test of a running role.
	TriggerSelfTest = "self-test"
)

// The attestation material a node started with.
const (
	// AttestationConfigured: the chain and the Certification Declaration
	// are the host's, loaded from files or given in memory.
	AttestationConfigured = "configured"
	// AttestationTestChain: the host gave no chain or no Certification
	// Declaration; the node attests with the CSA test material in its
	// place.
	AttestationTestChain = "test-chain"
	// AttestationFromProvider: a provider of the host's supplies the
	// material when a commissioner first asks, so the report cannot say
	// what it is. A provider that leaves the chain or the Certification
	// Declaration to the CSA test material is logged then.
	AttestationFromProvider = "provider"
	// AttestationInvalid: the configured files did not load, and
	// commissioning is blocked.
	AttestationInvalid = "invalid"
)

// StartStore is the database a start opened.
type StartStore struct {
	// Path is the file the role opened itself (a node's StorePath, the
	// controller's OpenDB is the host's and not known); "" for a handle
	// the host supplied. The public variant replaces it with a token that
	// keeps whether it is absolute and its extension.
	Path string `json:"path,omitempty" public:"path"`
	// SchemaVersion is the schema version this release writes
	// (store.SchemaVersion).
	SchemaVersion int `json:"schema_version,omitempty" public:"keep"`
	// New reports that the start found no identity of an earlier one and
	// made a new one: a node's database held no store, a controller's no
	// fabric. So is a first start; on an installation that ran before it
	// means that the database was lost, emptied or is at another path. The
	// start says it, not a later self-test.
	New bool `json:"new,omitempty"`
	// LockedBy is the process id of the instance lock's holder when the
	// open was refused for it; the public variant drops it.
	LockedBy int `json:"locked_by,omitempty" public:"pid"`
}

// StartListen is the operational UDP socket.
type StartListen struct {
	// Configured is the listen address the host configured, "" for the
	// default.
	Configured string `json:"configured,omitempty" public:"listen"`
	// Bound is the address the socket was bound to.
	Bound string `json:"bound,omitempty" public:"listen"`
	// Network is "udp" (an IPv6 socket that takes IPv4 when the host
	// allows dual stack) or "udp4".
	Network string `json:"network,omitempty" public:"keep"`
	// V6Only is the host's default for an IPv6 socket
	// (net.ipv6.bindv6only on Linux), nil where it is not read: true means
	// IPv4 does not reach the one socket.
	V6Only *bool `json:"v6only,omitempty"`
}

// StartMDNS is the own DNS-SD responder's start.
type StartMDNS struct {
	// IPv4 and IPv6 report the families whose port-5353 socket opened.
	IPv4 bool `json:"ipv4"`
	IPv6 bool `json:"ipv6"`
	// BindError is why neither family's socket opened.
	BindError string `json:"bind_error,omitempty" public:"text"`
	// NoInterface reports that no multicast interface was up at start.
	NoInterface bool `json:"no_interface,omitempty"`
	// Joins are the per-interface group joins, read from the responder's
	// log records: only a responder the node built itself logs through
	// the node's logger, so a host-supplied advertiser's joins — an
	// mdns.Responder the host built included — are not captured, and the
	// joins probe then says it did not run.
	Joins []StartJoin `json:"joins,omitempty"`
	// PublishError is why the start's publication failed, "" when it
	// went out.
	PublishError string `json:"publish_error,omitempty" public:"text"`
	// Sends are the announcements while the start is recorded, the last
	// per interface, with their reach ("all", "some", "failed", "none"),
	// from an mdns.Responder's observer.
	Sends []StartSend `json:"sends,omitempty"`
}

// StartJoin is one interface's multicast group join.
type StartJoin struct {
	Interface string `json:"interface" public:"iface"`
	// Family is "ipv4" or "ipv6".
	Family string `json:"family" public:"keep"`
	// Group is the multicast group, "" for the mDNS groups.
	Group string `json:"group,omitempty" public:"group"`
	OK    bool   `json:"ok"`
	// Error is the refusal, with its errno.
	Error string `json:"error,omitempty" public:"text"`
}

// StartSend is one announcement's reach on an interface.
type StartSend struct {
	Interface string    `json:"interface" public:"iface"`
	Reach     SendReach `json:"reach" public:"keep"`
}

// StartFabrics is the device side's load of the stored fabrics.
type StartFabrics struct {
	Stored int `json:"stored" public:"keep"`
	Loaded int `json:"loaded" public:"keep"`
	// ListError is why the stored fabrics could not be listed.
	ListError string `json:"list_error,omitempty" public:"text"`
	// Failed are the fabrics whose CASE identity did not load.
	Failed []StartFabricFailure `json:"failed,omitempty"`
}

// StartFabricFailure is one fabric that did not load.
type StartFabricFailure struct {
	Index uint8  `json:"index" public:"keep"`
	Error string `json:"error" public:"text"`
}

// StartClock is the clock check: the host's time against a floor no
// correct clock is behind.
type StartClock struct {
	Now time.Time `json:"now"`
	// Floor is the latest of the release floor, the build time and the
	// persisted last-known-good time.
	Floor time.Time `json:"floor"`
	// Source names the floor's origin: [FloorRelease], [FloorBuild] or
	// [FloorLastKnownGood].
	Source string `json:"source" public:"keep"`
}

// The origins of a clock floor.
const (
	// FloorRelease: a date before which this release did not exist.
	FloorRelease = "release"
	// FloorBuild: the build's version-control commit time.
	FloorBuild = "build"
	// FloorLastKnownGood: the persisted last-known-good time.
	FloorLastKnownGood = "last-known-good"
)

// The step names of a startup report.
const (
	StepStore       = "Store"
	StepAttestation = "Attestation"
	StepNetwork     = "Network"
	StepFabrics     = "Fabrics"
	StepWiring      = "Wiring"
	StepServices    = "Services"
)

// The error classes of a start's failed step ([StepError].Kinds).
const (
	KindStoreLocked          ErrorKind = "store-locked"
	KindStoreBusy            ErrorKind = "store-busy"
	KindStoreSchemaNewer     ErrorKind = "store-schema-newer"
	KindStoreCorrupt         ErrorKind = "store-corrupt"
	KindStoreForeignKeysOff  ErrorKind = "store-foreign-keys-off"
	KindStoreNoSealer        ErrorKind = "store-no-sealer"
	KindStoreUnseal          ErrorKind = "store-unseal"
	KindStoreOpen            ErrorKind = "store-open"
	KindStoreMigration       ErrorKind = "store-migration"
	KindStoreMissing         ErrorKind = "store-missing"
	KindAddressInUse         ErrorKind = "address-in-use"
	KindAddressUnavailable   ErrorKind = "address-unavailable"
	KindPermissionDenied     ErrorKind = "permission-denied"
	KindPortMissing          ErrorKind = "port-missing"
	KindAttestationFiles     ErrorKind = "attestation-files"
	KindAttestationProduct   ErrorKind = "attestation-product"
	KindNoMulticastInterface ErrorKind = "no-multicast-interface"
)

// The probes of a startup report beside the reachability ones.
const (
	// ProbeNameConflict queries the node's own host and instance names
	// and compares the answers with its own records.
	ProbeNameConflict = "mdns-name-conflict"
	// ProbeInterfaces judges the advertiser's interface allow-list.
	ProbeInterfaces = "interfaces"
	// ProbeContainer looks for container-internal addresses in the
	// advertisement.
	ProbeContainer = "container-network"
	// ProbeAttestation states the node's attestation material.
	ProbeAttestation = "attestation"
	// ProbePublication states whether the DNS-SD advertiser took the
	// controller's records.
	ProbePublication = "dns-sd-publication"
	// ProbeJoins states the per-interface multicast joins.
	ProbeJoins = "multicast-joins"
	// ProbeStoreLock states whether the database file is instance-locked.
	ProbeStoreLock = "store-lock"
)
