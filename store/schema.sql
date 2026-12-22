-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- The DDL for the matter_* tables this package reads and writes. It is
-- embedded into the package and reachable as store.Schema(), so a host does
-- not transcribe it: a copy is exactly what drifts unnoticed, and the
-- queries in this package are written against THIS text.
--
-- The package still takes an already-migrated *sql.DB and never opens a
-- database. A host with its own migration tool feeds this text through it;
-- a host without one calls store.Apply. Every statement is idempotent
-- (IF NOT EXISTS / INSERT OR IGNORE) so applying it on every boot is safe.
--
-- Endpoint identity (matter_endpoints) is deliberately absent: its key is
-- the host's own source identity, so it lives behind endpoint.Store and its
-- SQLite implementation ships its own schema in endpoint/sqlitestore.
--
-- sealed (v10) is the seal mark of a row in every table that holds a
-- secret: 1 when a store.Sealer sealed the row's secret columns
-- (store.NewSealed), 0 when they are stored as they are. The mark is the
-- row's because a clear key is random bytes that no value prefix could
-- tell from a sealed one. In matter_settings it marks the secret settings
-- only.

-- matter_fabrics records the operational fabrics the bridge participates
-- in. Mirrors the Fabric Descriptor from Matter Core Spec §11.18.5.
-- fabric_index is the stack-assigned 1..254 identifier used as foreign
-- key by every per-fabric child table.
--
-- root_cert holds the full Matter Certificate TLV envelope the
-- commissioner sent via AddTrustedRootCertificate. TrustedRootCertificates
-- serves list<octet_string<400>> of exactly those bytes; serving the bare
-- 65-byte EC-P256 public key instead makes a controller discard the whole
-- Subscribe-Initial ReportData stream. root_public_key is kept alongside it
-- as a cache: it is extractable from root_cert but is read on every Sigma1
-- lookup and on the CompressedFabricID HKDF (Matter §4.3.2.2).
--
-- pending is the row's commit state (v8, store.FabricPending): 0 committed,
-- 1 installed by an AddNOC that CommissioningComplete has not committed,
-- 2 credentials replaced by an UpdateNOC not yet committed. vid_statement
-- and vvsc are the fabric's VID verification data (NULL = none). The prior_*
-- columns hold, while pending is 2, the values the UpdateNOC replaced;
-- they are NULL otherwise. The columns follow root_cert in the order v8's
-- ALTER TABLE statements add them, so a database built by Migrations and
-- one built here hold the same table text (SchemaFingerprint).
CREATE TABLE IF NOT EXISTS matter_fabrics (
    fabric_index    INTEGER PRIMARY KEY CHECK(fabric_index BETWEEN 1 AND 254),
    fabric_id       BLOB    NOT NULL,
    node_id         BLOB    NOT NULL,
    root_public_key BLOB    NOT NULL,
    vendor_id       INTEGER NOT NULL CHECK(vendor_id BETWEEN 0 AND 65535),
    label           TEXT    NOT NULL DEFAULT '',
    compressed_id   BLOB    NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    root_cert       BLOB,
    pending INTEGER NOT NULL DEFAULT 0 CHECK(pending BETWEEN 0 AND 2),
    vid_statement BLOB,
    vvsc BLOB,
    prior_node_id BLOB,
    prior_vendor_id INTEGER CHECK(prior_vendor_id BETWEEN 0 AND 65535),
    prior_vid_statement BLOB,
    prior_vvsc BLOB
);

-- (fabric_id, root_public_key) is unique per Matter §11.18.4.5: the same
-- root MAY NOT add the same fabric twice.
CREATE UNIQUE INDEX IF NOT EXISTS matter_fabrics_id_root
    ON matter_fabrics(fabric_id, root_public_key);

