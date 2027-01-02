# Security model

What the module enforces, what it assumes of the host, and where it
stops, for both roles.

Two facts govern everything below:

1. **It is a library.** Several controls are ports the host wires. The
   bridge refuses to start without the ones it cannot serve correctly
   without (the ACL lister, the session lookup and registry, the ACK
   tracker, the subscription manager, the CASE provider, and group
   messaging with a Groups server); where an optional port is left
   unwired the module does something defined — usually a no-op — and the
   [host ports guide](guides/ports.md) says which. "The host will wire it"
   is an assumption, not a control.
2. **The store is handed in.** `store.New` takes an open `*sql.DB`.
   Fabric keys, operational keys, group keys and the controller's CA key
   live in that database **unencrypted**, and so do the CASE resumption
   secrets — a device's and the controller's — and a Wi-Fi node's network
   credentials ([what the store holds in clear](#what-the-store-holds-in-clear)). A
   device's store and the controller's seal them when the host hands it a
   sealer whose key lives outside the database (`store.NewSealed`,
   `node.StorePath.Sealer` and `node.StoreDB.Sealer`, `controller.Config.Sealer`; [sealing at
   rest](#sealing-at-rest)); without one the database is protected by
   nothing beyond the file. File location, permissions and the sealing key
   are the host's.

## Device side

| Threat | Control | Source |
| --- | --- | --- |
| Guessing the setup passcode | 20 failed commissioning attempts — a PASE pairing that fails, or a fail-safe armed in the open window that ends without commissioning — close the window and lock PASE out; the lockout lasts 15 minutes and doubles up to 4 hours; a window the host or an administrator opens resets the budget and the lockout. A node without a fabric opens its own window again by itself when the lockout ends, so nobody on the network can keep it from its first pairing for longer than one lockout at a time; that window has a budget of 20 and leaves the doubling as it is, so the guesses stay bounded: 60 in the first hour, and 20 in 4 hours once the lockout has grown (not with `Commissioning.WindowOnDemand`: there the host opens every window). ~10^8 passcodes against 80 guesses an hour. The budget and the lockout are the bridge's, not a transport's: attempts over UDP, TCP and BLE count against the same 20, and the lockout refuses PASE on all three — a party in radio range can spend the budget of IP commissioning | `bridge/commissioning_attempts.go` (`paseMaxErrors`, `paseLockoutCooldown`; one counter in `recordFailedAttempt`), `bridge/securechannel.go` (one refusal in `dispatchSecureChannel` ahead of every PASE opcode), `bridge/pase_close.go` (`failSafeSessionsClosed`), `node/commissioning.go` (`reopenAfterLockout`), `bridge/conn.go` (`Bridge.receive`), `bridge/ble.go` (`connReceiver.deliver` hands a BLE message to the same `receive`) |
| Two commissioners racing | one PASE handshake at a time; a second is ignored until the first ends or 60 s pass, and a PASE message of any other handshake meanwhile is ignored without being counted; a handshake that ran out its 60 s counts as one of the 20 failures when the slot is taken again, so abandoned handshakes start the lockout as failed ones do; while an established PASE session exists that is not closing, no new PASE exchange is accepted (matter.js `PaseServer.ts:80-82`) | `bridge/securechannel_router.go` (`Bridge.claimPase`), `bridge/commissioning_attempts.go` (`paseSessionExists`) |
| Anyone in Bluetooth range of a BLE node (`node.Network.GATT`) | the node is on the radio only while it has no fabric, and advertises only while its own window is open; what the radio reaches is PASE under the same attempt limit — the link is neither paired nor encrypted by the platform, and nothing relies on it. One central at a time, and a BTP handshake that must complete within 15 s of the connection or of its latest request. A central that connects and never starts the handshake is disconnected after 15 s; matter.js starts the timer only at the handshake request. A central that has not completed PASE when the window closes is disconnected, as connectedhomeip closes its BLE connections then; matter.js keeps the transport | `node/commissioning.go` (`followOnBLE`), `bridge/ble.go`, `transport/btp/accept.go`; [ADR 0031](adr/0031-ble-and-wifi-provisioning-on-the-device-side.md) |
| An abandoned commissioning | the fail-safe expires and rolls back what it covered: the pending key, trust root and CSR state and, if AddNOC or UpdateNOC completed, the fabric row it wrote — AddNOC inserts the row pending, UpdateNOC marks it pending with the values it replaced, in one write, and only CommissioningComplete commits it, as its last store write; `Node.Stop` expires an armed fail-safe and runs this rollback, `OnFabricRemoved` included, before it returns; a node that goes down inside the window otherwise rolls every pending row back when it starts again, and runs a rolled-back fabric's removal consequences, and for a rolled-back UpdateNOC the removal of the fabric's resumption records — already when the node is constructed, as the rollback itself is — and the host's `OnFabricUpdated`, before it serves; a rollback the store did not let land leaves the row pending, and the next fresh arm, fail-safe end, CommissioningComplete or start rolls it back — a fresh arm before it is recorded, so an arm from the fabric that rollback removes, or whose row it could not roll back, answers FAILURE and arms nothing, and a CommissioningComplete commits the row it finds pending for its fabric or answers FAILURE; an arm made while an expired fail-safe rolls back waits for the rollback; an arm — or a CommissioningComplete — that finds the fail-safe past its deadline runs that rollback itself, and when the rollback ends the arming session — one over PASE, or a CASE session of the fabric the expired window's AddNOC added — the arm answers FAILURE and arms nothing | `cluster/core/general_commissioning.go`, `cluster/core/operational_credentials.go` |
| A commissioning channel left open | the PASE sessions — the one AddNOC moved onto the new fabric included — are closed inside a CommissioningComplete answered OK, before its response is sent and without a CloseSession, as matter.js does; when the fail-safe ends — on its timer at once (and on an ArmFailSafe or CommissioningComplete that finds it past its deadline), and on an ArmFailSafe with expiry 0 inside the command when it came over another session (CASE), after its response only when it came over the PASE session itself; and when the commissioning window is revoked; the bridge does all three itself, with or without the node facade, for a host that mounts `core.GeneralCommissioning` and attaches its window | `bridge/pase_close.go`, `bridge/commissioning_window.go` |
| One fabric reading another's data | the dispatcher scopes every fabric-scoped attribute of the model on a request, whatever the server returns: a fabric-filtered read and every read of a fabric-sensitive list serve the accessing fabric's entries alone, and a read that is not fabric-filtered serves an entry of another fabric — every entry, for a session without a fabric — without its fabric-sensitive fields; an entry that names no fabric fails the path (the scope table is generated from the schema snapshot, `schema.VersionProfile.AttributeFabricScope`; held by `node`'s `TestFabricSensitiveFieldsWithheldFromOtherFabrics` for the root's servers, the device kit's and a stand-in for every other such list, and by `script/fabricscopecheck`). A fabric-sensitive event record (each event the snapshot marks so, from the same generated table) reaches only the session whose accessing fabric owns it, a commissioning session included, and needs the event's read privilege. A cluster outside the model states both in its description (`contract.ClusterDescription.EventAccess`, which a server built on a definition fills); the statement can only raise the model's access, and an event nothing states is read at View | `endpoint/dispatcher.go`, `im/fabric_scope.go`, `im/read.go` |
| Writing fabric-scoped state before a fabric exists | a write to a fabric-scoped attribute (AccessControl's ACL and Extension, Binding, GroupKeyMap, DefaultOTAProviders) or an invoke of a fabric-scoped command on a session with no accessing fabric — the commissioning channel before AddNOC included — is answered UnsupportedAccess before a cluster server sees it; the servers refuse it again on their own | `im/write.go`, `im/invoke.go`, `schema/fabric_scoped.go` (`IsFabricScopedInvoke`) |
| An operation beyond a subject's rights | every read, write, invoke and subscribe is checked against the ACL for the subject, the endpoint and the cluster's privilege. The subject is explicit (`contract.Subject`: its auth mode, accessing fabric, node id and CATs): the zero value is no one and every gate refuses it, and the node's own reads say so with `contract.InternalSubject()`, which the Interaction Model gates refuse; the implicit Administer of a commissioning session follows its auth mode (PASE), never fabric 0. A read or report is judged by one listing of the entries, renewed before each chunk it generates, so an ACL change takes effect at the next chunk; every write and every command reads the entries again. A listing that fails grants nothing | `endpoint/dispatcher.go` (`CheckACL`), `internal/readpass`, `contract/subject.go`, `cluster/core/access_control.go` |
| A bridge wired without its security ports | `Bridge.Start` refuses to run, before it binds a socket, without the ACL lister (running without an ACL is the explicit `endpoint.UnenforcedACL`), the session lookup and its subject resolver, the session registry, the ack tracker, the subscription manager and the CASE handler provider — each error wraps `bridge.ErrPortMissing` — and, once `Start` began, a required port and the commissioning window are fixed: their `Attach…` returns `bridge.ErrRequiredPortFixed`. The fail-safe's rollback runs through the server's role (`core.FailSafeContext`), and the facade's fabric and commissioning observers run first and cannot be removed by a host | `bridge/bridge.go` (`ErrRequiredPortFixed`), `bridge/bridge_lifecycle.go` (`missingRequiredPorts`), `cluster/core/general_commissioning.go` (`OnCommissioningComplete`), `cluster/core/operational_credentials.go` (`OnFabricRemoved`) |
| A peer whose NOC is only partly readable | CASE verifies the NOC and reads node id, fabric id and CATs from one decode (`sigma.PeerVerifier`): a NOC whose subject — its CATs included — cannot be read in full fails the handshake instead of yielding a partial identity, and the fabric id is compared before the signature is checked | `secure/sigma/sigma.go` (`PeerVerifier`), `secure/mattercert/verify.go` (`Verify`) |
| Group traffic from outside the group | group messages are authenticated with the group's operational key and checked against the Group ACL entries; per-key, per-sender counters reject replays for as long as the key is held, however many senders it has had. The key proves membership of the group, not the sender: the source node id is what a holder of the key states, and each id a holder states is one more counter kept, up to 256 senders per key: the next one's messages are dropped, and the senders the key holds keep their counters ([limits](guides/limits.md)) | `groups/` (`groups/decode.go`), [ADR 0009](adr/0009-groups-and-group-messaging.md) |
| A controller whose fabric is removed | the removal waits at most 2.5 s for the last reports to the fabric's subscribers and as long again for the farewells to its sessions, whatever its controllers answer or withhold; then the fabric's row, access-control entries, subscriptions and sessions are gone | `bridge/bridge.go` (`fabricLeavingBudget`), `cluster/core/operational_credentials.go` (`RemoveFabric`) |
| An administrator trying the codes of another fabric's users on a lock | SetCredential answers Duplicate for a code the lock holds, whichever fabric set it, as matter.js and connectedhomeip do; every other answer says the lock does not hold it. A fabric gets as many of these answers as a wrong code gets: at WrongCodeEntryLimit its SetCredential answers FAILURE for UserCodeTemporaryDisableTime. The count is the fabric's own, so lock and unlock and the other fabrics' administrators go on; the first setting of each index in that time is free, so codes can be entered in a row, and a lock with one fabric's codes counts nothing. An administrator who writes the two attributes can tighten this limit, not loosen it below what the host configured. A repeated code of another fabric and the end of the attempts are logged with fabric and node, never with the code. It slows the attempts down: with a limit of 3 in 60 s and ten free indexes a fabric gets 13 answers a minute, so long codes remain the protection | `cluster/lock/guesses.go` |
| A new controller while the host cannot attest | `Node.SetCommissioningBlocked` refuses every new commissioning, including a paired controller's multi-admin window; paired controllers keep working | `node/node.go`, `bridge/commissioning_window.go` |
| An OTA provider that names an address inside the network (HTTPS download announced) | the module's client connects to public addresses only, checked when it dials and at every redirect, and takes a redirect to `https://` only; a client the host passes (`node.OTAConfig.HTTPClient`) is the host's policy | `internal/destguard/destguard.go`, `cluster/core/ota_requestor_query.go` (`otaDefaultHTTPClient`) |

**Attestation of the node itself.** With no chain configured, the node
serves a **test chain** for the configured vendor and product, issued
under the CSA test PAA, and a test Certification Declaration: pairable with
every ecosystem's development mode, **not shippable**. Material that lacks
one of the two gets the test one in its place; the start report then says
`test-chain`. A product names its
vendor chain on disk with `node.AttestationFromFiles` in
`node.Config.Attestation`, holds it in memory with
`node.AttestationMaterial`, or supplies it on a commissioner's first
request with `node.AttestationProvider`; the DAC's key is a
`crypto.Signer` (`attestation.Chain.DACSigner`), so it may stay in an HSM
or a secure element. The reference daemon's `--attestation-dir` shows the
wiring. A chain that does not load fails `node.New`; with
`AttestationFromFiles.BlockCommissioningOnError` the node runs on the test
chain instead, refuses every commissioning and reports the error in
`Node.AttestationError` — it does not fall back silently.

### What the store holds in clear

A device's store from `store.New` keeps these secrets as they are, with
no encryption of its own; one from `store.NewSealed` seals every one of them
([sealing at rest](#sealing-at-rest)):

| Secret | Where |
| --- | --- |
| each fabric's operational private key — unless a host's operational keystore (`node.Config.OperationalKeystore`, `contract.OperationalKeystore`) keeps it, which leaves the column empty — and its IPK | `matter_node_identities` |
| the group key sets, up to three epoch keys each | `matter_group_keys` |
| on a JointFabricDatastore server given a store: the joint fabric's group key sets | `matter_settings`, keys `jointfabric.datastore:<key>`, as JSON |
| the CASE resumption records: one shared secret per fabric and peer, which lets a returning peer skip the full CASE handshake | `matter_resumption`, column `shared_secret` |
| on a Wi-Fi node (`node.Network.WiFi`): the committed networks, each SSID with its credentials — a secret of the home network, not only of this node | `matter_settings`, key `netcomm.wifi.networks`, as JSON |
| while an UpdateNOC waits for CommissioningComplete: the operational private key it replaced (empty under a host's operational keystore), so a restart inside the fail-safe window can restore it | `matter_node_identities`, column `prior_private_key` (since v8); cleared when CommissioningComplete commits the update or the fail-safe's end or a start rolls it back. A database a release before v8 left in the middle of an UpdateNOC holds it, with the IPK, in `matter_settings`, key `operational_credentials.pending_noc_update`, until the first start clears it |

Whoever can read the database file, or a copy of it — a backup, a support
bundle — reads all of them, as does the host process. `store.OpenSQLite`
creates the file readable by its owner only (0600) and leaves the mode of
an existing file alone; a database the host opens itself has the
permissions the host gave it.

Two kinds of secret are sealed before they are stored: the keys of an ICD
node's Check-In registrations and DoorLock credential data (AES-128-GCM).
The node keeps both sealing keys as settings of the same database
(`icd_management.key`, `door_lock.credential_key`), so the sealing keeps
those secrets out of a read of one table, not from a reader of the whole
file.

The factory reset (`node.Node.FactoryReset`, `controller.Controller.Erase`)
empties every `matter_*` table — the node's endpoint records among them,
when the node keeps them in the same file — and then rewrites the SQLite file
(`VACUUM`) and empties its write-ahead log (`wal_checkpoint(TRUNCATE)`):
afterwards none of the erased bytes — nor those of rows deleted before the
reset — are in the database file, its `-wal` or its `-shm`, measured in the
WAL mode, which a node's and a controller's store are in, and in the
rollback-journal mode a host's own handle may have. When that scrub cannot finish —
another connection's reader holds the `-wal`, a full disk fails the
`VACUUM` — the reset still completes (the rows are gone; a node pins its
fresh UniqueID) and its error wraps `store.ErrScrubIncomplete`: the erased
bytes may remain in the file until a scrub of it succeeds. The next start on
the file runs one, also after a power cut in the middle of a reset; a host
that does not start again runs `store.Scrub`. The Wi-Fi driver's copy of the
commissioned network goes with a node's reset when the driver can remove it
(`contract.WiFiDisconnector`); a driver that did not is `node.ErrWiFiNotLeft`.
Copies the module does not see — the
flash controller's wear-levelled blocks, file-system snapshots, the free
blocks of a deleted journal, backups — are outside what it can promise.
The copies `store/backup` keeps in a data directory (a backup's snapshot, the
stores a restore replaced, a store from before a migration) hold the keys as the
store does: its folders are their owner's alone, and `Directory.Forget` removes a
store's copies with a reset, and `Begin` those of a store whose reset was cut short.
Of a store that is sealed, or whose root key `controller.Config.CAKey` keeps, the copies in
clear are removed by `Directory.Opened` or the next `Begin`, by name and without overwriting
their blocks; with them goes the way back to a release without the sealing.
A snapshot the module writes (`store.Snapshot`, `Node.SnapshotStore`) is
the database rebuilt without its free pages: it holds no erased byte at
the moment it is taken, and it is a copy like any other from then on — a
later factory reset does not erase it, so a host deletes its snapshots
itself (the persistence guide's
[hot backup](guides/persistence.md#hot-backup-of-a-running-node)).
An endpoint store the host supplies (the `Endpoints` of `node.StorePath`, `node.StoreDB` or `node.StorePorts`) on a
database file of its own is erased row by row and not scrubbed: scrubbing
that file is the host's (`store.Scrub`).

### Sealing at rest

`store.NewSealed(ctx, db, sealer)` returns a store that seals every secret
of the table above, the ICD keys, DoorLock credential data (over the lock's
own encryption), the two sealing keys, the pending-NOC settings of a
release before v8 and the JointFabricDatastore record (settings under
`jointfabric.datastore:`, which carry the joint fabric's group key sets) —
every setting whose key is a `store.SecretSetting`, a host's own included (one
the host kept in clear before is taken over once with
`store.AdoptSecretSetting`, which scrubs the file of the clear value) —
under a `store.Sealer` the host supplies; `store.NewAESGCMSealer(key)` is
the standard-library one (AES-256-GCM, a random nonce per value, a 32-byte
key). The key must live outside the database — a file of its own, the
operating system's keychain, a TPM or a KMS: only then are the secrets in a
copy of the file, its free pages and its `-wal` included, unreadable without
it; the rest of the file — certificates, fabric and node ids, ACLs — stays
readable. Each value is bound to its table, column and row, so a value moved
to another row or column does not open.

Sealing protects the confidentiality of the secrets in a copy of the
database. It gives no integrity or rollback protection: the non-secret
columns and the seal marks are not authenticated, and an older sealed value
of the same row, written back into the file, opens.

The first `NewSealed` marks the database with a seal canary: a reserved
row of `matter_settings` holding a known value sealed under the sealer. On
the way in it seals every clear row and writes the canary in one
transaction, then scrubs the file as the factory reset does — also when no
row was in clear, because a fabric removed or a node forgotten before the
sealing left its keys in the free pages — so the clear
values of an existing database do not stay behind — measured in WAL mode
(`node.StorePath`, `controller.OpenDB`),
in the rollback journal's `DELETE` (SQLite's default), `TRUNCATE` and
`PERSIST` modes and under `locking_mode=EXCLUSIVE` (the scrub truncates a
kept `-journal`). Copies taken before the upgrade — backups, snapshots outside
what `store/backup` keeps, the blocks of a truncated `-wal` or `-journal` — keep the clear values, as for
the factory reset above. When the scrub cannot finish — a full disk, a
reader holding the `-wal` — `NewSealed` still returns the sealed store: the
scrub stays owed (`Store.ScrubOwed`), the node logs one warning, and every
later `NewSealed` runs it again. A host that wants to fail closed checks
`ScrubOwed` and stops.

After that, while the store is open, it is strict: it writes no secret in
clear, and a secret row it reads without the seal mark — a mark edited in
the file, a clear row planted — is refused with `store.ErrUnseal`, never
read as the secret; so is a value under another key or moved to another
row. A database that carries the canary is held to the same rule at every
open: `NewSealed` opens the canary first and refuses a clear secret row
instead of sealing it, and a store without the sealer (`store.New`)
refuses to write a secret into it (`store.ErrNoSealer`) and reads a sealed
one as `store.ErrNoSealer`. The canary is not tamper protection: whoever
can write the file can delete its row, and the database then counts as
never sealed. Every store of the database needs the sealer; a concurrent
writer without it on the same database is not supported. A secret of the
wrong length is refused on write and on read, in both stores, with or without
a sealer (the resumption secret 32 bytes, the IPK 16, the epoch keys 16; an
empty optional epoch key is stored as absent, and an empty private key — a
host's operational keystore keeps that key — is stored and read back
empty); a
key set row of the wrong length left by an earlier release is left out of
`ListGroupKeySets`, so the fabric's other key sets stay usable. Migration v10's `Down` refuses a database
that holds a sealed row.

Wiring: set `Sealer` in `node.StorePath` or `node.StoreDB` — the node applies
the schema, opens its credential store with `store.NewSealed` and `New`
returns its error. A host that imports the facade only fills it with
`node.NewAESGCMSealer(key)` (AES-256-GCM, the store's sealer) and tells a
wrong key from a missing sealer with `errors.Is(err, node.ErrUnseal)` and
`node.ErrNoSealer`, the store's errors. A host that builds the store itself applies the schema
(`store.Apply`), calls `store.NewSealed` and hands the store over as
`node.StoreDB{DB: db, Credentials: sealed}` (then without `Sealer`). A wrong
key fails `store.NewSealed`, and with it `New`, with `store.ErrUnseal`
before anything is written: `NewSealed` opens the canary first — on a
database the first `NewSealed` has not marked yet, one sealed value the
database already holds. Provisioning the key is the host's; to rotate it,
the host calls `node.Reseal(ctx, db, old, new)` for a node store (it
applies the schemas and runs `store.Reseal`; a controller uses `controller.Reseal`, below)
while no store is open on the file. The database may be one an earlier release
wrote, so a host can rotate the key in the same start as an update;
`store.Reseal` alone needs the schema applied. What `node.Reseal` does: one transaction opens every sealed value and the canary under
the old sealer and seals them under the new one, the canary last, then the
file is scrubbed of the values under the old key (a scrub that does not
finish is `store.ErrScrubIncomplete` — `node.ErrScrubIncomplete` through
the facade — after the commit and is owed to the next `NewSealed`). The transaction is atomic only with a journal:
`journal_mode=OFF` is not supported, as a Reseal that fails part-way
under it can leave the file half-moved. There is no unseal: the way back to a clear database is
a factory reset, which drops the canary with every other row, or a restore.
A node whose sealed store does not open — `New` failed with
`store.ErrUnseal`, the key lost or a value tampered with — has no
`FactoryReset` to call: the host erases the database itself with
`sqlitestore.New(db).EraseEndpoints(ctx)`, for the endpoint records, and then
`store.New(db).Erase(ctx, nil)` on the node's `*sql.DB`, which needs no sealer,
empties every table of `store` and
scrubs the file, or it removes the file; the next `New` starts
uncommissioned.
`Reseal` moves the device store's rows only, not the controller's node
registry on the same file: a controller's database rotates with
`controller.Reseal(ctx, db, old, new)`, which reseals both stores in one
transaction and scrubs once, and a registry kept alone with
`sqlstore.Reseal`. `controller.Reseal` first brings the database to the
schemas of the release that runs it, as `New` does, so a host can rotate the
key in the same start as an update; `store.Reseal` and `sqlstore.Reseal` need
the schema applied. A Reseal refused for a wrong key leaves the database at the
new schemas with every value as it was; a database that holds no store
(`store.ErrNoStore`) or that a newer release wrote (`store.ErrSchemaNewer`) is
left untouched. A secret in clear is refused with `ErrUnseal`: an update leaves
none in a sealed database, so the database was never sealed or its first
sealing did not finish, and `New` with the old key as `Sealer` seals it.

The controller takes the same sealer as `controller.Config.Sealer` (opt-in,
off by default), and its facade carries its own route:
`controller.NewAESGCMSealer(key)` builds the store's sealer,
`controller.ErrUnseal`, `controller.ErrNoSealer` and
`controller.ErrScrubIncomplete` are the store's errors for `errors.Is` (the
last wraps every error `controller.Reseal` returns after its commit, and a
`Controller.Erase` whose scrub did not finish), and `controller.Reseal`
rotates the key: `New` opens its store with `store.NewSealed` and its node
registry with `sqlstore.NewSealed`, under the same rules — a database
written without a sealer is sealed on the way in and its file scrubbed
(each store records the scrub it owes with its sealing; a scrub that did
not finish leaves both stores open, owed — `ScrubOwed` on each — and is
run by the next `New`), another key fails `New` with `store.ErrUnseal`,
and a store without the sealer reads a sealed secret as
`store.ErrNoSealer` (so `New` without it fails reading the sealed CA). The
registry carries its own seal canary (schema v3, the reserved
`matter_client_metadata` row `sqlstore.seal_canary`): `sqlstore.NewSealed`
opens it first, a marked registry refuses a clear secret value, and
`sqlstore.New` refuses to write a secret into it. The controller's factory
reset (`Controller.Erase`) drops it with the registry's rows. What a controller's database holds, sealed or
not:

| Sealed under `Config.Sealer` | Where |
| --- | --- |
| the CA: root (and ICAC) private key with its certificates | `matter_settings`, key `controller.ca` |
| the controller's fabric: IPK and operational private key with its NOC | `matter_settings`, key `controller.ca.fabric` |
| the CASE resumption records: one shared secret per node | `matter_resumption`, column `shared_secret` |
| the group key sets the controller writes to its nodes | `matter_group_keys` |
| a node's kept onboarding code (its setup passcode) | `matter_client_entries`, entry `onboarding.code`, field 0 |
| the controller's ICD Check-In key and pending key on a node | `matter_client_entries`, entry `icd.keys`, fields 0 and 1 |

| Not sealed | Where |
| --- | --- |
| the nodes' attribute values and versions | `matter_client_values`, `matter_client_versions` |
| the nodes' settings and commissioning records, the onboarding code's source, time and checks, an ICD registration's counters, subject and client type | `matter_client_entries`, entries `settings`, `record`, `onboarding`, `icd` |
| the DCL trust store a host keeps there (`controller.dcl.trust`) and every other setting | `matter_settings` |

A CA kept under another `ca.SettingStore.Key` than the default is sealed as
the default one is: both of its records are `store.SecretSetting`s. An
earlier release kept the records of such a key in clear, also in a sealed
store; those rows are refused (`store.ErrUnseal`) until the host adopts them
once with `store.AdoptSecretSetting`.

With `Config.CAKey` (`ca.Config.RootSigner`) the root key is not in the
database. A CA whose root key the database held loses it at the first `New`
with `CAKey`: the record is rewritten without the key, and the file is
scrubbed as the factory reset scrubs it, so the key's former bytes are in
none of the database's files, with or without a `Sealer`. When the scrub
cannot finish — a reader holding the `-wal`, a full disk — `New` succeeds,
logs `matter.store.seal_scrub_owed`, and the scrub stays owed
(`store.Store.ScrubOwed`) and is run by the next `New`. **Copies made
earlier still hold the key**: a backup or a snapshot, a file-system
snapshot, the storage's own old blocks. Where one may have left the host's
control, moving the key to a signer does not take it back; only a new CA
does. A database whose key an earlier release of this module moved to a
signer was not scrubbed: run `store.Scrub` on it once. The ICAC private key
of a controller with `Config.IntermediateCA` stays in the record under
`CAKey`. A program that builds `ca.New` with a signer on a store of its own
scrubs that store's medium itself.

*Source: `store/seal.go` (`Sealer`, `AESGCMSealer`, `NewSealed`;
`TestSealedStoreLeavesNoClearSecret`, `TestNewSealedSealsAClearDatabase`,
`TestSealedStoreWrongKeyOrNoSealer`, `TestSealedValueMovedDoesNotOpen`,
`TestSealedStoreRefusesClearRows`, `TestNewSealedLeavesNoClearSecretPerJournalMode`,
`TestNewSealedLeavesNoSecretDeletedBefore`, `TestAdoptSecretSettingLeavesNoFormerValue`,
`TestReadSideLengthChecks`, `TestMigrationV10DownRefusesSealedRows`), `store/migrations/v10.up.sql`,
`store/schema.sql` (`matter_resumption`), `store/resumption.go` (`SharedSecret`), `store/erase.go` (`Erase`, `Scrub`, `ErrScrubIncomplete`; `TestStoreEraseLeavesNoResidue`, `TestStoreEraseWhoseCheckpointAReaderBlocks`), `node/factory_reset.go` (`eraseStores`; `TestFactoryResetLeavesNoEndpointRecordResidue`, `TestFactoryResetWhoseScrubAReaderBlocksStillPins`), `cluster/core/network_commissioning_wifi.go` (`wifiNetworksKey`, `storedWiFiNetwork`, `WiFiNetworkCommissioning.save`), `store/icd_cipher.go` (`SettingICDKey`), `store/doorlock.go` (`SettingDoorLockCredentialKey`), `store/sqlite.go` (`OpenSQLite`), `controller/controller.go` (`Controller.oweRootKeyScrub`, `Controller.settleScrub`; `TestNewCAKeyLeavesNoFormerRootKey`, `TestNewCAKeyScrubStaysOwed`), `controller/ca/persist.go` (`SettingStore`).*

## Controller side

| Concern | Behaviour | What a host should do |
| --- | --- | --- |
| Device attestation | DAC → PAI → PAA chain, the Certification Declaration and, with a revocation store, the CRLs (Matter Core §6.2.4.1). Findings are resolved by `commissioner.Options.OnAttestationFailure`. | The zero policy rejects. A policy that accepts (`attestation.Accept`, `attestation.AcceptUnjudged`, or a function that says so) lets the steps after attestation run, network provisioning among them, so the Wi-Fi credentials or the Thread dataset of `commissioner.Options` (`WiFiNetwork`, `ThreadNetwork`) then go to a device whose attestation failed (`controller/commissioner/flow.go`, `flow.initializeSteps`, the step order). |
| Trust anchors | `attestation.Trust`: the built-in CD signers, the CSA's five and the one for tests (`attestation.KnownCDSigner`), the production PAAs and CD signers of the embedded DCL snapshot (`controller/dcl/snapshot`, refreshed by a reviewed `make update-dcl-snapshot`), plus the CSA test PAAs in `attestation.Development`; the online Distributed Compliance Ledger through `controller/dcl` on top | Use `attestation.Production` for real deployments, with a `dcl.CertificateStore` for the CRL revocation check — the snapshot holds no revocation data — and name the snapshot in its `CertificateOptions.Snapshot`. A PAA the production ledger lists no more is then withdrawn at the next update (daily by default): kept, refused as `PaaNotTrusted` from the store and from the snapshot, and trusted again once it is listed again (`controller/dcl/withdrawn.go`). A listing that failed, is empty or was cut withdraws nothing, nor does one that lacks more than a quarter of 16 or more known roots; that one is the warning `dcl.certificates.withdrawals_refused` at every update. Roots the host added itself are never withdrawn. Without an online store a root stays trusted until the module's snapshot is updated. Nothing contacts the ledger unless the host builds a client. With one, the controller also fetches the URLs the ledger's records name: CRL distribution points over `http:` or `https:` — the schema text matter.js carries allows both (`DeviceAttestationPkiRevocationDclSchema` `packages/types/src/dcl/device-attestation-revocation.ts:98-101` at db021da0) and matter.js fetches either (`DclCertificateService.ts:1639-1641`); the CRL is authenticated by its signature (`controller/dcl/revocation.go`, `CertificateStore.downloadCRL`) — and OTA images over `https:` only (`controller/dcl/ota.go`, `OTAVersions.Download`). The URLs the GitHub API's answers name, when the store mirrors the development certificates (`controller/dcl/github.go`), are treated the same way; the configured `GitHubConfig.APIURL` is the host's. Without a host `http.Client`, such a download connects to public addresses only: a loopback, private, link-local, unspecified or multicast address (IPv4, IPv6, IPv4-mapped) is refused when it is dialled — only those five classes; other special-use ranges such as 100.64.0.0/10, NAT64 64:ff9b::/96 or 6to4 2002::/16 are not refused; the check runs for the URL itself and every redirect hop, after name resolution (`internal/destguard/destguard.go`); `dcl.Client.AllowPrivateDestinations` lifts that for a lab (`softwareupdate.Images` takes the test-net client's switch for a test-net record). A host's `dcl.Client.HTTPClient` is the host's policy and is not guarded. The environment's proxy stays in use: a URL or redirect hop whose host is `localhost` or an IP address of those classes is refused before it is handed to the proxy — the host judged as net/http sends it (mapped to ASCII for a CONNECT), lower-cased, without leading or trailing dots, an IPv4 address in any inet_aton-style spelling (decimal, octal, hexadecimal, short forms) included; no proxy is handed a host outside ASCII — and a host name sent through the proxy is the proxy's to resolve and connect to. An image the host names by URL itself (`softwareupdate.Images.UpdateInfoFromURL`, `OTAVersions.DownloadHostURL`) may use `http:` and any address. A download that starts at an `https:` URL follows no redirect away from `https:`, whatever the host's `http.Client` (`downloadClient` in `controller/dcl/client.go`). |
| The fabric's root key | held in the fabric record in the host's store unless `ca.Config.RootSigner` / `ICACSigner` (and `commissioner.FabricConfig.OperationalSigner` for the operational key) hand it to a `crypto.Signer`: then the record holds the certificates and a key reference only; a three-tier PKI (root offline, an ICAC online) keeps the root out too | Protect the database, or keep the keys in an HSM, KMS or TPM behind a signer; `controller/ca/keyfile` is a passphrase-encrypted file signer and documents how to wire PKCS#11 or a KMS |
| Session resumption state | kept in the controller's database: one record per node it has had a CASE session with, holding that session's shared secret, so a restarted controller resumes instead of running full CASE (`controller/controller.go`, the `handshake.NewStoreResumption` over the store it opens in `New`; table `matter_resumption`). Without `Config.Sealer` the record is in clear, and whoever reads the database, or a copy of it, can resume a session as the controller's node with that device until the record is replaced; with it the record is sealed ([sealing at rest](#sealing-at-rest)). A device persists its records the same way, [in clear](#what-the-store-holds-in-clear) unless its store is sealed | Set `Config.Sealer` with a key outside the database, or protect the database as the fabric's keys: file permissions, an encrypted volume, backups treated as key material |
| Node identities | one fabric per controller database; node ids from the registry | Back up the database with the fabric |
| Thread border routers announced over DNS-SD | Not contacted unless the host gives `Config.ThreadDiagnostics` a transport. `otbr.DiagnosticsTransport` then sends HTTP requests to addresses of the host's own networks alone, checked where the connection is made, without a proxy or a redirect. The machine's own addresses on those networks are among them, for a border router that runs beside the controller, so any host on the link can have the controller send these requests to a service listening there on the REST port; only the loopback address is refused. `DiagnosticsConfig.AllowAddress` can refuse more. Devices, probes, answers and time are bounded ([limits](guides/limits.md)). The answers are not authenticated ([Thread border router](guides/thread-border-router.md)). | Turn it on where the user wants the diagnostics, and show them as information. |
| Kept onboarding codes | off by default. With `Config.KeepOnboardingCodes`, or after `Node.SetOnboardingCode`, the controller's store holds a node's QR or manual pairing code — the device's setup passcode — in plain text, as it holds the fabric's keys. Whoever reads the store or calls `Controller.Inventory()` can read it. The passcode is worth something whenever the device accepts it again: after a factory reset, or in a basic commissioning window. `client.SecretCode` renders as `redacted` under `fmt`, `slog` and `encoding/json`; `Reveal()` returns the text | Protect the database as the keys. An API that serves the inventory hands out setup passcodes: give it the authorisation an export of the fabric's keys would need, and call `Reveal()` only where the code is shown or printed |

### A device that is no longer trusted

`Registry.Decommission` asks the device to remove the fabric: the device does the
removing and says that it did. A device that is broken, or was changed by
someone, can answer so and keep everything. `Registry.Forget` does not reach the
device at all. What such a device still has:

- **Its operational certificate and the fabric's IPK.** The module revokes no
  operational certificate, and a node checks only that a certificate chains to
  the fabric's root. The device can go on opening CASE sessions to the
  fabric's nodes and to the controller. A session alone gives no rights: the
  node's access control list does. The controller administers its nodes under
  its own node id, so a former device has rights at a node where an entry names
  it, names no subject, or names a CASE authenticated tag it has. The
  controller itself lets only the nodes its registry holds reach the
  WebRTC requestor and the OTA provider, when it serves them, so a node that was
  decommissioned or forgotten is refused there (`controller/serve.go`,
  `servedACL`).
- **The epoch keys of its groups.** With them it can read and send the
  messages of those groups. `Controller.Groups().Remove` forgets the group on
  the controller alone; the members keep their keys.

What a host should do for a device it does not trust any more, lost and stolen
ones included:

1. Decommission it, or forget it when it cannot be reached.
2. Take it out of the access control lists and bindings of the other nodes,
   where the host has written it there.
3. Give the groups it was in new epoch keys: write a new key set to every
   member that stays (`KeySetWrite` and `GroupKeyMap` of
   GroupKeyManagement), and give the controller the same set with
   `Controller.Groups().Set`.
4. Where that is not enough, build a new fabric with a new root and commission
   the devices that stay into it. Only this makes the old certificate worthless.

## Not provided

- **Certification.** Nothing here is CSA-certified, and a product built on
  it is not certified by virtue of it ([ADR 0011](adr/0011-certifiability-is-a-goal.md)).
- **Encryption of the whole file at rest, OS hardening, network segmentation** — the host's.
- **A Thread radio on the device side** — out of scope: the module never
  joins the Thread mesh. What it serves of Thread on the device side — the
  Thread variant of NetworkCommissioning and ThreadBorderRouterManagement —
  runs against a host's border router over the OTBR REST API
  (`thread/otbr`), a plaintext HTTP link the operational dataset crosses
  in clear ([Thread border router](guides/thread-border-router.md)); the
  module's own client goes to the border router itself, not through a proxy
  the environment names. BLE
  on the device side is the host's radio (`node.Network.GATT`): its pairing
  and link security are the platform's, and the node is on it only while
  it has no fabric.

## Reporting a vulnerability

Please use GitHub's private vulnerability reporting on the repository
rather than a public issue.
