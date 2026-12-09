// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
)

// The persistence port. Each interface below is one area of the node's
// nonvolatile state, named after the Matter concept it holds, with exactly
// the methods the module's consumers call; [Port] is their sum. A consumer
// names the area it uses, never the whole port (ADR 0026 principle 7,
// "Persistence is one seam"); the
// node, which wires every consumer, holds a [Port].
//
// Two implementations ship: [Store] on SQLite and store/memstore in
// memory. A host's own backend implements the interfaces and proves it with
// the contract tests in store/storetest. What every implementation
// guarantees:
//
//   - Every method is atomic: a multi-row write (ReplaceACL,
//     ReplaceDefaultOTAProviders, SaveDoorLockAuth, RemoveGroupKeySet, …)
//     is applied whole or not at all, and a concurrent reader sees the state
//     before it or after it.
//   - Removing a fabric removes everything that fabric owns: its identity,
//     group key sets and key map, group table, groupcast groups, ACL,
//     resumption records, default OTA providers and ICD registrations —
//     the SQLite [Store] deletes each itself, so a handle without foreign
//     keys removes them too. Server subscriptions,
//     thermostat presets, door-lock records, owed fabric events, settings
//     and counters are not fabric-owned rows and stay (the bridge deletes a
//     fabric's subscriptions itself).
//   - A row that names a fabric the store does not hold is refused.
//   - A fabric row carries its commit state ([FabricPending]) and, while an
//     UpdateNOC is pending, the values it replaced: UpdateFabricCredentials,
//     CommitFabric and RollbackFabric each move it in one atomic write, so
//     the state survives a restart with the row and leaves with it.
//   - The fabric index is allocated from a counter that only moves forward
//     and wraps after 254, skipping occupied indexes (matter.js
//     FabricManager #nextFabricIndex).
//   - Returned slices are the caller's: mutating one never changes the store.
//   - A backend that closes — the SQLite [Store], whose handle the host
//     closes — returns a non-nil error from every method after that and
//     changes nothing (store_closed_db_test.go holds the SQLite store to it;
//     the port has no Close and storetest no closed case, and memstore
//     does not close). The node and the controller call no method after
//     their Stop or Close returned.
//
// matter.js has the same split one level down: a StorageService
// (packages/general/src/storage/StorageService.ts:37) resolves a driver —
// file, SQLite, memory (MemoryStorageDriver.ts:13) — behind the abstract
// StorageDriver get/set/values (StorageDriver.ts:26-42), and the server
// node receives it through its environment (packages/node/src/node/server/
// ServerEnvironment.ts:158, :171-174). Each fabric's state lives in a
// context of its own (createContext("fabric-<index>"), FabricManager.ts:251)
// whose clearAll runs when the fabric is deleted (FabricManager.ts:262-271);
// the cascade above is that clearAll. Go types the port by area instead of by key-value
// context, so a backend stores records, not opaque values.

