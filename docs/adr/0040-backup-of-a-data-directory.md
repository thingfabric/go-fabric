# ADR 0040 — A data directory starts from its archive

- **Status**: Accepted (owner, 2027-01-01)
- **Date**: 2027-01-02
- **Related**: [ADR 0026 — architecture principles](./0026-architecture-principles.md),
  [ADR 0035 — module-private seams](./0035-module-private-seams.md),
  `notes/parity/by_design.md` entries `BD-Matter-StoreBackupDirectory` and
  `BD-Matter-StoreSnapshotToFile`

## Context

The module writes a consistent copy of a running store (`store.Snapshot`) and puts one
back (`store.Restore`). What lies between the two, when the thing that is archived is the
directory and the archiver knows files only, was a recipe in the guide that each host
implemented: a snapshot beside the store, the live store left out of the archive, the
snapshot adopted where no live store was there.

The recipe had three gaps. An archive of a daemon that was not serving had no store in it
at all, because only the hook of a serving one made the snapshot. A live store deleted by
hand beside a forgotten snapshot looked like a restore. And a node's store was in the
rollback-journal mode, whose `-journal` appears and vanishes with each write: an archiver
that lists a directory and then reads it fails on a file that is gone.

## Decision

1. **Node stores are in the write-ahead log.** `node.StorePath` asks for it as
   `controller.OpenDB` does. `store.OpenSQLite` itself names no mode: a host's own file
   keeps the one it has. The module's opener keeps `-wal` and `-shm` in place while a
   handle is open and after it, and the close of the last handle brings the log into the
   file, also where a context cut a statement short.
2. **The live stores stay in the archive,** their logs included, and a snapshot lies beside
   them while a backup runs. So an archive holds a store in every state of the daemon.
3. **A marker tells the two directories apart.** A start writes `not-in-a-backup`, and the
   archive leaves it out. With it the live store wins, without it the snapshot does. The
   absence of a store decides nothing any more.
4. **The package is `store/backup`,** on package `store` alone. It owns what has to be
   equal in every host and every later release for an archive to start: names, manifest,
   order of steps, decision. Hooks, log texts and the archiver's configuration are the
   host's.
5. **The decision is a value.** `Begin` returns for each file what it starts from, why, and
   what refuses it; a store that cannot start does not stop the others. Only a snapshot
   that is not the one its manifest names refuses the directory, because nobody can tell then
   which files are whole.
6. **Every replacement is `store.Restore`,** under an instance lock that is held from the
   check to the decision, so no number a peer remembers goes back. What is replaced is kept
   once (`set-aside/`).
7. **Plain files belong to the set,** with a check of the host's. Stores and the settings that
   name them are of one moment.
8. **A copy before a schema migration,** made by `Begin`, which holds the lock and sees the
   schema. The packages that own a schema register how to read its version through the
   module-private seam, so the package names no table. A missing copy is told and does not
   stop the migration: a full disk must not keep an update down.

## Compared with others and with before

- **matter.js** (at `2fc8945be`). Its SQLite driver is in the write-ahead log too
  (`packages/nodejs/src/storage/sqlite/platform/NodeJsSqlite.ts:27`), with `synchronous`
  NORMAL (`:28`), where this module stays at EXTRA. It has nothing for a directory that is
  archived. Its other driver keeps the snapshot it replaced and falls back to it when the
  current one cannot be read (`packages/general/src/storage/wal/WalSnapshotStore.ts:78-127`):
  a fallback inside one store's format, without a marker, a set across stores or a target the
  host names. A change of driver renames the former directory
  (`packages/general/src/storage/StorageService.ts:802-807`); decision 8 is the like of it
  for a change of schema.
- **connectedhomeip** (at `043d5633`). Its storage delegate has get, set, delete and exists
  (`src/lib/core/CHIPPersistentStorageDelegate.h:28-113`); no counterpart was found.
- **Before.** The recipe stood in the guide and in two hosts, each with its own soundness
  check and its own adoption. `Store.Former` takes their snapshots over.
- **The cut.** A host that has no archiver uses nothing of it: no role depends on the
  package. A node does not know that it is being backed up; `Snapshotter` is the one thing
  the package asks of a role, and the `SnapshotStore` of both has its shape.

## Alternatives

- **The pragma in `store.OpenSQLite`** for every handle: it would convert a host's own
  file, which may lie in a directory SQLite can read only.
- **The live stores left out of the archive, and a snapshot at each stop:** a kill and a
  failed start make no snapshot.
- **A package beside the roles that wires them:** it would need to know both, and the host's
  lifecycle. The order of `Begin`, the roles and `Opened` is four calls.
- **Refusing a migration without a copy:** an update on a full disk would keep the daemon
  down.

## Consequences

- A store of an earlier release is converted at its first start. The earlier release opens
  it after that as well.
- A node on a `StorePath` in a directory that takes no write is not promised to start:
  SQLite needs the log's index there. A `StoreDB` handle in a rollback-journal mode does.
- The names and the manifest's format are a contract with archives that exist. A change of
  the format needs a reader for the former one.
- The archive is larger during a backup: it holds each store twice.
