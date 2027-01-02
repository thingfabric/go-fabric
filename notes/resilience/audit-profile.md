# Resilience audit profile

What a resilience audit of this module starts from. It is the input of the
owner's `resilience-audit` method, which several repositories share and which is
kept outside this one. The page describes structure, promises and decisions.
It never names an open finding.

go-fabric is a library: it has no process and no installation of its own.
"State" is what it asks the host to keep, "events" are what it promises the
host to survive. Two roles keep state, each in a SQLite file: a **node**
(`node.Config.Store`) and a **controller** (`controller.Config.DB`). What is
stored where is in the [persistence guide](../../docs/guides/persistence.md),
what a daemon minds in [operations](../../docs/guides/operations.md); neither is
repeated here. "Not stated" means that neither the documentation nor the code
answers the question.

## What a user would lose

1. **The controller's CA and fabric.** Without the root key no node accepts the
   controller any more: every device is reset and paired again.
2. **The node's fabrics, keys and access control lists.** Every ecosystem has to
   pair the bridge again.
3. **Endpoint numbers and UniqueIDs.** The bridge stays paired, but the
   ecosystems see other devices: rooms, names, automations and history go.
4. **The registry of paired nodes** (commissioning records, ICD keys, kept
   onboarding codes). A sleeping device that lost its registration is not heard.
5. **Door lock users, credentials and schedules; Wi-Fi networks; group keys.**
6. **Settings a controller wrote:** labels, scenes, bindings, presets,
   nonvolatile attributes.
7. **Counters that must not go backwards:** group data counter, event numbers,
   ICDCounter, the CA's certificate counter. Nobody sees the loss at once;
   messages or events are dropped as repeated.

## State

| State | Where it is kept | Written when | Can it be recreated | Version mark | Code |
| --- | --- | --- | --- | --- | --- |
| Fabrics, identities, ACL, group keys and tables | node file, `matter_*` tables | with the command that changes it; a fabric row carries its commit state (`pending`) | no | `store.schema_version` in `matter_metadata` (`store.SchemaVersion`, 13) | `store/fabric.go`, `store/identity.go`, `store/acl.go`, `store/groupkeys.go` |
| Rollbacks whose hooks are still owed | `matter_owed_fabric_events` | in the rollback's own write | no | as above | `RollbackFabric`, `AckOwedFabricEvent` in `store/` |
| Endpoint numbers and their high-water mark | `matter_endpoints`, `matter_endpoint_allocation` | when an endpoint is first assembled | no | none of its own | `endpoint/sqlitestore/`, `endpoint/allocate.go` |
| Settings: labels, scenes, bindings, nonvolatile attributes, UniqueID, ConfigurationVersions, Wi-Fi networks | `matter_settings` | a controller's write before it is answered, any other change after the server took it | no, UniqueID partly (derived again from the configuration) | as the first row | `store/settings.go`, `node/persist.go`, `node/nonvolatile.go` |
| The duration of a running relock or timed on | `matter_settings`, `nonvolatile.….timed` | after the command, and emptied when the state ends; the time left is not kept | no; without it a lock stays unlocked and a device on | as the first row | `node/kept_state.go`, `cluster/lock/timed.go`, `cluster/onoff/timed.go` |
| The duration of a lock's running lockout after wrong codes | `matter_settings`, `nonvolatile.….lockout` | when it begins, before the command is answered, and emptied when it ends; the count is not kept | no | as the first row | `node/kept_state.go`, `cluster/lock/attempts.go` |
| What EnableCharging and EnableDischarging allowed, instant and currents of each direction, and the charging targets | `matter_settings`, `nonvolatile.….session` | after the command; emptied when the device leaves the topology, but for the targets | no; without it a charger is disabled until the next command and has no targets | as the first row | `node/kept_state.go`, `cluster/energy/evse_kept.go` |
| That a pause or an adjustment of an appliance runs, and the user's opt-out | `matter_settings`, `nonvolatile.….session` | after the command, and changed when the session ends | no; without it an appliance stays paused, and an opt-out is the host's to state again | as the first row | `node/kept_state.go`, `cluster/energy/devicemanagement_kept.go` |
| Forgets that are not finished | setting `aggregator.forget_pending` | before the erase | no | as above | `node/reserve.go` |
| Door lock records, presets, suggestions | tables and settings per endpoint key | with the command | no | as above | `store/doorlock.go`, `store/thermostat_presets.go`, `store/thermostat_suggestions.go` |
| ICD registrations and ICDCounter | `matter_icd_registrations`, `matter_metadata` | with the command; the counter as it advances | by the controllers, later | as above | `store/icd.go` |
| Group data counter, event numbers | `matter_metadata`, a mark ahead of the value in use | before a number past the mark is used | no | as above | `groups/counter.go`, `im/eventlog.go` |
| Resumption records, subscriptions | `matter_resumption`, `matter_server_subscriptions` | per handshake, per subscription | yes, by a full CASE and a new subscription | as above | `store/resumption.go`, `store/server_subscriptions.go` |
| CA and fabric of a controller | settings `controller.ca`, `controller.ca.fabric`; the root key outside the file with `controller.Config.CAKey` | at creation; the certificate counter with every NOC | no | as the first row | `controller/ca/persist.go`, `controller/ca/keyfile/` |
| Registry of a controller: values, DataVersions, each node's own entries | `matter_client_*` tables | as reports arrive; entries with the change | values by reading the node again; entries not | four migration steps, found by the shape of the tables and, for v4, a mark | `controller/client/sqlstore/` |
| Update consents and available updates, diagnostic reports | settings `controller.ota.*`, `*.diagreport.*` | with the change | consents by asking again | as the first row | `controller/internal/updates/`, `internal/diagrecord/` |
| Ledger trust store, revocation lists | a file or setting the host names, `dcl.CRLStore` | after an update | yes, from the ledger | not stated | `dcl/store.go`, `controller/dcl/` |
| OTA images | the host's `softwareupdate` blobs, `bdx.FileSink` | after the download is checked | yes | not stated | `controller/softwareupdate/`, `bdx/sink.go` |