// Fabrics is the fabric table (Matter §11.18.5, FabricDescriptorStruct).
// Each row carries its own commit state ([FabricPending]): an AddNOC or
// UpdateNOC writes its fabric at once and marks the row, CommissioningComplete
// commits it, a fail-safe expiry or a start-up rolls it back — so the state
// can never disagree with the row it describes, and it leaves with the row.
// A rollback owes the fabric's observers a hook — removed or updated — and
// the table keeps that debt beside the rows ([OwedFabricEvent]) until the
// caller acknowledges it, so a crash between the rollback and the hook
// does not lose it. RemoveFabric does not remove owed events; a backend
// must not cascade them.
type Fabrics interface {
	// AddFabric inserts rec and returns its index: the record's, or one
	// allocated from the persisted next-fabric-index counter when the
	// record carries none. The row takes rec.Pending as given —
	// [FabricCommitted], or [FabricPendingAdd] for an AddNOC that
	// CommissioningComplete has not committed; [FabricPendingUpdate] or an
	// unknown state is refused and nothing is inserted.
	AddFabric(ctx context.Context, rec FabricRecord) (datatype.FabricIndex, error)
	// GetFabric returns [ErrFabricNotFound] for an index the table does
	// not hold.
	GetFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (FabricRecord, error)
	// ListFabrics returns every fabric by index ascending.
	ListFabrics(ctx context.Context) ([]FabricRecord, error)
	UpdateFabricLabel(ctx context.Context, fabricIndex datatype.FabricIndex, label string) error
	UpdateFabricVendorID(ctx context.Context, fabricIndex datatype.FabricIndex, vendorID datatype.VendorID) error
	UpdateFabricNodeID(ctx context.Context, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) error
	// UpdateFabricVIDVerification replaces the fabric's VID verification
	// statement and VVSC (nil or empty: none), both in one write. The data
	// is part of the row: it leaves with the row, and on a
	// [FabricPendingUpdate] row it changes the live values only, so a
	// rollback restores the ones the UpdateNOC found. It does not change
	// the row's [FabricPending] state. Returns [ErrFabricNotFound] for an
	// index the table does not hold.
	UpdateFabricVIDVerification(ctx context.Context, fabricIndex datatype.FabricIndex, statement, vvsc []byte) error
	// UpdateFabricVendorVerification writes what one
	// SetVIDVerificationStatement changes ([FabricVendorUpdate]): the
	// vendor id, the VID verification data, or both, in one atomic write —
	// both land or neither does. Each part keeps the semantics of its own
	// method (UpdateFabricVendorID, UpdateFabricVIDVerification): on a
	// [FabricPendingUpdate] row it changes the live values only, so a
	// rollback restores the ones the UpdateNOC found, and it does not
	// change the row's [FabricPending] state. An update that names neither
	// part changes nothing. Returns [ErrFabricNotFound] for an index the
	// table does not hold.
	UpdateFabricVendorVerification(ctx context.Context, fabricIndex datatype.FabricIndex, u FabricVendorUpdate) error
	// RemoveFabric removes the fabric and every row it owns; see the
	// cascade above. A pending row is removed like any other.
	RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	// UpdateFabricCredentials writes what an UpdateNOC changes ([FabricCredentials]):
	// the identity's NOC, ICAC and private key and the row's node id, in
	// one atomic write. It writes nothing else: the IPK, the vendor id and
	// the VID verification data stay as the row holds them when the write
	// lands. On a [FabricCommitted] row it first keeps the
	// current value of every field the update's fail-safe can change — the
	// identity and node id it writes, and the vendor id and VID
	// verification data — as the prior value and marks the row
	// [FabricPendingUpdate]; on a
	// FabricPendingUpdate row it keeps the prior values it already holds,
	// so a second UpdateNOC in the same fail-safe rolls back to the state
	// before the first; on a [FabricPendingAdd] row it only writes, since
	// that row's rollback deletes it. While the row is FabricPendingUpdate,
	// UpdateFabricVendorID, UpdateFabricNodeID and
	// UpdateFabricVIDVerification change the live values only: what they
	// write belongs to the pending update and is dropped by its rollback.
	// A crash at any point leaves the row as it was before the call or as
	// it is after it. Returns [ErrFabricNotFound] for an index the table
	// does not hold, [ErrIdentityNotFound] for a fabric without an identity,
	// and an error for an empty NOC; each changes nothing. An empty private
	// key is the key of a host's operational keystore, which keeps it.
	UpdateFabricCredentials(ctx context.Context, fabricIndex datatype.FabricIndex, c FabricCredentials) error
	// CommitFabric commits a pending row in one atomic write: the row
	// becomes [FabricCommitted] and every prior value is erased, so no later
	// rollback can reach them. A committed row is left as it is (nil).
	// Returns [ErrFabricNotFound] for an index the table does not hold.
	CommitFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	// RollbackFabric undoes a pending row in one atomic write and returns
	// the state it found: [FabricPendingAdd] — the row is deleted with
	// every row it owns, as RemoveFabric deletes it; [FabricPendingUpdate] —
	// every prior value moves back (identity and row), the prior values are
	// erased, the row is committed and the fabric's resumption records go
	// (they were made under the identity the rollback drops);
	// [FabricCommitted] — nothing changes. A rollback that undid a row
	// also records, in the same write, the hook it owes as an
	// [OwedFabricEvent] carrying the row as it stood before the rollback.
	// A crash at any point leaves the pending row or its rollback whole,
	// its owed event included. Returns [ErrFabricNotFound] (and
	// FabricCommitted) for an index the table does not hold.
	RollbackFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (FabricPending, error)
	// OwedFabricEvents returns every event a RollbackFabric recorded and
	// no AckOwedFabricEvent removed, by ID ascending (the order they were
	// recorded in).
	OwedFabricEvents(ctx context.Context) ([]OwedFabricEvent, error)
	// AckOwedFabricEvent removes the owed event id: its hook ran. An id
	// the table does not hold (acknowledged already) is no error.
	AckOwedFabricEvent(ctx context.Context, id uint64) error
}