-- matter_node_identities holds the per-fabric node operational
-- credentials: the NOC + optional ICAC + the private key matching the
-- NOC's public key + the Identity Protection Key. One identity per
-- fabric (the bridge has exactly one node per fabric).
--
-- ipk is the RAW AddNOC.IPKValue as the commissioner sent it. The CASE
-- handshake keys on the derived operational IPK instead — see
-- sigma.DeriveOperationalIPK — so a reader must not feed this column
-- straight into sigma.Identity.
--
-- prior_noc, prior_icac and prior_private_key (v8) hold, while the
-- fabric's row is pending 2, the credentials an uncommitted UpdateNOC
-- replaced; NULL otherwise. prior_private_key is stored as private_key is
-- (store.IdentityRecord.PrivateKey): as it is, or sealed under the row's
-- seal mark.
CREATE TABLE IF NOT EXISTS matter_node_identities (
    fabric_index    INTEGER PRIMARY KEY,
    noc             BLOB    NOT NULL,
    icac            BLOB,
    private_key     BLOB    NOT NULL,
    ipk             BLOB    NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    prior_noc BLOB,
    prior_icac BLOB,
    prior_private_key BLOB,
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_group_keys persists the EpochKey triples per
-- (fabric, group_key_set_id) per Matter §11.2.5.4. epoch_key_1 and
-- epoch_key_2 are optional (nullable) — the active key may rotate
-- without filling all three slots.
CREATE TABLE IF NOT EXISTS matter_group_keys (
    fabric_index        INTEGER NOT NULL,
    group_key_set_id    INTEGER NOT NULL CHECK(group_key_set_id BETWEEN 0 AND 65535),
    security_policy     INTEGER NOT NULL CHECK(security_policy BETWEEN 0 AND 1),
    epoch_key_0         BLOB    NOT NULL,
    epoch_start_0       INTEGER NOT NULL,
    epoch_key_1         BLOB,
    epoch_start_1       INTEGER,
    epoch_key_2         BLOB,
    epoch_start_2       INTEGER,
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    PRIMARY KEY(fabric_index, group_key_set_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_group_key_map binds GroupID -> GroupKeySetID per fabric
-- (Matter §11.2.6.1 GroupKeyMap attribute).
--
-- group_key_set_id deliberately carries no foreign key to
-- matter_group_keys: a GroupKeyMap entry may name a key set that is not
-- written yet. matter.js accepts such a write and leaves the existence
-- check commented out because certification tests write the map first
-- (GroupKeyManagementServer.ts #validateGroupKeyMap); an entry whose key
-- set is missing authenticates nothing. KeySetRemove drops the entries
-- that name the removed set explicitly (store.RemoveGroupKeySet). A
-- database created with the earlier foreign key is rebuilt by
-- store.Upgrade, which store.Apply runs.
--
-- position keeps the order the map was written in (migration v11):
-- ListGroupKeyMappings reads by position, then group_id.
CREATE TABLE IF NOT EXISTS matter_group_key_map (
    fabric_index        INTEGER NOT NULL,
    group_id            INTEGER NOT NULL CHECK(group_id BETWEEN 0 AND 65535),
    group_key_set_id    INTEGER NOT NULL,
    position            INTEGER NOT NULL DEFAULT 0 CHECK(position >= 0),
    PRIMARY KEY(fabric_index, group_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_group_table persists the group membership of this node's
-- endpoints per fabric — the GroupKeyManagement GroupTable attribute
-- (Matter §11.2.6.2, GroupInfoMapStruct) that the Groups cluster's
-- AddGroup / RemoveGroup maintain. endpoints_json is the ordered endpoint
-- list as a JSON array. group_name_absent (migration v13) is 1 for an
-- entry without a GroupName (one Groupcast JoinGroup created), where
-- group_name is ''. Mirrors matter.js GroupKeyManagementServer state
-- `groupTable`, which is persisted (packages/node/src/behaviors/
-- group-key-management/GroupKeyManagementServer.ts addEndpointForGroup /
-- removeEndpoint).
CREATE TABLE IF NOT EXISTS matter_group_table (
    fabric_index        INTEGER NOT NULL,
    group_id            INTEGER NOT NULL CHECK(group_id BETWEEN 1 AND 65535),
    group_name          TEXT    NOT NULL DEFAULT '',
    endpoints_json      TEXT    NOT NULL,
    group_name_absent   INTEGER NOT NULL DEFAULT 0 CHECK(group_name_absent IN (0, 1)),
    PRIMARY KEY(fabric_index, group_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_groupcast_groups persists the Groupcast cluster's per-group
-- properties: the multicast address policy (MulticastAddrPolicyEnum:
-- 0 IanaAddr, 1 PerGroup) and whether the group carries an auxiliary
-- access control entry. A row is what makes a group a Groupcast member
-- beyond the group table. Mirrors matter.js GroupcastServer state
-- `groupProperties` (GroupPropertiesStruct: GroupId, McastAddrPolicy,
-- HasAuxiliaryAcl, FabricIndex; quality N), which together with
-- GroupKeyManagement's groupTable and groupKeyMap is the source the
-- Membership attribute is derived from
-- (packages/node/src/behaviors/groupcast/GroupcastServer.ts).
CREATE TABLE IF NOT EXISTS matter_groupcast_groups (
    fabric_index        INTEGER NOT NULL,
    group_id            INTEGER NOT NULL CHECK(group_id BETWEEN 1 AND 65535),
    mcast_addr_policy   INTEGER NOT NULL CHECK(mcast_addr_policy BETWEEN 0 AND 255),
    has_auxiliary_acl   INTEGER NOT NULL DEFAULT 0 CHECK(has_auxiliary_acl IN (0, 1)),
    PRIMARY KEY(fabric_index, group_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_acl_entries persists the per-fabric AccessControl list
-- (Matter §9.10.6.3). Subjects + Targets are JSON-encoded inline because
-- they are short list-of-records and the access path is always
-- "load whole ACL for fabric" — relational normalisation buys nothing
-- here. position orders entries; the Matter spec evaluates ACEs in
-- list order.
CREATE TABLE IF NOT EXISTS matter_acl_entries (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    fabric_index    INTEGER NOT NULL,
    privilege       INTEGER NOT NULL CHECK(privilege BETWEEN 1 AND 5),
    auth_mode       INTEGER NOT NULL CHECK(auth_mode BETWEEN 1 AND 3),
    subjects_json   TEXT    NOT NULL,
    targets_json    TEXT,
    position        INTEGER NOT NULL,
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS matter_acl_position
    ON matter_acl_entries(fabric_index, position);

-- matter_resumption persists CASE-resumption identifiers per Matter
-- Core Spec §4.13.2.4. ResumptionID is the 16-byte token the bridge
-- emits in Sigma2 so a returning peer can re-establish a session via
-- Sigma1 with the resumption-id field populated, skipping the full
-- handshake.
--
-- The session_* and following columns (migration v9) are the peer's
-- session parameters a CASE client resumes with
-- (store.ResumptionRecord.SessionParameters); 0 is absent, and a record
-- the responder wrote carries none. One record per peer serves both roles;
-- initiator (migration v12) is the role that wrote it last, 1 for the
-- CASE client of client/handshake, 0 for a responder and every writer that
-- does not set it; each role has a per-fabric cap of its own by write_seq
-- (v11) — 16 rows of initiator 0, 1024 of initiator 1 — and a write evicts
-- only rows of its own role.
--
-- case_authenticated_tags carries the CATs from the initiator's NOC
-- subject as JSON (e.g. [1099511627777]); NULL and '[]' both mean
-- "no CATs". They must survive across restarts so a resumed session
-- re-applies the same fabric-scoped privilege.
CREATE TABLE IF NOT EXISTS matter_resumption (
    fabric_index    INTEGER NOT NULL,
    peer_node_id    BLOB    NOT NULL,
    resumption_id   BLOB    NOT NULL,
    shared_secret   BLOB    NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at    TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    case_authenticated_tags BLOB NOT NULL DEFAULT '[]',
    session_idle_interval INTEGER NOT NULL DEFAULT 0 CHECK(session_idle_interval BETWEEN 0 AND 4294967295),
    session_active_interval INTEGER NOT NULL DEFAULT 0 CHECK(session_active_interval BETWEEN 0 AND 4294967295),
    session_active_threshold INTEGER NOT NULL DEFAULT 0 CHECK(session_active_threshold BETWEEN 0 AND 65535),
    data_model_revision INTEGER NOT NULL DEFAULT 0 CHECK(data_model_revision BETWEEN 0 AND 65535),
    interaction_model_revision INTEGER NOT NULL DEFAULT 0 CHECK(interaction_model_revision BETWEEN 0 AND 65535),
    specification_version INTEGER NOT NULL DEFAULT 0 CHECK(specification_version BETWEEN 0 AND 4294967295),
    max_paths_per_invoke INTEGER NOT NULL DEFAULT 0 CHECK(max_paths_per_invoke BETWEEN 0 AND 65535),
    supported_transports INTEGER NOT NULL DEFAULT 0 CHECK(supported_transports BETWEEN 0 AND 65535),
    max_tcp_message_size INTEGER NOT NULL DEFAULT 0 CHECK(max_tcp_message_size BETWEEN 0 AND 4294967295),
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    write_seq INTEGER NOT NULL DEFAULT 0 CHECK(write_seq >= 0),
    initiator INTEGER NOT NULL DEFAULT 0 CHECK(initiator IN (0, 1)),
    PRIMARY KEY(fabric_index, peer_node_id),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- Resumption ID is globally unique (Matter §4.14.2.3: 16-byte random
-- with negligible collision probability). Index lets the responder
-- look up by ID alone when the initiator's NodeID is unknown until
-- decode.
CREATE UNIQUE INDEX IF NOT EXISTS matter_resumption_id ON matter_resumption(resumption_id);

-- matter_diagnostics persists the GeneralDiagnostics counters that need
-- to survive restarts: RebootCount plus accumulated
-- TotalOperationalHours from prior process lifetimes.
--
-- Single-row table (id=1 invariant): there is exactly one bridge per
-- process, the counters are global, no fabric- or endpoint-scoping is
-- needed.
CREATE TABLE IF NOT EXISTS matter_diagnostics (
    id                       INTEGER PRIMARY KEY CHECK (id = 1),
    reboot_count             INTEGER NOT NULL DEFAULT 0,
    base_operational_hours   INTEGER NOT NULL DEFAULT 0,
    updated_at               INTEGER NOT NULL
);

-- Seed the singleton row so subsequent UPSERTs hit an existing record.
INSERT OR IGNORE INTO matter_diagnostics (id, reboot_count, base_operational_hours, updated_at)
    VALUES (1, 0, 0, CAST(strftime('%s','now') AS INTEGER));

-- matter_metadata is a key-value store for per-process Matter counters.
--
-- next_fabric_index makes AddFabric allocate monotonically rather than
-- re-using a freshly-removed slot.
CREATE TABLE IF NOT EXISTS matter_metadata (
    key   TEXT    PRIMARY KEY,
    value INTEGER NOT NULL
);

INSERT OR IGNORE INTO matter_metadata (key, value) VALUES ('next_fabric_index', 1);

-- matter_settings is a key-value store for per-process Matter strings
-- that must survive restarts (writable cluster attributes such as
-- BasicInformation.NodeLabel / Location per Matter §11.1.5 "N"
-- quality). Kept separate from matter_metadata, whose value column is
-- INTEGER for counters.
CREATE TABLE IF NOT EXISTS matter_settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1))
);

-- matter_persistent_subscriptions is the first attempt at subscription
-- persistence. Its Go API (PersistentSubscription*) was deprecated in
-- v0.2.0 and removed in v0.3.0; nothing in this module writes or reads the
-- table. The CREATE stays: every database a v0.2.x store applied carries
-- the table already, so dropping the statement would not remove it, and
-- keeping it leaves old and new databases with the same schema.
-- matter_server_subscriptions replaces it.
CREATE TABLE IF NOT EXISTS matter_persistent_subscriptions (
    id                  INTEGER  PRIMARY KEY AUTOINCREMENT,
    fabric_index        INTEGER  NOT NULL,
    node_id             BLOB     NOT NULL,
    paths_json          TEXT     NOT NULL,
    intervals_json      TEXT     NOT NULL,
    created_at          TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Index on fabric_index so the load path filters by fabric efficiently
-- on fabric-removal teardown.
CREATE INDEX IF NOT EXISTS matter_persistent_subscriptions_fabric
    ON matter_persistent_subscriptions(fabric_index);

-- matter_server_subscriptions holds the server subscriptions of CASE
-- sessions that are active right now, so they can be re-established
-- under their old SubscriptionId after a restart (docs/adr/0008, mirroring
-- matter.js SubscriptionsServer). One row per SubscriptionId; payload is
-- the im/subscription.PeerSubscription encoding and is opaque to this
-- package. The bridge clears the table when it loads it at start-up and
-- writes back each subscription that becomes active again.
--
-- save_seq (v8) is the save order: each save sets it one past the table's
-- largest, so the rows load in the exact order they were saved, where
-- updated_at's whole seconds tie; 0 is a row saved before v8.
CREATE TABLE IF NOT EXISTS matter_server_subscriptions (
    subscription_id     INTEGER  PRIMARY KEY,
    fabric_index        INTEGER  NOT NULL,
    peer_node_id        BLOB     NOT NULL,
    payload             BLOB     NOT NULL,
    updated_at          TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    save_seq INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS matter_server_subscriptions_fabric
    ON matter_server_subscriptions(fabric_index);

-- matter_ota_default_providers persists the OTA Software Update Requestor's
-- DefaultOTAProviders: a fabric-scoped list, nonvolatile as matter.js keeps
-- it (ota-software-update-requestor.element.ts, quality "N"). position keeps
-- the order a controller wrote; a removed fabric takes its entries along.
-- New in brief N (ADR 0019); `IF NOT EXISTS` is its migration, as for every
-- table this file adds.
CREATE TABLE IF NOT EXISTS matter_ota_default_providers (
    fabric_index        INTEGER  NOT NULL,
    position            INTEGER  NOT NULL,
    provider_node_id    BLOB     NOT NULL,
    endpoint            INTEGER  NOT NULL CHECK(endpoint BETWEEN 0 AND 65535),
    PRIMARY KEY(fabric_index, position),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_thermostat_presets persists a Thermostat endpoint's presets and
-- its active preset handle, both nonvolatile in matter.js
-- (packages/node/src/behaviors/thermostat/ThermostatServer.ts persistedPresets,
-- quality "N"; thermostat-cluster.element.ts ActivePresetHandle "X N").
-- endpoint_key names the endpoint as the host does (its StableKey); presets
-- is the TLV encoding of the Presets list (thermo.EncodePresets), so the
-- stored value is the attribute's own; active_preset_handle is NULL for no
-- active preset. New in brief BL; `IF NOT EXISTS` is its migration (v5).
CREATE TABLE IF NOT EXISTS matter_thermostat_presets (
    endpoint_key            TEXT       PRIMARY KEY,
    presets                 BLOB       NOT NULL,
    active_preset_handle    BLOB,
    updated_at              TIMESTAMP  NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- matter_doorlock_users, matter_doorlock_credentials and
-- matter_doorlock_schedules hold the DoorLock server's user database, its
-- credentials and its week-day, year-day and holiday schedules
-- (cluster/lock AuthStore), one set per lock endpoint named by the host's
-- endpoint_key. matter.js keeps the same five lists as nonvolatile state of
-- the server (DoorLockServer.ts State :1538-1574); a credential's data is
-- stored encrypted, under the key the server keeps in matter_settings
-- (door_lock.credential_key). Users and credentials outlive the fabric
-- that created them, as in matter.js, so there is no foreign key into
-- matter_fabrics. A user's credential references ride as JSON, the
-- schedules of the three kinds in one table (user_index 0 for a holiday
-- schedule, which belongs to no user). Migration v6.
--
-- created_through_matter and modified_through_matter (v10) say whether a
-- Matter command created the record and made its last change
-- (store.DoorLockUser.CreatedThroughMatter); a record the host seeded keeps
-- both 0, and a row a release before v10 stored takes 1.
CREATE TABLE IF NOT EXISTS matter_doorlock_users (
    endpoint_key               TEXT     NOT NULL,
    user_index                 INTEGER  NOT NULL CHECK(user_index BETWEEN 1 AND 65535),
    user_name                  TEXT     NOT NULL,
    user_unique_id             INTEGER,
    user_status                INTEGER  NOT NULL,
    user_type                  INTEGER  NOT NULL,
    credential_rule            INTEGER  NOT NULL,
    credentials_json           TEXT     NOT NULL,
    creator_fabric_index       INTEGER  NOT NULL,
    last_modified_fabric_index INTEGER  NOT NULL,
    expiring_user_expires_at   INTEGER,
    created_through_matter INTEGER NOT NULL DEFAULT 1 CHECK(created_through_matter IN (0, 1)),
    modified_through_matter INTEGER NOT NULL DEFAULT 1 CHECK(modified_through_matter IN (0, 1)),
    PRIMARY KEY(endpoint_key, user_index)
);

CREATE TABLE IF NOT EXISTS matter_doorlock_credentials (
    endpoint_key               TEXT     NOT NULL,
    credential_type            INTEGER  NOT NULL,
    credential_index           INTEGER  NOT NULL CHECK(credential_index BETWEEN 0 AND 65535),
    credential_data            BLOB     NOT NULL,
    creator_fabric_index       INTEGER  NOT NULL,
    last_modified_fabric_index INTEGER  NOT NULL,
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    created_through_matter INTEGER NOT NULL DEFAULT 1 CHECK(created_through_matter IN (0, 1)),
    modified_through_matter INTEGER NOT NULL DEFAULT 1 CHECK(modified_through_matter IN (0, 1)),
    PRIMARY KEY(endpoint_key, credential_type, credential_index)
);

CREATE TABLE IF NOT EXISTS matter_doorlock_schedules (
    endpoint_key        TEXT     NOT NULL,
    kind                TEXT     NOT NULL CHECK(kind IN ('week_day', 'year_day', 'holiday')),
    schedule_index      INTEGER  NOT NULL CHECK(schedule_index BETWEEN 0 AND 255),
    user_index          INTEGER  NOT NULL,
    days_mask           INTEGER  NOT NULL DEFAULT 0,
    start_hour          INTEGER  NOT NULL DEFAULT 0,
    start_minute        INTEGER  NOT NULL DEFAULT 0,
    end_hour            INTEGER  NOT NULL DEFAULT 0,
    end_minute          INTEGER  NOT NULL DEFAULT 0,
    local_start_time    INTEGER  NOT NULL DEFAULT 0,
    local_end_time      INTEGER  NOT NULL DEFAULT 0,
    operating_mode      INTEGER  NOT NULL DEFAULT 0,
    PRIMARY KEY(endpoint_key, kind, user_index, schedule_index)
);

-- matter_icd_registrations persists the ICD Management server's registered
-- Check-In clients with their ICDToken keys: the fabric-scoped
-- RegisteredClients (quality "N") and matter.js's nonvolatile icdKeys beside
-- it (IcdManagementServer.ts State :787-791). position keeps the order the
-- clients first registered; a removed fabric takes its registrations along.
-- New in brief CH (migration v7).
CREATE TABLE IF NOT EXISTS matter_icd_registrations (
    fabric_index        INTEGER  NOT NULL,
    position            INTEGER  NOT NULL,
    check_in_node_id    BLOB     NOT NULL,
    monitored_subject   BLOB     NOT NULL,
    icd_key             BLOB     NOT NULL,
    client_type         INTEGER  NOT NULL CHECK(client_type BETWEEN 0 AND 255),
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    PRIMARY KEY(fabric_index, position),
    FOREIGN KEY(fabric_index) REFERENCES matter_fabrics(fabric_index) ON DELETE CASCADE
);

-- matter_owed_fabric_events keeps the fabric hooks a rollback owes
-- (store.OwedFabricEvent): RollbackFabric records one in its own
-- transaction — kind 1 for a removed fabric (an uncommitted AddNOC), 2 for
-- a reverted one (an uncommitted UpdateNOC) — with the fabric's identity as
-- the row held it before the rollback, and the node removes it once the
-- hook ran (AckOwedFabricEvent). No foreign key: the fabric of a kind-1
-- event is gone. New in review II, decision 109 (migration v9).
CREATE TABLE IF NOT EXISTS matter_owed_fabric_events (
    id                  INTEGER  PRIMARY KEY AUTOINCREMENT,
    kind                INTEGER  NOT NULL CHECK(kind BETWEEN 1 AND 2),
    fabric_index        INTEGER  NOT NULL CHECK(fabric_index BETWEEN 1 AND 254),
    fabric_id           BLOB     NOT NULL,
    node_id             BLOB     NOT NULL,
    root_public_key     BLOB     NOT NULL,
    compressed_id       BLOB     NOT NULL,
    vendor_id           INTEGER  NOT NULL CHECK(vendor_id BETWEEN 0 AND 65535),
    label               TEXT     NOT NULL DEFAULT ''
);