A host's own backend behind `store.Port` has to give the guarantees of the
persistence guide; `store/storetest` and `endpoint/endpointtest` check them.
`store/memstore` loses everything by design.

## Supported upgrades

| From | To | Way back | Where it is promised |
| --- | --- | --- | --- |
| Every release since v0.1.0 (a controller's file since v0.4.0, the first with a registry) | this release; versions may be skipped, since `Apply` runs every step that is due | none without a copy made before | decided by the owner on 2027-01-01; the step itself: operations, "Upgrading", and persistence, "Schema changes" |
| A node or controller file of a newer release | v0.40.0 and later | refused with `store.ErrSchemaNewer`, nothing written | `BD-Matter-StoreSchemaStamp` in [`by_design.md`](../parity/by_design.md) |
| The same | before v0.40.0 | no check: these releases do not read the mark | not stated |
| A host with its own migration tool | `Migrations()`, then once `store.Upgrade` | `Down` of each step; v3's is lossy | persistence, "Schema changes" |

The API has no compatibility promise before `v1.0.0` ([README](../../README.md),
"API stability"); the stored state has no such exception written down. The
releases that moved a schema:

| Schema | Steps and the first release that has them |
| --- | --- |
| `store` | v1 v0.1.0, v2 and v3 v0.2.0, v4 v0.3.0, v5 v0.8.3, v6 v0.8.4, v7 v0.12.0, v8 to v11 v0.23.0, v12 v0.24.0, v13 v0.46.0 |
| `controller/client/sqlstore` | v1 v0.4.0, v2 and v3 v0.23.0, v4 v0.37.0 |
| `endpoint/sqlitestore` | v1 v0.1.0 |

The files in the field come from the consumers: openccu-loom since go-fabric
v0.1.0, go-ha2fabric and go-fabric-server since v0.11.0 (the `go.mod` of their
release tags).

## Dependencies

| Needs | If it is gone at start | If it goes while running | Code |
| --- | --- | --- | --- |
| The database file | locked, newer or damaged: `New` fails and the startup report names the cause; readable but refusing every write: both roles start and serve what is stored | a controller's change is answered FAILURE and not applied; other refused writes are logged and made again, in a node after 1 s, doubling to 5 min, and at the stop, in a controller's registry after 1 min, doubling to 1 h; fabrics a node could not read are read again | `store/sqlite.go`, `node/later.go`, `node/fabric_load.go`, `controller/client/cache.go` |
| The sealing key | `New` fails; a wrong key is never an empty store | not applicable | `store/seal.go` |
| A network interface | both roles start without one and join it when it appears; a controller refuses an unknown named interface | followed by the interface check, the group addresses included | `mdns/`, `client/discovery/`, `bridge/` |
| The UDP port | `Start` fails and can be called again | opened again after 1 s, doubling to 1 min; `Node.Health` and `Controller.NetworkErr` report it meanwhile | `internal/udpserve/`, `node/health.go` |
| A controller (seen from a node) | its subscriptions are established again under their old ids | the subscription ends after three failed reports and is tried again after 5 min, with growing pauses up to 6 h, twelve times | `bridge/`, ADR 0008 |
| A node (seen from a controller) | the registry serves the stored image; the subscription is tried again, 15 s doubling to 1 h, with jitter; a session the node opens ends the pause | the same | `client/interaction/sustained.go`, `client/peer/timing.go` |
| Wi-Fi through `contract.WiFiDriver` | tried again after 5 s, doubling to 5 min | left to wpa_supplicant; after its restart, or a lost system bus (again after 1 s, doubling to 1 min), the driver takes the interface again and the node joins again | `cluster/core/network_commissioning_wifi.go`, `wifi/wpasupplicant/` |
| BLE: BlueZ, ESPHome proxies | the constructor fails; with `Options.AwaitRadio` it opens and takes the radio up when it appears | a proxy is connected again after 2 s, doubling to 1 min; BlueZ, its adapter and the system bus: again after 1 s, doubling to 30 s, with the service, the advertisement and a running scan; what the platform refuses a node is tried again after 1 s, doubling to 1 min | `ble/bluez/`, `ble/esphome/`, `bridge/ble.go`, `controller/ble/` |
| Compliance Ledger, CRL servers | the stored trust store, then the snapshot in the module; the stored revocation lists, checked again | a failed refresh is made again after 1 min, doubling to 1 h; an answer that cannot be read in full takes nothing known back | `controller/dcl/`, `internal/dclseam/refresh.go` |
| Border router | no diagnostics | the next request; an enable of the Thread interface is sent again after 1 s, doubling to 1 min | `thread/otbr/`, `thread/netdiag/` |
| The host's ports and callbacks | a required port that is missing is refused (`ErrPortMissing`) | a panic is contained; a call that does not return gives up its turn after 5 s, a stop and a removal do not outlast their context | `bridge/`, `endpoint/`, concurrency guide |

## Promises

| Event | What the documentation promises | Where |
| --- | --- | --- |
| Restart | fabrics, keys, ACL, endpoint numbers, UniqueID, nonvolatile values, resumption and subscriptions survive | persistence, "What survives a restart" |
| Crash during a commissioning | the next start rolls the uncommitted fabric or update back and delivers its hooks at least once | persistence, `FabricRecord.Pending` |
| Crash of a controller during a commissioning | the node is named as unfinished at the next start; the host resumes, decommissions or forgets it | getting started with the controller |
| Crash during `Aggregator.Forget` | the next `New` finishes it | persistence, `aggregator.forget_pending` |
| Crash between a server's change and its store write | the value before the change is served | persistence, `nonvolatile.` keys |
| A store that refuses a write | FAILURE, nothing applied | persistence, "Store errors" |
| A multi-row write | whole or not at all, per method of the port; none across methods | persistence, "The persistence port" |
| A second process on the file | refused, with the holder's process id | `store.OpenSQLite` |
| Update | `Apply` at every boot brings the file to this release | operations, "Upgrading" |
| Downgrade | only from a copy made before the update | operations, "Upgrading" |
| Backup of a running node or controller | one consistent copy, written atomically | persistence, "Hot backup" |
| Restore | `store.Restore`: whole or not at all, no number a peer remembers goes back; what was removed since is back, what was added is gone | persistence, "Restoring a snapshot" |
| Factory reset | everything erased and scrubbed; one that was cut short is finished by the next `New` | operations, "Factory reset" |
| Stop | ends within its context; `Node.Run` allows 5 s; what was cut short is reported and a second `Stop` finishes | concurrency, "Contexts and shutdown" |
| Start that fails | can be tried again, or goes on degraded with `ErrStartIncomplete` | the same |
| Power cut | what a peer was told had succeeded is there afterwards, and the file can be read | decided by the owner on 2027-01-01 |
| Full disk, and its end | the same; once there is space again the service goes on without a restart | decided by the owner on 2027-01-01 |
| Months of running | not stated as a whole; single bounds are in [limits](../../docs/guides/limits.md) | |

## Growth

| What grows with time or use | Limit | Code |
| --- | --- | --- |
| Whatever a peer can fill | the limits page | [`limits.md`](../../docs/guides/limits.md) |
| Event log of a node, in memory | 2,200 events | `im/eventlog.go` |
| Diagnostic reports in the store | 20 per kind, 2 MiB each | `internal/diagrecord/`, `diagreport/` |
| Resumption records | 16 per fabric as responder, 1024 as initiator | `store/resumption.go` |
| Subscriptions in the store | the subscription quota per fabric | `store/server_subscriptions.go` |
| Endpoint numbers | 2 to 65534; then the pass starts over at the numbers no record holds | `endpoint/allocate.go` |
| Settings and reservations of devices that are gone | kept until `Aggregator.Forget`, which is the host's call | `node/reserve.go` |
| A controller's image of one node | 32 MiB | `controller/client/image_bounds.go` |
| Nodes in a registry | not stated | `controller/client/registry.go` |
| Revocation lists of issuers nobody asks about | 180 days | `controller/dcl/crlrecords.go` |
| Stored revocation lists of an issuer the ledger shows in part | 64 and those in date | `controller/dcl/revocation.go` |
| OTA images | 1 GiB in all | `controller/softwareupdate/images.go` |
| The database file itself | not stated; scrubbed by erase and sealing only | `store/erase.go` |

## Checks that already run

| Check | Covers | Does not cover |
| --- | --- | --- |
| `TestApplyUpgradesEveryStep`, `TestMigrationsMatchApply`, `TestMigrationV…` in `store/`; their counterparts in the two other stores | every step leads to today's schema; rows of the changed tables stay | files a released version wrote |
| `TestUpgradeFromReleases` in `node/` and `controller/`, `TestUpgradeEndsBetweenItsSteps` | databases the released code wrote, v0.1.0 to v0.51.0; an upgrade that ends after any statement | a release after the newest fixture: `TestUpgradeFixtureOfTheNewestLayout` asks for one with each new layout |
| `TestStoredRecordLoadsUnchanged` in `controller/ca` | the CA record of go-fabric 0.45 | the records of other releases |
| `TestUpgradeOfOneDatabaseTwiceAtOnce` (`store`, `sqlstore`) | two upgrades at once | |
| `TestApplyStampsAndRefusesANewerSchema` | the refusal of a newer file | a registry alone, without the tables of `store` |
| `store/snapshot_test.go`, `node/snapshot_test.go`, `controller/snapshot_test.go` | a copy under write load, its atomicity, sealing | |
| `TestRestoreInterruptedAtEachStep`, `fabrictest/restore_test.go`, `TestNoSerialRepeatsAfterARestore` | a restore that ends at any step; a restored copy over the wire; the counters | a second host on the same copy |
| `node/pending_fabric_restart_test.go`, `node/forget_crash_test.go` | a crash at named writes, by a store that stops writing | the end of a real process; a full disk |
| `store/storetest`, `endpoint/endpointtest` | the guarantees of a backend | faults of the file below it |
| `fabrictest`: restart, silent restart, factory reset | both roles on an in-memory network under a fake clock | real interfaces |
| `TestCyclesLeaveNothingBehind` in `fabrictest/` | devices, controller restarts, network outages and fabrics that come and go, ten times each: goroutines, timers, rows and settings stay as many | memory; thousands of cycles; steps of the wall clock, which the tests of the single timers cover |
| `subscription-restart` of the chip-tool suite, the matter.js controller | subscriptions after a restart, against foreign controllers | upgrades |
| `make race`, `make stress-flakes` at night | data races, timing defects that came back | leaks in general: only code under a `testing/synctest` bubble is held to end its goroutines, and one test in `thread/netdiag` counts them |

No check runs a node or a controller for hours of real time.

## Accepted by decision

The entries (`BD-…`) are in [`by_design.md`](../parity/by_design.md), whose other
entries count as well.

| Limit | Where it is recorded |
| --- | --- |
| No way back from an update without a copy | operations, "Upgrading"; BD-Matter-StoreSchemaStamp |
| A copy put in place by hand, and one restored twice without the former file, may repeat counters under a key | persistence, "Restoring a snapshot" |
| A change that is not a controller's write is stored after the server took it | BD-Matter-NonVolatileWrite-StoredBeforeApplied |
| A node that fails to load is kept as unavailable (`client.ErrLoadFailed`) until the next start; its data stays | `controller/client` (`NewRegistry`), as matter.js |
| A stored CA that is not valid is refused and never replaced | BD-Matter-Controller-StoredCANeverReplaced |
| After a restart a relock and a timed on have their whole time again, once the host says the lock is still unlocked or the device still on; nothing is moved at the start itself | BD-chip-DoorLock-RelockAfterStart, BD-Matter-OnOff-TimedOnAfterStart; persistence, "Timed states" |
| After a restart a lock's lockout runs whole again, with the count at zero | BD-Matter-DoorLock-LockoutAcrossARestart; persistence, "Lockout of a lock" |
| A lock that leaves the topology keeps its lockout; one that ended while it was away runs once more after a restart in between | persistence, "Lockout of a lock" |
| After a start without a time a charge goes on past its instant and a discharge waits | BD-chip-EVSE-EnableOutlivesTheServer; limits, "Timed states" |
| After a start a pause or an adjustment ends with the cause Offline; its end event is left out when duration or energy is not known | BD-chip-DEM-SessionEndsWithItsServer; persistence, "Sessions of the energy servers" |
| A process that ends before the store took what a command allowed or ended on a charger starts with the record before | limits, "Timed states" |
| A process that ends before the store took the duration of a timed state starts without it | persistence, "Timed states" |
| A relock does not look at the door's position | limits, "Timed states" |
| The store's lock is the kernel's and is shared within one process | BD-Matter-StoreInstanceLock |
| Stored subscriptions are bounded per fabric | BD-Matter-PersistedSubscriptionsBounded |
| A resumption store that cannot answer leads to a full CASE | BD-Matter-ResumptionLookupError |
| Camera settings and chimes are the host's to keep | BD-Matter-CameraPersistenceIsTheHosts |
| A time-zone transition takes effect before it is stored | BD-chip-TimeSync-StateBeforePersist |
| An uncommissioned node's own window closes after 48 h and stays closed until the host opens it | `Node.Start` |
| The certificates of a controller and its nodes end after ten years; the start report names the controller's own in the last year, nothing renews them | getting started with the controller |
| A controller writes each reported change as it arrives unless the host sets `FlushInterval` | getting started with the controller, `FlushInterval` |
| Unreachable nodes on one Wi-Fi or Ethernet network can hold up the next connection; a command goes ahead of them | limits, `client/peer` |
| References to TLS endpoints saved by releases before v0.46.0 start at 0, as those did not say who held them | `cluster/tls`, `NewClientManagement` |
| A store on a file system that refuses the lock is not opened | diagnostic reports, "the instance lock" |
| A stored fabric whose fault no later read changes, a key that does not match its certificate for one, stays offline until the next start | `node/fabric_load.go` |
| The undoing of a failed `controller.New` is limited to 5 s on the controller's clock; no test holds it up | `controller/controller.go`, `undoTimeout` |
| The resumption record of a handshake that ended just as an `UpdateNOC` was stored is not resumed from; it stays for the next run only if the store refuses its removal until the node has stopped | `node/security.go`, `sweepRecords` |
| A node that was stopped does not start again; the host builds a new one | getting started, "Stopping" |

## Slices

In this order. The topic letters are those of the method's catalogue: A upgrade,
B backup and restore, C interrupted and refused writes, D start and stop, E lost
dependencies, F long runs, G locks and callbacks, H load, I notice and repair, J
delivery, K Matter. J has no slice: a library is not delivered as a program.

The last audit read the code at `2a45cf77aa` (v0.52.0, with the nested modules).

| # | Slice (event, process) | Files | Catalogue topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Upgrade of a node | `store/` (schema, migrations, seal steps), `endpoint/sqlitestore/`, `node/persist.go`, `node/surface_stability.go`, `openStores` in `node/` | A, I, K | 2027-01-01 |
| 2 | Upgrade of a controller | `controller/client/sqlstore/`, `controller/ca/`, `controller/open.go`, `controller/reseal.go`, `dcl/store.go`, `controller/dcl/crlrecords.go`, `controller/internal/updates/` | A, I, K | 2027-01-01 |
| 3 | A write of a node is interrupted or refused | `store/`, `endpoint/`, `node/nonvolatile.go`, `node/reserve.go`, `node/fabric_state.go`, the persisting servers in `cluster/` | C, I, K | 2027-01-01 |
| 4 | A write of a controller is interrupted or refused, commissioning included | `controller/commissioner/`, `controller/ca/`, `controller/client/`, `controller/groups.go`, `controller/softwareupdate/`, `bdx/sink.go`, `internal/dclfetch/` | C, I, K | 2027-01-01 |
| 5 | Backup, restore, factory reset | `store/snapshot.go`, `store/erase.go`, `node/snapshot.go`, `node/factory_reset.go`, `controller/snapshot.go`, `controller/erase.go`, `groups/counter.go` | B, C, K | 2027-01-01 |
| 6 | Start and stop, also half of one | `node/node.go`, `bridge/bridge_lifecycle.go`, `controller/controller.go`, `store/lock*.go` | D, I | 2027-01-01 |
| 7 | A node restarts or its network goes: sessions, subscriptions, commissioning | `bridge/`, `im/subscription/`, `im/eventlog.go`, `secure/operational/`, `icd/`, `mdns/` | E, F, K | 2027-01-01 |
| 8 | A controller restarts or its nodes go | `controller/client/`, `client/`, `controller/internal/nodecycle/` | E, H, K | 2027-01-01 |
| 9 | An outside service goes: ledger, border router, BlueZ, wpa_supplicant, ESPHome | `controller/dcl/`, `thread/`, `controller/ble/`, `ble/`, `wifi/`, `cluster/core/network_commissioning_wifi.go` | E, I | 2027-01-01 |
| 10 | Months of running: leaks, tables, clock changes, certificates that expire | every goroutine of the concurrency guide, `clock/`, `controller/`, `bridge/`, `store/` (file size) | F, H | 2027-01-01 |
| 11 | A host callback that waits, calls back or panics | `node/observers.go`, `bridge/`, `controller/client/observers.go`, `cluster/specserver/`, `internal/changetx/` | G, H | 2027-01-01 |