// Identity is the node's operational identity on each fabric: NOC, ICAC,
// operational key and IPK.
type Identity interface {
	UpsertIdentity(ctx context.Context, rec IdentityRecord) error
	// GetIdentity returns [ErrIdentityNotFound] for a fabric without one.
	GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (IdentityRecord, error)
}

// ACL is the AccessControl cluster's per-fabric entry list (Matter §9.10).
type ACL interface {
	// ListACL returns the fabric's entries in list order.
	ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]ACLEntry, error)
	// ReplaceACL swaps the fabric's entries for entries, renumbering
	// Position 0..n-1 in input order.
	ReplaceACL(ctx context.Context, fabricIndex datatype.FabricIndex, entries []ACLEntry) error
}

// GroupKeys is GroupKeyManagement's key sets and key map (Matter §11.2).
type GroupKeys interface {
	UpsertGroupKeySet(ctx context.Context, rec GroupKeySet) error
	// GetGroupKeySet returns [ErrGroupKeySetNotFound] for a missing set.
	GetGroupKeySet(ctx context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) (GroupKeySet, error)
	// ListGroupKeySets returns the fabric's sets by GroupKeySetID ascending.
	// A stored set whose epoch key has a refused length is left out — key
	// set 0 included — and nothing is logged; GetGroupKeySet of its id
	// returns the error, and an upsert of the id replaces it.
	ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]GroupKeySet, error)
	// RemoveGroupKeySet removes the set and the key-map entries naming it.
	RemoveGroupKeySet(ctx context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) error
	// RemoveGroupKeysByFabric removes every set and key-map entry of the
	// fabric.
	RemoveGroupKeysByFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	SetGroupKeyMapping(ctx context.Context, m GroupKeyMapping) error
	RemoveGroupKeyMapping(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error
	// ReplaceGroupKeyMappings swaps the fabric's key map for mappings in
	// one atomic write, as ReplaceACL swaps an ACL: the rows are written
	// in input order and read back in it; each mapping's
	// FabricIndex is ignored (the rows are fabricIndex's). A GroupID twice
	// in mappings is refused, and so is a non-empty map for a fabric the
	// store does not hold; a refusal changes nothing.
	ReplaceGroupKeyMappings(ctx context.Context, fabricIndex datatype.FabricIndex, mappings []GroupKeyMapping) error
	// ListGroupKeyMappings returns the fabric's key map in the order it
	// was written: ReplaceGroupKeyMappings' input order, a GroupID
	// SetGroupKeyMapping adds after the rest, a GroupID it rewrites in its
	// place.
	ListGroupKeyMappings(ctx context.Context, fabricIndex datatype.FabricIndex) ([]GroupKeyMapping, error)
}

