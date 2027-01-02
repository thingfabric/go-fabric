# Persistence

A node keeps its state behind a port, `store.Port`. The shipped backend is
SQLite: the `store` package works on a `*sql.DB` it is handed — the host
opens the database, picks the driver and owns the handle, or the node opens
it for `node.StorePath` — and embeds the DDL its queries are written
against and applies it. `store.OpenSQLite` is the module's opener (the
pure-Go driver and its pragmas), which `node.StorePath` and
`controller.OpenDB` use; `store.New` itself never opens a database. The second backend, `store/memstore`,
keeps the same state in memory. This page describes the port and what a
backend of a host's own must guarantee, then lists what SQLite stores
where, what survives a restart, and how schema changes reach a host.

## The persistence port

`store.Port` is the sum of one interface per area of the node's state, each
named after the Matter concept it holds and carrying exactly the methods the
module's consumers call:

| Area | Holds | Consumers |
| --- | --- | --- |
| `store.Fabrics` | the fabric table; `AddFabric` allocates the index; the hooks a rollback owes (`OwedFabricEvents`, `AckOwedFabricEvent`) | OperationalCredentials, the node's CASE identities, commissioning window and start, the group manager |
| `store.Identity` | per fabric: NOC, ICAC, operational key, IPK | OperationalCredentials, the node's CASE identities |
| `store.ACL` | the AccessControl list per fabric | AccessControl, the bridge's access checks |
| `store.GroupKeys` | key sets and the GroupKeyMap; `ReplaceGroupKeyMappings` swaps a fabric's whole map at once | GroupKeyManagement, OperationalCredentials (the IPK set), the group manager |
| `store.Groups` | the group table and the Groupcast groups (`groups.Store` embeds it) | the group manager |
| `store.Resumption` | CASE resumption records, one per (fabric, peer) for both roles; a record carries the peer's session parameters (zero is absent) | the operational session manager, the node's CASE initiator |
| `store.ServerSubscriptions` | the subscriptions of active CASE sessions | the bridge's subscription persistence |
| `store.Settings` | string settings and counters; `SetSettings` writes several keys at once and `DeleteSettings` deletes several, all or none; `DeleteSettingsWithPrefix` deletes every key under a root ending in `.` | the facade, AccessControl's Extension, the terms acceptance, the group counter, the event-number ceiling |
| `store.OTA` | the OTA requestor's DefaultOTAProviders and state | the OTA requestor |
| `store.ThermostatPresets` | a Thermostat endpoint's presets | the Thermostat server (`store.NewThermostatPresetStore`) |
| `store.EndpointRecords` | the deletion of everything `ThermostatPresets`, `DoorLocks` and a `ThermostatSuggestionStore` keep under an endpoint's key, in one write | `Aggregator.Forget` |
| `store.DoorLocks` | a lock endpoint's users, credentials and schedules | the DoorLock server |
| `store.ICD` | the ICD Management server's registered Check-In clients with their keys, and the ICDCounter | ICD Management (`node.Config.ICD`) |
| `store.Eraser` | `Erase`: every row of every area, the next fabric index back at 1, and the settings given stored in the same write; the SQLite store then rewrites the file and empties its `-wal`, so the erased bytes remain in none of the store's files (flash wear-levelling, file-system snapshots and backups are beyond the module's reach) | the factory reset (`node.Node.FactoryReset`, `controller.Controller.Erase`) |

A consumer names the areas it uses, never the whole port; the node, which
wires every consumer, holds a `store.Port`.

**Two implementations.**