// Groups is the group table (GroupKeyManagement.GroupTable, the Groups
// cluster's membership) and the Groupcast cluster's groups. groups.Store is
// this area plus the fabric and key-set reads the group manager needs.
type Groups interface {
	// UpsertGroupTableEntry refuses an entry without endpoints.
	UpsertGroupTableEntry(ctx context.Context, e GroupTableEntry) error
	RemoveGroupTableEntry(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error
	// ListGroupTable returns the fabric's entries by GroupID ascending.
	ListGroupTable(ctx context.Context, fabricIndex datatype.FabricIndex) ([]GroupTableEntry, error)
	UpsertGroupcastGroup(ctx context.Context, g GroupcastGroup) error
	RemoveGroupcastGroup(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error
	// ListGroupcastGroups returns the fabric's groups by GroupID ascending.
	ListGroupcastGroups(ctx context.Context, fabricIndex datatype.FabricIndex) ([]GroupcastGroup, error)
}

// Resumption is the CASE session-resumption records, one per (fabric,
// peer), found by resumption id or by peer.
type Resumption interface {
	// UpsertResumption refuses a ResumptionID that is not 16 bytes and a
	// SharedSecret that is not 32. It stores the record's role
	// (ResumptionRecord.Initiator; a rewrite takes the role of the write).
	// A fabric keeps at most 16 records with Initiator false (a CASE
	// responder's, and every writer's that does not set it) and 1024 with
	// Initiator true (the CASE client of client/handshake: a controller's,
	// the node's client stack's): the write of one more evicts the
	// fabric's record of the same role written least recently (a rewrite
	// counts as a write), never one of the other role and never another
	// fabric's (BD-Matter-ResumptionRecordsPerFabric).
	UpsertResumption(ctx context.Context, rec ResumptionRecord) error
	// GetResumptionByID and GetResumptionByPeer return
	// [ErrResumptionNotFound] on a miss.
	GetResumptionByID(ctx context.Context, resumptionID []byte) (ResumptionRecord, error)
	GetResumptionByPeer(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (ResumptionRecord, error)
	RemoveResumption(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) error
	RemoveResumptionsByFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
}

// ServerSubscriptions is the server subscriptions of active CASE sessions,
// kept so they can be re-established after a restart (ADR 0008). The
// payload is opaque to the store.
type ServerSubscriptions interface {
	SaveServerSubscription(ctx context.Context, subscriptionID uint32, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, payload []byte) error
	DeleteServerSubscription(ctx context.Context, subscriptionID uint32) error
	DeleteServerSubscriptionsByFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	// LoadServerSubscriptions returns every payload, the least recently
	// saved first.
	LoadServerSubscriptions(ctx context.Context) ([][]byte, error)
	ClearServerSubscriptions(ctx context.Context) error
}

// Settings is the node's string settings and its counters. The keys are
// the callers' (the Setting… and MetadataKey… constants, each cluster's
// own), and each says whether its value is a secret ([SettingKey]): an
// implementation that keeps secrets apart — sealed, as [NewSealed]'s
// Store, or in a key store of its own — tells them by the key, never by a
// list of names. A counter is a uint64 at most 1<<62.
//
// An implementation may reserve keys for itself: [Store] keeps the seal
// canary and the sealed marks of [AdoptSecretSetting]
// ("store.secret_sealed:<name>"). A write of a reserved key is refused, a
// delete that names one leaves it, and a key's mark goes only with the
// key's own delete.
type Settings interface {
	GetSetting(ctx context.Context, key SettingKey) (value string, ok bool, err error)
	SetSetting(ctx context.Context, key SettingKey, value string) error
	// SetSettings writes every key of values or none: one change that
	// spans several keys lands whole or not at all. A reader sees the
	// keys as they stood before the call or as they stand after it, never
	// some of each, and a crash at any point leaves all of the old values
	// or all of the new ones. An error means nothing was written. An
	// empty (or nil) map is a no-op that returns nil. The map is the
	// caller's; the store keeps no reference to it.
	// A nil key, and one name given as both kinds, are errors.
	SetSettings(ctx context.Context, values map[SettingKey]string) error
	// CreateSetting writes value under key only when the key holds none,
	// atomically: of several callers that create one key at once, on one
	// store or on several over one database, exactly one writes it, and
	// every one returns the value the key holds afterwards (stored) and
	// whether it was this call that wrote it (created). An error writes
	// nothing.
	CreateSetting(ctx context.Context, key SettingKey, value string) (stored string, created bool, err error)
	// DeleteSettings removes every key of keys in one atomic write, as
	// SetSettings writes them: all go or none does. A key the store does
	// not hold is no error; no key is a no-op that returns nil.
	DeleteSettings(ctx context.Context, keys ...SettingKey) error
	// DeleteSettingsWithPrefix removes every key that begins with prefix in
	// one atomic write. The prefix is a key root and must end in "." — so
	// "scenes.ab." never takes "scenes.abc.…" — and any other prefix, the
	// empty one included, is refused with nothing removed. The counters
	// are not settings and stay.
	DeleteSettingsWithPrefix(ctx context.Context, prefix string) error
	GetMetadataCounter(ctx context.Context, key string) (value uint64, ok bool, err error)
	SetMetadataCounter(ctx context.Context, key string, value uint64) error
}

// OTA is the OTA Software Update Requestor's nonvolatile state: the
// fabric-scoped DefaultOTAProviders and the requestor's own encoding of the
// rest.
type OTA interface {
	// ListDefaultOTAProviders returns every fabric's entries, by fabric
	// and then in the order they were written.
	ListDefaultOTAProviders(ctx context.Context) ([]OTAProviderLocation, error)
	ReplaceDefaultOTAProviders(ctx context.Context, fabricIndex datatype.FabricIndex, entries []OTAProviderLocation) error
	LoadOTARequestorState(ctx context.Context) (state []byte, ok bool, err error)
	SaveOTARequestorState(ctx context.Context, state []byte) error
}

// ThermostatPresets is the Thermostat server's persisted presets and active
// preset handle, per endpoint (the host's key for it).
type ThermostatPresets interface {
	LoadThermostatPresets(ctx context.Context, endpointKey string) (presets, activeHandle []byte, ok bool, err error)
	SaveThermostatPresets(ctx context.Context, endpointKey string, presets, activeHandle []byte) error
}

// DoorLocks is the DoorLock server's user database, credentials and
// schedules, per endpoint. (The lock's credential key is a setting.)
type DoorLocks interface {
	// LoadDoorLockAuth returns saved false until SaveDoorLockAuth ran for
	// the endpoint; users, credentials and schedules come back by index.
	LoadDoorLockAuth(ctx context.Context, endpointKey string) (auth DoorLockAuth, saved bool, err error)
	// SaveDoorLockAuth replaces the endpoint's records; a duplicate index
	// is refused.
	SaveDoorLockAuth(ctx context.Context, endpointKey string, auth DoorLockAuth) error
}

// ICD is the ICD Management server's nonvolatile state: the registered
// Check-In clients with their keys, per fabric, and the ICDCounter. A
// node that is no ICD never touches it.
type ICD interface {
	// ListICDRegistrations returns every fabric's registrations, by
	// fabric and then in the order they first registered.
	ListICDRegistrations(ctx context.Context) ([]ICDRegistration, error)
	// ReplaceICDRegistrations replaces one fabric's registrations; a
	// removed fabric takes its registrations along.
	ReplaceICDRegistrations(ctx context.Context, fabricIndex datatype.FabricIndex, regs []ICDRegistration) error
	// LoadICDCounter returns ok false before the first SaveICDCounter.
	LoadICDCounter(ctx context.Context) (counter uint32, ok bool, err error)
	SaveICDCounter(ctx context.Context, counter uint32) error
}

// Eraser erases the whole store: the factory reset (node.Node.FactoryReset,
// controller.Controller.Erase). Every row of every area goes; the store is
// then what a freshly applied schema holds, the next fabric index back at
// 1. Mirrors matter.js ServerNode.resetStorage
// (packages/node/src/node/ServerNode.ts:242-256), which clears the fabrics,
// the sessions, the occurrences and the credentials and erases the node's
// store: Matter requires a factory reset to remove "all security- and
// privacy-related data and key material" (Core §13.4). The SQLite [Store]
// also scrubs the file, so the erased bytes are not left in its free pages
// or its write-ahead log ([Store.Erase]).
// fabric:reachable:reason="the method set store.Port embeds; node and controller call Erase through Port, so no call edge names the interface itself"
type Eraser interface {
	Erase(ctx context.Context) error
}

// Port is the whole persistence port: every area. [Store] and
// store/memstore implement it; the Credentials of node.StorePath,
// node.StoreDB and node.StorePorts take one.
type Port interface {
	Eraser
	Fabrics
	Identity
	ACL
	GroupKeys
	Groups
	Resumption
	ServerSubscriptions
	Settings
	OTA
	ThermostatPresets
	DoorLocks
	ICD
}

var _ Port = (*Store)(nil)