- `store.New(db)`, SQLite. `node.StorePath` and `node.StoreDB` build
  it; their `Credentials` takes one you built. The factory reset
  erases the stores the node used — an override as it is, whether the node
  still runs or was stopped before. An endpoint-store override
  (the variant's `Endpoints`) is erased row by row and not scrubbed: when it
  keeps its records in a database file of the host's own, scrubbing that
  file is the host's (`store.Scrub`).
- `memstore.New()` (`store/memstore`), in memory, for tests and for a small
  daemon that accepts losing its state on restart: a process that exits
  forgets every fabric, and each controller has to commission the node
  again. Pair it with the in-memory endpoint store:

```go
cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()} // epmem: endpoint/memstore
```

`fabrictest` devices run on these two by default; `fabrictest.Options`'s
`StoreOnDisk` puts them on a SQLite file.

**What a backend of the host's own must guarantee.**

- **Atomic per method.** A multi-row write (`ReplaceACL`,
  `ReplaceDefaultOTAProviders`, `SaveDoorLockAuth`, `RemoveGroupKeySet`,
  `RemoveFabric`, …) applies whole or not at all, and a refused write
  changes nothing. The port has no transaction across methods; a change
  that spans several settings keys is one `SetSettings` or `DeleteSettings`
  call, which writes every key or none (the SQLite store in one
  transaction), a GroupKeyMap write is one `ReplaceGroupKeyMappings`, and
  a SetVIDVerificationStatement one `UpdateFabricVendorVerification` (the
  vendor id and the VID data together). `DeleteSettingsWithPrefix` refuses
  a prefix that does not end in `.`, so `scenes.ab.` never takes
  `scenes.abc.…`.
- **A closed backend.** After the backend is closed every method returns
  a non-nil error and changes nothing; the node and the controller call
  no method after their `Stop` or `Close` returned.
- **The fabric cascade.** `RemoveFabric` removes everything the fabric
  owns: its identity, key sets, key map, group table, Groupcast groups,
  ACL, resumption records, default OTA providers, ICD registrations and
  server subscriptions. Presets, lock records, owed fabric events, settings and
  counters stay. A row naming a fabric the store does not hold is refused, a
  server subscription excepted. What a cluster server keeps
  for a fabric under its own settings key — the AccessControl Extension
  entry, Binding lists, scene tables, the TLS tables, the trusted time
  source, and a lock user's or credential's creator and last-modified
  fabric, which the DoorLock server sets to 0 as connectedhomeip does
  while the users, credentials and schedules stay — the server
  drops itself when the node removes the fabric
  (`contract.FabricScopedState`), and the node drops what is stored for a
  fabric the table no longer holds before it serves a topology: at start
  and whenever an endpoint joins.
- **The fabric row carries its commit state.** `FabricRecord.Pending`
  is `FabricCommitted`, `FabricPendingAdd` (an AddNOC that
  CommissioningComplete has not committed; `AddFabric` takes it) or
  `FabricPendingUpdate`. `UpdateFabricCredentials` writes an UpdateNOC's
  NOC, ICAC, private key and node id in one write, which takes the fabric's
  resumption records with it — the vendor id and VID
  data stay as the row holds them when it lands — and, on a committed row,
  first keeps those values and the vendor id and VID data as the prior and
  marks the row; a second update before the commit keeps the first prior.
  The private key is empty when a host's operational keystore
  (`node.Config.OperationalKeystore`, `contract.OperationalKeystore`)
  keeps it: the store takes and returns an empty key, and the node's
  default keystore, which reads the key from this row, signs nothing for
  a row without one.
  `CommitFabric` commits and erases the prior values;
  `RollbackFabric` deletes a pending add with everything it owns, or moves
  a pending update's prior values back and deletes the fabric's resumption
  records, and returns the state it found. In the same write it records
  the hook the rollback owes — the fabric's removal or its update — with
  the fabric's identity as the row held it (`store.OwedFabricEvent`);
  `OwedFabricEvents` lists them by ID and `AckOwedFabricEvent` removes one.
  The node runs the owed hooks at its start and acknowledges each after
  them, so a crash between a rollback and its hooks delivers them at the
  next start: at least once. This holds for hooks registered with
  `ObserveAsync` too, and for a rollback a fail-safe's end makes while
  the node runs: the event is acknowledged once the queued hooks ran, and
  the callback queue never drops an owed event's hook or its
  acknowledgement.
  While an update is pending, `UpdateFabricVendorVerification` (the vendor
  id and the VID verification data, both or neither) and
  `UpdateFabricNodeID` change the live values only. Each of these is one
  atomic write, and the state is on disk with the row, so a
  restart finds it. Readers see a pending row like any other.
- **Monotonic counters.** The fabric index comes from a counter that only
  moves forward, wraps after 254 and skips occupied indexes, so a removed
  index is not reissued at once (matter.js FabricManager
  `#nextFabricIndex`); SQLite keeps it as the metadata counter
  `next_fabric_index`. A metadata counter holds at most 2^62.
- **The settings' keys are the callers'.** The store keeps any key as it
  is given (the settings keys below), and each key says whether its value
  is a secret: a `store.Setting` or a `store.SecretSetting`, declared by
  the key's owner; `ota_requestor.state` and
  `door_lock.saved:<key>` are written by the store's own OTA and DoorLock
  methods.
- **Lists in their order** (fabrics by index, key sets and the key map
  and group tables by id, ACL in list order, subscriptions least recently
  saved first), **the not-found sentinels** (`ErrFabricNotFound`,
  `ErrIdentityNotFound`, `ErrGroupKeySetNotFound`, `ErrResumptionNotFound`),
  **copies** (a slice a caller passes or receives is the caller's), and
  **safety for concurrent use**.

`store/storetest` proves it: `storetest.Run(t, open)` runs one table of
cases against any `store.Port`, each on a fresh store from `open`. `store`
runs it against SQLite and `store/memstore` against itself; a host runs it
against its own backend:

```go
func TestMyBackend(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Port { return mybackend.Open(t.TempDir()) })
}
```

matter.js has the same seam one level down: a `StorageService`
(`packages/general/src/storage/StorageService.ts:37`) resolves a driver
(file, SQLite or `MemoryStorageDriver`) behind the abstract
`StorageDriver` (`StorageDriver.ts:26-42`), the server node receives it
through its environment (`packages/node/src/node/server/ServerEnvironment.ts:158`,
`:171-174`), and each fabric's state lives in a `fabric-<index>` context
(`packages/protocol/src/fabric/FabricManager.ts:251`) cleared when the
fabric is deleted (`FabricManager.ts:262-271`). go-fabric types the port by
area instead of by key-value context, so a backend stores records, not
opaque values.

*Source: `store/port.go` (`Port`, `Fabrics`, `Identity`, `ACL`, `GroupKeys`), `store/memstore/memstore.go` (package doc), `endpoint/memstore/memstore.go` (package doc), `store/storetest/storetest.go` (package doc), `store/contract_test.go`, `groups/manager.go` (`Store`), `fabrictest/site.go` (`StoreOnDisk`), `node/config.go` (`Store`).*

## Opening the database

```go
db, err := sql.Open("sqlite", "file:node.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(EXTRA)&_pragma=journal_mode(WAL)&_txlock=immediate")
```

- `foreign_keys(1)` is required: the schema refuses a row that names a
  fabric the store does not hold, and cascades, only with it on.
  `store.Apply` and `store.Upgrade` refuse a handle without it
  (`store.ErrForeignKeysOff`), and with them `node.New`. Removing a fabric does not rest on it: the store
  deletes every row the fabric owns itself.
- `busy_timeout` makes a contended write wait instead of failing.
- `journal_mode(WAL)` keeps the store in the write-ahead log: readers and a
  writer do not wait for each other, and no journal appears and vanishes beside
  the file with each write. The mode stays in the file. A handle of your own may
  keep a rollback-journal mode; the module works in both.
- `synchronous(EXTRA)` keeps the last confirmed write through a power cut.
  In WAL mode EXTRA and FULL are the same; NORMAL loses confirmed writes.
  With a rollback journal a commit is the deletion of the journal, and only
  EXTRA syncs the directory after it: with SQLite's default, FULL, the journal
  can be back after the cut, and the next open undoes the transaction, a
  pairing for one.
- `_txlock=immediate` begins every transaction that is not read-only
  with BEGIN IMMEDIATE. The store's transactions read before they write;
  begun with a plain BEGIN, such a transaction starts as a read
  transaction, and SQLite refuses its upgrade beside another writer with
  `SQLITE_BUSY` at once, without waiting out `busy_timeout`. A
  `sql.TxOptions{ReadOnly: true}` transaction keeps a plain BEGIN.
- All five go in the DSN. A pragma set with a statement applies to
  one pooled connection only.

`node.StorePath` has the node open a file with exactly this DSN
(modernc.org/sqlite, through `store.OpenSQLite`) and close it on `Stop`;
`node.StoreDB` takes a handle you opened. `controller.OpenDB` opens a
controller's database the same way.

`store.OpenSQLite` does two things a DSN cannot. It leaves `-wal` and `-shm` in
place when the last connection closes, so neither name vanishes under a tool that
copies the directory, and a start on a full disk finds them. And closing its
last handle always brings the log into the file, also when a write was cut short
by its context before the close, where SQLite alone leaves the log with
confirmed writes. So after an orderly stop the database file is the whole store,
and its `-wal` is empty. After a kill it is the file together with its `-wal`.

`node.New` applies the device schemas (`store.Apply` and
`sqlitestore.Apply`) to the database on every boot. Both scripts are
idempotent, and a database that has the whole schema is only read.
`store.Apply` and `store.Upgrade`, and the same two of `sqlstore` for a
controller's registry, take the logger on which an upgrade says what it
deleted or moved; nil is `slog.Default()`.

*Source: `node/store_path.go`, `store/sqlite.go` (`OpenSQLite`), `controller/open.go` (`OpenDB`), `store/doc.go` (package doc), `node/node.go` (`openStores`).*

## The device database

### Tables of `store` (the `matter_*` schema)

| Table | Since | Holds |
| --- | --- | --- |
| `matter_fabrics` | v1 (v0.1.0), columns added in v8 | each fabric: index, fabric id, node id, root certificate and key, vendor, label, compressed fabric id; since v8 its commit state (`pending`: 0 committed, 1 an uncommitted AddNOC, 2 an uncommitted UpdateNOC), its VID verification statement and VVSC, and while it is 2 the node id, vendor id and VID data the UpdateNOC replaced |
| `matter_node_identities` | v1, columns added in v8 and v10 | per fabric: NOC, ICAC, the operational private key (empty when a host's `contract.OperationalKeystore` keeps it), the IPK as the commissioner sent it; since v8, while the fabric is a pending update, the NOC, ICAC and private key the UpdateNOC replaced (the prior key stored as the key is); since v10 the row's seal mark (`sealed`). The keys are in clear unless the store is `store.NewSealed`'s ([sealing at rest](../security.md#sealing-at-rest)) |
| `matter_group_keys` | v1, a column added in v10 | group key sets per fabric, up to three epoch keys; since v10 the row's seal mark |
| `matter_group_key_map` | v1, rebuilt in v3, a column added in v11 | GroupKeyMap: group id to key set; since v3 without a foreign key, so an entry may name a key set not yet written; since v11 the entry's place in the order the map was written (`position`), the order it reads back in |
| `matter_acl_entries` | v1 | the AccessControl list per fabric, in order |
| `matter_resumption` | v1, columns added in v9, v10, v11 and v12 | CASE resumption records with the peer's CATs, at most 16 of the CASE responder's per fabric (the least recently written goes first, by the store's own write counter `write_seq`, added in v11); the records the CASE client writes have a bound of their own, 1024 per fabric, and each role evicts only its own (the role, `initiator`, added in v12; a record from before v12 counts as the responder's); the record's shared secret is stored in clear, like the fabric's keys ([security model](../security.md#what-the-store-holds-in-clear)), unless the store seals it (v10's seal mark) |
| `matter_diagnostics` | v1 | a single-row counter table, created and seeded but read by nothing (its typed API is removed in v0.10.0); the facade keeps its counters in `matter_settings`. `Erase` seeds its row again, as every row the schema seeds |
| `matter_metadata` | v1 | integer counters: `next_fabric_index`, `event_number_ceiling`, since v0.12.0 an ICD node's `icd_management.counter`, and with `Commissioning.RotatingDeviceID` the Rotating Device Identifier's `rotating_device_id_lifetime_counter`, advanced at every advertised commissioning window; since this release `store.schema_version`, the schema version the database was last written by (`store.SchemaVersion`), which refuses an older release (`store.ErrSchemaNewer`) |
| `matter_settings` | v1, a column added in v10 | string key/value pairs (next section); since v10 the seal mark of a secret setting |
| `matter_persistent_subscriptions` | v1 | unused since v0.3.0; kept so old and new databases have the same schema |
| `matter_group_table` | v2 (v0.2.0), a column added in v13 | GroupTable: the endpoints of each group and its name; `group_name_absent` (v13) marks a group without a name, one Groupcast JoinGroup created, whose GroupTable entry leaves GroupName out (an entry from before v13 keeps its name) |
| `matter_groupcast_groups` | v2 | the Groupcast cluster's per-group properties |
| `matter_server_subscriptions` | v2, a column added in v8 | the subscriptions of active CASE sessions, to re-establish after a restart; since v8 the exact order they were saved in (`save_seq`), which the re-establishment walks newest first |
| `matter_ota_default_providers` | v4 (v0.3.0) | the OTA requestor's DefaultOTAProviders |
| `matter_thermostat_presets` | v5 (v0.8.3) | a Thermostat endpoint's presets and active preset handle |
| `matter_doorlock_users`, `matter_doorlock_credentials`, `matter_doorlock_schedules` | v6 (v0.8.4), columns added in v10 | a lock endpoint's users, credentials (encrypted) and schedules; since v10 whether a Matter command created a user or credential and made its last change (`created_through_matter`, `modified_through_matter`: GetUser and GetCredentialStatus answer its fabric indexes only then; a record seeded through `lock.Config.Initial` answers them null, a row from before v10 takes 1), and a credential row's seal mark |
| `matter_icd_registrations` | v7 (v0.12.0) | an ICD node's registered Check-In clients per fabric: check-in node id, monitored subject, key, client type; removed with the fabric. Since v0.12.1 the key is sealed at rest (AES-128-GCM under `icd_management.key`, bound to its row); `store.Upgrade` seals the keys an earlier release stored in clear. Since v10 the row's seal mark: under `store.NewSealed` the host's sealer seals the key instead |

### Tables of `endpoint/sqlitestore`

| Table | Holds |
| --- | --- |
| `matter_endpoints` | one row per source: its stable key's string form, its scope, its endpoint number and device type |
| `matter_endpoint_allocation` | the high-water mark of endpoint numbers. A removed source's number is never reused, because a controller caches accessories by number; only the factory reset (`endpoint.Store.EraseEndpoints`) restarts it, so the node that comes back numbers from 2 as a fresh install |

The stable key's string form is the primary key. If a host changes how its
key renders, the row is orphaned and the source gets a new endpoint number.

*Source: `store/schema.sql`, `store/migrations.go` (`migrationVersions`), `store/migrations/v1.up.sql`, `store/metadata.go` (`metadataKeyNextFabricIndex`), `store/settings.go` (`MetadataKeyEventNumber`), `endpoint/sqlitestore/schema.sql` (`matter_endpoints`, `matter_endpoint_allocation`).*

### Settings keys

`matter_settings` holds the controller-written attribute values and the
facade's own state. A store from `store.NewSealed` seals the value of every
key that is a `store.SecretSetting` — in the module `netcomm.wifi.networks`,
`door_lock.credential_key`, `icd_management.key`, the two
`operational_credentials.pending_noc*` keys,
`commissioning.rotating_device_id.unique_id`, every `jointfabric.datastore:`
key and the controller's `controller.ca` and `controller.ca.fabric`, and a
host's own — and marks their rows (`sealed`, v10); the other values stay as
they are ([sealing at rest](../security.md#sealing-at-rest)). The row is the
truth on a read: a sealed row read or overwritten through a `store.Setting`
is `store.ErrSettingKind`, and a `SecretSetting` whose row a sealed store
finds in clear is `store.ErrUnseal`. `store.seal_canary` and every key
that begins with `store.secret_sealed:` are reserved: the seal canary
`NewSealed` writes and the marks of `store.AdoptSecretSetting`. The
Settings methods neither write them nor delete them by name; a mark goes
with its value, in the same transaction, when the value is deleted.

| Key | Written by | Holds |
| --- | --- | --- |
| `basic_information.node_label`, `basic_information.location` | the facade | the root's NodeLabel and Location as a controller wrote them, the NodeLabel also as `Node.SetNodeLabel` set it, the Location also as a commissioner's SetRegulatoryConfig set it; both in one write. The Location returns to `XX` once the last fabric is gone and the node idle, or at the next start when the node stopped before that |
| `basic_information.location_commissioned` | the facade | present from a completed commissioning until the Location was returned after the last fabric; a start without a fabric that finds it returns the Location |
| `basic_information.configuration_version` | the facade | the root's ConfigurationVersion |
| `basic_information.matter_version` | the facade | the Matter version the node last ran at, as its patch (`1.6.1`), for one use: a start at another version raises the root's ConfigurationVersion, stored in the same write. Which version the node runs at is the host's `Config.Surface`, never this |
| `basic_information.unique_id` | the facade | UniqueID, derived on the first boot and pinned; a store that refuses it then is asked again while the node runs |
| `commissioning.rotating_device_id.unique_id` | the facade | with `Commissioning.RotatingDeviceID`: the Rotating Device Identifier's unique id, 16 random bytes in hex, drawn at the first advertised window, sealed under `store.NewSealed`; its lifetime counter is the `matter_metadata` counter `rotating_device_id_lifetime_counter` |
| `bridged_node_label.<key>` | the facade | a bridged endpoint's NodeLabel |
| `bridged_configuration_version.<key>` | the facade | a bridged endpoint's ConfigurationVersion |
| `scenes.<key>` | the facade | a bridged endpoint's scene table |
| `binding.<key>`, `binding.@<endpoint>` | the facade | an endpoint's Binding list; `@` and the number for an endpoint without a stable key |
| `node.factory_reset_pending` | the facade | the mark of a factory reset that began and has not erased the store yet; the next `New` finishes it ([Factory reset](operations.md#factory-reset)) |
| `aggregator.forget_pending` | the facade | the `Aggregator.Forget` batches whose erase is still owed, a JSON list with one element per forget: its key list, or `{"keys": […], "keep": […]}` when the forget leaves the endpoint records of a served endpoint it held back, which a forget the next `New` finishes spares too (a release before this one cannot read the second form); the next `New` finishes them, and a key added again leaves the record |
| `user_label.root`, `user_label.aggregator` | the facade | the UserLabel lists of the root and the Aggregator |
| `bridged_user_label.<key>` | the facade | a bridged endpoint's UserLabel list, when its device declares the cluster; a controller's write is stored before it answers, and a refused store write answers FAILURE; a write the server refuses puts the stored list back, and when the store refuses that too, the list the server holds is written when the node stops. `Aggregator.Forget` erases it |
| `nonvolatile.<key>.<cluster>.<attribute>`, `nonvolatile.@<endpoint>.<cluster>.<attribute>` | the facade | the value a nonvolatile attribute the module holds was last changed to, the cluster and attribute id in hex: every attribute whose generated definition carries the N quality, writable or not, not fabric-scoped and neither kept under a key of its own above nor stated at every start by the configuration or the topology (FixedLabel, PowerSource's Order, PowerTopology, …: `keptElsewhere` in `node/nonvolatile.go`), of a server the module holds — the root's own, not one the host mounts there (`Config.RootServers`) (ActiveLocale, HourFormat, ActiveCalendarType, TemperatureUnit, NetworkCommissioning's InterfaceEnabled, …) and, on a bridged endpoint, one its `device.Device` built itself where no declared host port takes the attribute (`Device.HoldsAttribute`: OnOff, CurrentLevel and the colour, their StartUp attributes, WindowCovering's Mode and positions, the Thermostat's limits, the camera's allocated streams, stream priorities and push transports, the Chime's selection, …). The value is the TLV of the value, hex. Every change is stored, whatever made it. A controller's write is stored before the server takes it: a refused store write answers FAILURE and the value is not in effect, a write the server refuses puts the stored value back, and the value the server holds after it applied the write (WindowCovering's Mode without CalibrationMode under MaintenanceMode, a companion setpoint the write moved) replaces it, so a restart serves what was served. Any other change — a command (SetpointRaiseLower), the host's `Set`, a companion the server moves — is stored after the server committed it, from the server's change notification; a store that refuses it is logged and the value is written again at the next change of the attribute, while the node runs, and when it stops. A crash between such a commit and its store write leaves the value stored before the change, which the restart serves. Only writes of the same attribute wait for one another (a host's `OnWrite` veto included). It is restored before the endpoint is served and overrides the declaration's `Initial`, once per server: a `Device` the host removes and adds again keeps what it holds and its stored values; one the host forgets (`Aggregator.Forget`) is let go, its later changes are not stored, and every value stored under its key and its parts' keys is erased, so a device added under the key afterwards starts from its declaration's `Initial`. A controller's write that reaches a server no longer in its key's place — a `Device` the host replaced or forgot, answering on the topology the write was resolved on — is not stored. A server restores through its `specserver.Restorer` where it has one: the camera's allocated streams come back with their reference counts at 0, and a light's StartUp rule is applied to the restored values where its construction applies it. Under the Aggregator a restored StartUp attribute is read back, not applied. A value a host port holds (a state source's) is the port's: its restore is refused and logged at Debug |
| `nonvolatile.<key>.<cluster>.timed` | the facade | how long a command gave the state the device is in: the time of the running relock of a lock (UnlockWithTimeout, or AutoRelockTime at the unlock) and the OnTime of a running OnWithTimedOff, as a Go duration (`30s`); empty when none runs. The whole time, not what is left of it. Any server of a bridged endpoint with a stable key that keeps a `contract.KeptTimed`, a host's own too ([Timed states](#timed-states)) |
| `nonvolatile.<key>.<cluster>.lockout` | the facade | the whole duration of a lock's running lockout after wrong codes, as a Go duration; written when the lockout begins and emptied when it ends, empty when none runs. Any server of a bridged endpoint with a stable key that keeps a `contract.KeptLockout` ([Lockout of a lock](#lockout-of-a-lock)) |
| `nonvolatile.<key>.<cluster>.session` | the facade | what commands agreed on with the device, as JSON the server reads back: for EnergyEvse the instant and the currents of each direction and the charging targets, for DeviceEnergyManagement that a pause or an adjustment runs, and the user's opt-out; empty when there is nothing. Any server of a bridged endpoint with a stable key that keeps a `contract.KeptSession` ([Sessions of the energy servers](#sessions-of-the-energy-servers)) |
| `gendiag.reboot_count` | the facade | RebootCount: 0 on a database's first boot, then one more per boot; a count the store refuses is saved later in the run |
| `gendiag.operational_ms` | the facade | accumulated operational time (`gendiag.operational_hours` is read once as its legacy form) |
| `ota_requestor.state` | `store` | the OTA requestor's state |
| `store.start` | `store/backup`, `store.Snapshot`, `store.Restore` | the name the last start drew for the store, which the marker of the directory has as well; `copy` in a file `store.Snapshot` wrote, `restored` and a name once the numbers were raised |
| `store.restored` | `store.Restore` | a number drawn at each restore, by which a counter in a sealed record goes on past the one the snapshot holds: the serial numbers of a controller's CA (`controller/ca`) |
| `door_lock.credential_key` | `cluster/lock` | the key the DoorLock server encrypts credential data with; sealed under `store.NewSealed` |
| `icd_management.key` (`store.SettingICDKey`) | `store` | the key a store without a sealer seals the ICD registrations' keys with; created with the first registration. A store from `store.NewSealed` creates none (its sealer seals the ICD keys) and seals one an earlier store left |
| `door_lock.saved:<key>` | `store` | a lock endpoint's records were saved at least once; `Aggregator.Forget` erases it with them |
| `access_control.extension.<fabric>` | `cluster/core` | AccessControl's Extension list per fabric |
| `matter.fabric.<fabric>.vid.statement`, `matter.fabric.<fabric>.vid.vvsc` | `cluster/core` (releases before v8) | the VID verification statement and VVSC per fabric, hex, as releases before v8 kept them; the data now lives in `matter_fabrics` (`UpdateFabricVendorVerification`), `store.Upgrade` moves every such key into its fabric's columns and deletes it, and nothing writes the keys any more |
| `operational_credentials.pending_noc`, `operational_credentials.pending_noc_update` | `cluster/core` (releases before v8) | what an AddNOC (the first key) or an UpdateNOC (the second) of a release before v8 wrote that CommissioningComplete had not committed, as JSON. Since v8 the fabric row carries that state itself (`matter_fabrics.pending`): an AddNOC inserts its row pending, an UpdateNOC marks it pending with the values it replaced, CommissioningComplete commits it with one write, and a fail-safe's end, a fresh arm and every start roll back each row still pending. A start that finds one of the two keys — a database such a release left in the middle of a commissioning — rolls back exactly what that release's start rolled back (an AddNOC's fabric by its index, or, when the index was never written, the fabric with that id and root key only if it has no identity yet; an UpdateNOC's replaced credentials when the fabric still carries the marker's id and root key) and clears the key; nothing else reads or writes them |
| `basic_information.surface_digest` | the facade | the root's effective surface digest, against which a surface change raises ConfigurationVersion; a change's digests are stored in one write with the ConfigurationVersions it raised, so a refused write stores neither and the next start announces the change again. A store with a fabric and without this key is of a release before v0.15.0: the versions are raised once, as it cannot be told whether the surface is the same |
| `bridged_surface_digest.<key>`, `bridged_surface_digest.@<endpoint>` | the facade | a bridged endpoint's (or an unkeyed endpoint's) effective surface digest |
| `endpoint_number_reserved.<key>` | the facade | a removed endpoint's reservation: the stable keys of its tree, whose numbers stay held until `Forget` |
| `timesync.trusted_time_source`, `timesync.default_ntp`, `timesync.time_zone`, `timesync.dst_offset` | `cluster/core` | TimeSynchronization's TrustedTimeSource, DefaultNTP, TimeZone and DSTOffset — the four values connectedhomeip persists (`TimeSyncDataProvider`), under the module's own keys; the offset of the node's UTC over its clock is not stored |
| `general_commissioning.tc_acceptance` (`store.SettingTermsAcceptance`) | `cluster/core` | the committed terms-and-conditions acceptance (`<version>:<bits>`) of GeneralCommissioning's TC feature (`node.Commissioning.TermsAndConditions`); written at CommissioningComplete or by a SetTCAcknowledgements outside a fail-safe window, deleted with the last fabric, erased by the factory reset |
| `netcomm.wifi.networks` | `cluster/core` | NetworkCommissioning's committed Wi-Fi networks, each with its SSID and its credentials, as JSON; written at CommissioningComplete on a Wi-Fi node (`node.Network.WiFi`), before the fabric is committed: a store that refuses it fails CommissioningComplete with nothing committed, and a fabric commit that fails after it writes the previous list back. The credentials are stored in clear, like the fabric's keys, unless the store seals them: whoever reads the database reads the Wi-Fi passphrase ([security model](../security.md#what-the-store-holds-in-clear)) |
| `thermostat_user_interface_configuration.keypad_lockout` (`thermo.DefaultKeypadLockoutSetting`) | `cluster/thermo` | ThermostatUserInterfaceConfiguration's KeypadLockout, when the server is given `Settings`; `ThermostatUIConfig.SettingKey` names another key, which a second endpoint with the cluster needs |
| `thermostat.suggestions.<key>`, `thermostat.overridden_suggestion.<key>` | `cluster/thermo` (`store.ThermostatSuggestionStore`) | a Thermostat endpoint's ThermostatSuggestions (the TLV of the list, hex) and the UniqueID of the entry a manual override holds (decimal, empty for none), written together, when the server is given `ThermostatConfig.SuggestionStore`; `<key>` is the endpoint key the host names, as for its `ThermostatPresetStore`. A start drops the stored entries that name no preset. `Aggregator.Forget` erases them |
| `tls.certificates:<key>`, `tls.endpoints:<key>` | `cluster/tls` | the certificate tables of TlsCertificateManagement and the provisioned endpoints of TlsClientManagement, when the servers are given a `Store`; `<key>` is the server's `Key` |
| `jointfabric.datastore:<key>` | `cluster/jointfabric` | the JointFabricDatastore server's record, when it is given a `Store`; `<key>` is the server's `Key`. It carries the joint fabric's group key sets; sealed under `store.NewSealed` |
| `node.diagreport.index` | the facade | the heads of the node's kept diagnostic reports, newest first, the newest 20 per kind ([Diagnostic reports](diagnostic-reports.md); JSON) |
| `node.diagreport.report.<…>` | the facade | one kept device-side diagnostic report by its id: the full variant, free of secrets, a successful one compact (JSON, schema `go-fabric.diagreport/v1`) |
| `node.diagreport.last_known_good` | the facade | the last-known-good time the startup report's clock check rests on: the build's time at the first start, raised to it when a later release starts (RFC 3339, UTC; [Diagnostic reports](diagnostic-reports.md#startup)) |
| `node.diagreport.running` | the facade | the id, start and window kind of a commissioning attempt running under an armed fail-safe, written at the arm and deleted when its report is kept; a start that finds it keeps that attempt's report as cancelled with the end `restart` (JSON) |
| `store.secret_sealed:<name>` | `store` | the mark `store.AdoptSecretSetting` keeps once the host secret `<name>` is sealed: from then on a clear row of `<name>` is refused, not adopted. Reserved: no Settings write sets it, and it is deleted only with `<name>` |

`<key>` is the endpoint's stable key in `String()` form, the same identity
endpoint numbers are kept under. `Aggregator.Forget` deletes, in one
`DeleteSettings` write, every key above kept under a forgotten key — the
NodeLabel, the ConfigurationVersion, the scene table, the Binding list,
the UserLabel list, the surface digest and the nonvolatile values — so a
device added under the key afterwards starts from its declaration. With
them go, in one `store.EndpointRecords` write, the records the store keeps
under the key in areas of its own: a lock's users, credentials and
schedules, and a Thermostat's presets and suggestions. That is the node's
store: records a host keeps in another store, or under another key than the
endpoint's stable key, are the host's to delete. A lock whose records went
starts from its declaration's when it is mounted, also when it was built
before the `Forget`; a Thermostat server reads its presets and suggestions
when it is built, so build one for a forgotten key after the `Forget`. A
served endpoint, in any partition, whose key or a part key lies in a
forgotten tree is taken off the wire for the erasure and served again
after it, at the endpoint number it had; only a key the batch forgot and
adds again starts with a fresh number, and its parts with it. A part key
that another endpoint serves cannot be forgotten by name
(`ErrUnknownKey`). A host
that keeps scenes and labels itself sets `Config.EndpointState`
(`node.NewEndpointState` is the facade's own), and the `scenes.` and
`bridged_node_label.` keys are then not written.

### Store errors

A change a controller causes is stored with the change: the store write
comes first, and a refused store answers FAILURE and applies nothing — an
attribute write, a scene command's change of the table, a bridged
endpoint's NodeLabel. A scene table the store could not read stays
unloaded: every scene command answers FAILURE and nothing is stored over
the stored table until a read succeeds. The consequences of a change — the
OTA requestor's progress, the scenes a group's or a fabric's removal takes
along — are applied whatever the store answers, logged when it refuses,
and stored with the next change. The rule is stated once, in the package
documentation of `store`.

A node starts on a store that refuses every write (a full disk): it serves what is stored. Each thing it could not write is a warning
(`node.store.write_refused`), and the node writes it once the store takes
writes again, without a restart: after one second, then at growing intervals
of at most five minutes, and once more at `Stop`. Until then a change a
controller makes answers FAILURE, as above. Three starts still need a write
and fail without it: one on a database whose schema is not current, one
that has to undo a commissioning that a restart cut short, and one that has
to finish a factory reset.
That is a disk without a free block whose directory still takes writes, on which
the node ran before. A node on a directory it may not write to, a read-only mount
for one, is not promised to start on a `StorePath`: SQLite needs the `-shm` file
of the write-ahead log there and writes it. A `StoreDB` handle on a file in a
rollback-journal mode starts there too.

A host may use the settings table for its own state, as the reference
daemon does with `blind.position`. Pick a prefix that none of the keys
above use. A host's secret is a `store.SecretSetting`, sealed as the
module's are (the reference daemon's `tlssim.keys` and
`jointfabricsim.key`). A key that becomes a secret after a release wrote
it in clear owes an upgrade step: a sealed store refuses the clear row
through the `SecretSetting` (`store.ErrUnseal`). The owner reads the key
through `store.AdoptSecretSetting`, which adopts the clear row once — it
reads it through the `store.Setting` of the same name, writes it back
sealed together with the mark `store.secret_sealed:<name>` in the same
transaction, and logs the adoption — and marks a row it finds sealed. The
adoption is the store's own (`store.SecretAdopter`, which `store.Store`
has); over a store without it the key is read as it is, adopting nothing — a
wrapper around `store.Store` must forward `AdoptSecret`, or the clear row stays
`store.ErrUnseal`. Once the mark stands, a clear
row is `store.ErrUnseal` again and is not adopted: a value written into
the file in clear later is refused, not taken. The mark bounds the
adoption to once; it is no protection against a writer of the file, who
can delete it as well as the seal canary. Over the Settings port it goes
only with its value: a factory reset that deletes `<name>` deletes the
mark, and a delete of everything under `store.` leaves it. The reference daemon reads
`tlssim.keys` and `jointfabricsim.key` this way
(`examples/reference-bridge/tls.go`, `jointfabric.go`).

*Source: `store/settings.go` (`SettingNodeLabel`, `SettingLocation`, `SettingUniqueID`, `SettingTermsAcceptance`), `node/persist.go` (`rootConfigVersionKey`, `endpointLabelKeyRoot`, `endpointConfigVersionKey`, `scenesKeyRoot`, `bindingKeyRoot`, `rebootCountSetting`, `operationalTimeSetting`, `legacyOperationalHoursSetting`), `node/nonvolatile.go`, `device/held.go`, `node/persist.go` (`countBoot`, `loadOperationalTime`, `storeOperationalTime`, `bindingKey`), `node/root.go` (`rootUserLabelsKey`, `aggregatorUserLabelsKey`), `node/user_labels.go` (`bridgedUserLabelKeyRoot`), `node/node.go` (`settingRotatingIDUniqueID`), `store/ota.go` (`otaRequestorStateKey`), `store/doorlock.go` (`SettingDoorLockCredentialKey`, `settingDoorLockSaved`), `store/icd.go`, `cluster/core/access_control.go` (`aclExtensionSettingKey`), `store/schema.go` (`vidSettingKey`), `cluster/core/operational_credentials_pending.go` (`pendingNOCSettingKey`, `pendingNOCUpdateSettingKey`), `node/surface_stability.go` (`rootSurfaceKey`, `endpointSurfaceKey`), `node/reserve.go` (`endpointReservedKeyRoot`, `forgetPendingKey`), `cluster/core/time_synchronization_features.go` (`timeSyncKeyTrustedTimeSource`, `timeSyncKeyDefaultNTP`, `timeSyncKeyTimeZone`, `timeSyncKeyDSTOffset`), `cluster/core/network_commissioning_wifi.go` (`wifiNetworksKey`), `cluster/thermo/thermostatuserinterfaceconfiguration.go` (`DefaultKeypadLockoutSetting`), `store/thermostat_suggestions.go` (`thermostatSuggestionsKeyRoot`, `thermostatOverrideKeyRoot`), `cluster/tls/persist.go` (`settingCertificates`, `settingEndpoints`), `cluster/jointfabric/datastore.go` (`settingPrefix`), `examples/reference-bridge/persist.go` (`blindPositionKey`).*

`script/docscheck` (`TestSettingsKeysDocumented`) holds the table to the
code: a `SetSetting` call that states its key as a constant fails the
build while the key is not in a table of this page.

## What survives a restart

| Survives | Does not survive |
| --- | --- |
| fabrics, NOCs, keys, ACL | live PASE and CASE sessions (controllers reconnect, with resumption) |
| group keys, group table, Groupcast properties | the event log's events (their numbers continue past the stored ceiling; numbers handed out while the store refused to raise it are given again after a crash in that time) |
| endpoint numbers, labels, ConfigurationVersions, scene tables, bindings, the nonvolatile attributes the module holds (`nonvolatile.` keys), the duration of a running relock or timed on, a lock's running lockout, what a charger was allowed, a running pause or adjustment of an appliance | an open commissioning window (an uncommissioned node opens its own again at `Start`) |
| CASE resumption records | the diagnostic event ring behind DiagnosticLogs |
| the subscriptions the node held when it stopped, on CASE sessions, re-established under their old ids (not on an ICD node, whose controllers re-subscribe on a Check-In) | |
| UniqueID, RebootCount, operational time, OTA default providers | |
| an ICD node's Check-In registrations and ICDCounter | |

A restart does not re-identify the node: UniqueID is pinned, and fabrics
and endpoint numbers are the same.

*Source: `node/node.go` (`New`), `node/node.go` (`Node.Start`), `store/schema.sql` (`matter_server_subscriptions`), `node/security.go` (`wireSecurity`), `bridge/bridge.go` (`AttachSubscriptionStore`), `node/config.go` (`BasicInformation.UniqueID`).*

### Timed states

A lock opened with UnlockWithTimeout, or in any way under AutoRelockTime, and a device
switched on with OnWithTimedOff end that state by themselves, on a timer of
their cluster server. What happens when the server ends first:

- **The process starts again** (also an update that stops the node and starts
  it). The store has the duration. When the host reports that the lock is
  still unlocked, or the device still on, the **whole** duration runs anew
  from there, and then the lock locks or the device goes off. How long the
  node was away is not known without trusting a clock, so nothing is moved
  at the start itself. The state is the one the host reports: a lock whose
  state is not known yet waits for the report. If the first report says
  locked, or off, nothing is left to end, and the duration is dropped. A lock
  first reported unlocked with no duration stored has AutoRelockTime, if set.
- **The endpoint is replaced in the running process**, by
  `Aggregator.Replace` or a reassembly that builds its servers anew under
  the same stable key, whatever the number. The time goes on where it was. One that ran out
  in between ends at once. The replacement waits for a command the device
  still carries out, until its context ends; one that takes longer, or that
  replaces the device itself from inside the host's call, hands its time to
  the new server when it returns. A stop of the node waits in the same way,
  within its own context, and stores the duration before it returns.

StartUpOnOff goes first. Where the server applies it, on an endpoint that is
not bridged, and it is not null, the device stays as StartUpOnOff leaves it
and the duration is dropped. After a start OnTime shows the whole time and
counts down, after a replacement what is left. OffWaitTime is 0 after both:
a guard that kept a sensor from switching the device on again ends with the
server.

The duration is dropped when the state ends, whoever ends it, and a new
command replaces it. Removing the endpoint and a factory reset drop it too.
A store that refuses the write does not fail the command; the node writes
the duration with the next one the store takes, and a process that ends
before that starts with the duration stored last: without the new one, or
with one whose state has ended. A lock or a switch-off the device refuses
keeps its duration, and the next start tries once more; a switch-off refused
after a start already does when the host next reports the device on.

The duration says nothing of when it was stored. An endpoint the host does not
add for several runs keeps the one of the run it was last in; when it comes
back unlocked, or on, that time runs, also when somebody left it so on
purpose. `Aggregator.Forget` drops it. `store.Restore` drops all of them, as
the devices are no longer in the state of the snapshot's moment. An endpoint
without a stable key keeps none over a restart: nothing says that the next
one under its number is the same device. Nor does it hand its time on to a server
in its place while the process runs, which could be another device's.

A host tells the module the state it finds at a start: `lock.StateSource`
with a change notifier (`contract.ChangeNotifier`) or `SetLockState` for a
lock, `Set` for On/Off. A `StateSource` that reports no changes is asked at
the start only.

A host's own cluster server takes part by implementing
`contract.KeptStateKeeper` with a state of the kind `contract.KeptTimed`; the store key and the hand-over between two
servers come with it.

*Source: `contract/kept_state.go` (`KeptStateKeeper`), `internal/timedstate/kept.go`, `cluster/lock/timed.go`, `cluster/onoff/timed.go`, `bridge/kept_state.go`, `node/kept_state.go`.*

### Lockout of a lock

After WrongCodeEntryLimit wrong codes a lock refuses lock and unlock commands
for UserCodeTemporaryDisableTime. Neither a restart nor a new server ends that:

- **The process starts again.** The store has the duration of a lockout that
  was running, and the whole of it runs anew from the start of the lock's
  server, with the count at zero. It lasts as long as it was given, also when
  the two attributes have other values by then, and ends by itself. No clock
  has to be right for it. A node that starts again and again within that time
  keeps the lockout, until it once runs for the whole of it.
- **The endpoint is replaced in the running process**, under the same stable
  key, whatever the number. The new server goes on with the count, with what
  is left of the lockout and with the limit on SetCredential attempts.
- **The device is taken out of the topology and comes back.** It is as if it
  had been there: the count is the one it had, and the lockout has gone on
  by the clock. After a restart in between, a lockout that was running when
  the device left runs whole again, also if it would have ended by then.

The store is written when a lockout begins, before the command is answered,
and when it ends, never for a single attempt. A store that refuses the write
does not end the lockout; the node writes it with the next change, or when it
stops. `Aggregator.Forget` and a factory reset drop it, and the count.
A restored snapshot made during a lockout has it run once more. An endpoint
without a stable key stores none; its number finds the count and the lockout
again until the node stops. At another lock that got the number the lockout
refuses commands for at most 255 seconds. What the host
reports of the lock, a key or a keypad of its own among it, is not concerned.

A host's own cluster server takes part by implementing
`contract.KeptStateKeeper` with a state of the kind `contract.KeptLockout`.

*Source: `contract/kept_state.go` (`KeptStateKeeper`), `cluster/lock/attempts.go`, `bridge/kept_state.go`, `node/kept_state.go`.*

### Sessions of the energy servers

What EnableCharging and EnableDischarging allowed is an instant, not a
duration, and the server of a charger takes it up as it was given:

- **The process starts again.** A direction whose instant is ahead, or that
  has none, is enabled again with its currents; one whose instant has passed
  is disabled. SupplyState follows from that. The host is told once the server
  is served (`energy.EvseStateChanged`), of Disabled too, since its charger may
  have gone on while the process was away: it sets the charger from
  `SupplyState()`. Without a stored record, at the first start of a charger or
  of a database from an earlier release, it is told nothing. SupplyState is
  Disabled then, and a charge that runs is not stopped on a guess; a host that
  wants it stopped does so itself. A node that has no time yet lets a charge go on
  and checks the instant as soon as it has one. A discharge that has an
  instant waits for the time: until then it does not run, so a vehicle is not
  drained past the end its owner set.
- **The endpoint is replaced in the running process.** The new server goes on
  with both directions.
- **The device is taken out of the topology**, forgotten, or the node reset.
  The supply is disabled and the host is told.

A fault and a running charge are not stored: the host reports the state of
its hardware after a start.

The targets of SetTargets are the user's plan and are stored with what was
allowed. They stay over a restart and a replacement, and also when the device is
taken out of the topology; ClearTargets, `Aggregator.Forget` and a factory reset
remove them. The host is told (`energy.EvseChargingPreferencesChanged`) and reads
them from `Targets()`. Stored targets the server would not accept in a command are
left out with a log line.

A store that refuses the write fails none of these commands: the server acts on
the command, which answers success, and the node writes the record with the next
one the store takes. What a process that ends before that leaves is in
[Limits](limits.md#timed-states).

`store.Restore` decides for each stable key. For a device the replaced database
knows, one it has any nonvolatile value of, its record stays, and a missing one
means that there is none: the device is where the commands since the snapshot left
it. For a device it does not know, and when it cannot be read, the snapshot's
record counts. So a restore into an installation made anew brings back the
opt-out and the targets, and a supply until its instant.

A pause or an adjustment DeviceEnergyManagement runs for an energy manager is
a duration, but it does not run anew: it could last longer than the appliance
allows, and the manager's subscription is gone.

- **The process starts again.** The server calls the host's cancel method with
  the cause Offline. The host answers success also when it knows of no such
  session; one it refuses stays stored, and it is asked again when it next
  sets ESAState and at the next start. The end of an adjustment is an event
  with its duration and energy only if the node's time and
  `DemInterruptedEnergy` give both. In a running process too an end whose energy
  the host did not say, because `ApproxEnergyDuringSession` panicked, is no event
  but a warning in the log.
- **The endpoint is replaced in the running process.** The session goes on for
  the time it has left, with its state and cause. What the new server does not
  support ends with the cause Offline.
- **The device is taken out of the topology**, forgotten, or the node reset.
  The session ends with the cause Offline. One the host refuses to end stays
  stored, and the host is asked again when the device returns and at the next
  start; after `Aggregator.Forget` or a factory reset it is not.

The user's opt-out (`OptOutState`) is kept over a restart, a replacement and a
removal, unless the host states one of its own.

*Source: `cluster/energy/evse_kept.go`, `cluster/energy/devicemanagement_kept.go`, `bridge/kept_state.go`, `node/kept_state.go`.*

### Kept states without the facade

A host that assembles a `bridge.Bridge` itself stores the states of
`contract.KeptStateKeeper` itself. The bridge hands a state to the server that
replaces another one, and holds what is left of a device that was taken out of
the topology until its stable key is served again, across a `Stop` as well:

- Before the host calls `Restore` of a new server's state it asks
  `Bridge.HoldsKeptState` for the key, cluster and kind. If that is true the
  bridge gives the server its state, and the stored one is older.
- When a device is gone for good, `Bridge.DropKeptStates` ends what the bridge
  holds of it. As long as the host does not call it, the closed servers stay in
  memory ([Limits](limits.md#timed-states)).
- After a factory reset `Bridge.DropAllKeptStates` does so for all of them.

A `node.Node` does all three, the second in `Aggregator.Forget`.

*Source: `contract/kept_state.go` (`KeptStateKeeper`), `bridge/kept_state.go` (`HoldsKeptState`, `DropKeptStates`, `DropAllKeptStates`).*

## The controller database

A controller keeps its state in the same kind of file. The reference
controller and the quickstart apply `store.Apply` (for the settings table)
and `sqlstore.Apply`:

| Where | Holds |
| --- | --- |
| `matter_settings` `controller.ca` | the CA: root certificate, root key, certificate counter (JSON, matter.js field names) |
| `matter_settings` `controller.ca.fabric` | our fabric: fabric id, root node id, IPK, index, label, our key and NOC |
| `matter_settings` `controller.dcl.trust` | the DCL trust store (reference controller, with `--dcl prod`; `controller.dcl.trust.testnet` with `--dcl testnet`) |
| not in the database: `controller/dcl.CertificateOptions.CRLStore` | the revocation lists in use per issuer, and the day each issuer was last asked about; the reference controller keeps them in the directory `<db>.crls/` (`dcl.DirectoryCRLStore`) |
| `matter_settings` `controller.ota.consents` | the OTA update manager's consents, with `Config.OTA`: peer, target, transfer options, the time a failed update failed (JSON; no key while there is none) |
| `matter_settings` `controller.ota.available` | the updates the OTA update manager's checks found, with `Config.OTA`: peer, the update's details, the node's version it was found against, when, whether the finding check asked the ledgers only, the last failed check of its product (JSON; no key while there is none) |
| `matter_settings` `controller.diagreport.index` | the heads of the kept diagnostic reports, newest first, the newest 20 per kind ([Diagnostic reports](diagnostic-reports.md); JSON) |
| `matter_settings` `controller.diagreport.last_known_good` | the last-known-good time the startup report's clock check rests on (RFC 3339, UTC; [Diagnostic reports](diagnostic-reports.md#startup)) |
| `matter_settings` `controller.diagreport.report.<…>` | one kept diagnostic report by its id: the full variant, free of secrets, a successful one compact (JSON, schema `go-fabric.diagreport/v1`) |
| `matter_client_values` | each paired node's attribute values, as TLV |
| `matter_client_versions` | each stored cluster's DataVersion |
| `matter_client_entries` | each node's own entries, apart from its attribute values so no reported attribute can reach one: `settings` (disabled, auto-subscribe, default subscription), `record` (the commissioning record) |
| `matter_client_entries`, `icd.keys` and `icd` | each node's ICD Check-In registration: the key and the pending key in `icd.keys` (a secret), counter state, monitored subject and client type in `icd` |
| `matter_client_entries`, `onboarding.code` and `onboarding` | a node's onboarding code, when kept (`Config.KeepOnboardingCodes`) or attached: the code in `onboarding.code` — a secret, like the keys above — its source, the time and the checks it passed in `onboarding` |
| `matter_metadata`, `store.seal_scrub_owed` | set while the file owes a scrub: of an erase, of a sealing, of a secret adopted with `store.AdoptSecretSetting`, or of a root key `controller.Config.CAKey` took out of the database (`store.Store.ScrubOwed`) |
| `matter_client_metadata` | the registry's marks: `sqlstore.seal_scrub_owed` while a sealing's scrub of the file has not finished (`sqlstore.NewSealed`, `Store.ScrubOwed`), the seal canary `sqlstore.seal_canary`, its sealed value in `data` (v3), and the registry's schema version `sqlstore.schema_version` |

The two `controller.ca` keys are `ca.SettingStore`'s default; another
`Key` moves both. The controller keeps one CASE resumption record per node
in `matter_resumption`, so a restarted controller resumes instead of
running full CASE. With `controller.Config.Sealer` the CA, the fabric, the
resumption records, the group key sets, the kept onboarding codes and the
ICD keys are sealed ([security](../security.md#sealing-at-rest)).

*Source: `controller/ca/persist.go` (`SettingStore`, `DefaultSettingKey`), `controller/client/sqlstore/sqlstore.go` (`Store`, `New`), `controller/client/sqlstore/schema.sql` (`matter_client_values`, `matter_client_versions`, `matter_client_entries`, `matter_client_metadata`), `controller/client/entries.go` (the entries), `examples/reference-controller/cli/stack.go` (`dclTrustKey`, `selfKey`, `groupKeyPref`), `examples/reference-controller/README.md` (The database), `node/client.go` (`NewStoreResumption`).*

## A missing database

`node.New` and `controller.New` set up whatever database they are given. One
that is missing or empty therefore starts a new installation: no fabric, new
endpoint numbers, and on a controller a new certificate authority, which no
device paired before belongs to. Both log that at Warn
(`matter.node.store.new`, `matter.controller.fabric.new`), and the start
report carries it (`store.new`). A first start logs it too; on an
installation that ran before, stop, and put the database back before
anything is paired.

A host that knows it ran before asks for the database it had:

```go
cfg.Store = node.StorePath{Path: path, MustExist: ranBefore} // node.Config
cfg.DB, cfg.DBMustExist = db, ranBefore                      // controller.Config
```

`New` then fails with `store.ErrNoStore` (diagnosis
[`store-missing`](troubleshooting.md#store-missing)) and sets nothing up. A
store that was reset or erased counts as one that exists. Keep the sign
that it ran outside the database, or the two are lost together. A host whose
own migration tool creates the tables asks `store.Inspect` before the tool
runs, as afterwards the tables are there either way.

## Schema changes

Each schema ships three ways:

- **`Apply`** runs the whole DDL. It is idempotent and safe on every boot,
  and it writes only what the database lacks: a current one opens on a full
  or read-only disk too.
  `store.Apply` then runs `store.Upgrade`, which rebuilds what an
  idempotent `CREATE` cannot change (the v3 rebuild of
  `matter_group_key_map`, v8's added columns) and moves data an earlier
  release kept elsewhere (the VID settings into `matter_fabrics`). A host
  that runs `Migrations()` with its own tool calls `store.Upgrade` after it,
  for the moves: after all the steps, never before one, as a step that adds
  a column `Upgrade` already added fails with "duplicate column name". On a
  database that lacks tables of the schema `Upgrade` is
  `store.ErrSchemaIncomplete`, names them and writes nothing. `sqlstore.Apply` likewise runs
  `sqlstore.Upgrade`, which adds v2's seal mark to `matter_client_values`
  and v3's `data` column, the seal canary's, to `matter_client_metadata`,
  and runs v4, which moves the nodes' own entries out of
  `matter_client_values` into `matter_client_entries` (the values a v3
  release sealed move with the next `sqlstore.NewSealed`, which opens them
  under the key it checks on the canary). The registry has a schema
  version of its own (`sqlstore.SchemaVersion`), stamped and refused as the
  store's is; `controller.New` asks for both before it writes either
  (`sqlstore.CheckSchema`), so a database it refuses stays as it was.
- **`Migrations()`** returns the same schema as versioned steps (`v1`,
  `v2`, …), each with `Up` and `Down`, for a host that runs its own
  migration tool. A released step never changes. Pin
  `len(Migrations())` and the last version, so the next release's new step
  fails the pin at the dependency bump instead of at a live write. The
  last step is stamped into the database (`store.SchemaVersion`); a release
  whose own is lower refuses it (`store.ErrSchemaNewer`), so take a
  [backup](#backup) before the update. `v3`'s
  `Down` is lossy; `v8`'s rolls every pending fabric back first (an
  uncommitted AddNOC's fabric is deleted, which needs the foreign-key
  pragma for its cascade) and writes the VID data back into the settings.
- **`SchemaFingerprint(db)`** hashes the module's tables and indexes as
  SQLite records them. Compare it with the value the CHANGELOG records for
  the release to know your tables match. A host's own tables and indexes
  do not change it.

| Package | `Schema`/`Apply` | `Migrations` | `SchemaFingerprint` |
| --- | --- | --- | --- |
| `store` | yes | yes | yes |
| `controller/client/sqlstore` | yes | yes (its own list) | yes |
| `endpoint/sqlitestore` | yes | yes (its own list) | yes |

The schemas are independent and can be applied in either order.

*Source: `store/schema.go` (`Schema`, `Apply`, `Upgrade`), `store/migrations.go` (`Migration`, `Migrations`, `SchemaFingerprint`), `controller/client/sqlstore/schema.go` (`Schema`, `Apply`, `Upgrade`, `Migrations`, `SchemaFingerprint`), `endpoint/sqlitestore/sqlitestore.go` (`Schema`, `Apply`), `endpoint/sqlitestore/schema.sql`.*

## Backup

The module writes a consistent copy of a running store
(`node.Node.SnapshotStore`, `controller.Controller.SnapshotStore`,
`store.Snapshot`, [below](#hot-backup-of-a-running-node)) and puts one back
(`store.Restore`, [below](#restoring-a-snapshot)). Around the two, `store/backup`
keeps a data directory restorable that a file-level tool archives
([below](#backup-of-a-data-directory)); the archiver itself is the host's. What a
backup has to respect:

- **The file holds private keys.** The node's operational keys — unless
  a host's operational keystore (`node.Config.OperationalKeystore`) keeps
  them, in which case they are not in the file — and the controller's CA
  key are stored unencrypted, unless the store seals
  them (`store.NewSealed`; for a controller `controller.Config.Sealer`,
  [sealing at rest](../security.md#sealing-at-rest)). The store's documentation leaves file-system protection to the
  operator. Protect the database and every copy of it like the keys — and,
  under a sealer, keep the sealing key out of the backup.
- **Copy a consistent state.** Stop the node first, or back up the
  snapshot the node writes ([hot backup](#hot-backup-of-a-running-node)).
  Copying the file of a running node can catch a write half-done. A copy of
  a stopped or killed node takes the `-wal` along with the file.
- **Run one copy at a time.** A restored database is the same node: the
  same fabrics, the same operational identity. Two running copies answer
  as one node under one identity.
- **Restore with `store.Restore`.** It raises the numbers that must not go
  back. A copy put in place by hand goes on with the numbers of its moment,
  which the store has used since; [below](#what-a-restored-copy-means) is what
  that does.

**What belongs to a backup.** The database is not everything a restore on a new
machine needs:

| What | Where it is | Without it |
| --- | --- | --- |
| the database | a snapshot of it | every pairing is lost |
| the sealing key | where the host's `Sealer` reads it | a sealed copy does not open (`store.ErrUnseal`). Keep a copy of the key, but not in the same place as the backup |
| a controller's CA key (`controller.Config.CAKey`; the file of `controller/ca/keyfile`, or the HSM or KMS) | outside the database | the controller cannot issue a certificate for its fabric: every device has to be paired again |
| a controller's operational key, when a signer holds it (`commissioner.FabricConfig.OperationalSigner`) | with the signer | the controller's identity does not load |
| a node's operational keystore (`node.Config.OperationalKeystore`) | with the host | the fabrics do not load. Back it up at the same moment as the database: a keystore that took an UpdateNOC since holds another key than the copy's certificate names, and that fabric does not load |
| the host's own configuration and device list | with the host | the bridged devices keep their numbers only under the same stable keys |

What may be missing: the revocation lists (`CRLStore`) and OTA images, which are
fetched again.

*Source: `groups/counter.go` (`GroupDataCounterKey`, `dataCounter`), `store/doc.go` (package doc, Secrets at rest), `store/schema.sql` (`matter_node_identities`), `store/seal.go` (`NewSealed`), `examples/reference-controller/README.md` (The database).*

### Hot backup of a running node

`node.Node.SnapshotStore(ctx, path)` writes a consistent copy of the
node's store to `path` while the node runs; `controller.Controller.SnapshotStore`
does the same for a controller's database, and `store.Snapshot(ctx, db, path)`
for any SQLite handle a host holds. What the copy is:

- **One moment.** The copy is SQLite's `VACUUM INTO` on one connection of
  the store's pool: one read transaction, so the file holds the whole
  database as of one moment — the credential store (fabrics, operational
  keys, ACL, groups, persisted subscriptions, settings) and the endpoint
  numbers, which share the file.
- **No writer fails.** Under the write-ahead log, which `StorePath` and
  `controller.OpenDB` use, the writers commit while the snapshot reads; on a
  handle in a rollback-journal mode a commit waits for the read to end under the
  5 s busy timeout `store.OpenSQLite` sets. A commissioning, a label write or a persisted
  subscription during the snapshot does not fail
  (`TestSnapshotStoreUnderWriteLoad`, `TestSnapshotWritersDoNotFail`). That
  holds when every connection of the pool has a busy timeout and the pool
  has a connection for a writer beside the snapshot's: a `StoreDB` handle
  the host limited to one open connection (`SetMaxOpenConns(1)`) makes a
  writer wait for the pool until its context ends. In the rollback-journal
  mode a writer's wait is bounded by the busy timeout: snapshots taken back
  to back without a gap can keep a writer past it on a loaded machine
  (measured under `make race`); a backup takes one snapshot.
- **Compacted.** The copy is the database rebuilt without its free pages:
  it holds no bytes of rows deleted before it.
- **Sealed stays sealed.** A store under `Sealer` is copied as it is; the
  copy opens only with the same sealer (`node.ErrUnseal` under another).
- **Atomic.** The copy is written to a temporary file beside `path`
  (`<name>.tmp-<digits>`, mode `0600`), synced, renamed onto `path` —
  replacing a file there — and the directory synced. A reader of `path`
  sees the former file or the whole copy. A failure before the rename
  removes the temporary file and leaves `path` as it was; a failure of the
  directory's sync comes after the rename, and the copy is then at `path`,
  complete, with only its directory entry perhaps not yet on the disk.
  Temporary files of `path` that a process killed during a snapshot left
  behind are removed by the next snapshot of the same `path`; run one
  snapshot of a path at a time (the node's own calls are serialised). The
  directory must exist.
- **Never onto the store.** A `path` that names the store's file or one of
  its companions (`-wal`, `-shm`, `-journal`) — also through a symbolic
  link or a relative path — is `store.ErrSnapshotTarget`.
- **Which stores.** `StorePath` and `StoreDB` without overrides; on a
  `StoreDB` the snapshot only reads the host's handle. A `StorePorts` node,
  or one with a `Credentials` or `Endpoints` override, keeps its state
  elsewhere and is `node.ErrSnapshotUnsupported`: the host backs those
  stores up itself. A `StorePath` node after `Stop` has closed its file
  (`node.ErrStopped`); back up the stopped file directly.
- **Lifecycle.** `SnapshotStore` waits for a `Start`, `Stop` or
  `FactoryReset` in progress, and a `Stop` waits for a snapshot. Called
  from a callback the node runs inside `Stop` or `FactoryReset`, it waits
  for the lifecycle that waits for the callback and returns only when its
  context ends.

**The copy is outside the erase promise.** A snapshot is a copy like any
backup: `Node.FactoryReset` and `Controller.Erase` erase the store, not a
snapshot of it, and the fabrics and keys in a snapshot that is left lying
around survive the reset. A host that resets a node deletes its snapshots
itself.

A host whose data directory is archived as a whole, by a supervisor or a
file-level tool, uses the package of the [next section](#backup-of-a-data-directory)
instead of calling these itself.

*Source: `store/snapshot.go` (`Snapshot`, `ErrSnapshotTarget`), `node/snapshot.go` (`Node.SnapshotStore`, `ErrSnapshotUnsupported`), `controller/snapshot.go` (`Controller.SnapshotStore`), `store/snapshot_test.go`, `node/snapshot_test.go`.*

### Backup of a data directory

`store/backup` is for a daemon whose whole data directory is archived by something
that copies files: the supervisor of a Home Assistant add-on, a cron job, `rsync`. The
archive may be made while the daemon serves, after it stopped, after a start that failed
or after a kill, and each of them starts again. The package serves the stores of a node
and of a controller alike, and plain files of the host that belong to them.

**What goes into the archive.** Everything in the directory but `backup.Excludes()`:

| Left out | Why |
| --- | --- |
| `not-in-a-backup`, `not-in-a-backup.begun` | the marker, and the file it is made in: a start writes it, and a directory without it comes out of an archive. **An archive that holds the marker starts from the torn live files** |
| `*-shm`, `*.lock`, `*.pid`, `*.tmp-*`, `*.part-*` | the index of a log, the lock of an open store and that of the directory (Windows lets nobody read one), the holder's process id, temporary files |
| `set-aside*`, `before-migration` | copies that are a way back on this machine alone |

The live stores stay in the archive, **with their `-wal`**: after a kill it holds
confirmed writes that the file lacks. A repository whose exclusion list lives in a file (an
add-on's `config.yaml`) holds that list to `Excludes()` in a test. A pattern is matched
with the end of a path, name by name. How the archiver matches its patterns, and when it
runs its hooks, is to be verified with it.

**The steps of the host.**

```go
set := backup.Set{
	Stores: []backup.Store{{Name: "node.db", Former: "node.db.snapshot"}, {Name: "controller.db"}},
	Files:  []backup.File{{Name: "settings.json", Check: checkSettings}},
}
data, decisions, err := backup.Begin(ctx, dir, set) // before any store is opened
if err != nil {
	return err // nothing is open; errors.Is(err, backup.ErrMismatch) below
}
for _, d := range decisions {
	log.Info("store", "name", d.Name, "from", d.Source, "why", d.Reason,
		"err", d.Err, "numbers", d.NumbersErr, "no_copy", d.CopyErr,
		"mode", d.ModeErr, "dropped", d.Dropped, "not_dropped", d.DropErr,
		"aside_in_clear", d.AsideInClear)
	if d.Err != nil || !d.Store {
		continue // do not open a refused store: the role would set a new one up in it
	}
	// Build the role on node.StorePath or controller.OpenDB, with MustExist unless
	// d.Reason is backup.New. Then, once it is built:
	dropped, err := data.Opened(ctx, d.Name)
	if len(dropped) > 0 || err != nil {
		log.Warn("copies of the store", "name", d.Name, "dropped", dropped, "err", err)
	}
}
```

1. **At start: `Begin`**, before a store is opened. It decides for each file, restores
   what a snapshot wins for, and writes the marker. Start the roles whose `Decision.Err`
   is nil.
2. **After each role is built: `Opened`,** also for a store that was not there at the start:
   a new one, or one the daemon makes later and `Begin` was not told of. The marker then lists
   it, and the next start finds it `Running`.
   Without the call, or when the daemon ends before it, the numbers of that store rise once.
   So they do when a further `Begin` of the process, which does not name the store, comes
   between its making and the call. A store that is deleted without `Forget` can cost a later
   one the step as well: the new file may get the number the file system had given the old
   one, and then looks like it, renamed.
   Until the call each start tells again what was restored, with the same `Reason`: the daemon may have ended before it logged the decisions.
   Once the roles are up, call `Forget` for each store and file that the settings no longer
   name and that is gone: a store deleted without it makes each backup incomplete, and a
   restore brings its older copy back.
   `Opened` removes what the store was restored from. For
   a store `Begin` refused it is `ErrRefused` and removes nothing. Of a store that is sealed
   it also removes the copies in clear, and names them ("Keys" below).
3. **Before the copy: `Take`**, with the stores and the plain files of the moment: the
   `SnapshotStore` of each running role, `data.Closed(name)` for a store no role has open,
   and the `File` of each plain file. That is every store and file the directory has, those of
   a role that is switched off included: one that is left out is named in the error, with
   `ErrLeftOut`. Is it gone for good, call `Forget` for it. `Take` writes `backup-snapshot/`
   beside the live stores. An `*backup.IncompleteError` says that the snapshot stands and that
   something is missing in it; it names each store and file. Go on with the copy, log each as
   an error, and tell whoever reads the backup's result.
   With any other error (no store could be copied, the disk is full, the context ended)
   fail the backup: there is no new snapshot, and that of an earlier backup, where there is
   one, stays. Nothing waits for a `Take` that runs; a second one is `ErrTaking`, and
   a `Forget` or `Remove` meanwhile makes it fail. Ask `errors.As` for the `IncompleteError`
   before `errors.Is` for a context error: it unwraps to the reasons of its stores, and one of
   them may be the deadline of a `Snapshotter` alone.
   Until the archiver is through, no further `Take`, no `Remove` and no new start of the
   daemon: it would read the manifest of one snapshot and the files of another, and that
   archive is `ErrMismatch`.
4. **After the copy: `Remove`**, and once more when the daemon ends, after its stores
   closed. Call it after a `Take` that failed as well: of the earlier snapshot it then leaves
   the copies of the stores that `Take` has no good copy of.
5. **After a factory reset, or when a node is deleted: `Forget(name)`.** It takes the name
   off the marker, so that an old file that comes to lie under it is not taken for the
   daemon's own; after a reset in place call `Opened` once the role is up again, or the numbers
   of the store rise once. It removes the
   store's copies from every folder. They hold its keys. `Forget` unlinks the files and does
   not overwrite them: the blocks are the file system's. Call it before the reset as well:
   when the daemon ends between the reset and the call, nothing tells the next start that
   the copies are to go. A `Forget` that was cut short itself is ended by the next start. A reset that was itself cut short needs no call: `Begin` sees it,
   and removes the copies before the role ends it.

```go
stores := map[string]backup.Snapshotter{"node.db": n.SnapshotStore, "controller.db": data.Closed("controller.db")}
err := data.Take(ctx, stores, []backup.File{{Name: "settings.json", Check: checkSettings}})
var incomplete *backup.IncompleteError
if errors.As(err, &incomplete) {
	for _, m := range incomplete.Missed {
		log.Error("not in the backup", "name", m.Name, "err", m.Err, "older_copy", m.Kept, "given_up", m.Dropped)
	}
} else if err != nil {
	return err // the backup has failed
}
```

An archive made without the two hooks is whole too while the daemon is down. While it
serves, only the snapshot is, because a copy of a file that is being written is none.

**What `Begin` decides.** "Sound" is the check of `store.Restore`, and for a plain file
the host's `Check`.

| Marker | Snapshot | Live store | The store starts from | `Reason` |
| --- | --- | --- | --- | --- |
| yes | none | there | the live one | `Running` |
| yes | any | sound | the live one: the hook after the copy did not run | `SnapshotLeft` |
| yes | any | sound, and an older copy somebody put there | the live one; its numbers are raised. Log a warning | `PutBack` |
| yes | sound | missing or empty | the snapshot | `RestoredInPlace` |
| yes | sound | damaged | the snapshot; the live one is set aside. Log an error | `RestoredOverDamaged` |
| yes | unsound, or without the store | missing or damaged | nothing: refused, and unchanged | `Refused` |
| yes | any | an older copy beside the log of the former store | nothing: refused, and unchanged | `Refused` |
| yes | none | missing or empty | nothing: the role sets a new one up, or refuses with `MustExist` | `Missing` |
| does not list the store | any | missing | nothing: a store that is new here | `New` |
| any | any | its lock cannot be had: a symbolic link that leads nowhere, a folder under the name of the lock | nothing: refused, and unchanged; where a snapshot is to restore the store `Begin` fails instead | `Refused` |
| does not list the store | none | sound | the live one; its numbers are raised | `AtRest` |
| does not list the store | none | damaged | nothing: refused, and unchanged | `Refused` |
| no | sound | any | the snapshot; the live one is set aside | `Restored` |
| no | sound, without the store | sound | the live one, made between the snapshot and the copy, or missed by `Take`; its numbers are raised. Log a warning | `NotInSnapshot` |
| no | sound, without the store | damaged | nothing: refused, and unchanged | `Refused` |
| no | sound, missed the store | missing | nothing: the role refuses with `MustExist` | `Missing` |
| no | sound, with an older copy of the store | sound | the live one; its numbers are raised. Log a warning | `NotInSnapshot` |
| no | sound, with an older copy of the store | missing or damaged | the older copy, of `Decision.SnapshotTime`; a damaged live one is set aside. Log an error | `RestoredOlder` |
| no | not what its manifest says | any | `ErrMismatch` for the whole directory, and nothing is changed | - |
| no | none | sound | the live one: an archive of a daemon at rest, or the first start with this package; its numbers are raised | `AtRest` |
| no | none | damaged | nothing: refused, and unchanged | `Refused` |
| no | none | missing | nothing: a new installation | `New` |

The marker lists the stores a start has taken over, and answers for those alone. It lists a
store only while there is one: a name whose file was missing or damaged at a start goes off,
and what lies there later is checked and raised. A store
that is named later, because its role was switched off or the host calls `Begin` once for
each role, is checked and raised by the start that names it first. All `Begin` of one process
on a directory share what they know: a backup one of them makes is the others' as well. Of a store it lists,
without a snapshot, `Begin` does not check the live file: there is nothing to take in its
place, and the role's own open refuses a damaged one.

A plain file that is not there is `New` at every start until one, or a `Take`, has seen it, and
`Missing` from then on: an optional settings file nobody has written yet is no reason for a
warning, and one that is gone is.

`Store.Former` names the snapshot an earlier recipe of the host left beside the store
(`node.db.snapshot`). Where no snapshot of the package has the store, it is taken as one of
the package's own would be: for a live store that is missing or empty (`RestoredFormer`),
and for a damaged one, which is set aside (`RestoredFormerOverDamaged`, log an error). It is
checked whole first; where it is unsound too, the store is refused, both files stay as they
are, and the refusal names both. It goes with `Opened`.

A live store counts as damaged only where SQLite finds the file so; a row that breaks a
`CHECK` of the host's is none. One that cannot be read for
another reason, a missing permission or an I/O error, is refused, and nothing takes its
place; one of a newer release or sealed with another key is whole, and its role refuses it.

A start from an archive decides for everything the snapshot names, whether the host names
it or not: a file that was given to `Take` alone comes back too, without a `Check`, and its
decision is among those of `Begin`. In the daemon's own directory a file the host does not
name is not looked at.

**What to know.**

- **Numbers.** Each snapshot is put in place with `store.Restore`
  ([below](#restoring-a-snapshot)): no number goes back, and what it says about a restored
  copy holds here. A live store taken without the marker may be an older one too, and the
  file does not say so. `Begin` therefore raises its numbers by the same step, in the store
  itself; timed states and sessions stay. `Decision.NumbersErr` says that this failed: the
  store starts with the numbers it has, and the next start tries again.
- **The first start of a release with this package** finds no marker either, and raises the
  numbers of each store by that one step, all those [below](#restoring-a-snapshot):
  controllers see a gap in the event numbers and read the configuration again, because the
  ConfigurationVersions of the node and its bridged devices rise by 1000; a device added
  later gets an endpoint number 1000 further on; the counters of Check-In and group messages
  rise by 2^20, that of the Rotating Device Identifier by 1000, and the serial numbers of a
  controller's certificates by a number drawn. From then on the marker lists the store, and a start changes no number.
- **One step for each restore.** However often a start is cut short or fails at a later
  file, the numbers rise once: the decision has a name, which is written into each store
  with its new numbers.
- **A store put back by hand.** Each start draws a name for each store and writes it into
  the store and into the marker. So a start sees that somebody replaced the file of a
  listed store by an older copy while the daemon was stopped: it checks the file whole,
  raises its numbers once, and says `PutBack`. A file `store.Snapshot` wrote says itself
  that it is a copy, whichever run it is of. A copy beside the `-wal` or `-journal` that
  the former store left after a kill is `Refused` until that file is removed, and nothing is
  changed: SQLite would mix the two. To put back a copy that has a log of its own, open it
  elsewhere first with SQLite, which ends the log, and take the one file. Two things stay unseen. One is a plain copy of
  the file (`cp`) made while the daemon ran and put back before the next start: it has the
  name of that run, and the numbers of its moment. The other is the time in which the name
  could not be written, on a full disk for instance, until a start can. `store.Restore` is
  the way to put a copy back: it also removes the log of the former file, and compares the
  numbers with those of the former store. An old file without the mark of a copy that is
  put there while the daemon runs and is then told with `Opened` is taken for one the
  daemon made, unless a `Begin` of the process saw it first.
- **Empty the directory before a restore.** An archive laid over a live directory leaves the
  marker there, and the start then takes the live files, which may be the torn copy.
- **What the directory knows.** `Directory.Entries` lists the stores and plain files the
  package knows there, and whether each still lies in it: one that does not was deleted
  without `Forget`, or lost. `backup.CheckName` tells before a start whether a name can be a
  store's; one that cannot, as `Excludes` leaves it out for instance, fails the whole `Begin`.
- **Look before `Begin`.** It leaves a `<store>.lock` for each store it was given, one that
  does not exist included. A host that takes such files for the sign of an earlier run looks
  before the call.
- **Modes.** `Begin` takes the access of others from each store it takes over (`0600`) and
  from the snapshot folder it finds (`0700`), whatever the archiver gave them. It follows no
  symbolic link out of the directory. `Decision.ModeErr` says that it failed; the store
  starts. A plain file that is restored has the mode `0600`, a live one keeps its own. What
  is restored belongs to the daemon's user.
- **A cut start** is made up for by the next one, wherever it ended; the package's
  documentation says what holds after each step.
- **`set-aside/`** has the live files restores replaced, a folder for each store and plain
  file. Each is kept until the same one is restored again, or `Forget` is called for it. What it is good for depends on how the archive was restored.
  In a directory that was emptied first, as it should be, it holds the archive's own live
  files, which may be torn, and **is no way back to the stores from before the restore**;
  those went with the emptying, `before-migration/` too. Who may want them back copies the
  directory first, with the daemon stopped.
- **`before-migration/`** has one copy of each store from before its schema was last
  migrated, under the versions it holds (`node.db/store-v12.db`). `Begin` makes it. A
  schema goes one way: to go back to the earlier release, put this copy in place with
  `store.Restore`. While a migration has not ended, a store that was written since the copy
  gets a second one beside it at the next attempt (`store-v12.latest.db`): `Begin` keeps a
  hash of the file and compares. The first is the store no step of the migration has touched;
  the second has what the earlier release wrote after a failed update, or is a store half way
  through. `Decision.Copy` names the newest. Without room on the disk there is no copy, `Decision.CopyErr` says so,
  and the migration goes on.
- **`ErrMismatch`.** The archive is incomplete or was changed. Restore it again, or take
  an earlier one. Who knows that the live stores in it are whole, because the daemon was
  down when the archive was made, removes `backup-snapshot/` and starts again.
- **The snapshot can be older than the live store** in an archive made while the daemon was
  down, when an earlier backup's second hook had not run. The snapshot wins; the newer store
  is in `set-aside/`.
- **A store that could not be copied.** Its last good copy is not lost to the backups that
  follow: where an earlier snapshot still lies in the directory, `Take` carries the copy over
  into the new one (`Missed.Kept` is its time). It does so for a store it was not given as
  well (`ErrLeftOut`), also when the file is gone: whoever deleted the store calls `Forget`.
  A copy that cannot be read at the moment goes along unread, by a hard link or a rename, and
  `Missed.Err` says so; one that is not the file that was written, or holds in clear what the store has sealed since, is given up
  (`Missed.Dropped`). `Remove` leaves such a copy in place, and `backup-snapshot/` with it,
  until a `Take` copies the store again, a start opens it or `Forget` gives it up. After a
  backup whose second hook ran there is no earlier snapshot, and the last good copy is in the
  archives: `Missed.Kept` is then zero.
- **A backup that failed.** `Take` may end before it has come to a store, or after it found one
  damaged. What the earlier snapshot has of a store it did not copy may then be the last good
  copy, so `Remove` leaves it, as an older copy with its own time. It goes when a `Take` copies
  the store, when a start finds the live file whole and the store opens, or with `Forget`.
- **One process for a directory.** `Begin`, `Take` and `Remove` of another process are refused
  with a `*store.LockError` while one of them works, by the lock `backup-snapshot.lock`, where
  the operating system has one (`store.LocksInstances`). Between the calls nothing keeps a second
  process off but the locks of the open stores: what one process knows of the directory the
  other does not, so let one alone call the package.
  A daemon that is restarted quickly can meet the former process still inside its `Take`:
  `Begin` is then the `*store.LockError`, and is to be tried again after a moment.
- **An archive put under a running daemon.** The marker is gone then, and `Take`, `Opened`,
  `Forget` and `Remove` return `ErrNotBegun` and change nothing: the next start takes the
  archive's snapshot. Stop the daemon before a restore all the same, for its open stores write on.
- **A `File.Check`** judges the bytes it is given and calls nothing of the package: `Begin` asks
  it while it holds the directory, and would wait for itself.
- **A refused store.** What the snapshot holds of it may be its last copy. `Remove` leaves
  that in place, and `Take` carries it over as it is, damaged or not, and names the store in
  its `IncompleteError`: the others are backed up. Where the manifest cannot be read nobody can tell what
  the last copy is, and `Take` fails with `ErrRefused`. Both end when a start takes the store
  or `Forget` gives it up. The same goes without a restart: where a store
  is damaged while the daemon runs and the manifest of an earlier snapshot cannot be read, each
  `Take` fails and `Remove` leaves the folder. Call `Forget` for the damaged store, then
  `Remove`: its copy is given up, and the next `Take` has the others.
- **A store that is refused though it ran before.** The check of a store that is taken over is
  SQLite's `integrity_check`, which finds damage an open does not. The file is as it was, and
  each start checks it again. The ways out: restore an earlier archive; or put a sound copy in
  place with `store.Restore`, from a backup, or one SQLite's own tools rebuilt from a copy of
  the damaged file; or, when the store is given up, move the file away with its `-wal`, call
  `Forget`, and set the role up anew.
- **Room for a backup.** While `Take` runs, the disk holds the earlier snapshot, if there is
  one, and the new one. Where that is too much, call `Remove` first.
- **A full disk** does not keep a daemon down whose stores are its own. The marker is then
  written by the next `Take`, and the numbers are raised by the next start. A restore needs
  the room: `Begin` fails, and goes on once there is some.
- **Keys.** Every copy holds the stores' keys; the folders are their owner's alone (0700).
  Once a store is sealed (`node.StorePath.Sealer`, `node.StoreDB.Sealer`, `controller.Config.Sealer`), no copy in clear
  stays in the directory: `Opened` removes those in `before-migration/` and `set-aside/` and
  `Store.Former`, and returns their names; a later `Begin` removes what is left and names it in
  `Decision.Dropped`, or says in `Decision.DropErr` why it could not. A copy that cannot be
  read goes as well, but for the damaged file a start has just set aside in the place of which
  an older copy started: what was written last is in it alone. It stays until the store has opened and the process after that began, and
  `Decision.AsideInClear` says that it may hold secrets in clear: copy it elsewhere, or remove
  it. This is about stores: a plain file in `set-aside/` stays as it is, and a host that keeps a
  secret in one calls `Forget` for the file. The snapshot of a backup that runs while a store is sealed for
  the first time keeps its copy in clear until `Remove`. The same holds for copies with the root key once `controller.Config.CAKey`
  keeps it. **That ends the way back to the release or the configuration without sealing**: who
  wants to keep it copies the directory elsewhere before. An archive made before the sealing
  keeps its secrets in clear. For a key that leaves a store in another way, `Forget` is the
  way.
  The sealing key does not belong into the archive.
- **Windows** has the limits of `store.Restore`: directories are not synced there.

*Source: `store/backup` (package doc, `Begin`, `Directory`, `Excludes`), `store/backup/begin_internal_test.go`, `store/backup/take_internal_test.go`, `store/backup/migration_internal_test.go`, `store/backup/numbers_internal_test.go`, `store/backup/takeover_internal_test.go`, `store/backup/missed_internal_test.go`, `store/backup/announce_internal_test.go`, `store/backup/oldcopy_internal_test.go`, `store/backup/process_internal_test.go`, `fabrictest/backup_test.go` (`TestAnArchiveStarts`).*

### Restoring a snapshot

`store.Restore(ctx, snapshot, path)` puts a copy of a snapshot in the place
of a store's file, for a node and for a controller. Call it while the role is
stopped and its handle closed, as the user the daemon runs as: the restored
file belongs to the user that restores it, mode `0600`.

Do not copy or rename the file into place by hand. A process that was killed
leaves the database's log or journal behind (`node.db-wal`,
`node.db-journal`), and a power cut does too. SQLite does not see that it
belongs to another file: it plays it into the restored one at the next open,
and the store is damaged or mixes two moments. Who has to do it by hand
removes `<file>-wal`, `<file>-shm` and `<file>-journal` first and keeps a
second copy of the backup.

What `Restore` guarantees:

- **The former companions go** before the restored file takes its place.
- **Checked first.** It copies the snapshot and runs SQLite's integrity check
  on the copy before it touches the former store. A file that is damaged,
  empty, no database, or has a `-wal` or `-journal` of its own beside it is
  `store.ErrSnapshotUnsound`; one a newer release wrote is
  `store.ErrSchemaNewer`. One made while a [factory reset](operations.md#factory-reset)
  was under way is `store.ErrSnapshotResetPending`: the next node on it would
  finish the reset. The former store is then as it was. A file put in place by
  hand is not checked, and such a copy is erased at the next start.
- **Never into a running store.** It takes the store's instance lock: a
  store that is open, in this process or another, is `store.ErrLocked`. A
  symbolic link counts as the file it leads to; two hard links to one file, and
  a process of v0.52.0 or earlier that opened the store through a symbolic link,
  have a lock of their own and are not noticed.
- **No timed state comes back.** The time a command of the snapshot's moment
  gave a lock or a light is dropped ([Timed states](#timed-states)).
- **No session goes back.** What commands allowed a charger or asked of an
  appliance stays as the former store has it, when that one can still be read
  and knows the device
  ([Sessions of the energy servers](#sessions-of-the-energy-servers)).
- **The snapshot stays.** It is copied, not moved; delete it afterwards when
  it is no backup, as it holds the keys.
- **All or nothing.** Until the checked copy is on the disk the former store
  is untouched. From then on the restore is decided: the copy waits beside
  the store as `<file>.restore-pending`, and whatever ends the process, the
  next `store.OpenSQLite` of the file (`node.StorePath`,
  `controller.OpenDB`) finishes the restore before it opens it. A host that
  opens its file with a driver of its own calls `Restore` again after a crash.

- **No number goes back.** The restored file is the snapshot but for the
  numbers a peer remembers. They go on above those of the snapshot and of the
  former store, when that one can still be read, by a step that is more than a
  store uses between two backups: event numbers by 2^32, the counters of
  Check-In and group messages by 2^20, the next endpoint number, the
  ConfigurationVersions and the counter of the Rotating Device Identifier by 1000, and the serial numbers of a controller's
  certificates by a number drawn at each restore. So no controller skips an event because it has
  seen its number, no client takes a Check-In for a replay, and a device added
  after the snapshot does not leave its endpoint number to another one. The
  endpoint numbers end at 65534; past that, new devices get the lowest free
  ones.

#### What a restored copy means

The store is the one of the moment of the copy, whatever happened since:

- **What was removed is back.** An administrator (a controller's fabric) that
  was removed after the copy has access again, with its access list and a valid
  certificate. Remove it again. A controller holds the nodes it has
  decommissioned since.
- **What was added is gone.** A fabric paired after the copy does not know the
  node any more; its ecosystem shows a device that does not answer, to be
  removed there and paired again. A node a controller paired after the copy is still on
  the controller's fabric and has to be reset before it can be paired again. A
  bridged device added after the copy comes back under a new endpoint number,
  and the controllers see a new device.
- **One running copy**, as for every [backup](#backup).
- **Counters under a key.** When the former store was gone at the restore, and the
  same copy may have been restored before, a counter can come again. An ICD's
  client then takes its Check-Ins for replays until it registers again. Under
  group keys a receiver that remembers it drops the messages as duplicates, and two
  messages under one key and one counter lose their confidentiality towards each
  other. New epoch keys end both. A controller that sends to groups writes new
  key sets to its groups' nodes before it sends again; for a node that sends
  group messages, the administrator that wrote its key sets writes new ones.

A copy **put in place by hand** has none of the raised numbers, unless `store/backup`
sees it at the next start ([above](#backup-of-a-data-directory)). One start of the
former store since the copy is enough for a group counter to come again, so
always write new group key sets; a client of an ICD node may refuse its
Check-Ins until it registers again; controllers may skip events; and devices
added since can exchange their endpoint numbers, which is mended only by
removing and adding them in each ecosystem.

*Source: `store/restore.go` (`Restore`, `ErrSnapshotUnsound`), `store/restore_counters.go` (`risingNumbers`; `TestRestoreRaisesWhatMustNotGoBack`), `fabrictest/restore_test.go` (`TestRestoredStoresServe`), `store/lock.go` (`acquireLock`), `store/restore_internal_test.go`.*

