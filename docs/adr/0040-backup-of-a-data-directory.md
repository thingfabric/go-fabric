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
   check to the decision. What is replaced is kept until the same store or file is restored again (`set-aside/`). **A live store taken
   without the marker is checked whole, and its numbers rise by the same step, in place:**
   the archive of a daemon at rest may be older than what the daemon did since, and nothing
   in the directory says so. So no number a peer remembers goes back on either way. The step
   belongs to one change of one store: a name drawn for it is on the disk before the change and in the
   store with the raised numbers, in one transaction, so a start that is cut or fails again and
   again adds one step in all. The name is used once. A copy made of the store later carries it
   as well, and a second use would take that copy for one that was raised. The first start of a release with this package cannot be told
   from such an archive and takes the step too.
7. **Plain files are taken and restored with the stores,** with a check of the host's. Stores
   and the settings that name them are of one moment. `Take` is given both for the moment; what
   `Begin` is given says only what a start decides on. A winning snapshot restores what it
   holds, whoever names it.
8. **A copy before a schema migration,** made by `Begin`, which holds the lock and sees the
   schema. The packages that own a schema register how to read its version through the
   module-private seam, so the package names no table. A missing copy is told and does not
   stop the migration: a full disk must not keep an update down. The copy belongs to the
   state it was made of: until the migration has ended, a store written since gets a second
   one beside the first. What has written it cannot be told, for a step may change rows alone.
9. **No copy in clear outlives the sealing of its store.** A sealed store whose directory
   holds a copy from before gives its secrets away all the same. The packages that keep
   secrets register how to tell from a database whether it gives them away; the start that
   seals a store removes the copies that do, or the next one, and the host is told. The damaged
   file a start set aside waits until the store has opened and for the process after that, for
   it alone has what was written last;
   the decision says that it may hold secrets in clear. That
   costs the way back to the release or the configuration without sealing.
10. **The marker lists what was taken over, and is there.** One marker for the directory would answer for a
   store no start has looked at, and a name without a store for whatever file comes to lie
   there. So a store that is new, missing or damaged at a start is not listed; the marker keeps
   apart that there was one. A name it does not list is checked and raised. `Opened`
   lists a store the daemon made while it ran, once the store is set up and its name is on the
   disk, and only where its file did not lie there when `Begin` decided. A file is known again by
   the number the file system gives it, which a deleted one leaves to the next: a doubt costs the
   step. So a cut at any
   point, and a store no start was told of, costs one step of the numbers and never saves
   one. `Forget` takes the name off. The marker also keeps what a start
   restored until `Opened` is called, and the next start tells it again: one that ends between
   the marker and the host's log would else leave a restore nobody heard of. What a process knows of a directory is one state, however
   many `Begin` it makes on it.
11. **A reset that was begun takes the copies with it.** The store says that it was; `Begin`
   sees it and removes the store's copies before the role ends the reset. The host has no
   duty there.
12. **A backup goes on without what it cannot copy, and says so.** `Take` copies every store
   and file it can, checks each copy, and returns an `*IncompleteError` that names what is
   missing. It is an error, as a snapshot without a store is none to take for a whole one, and a
   type of its own, as the snapshot stands. What is not about one file
   (the context, a full disk, a folder that takes no file, not one store copied, a former
   snapshot that cannot be read) is any other error, and the former snapshot stays. The manifest keeps what was missed, and an older good copy
   the former snapshot had of it goes along with its own time. That copy is decided on its
   own at a restore: the live file if it is whole, else the older copy, else a refusal of
   that store alone. A copy that cannot be read goes along unread. What the marker lists and
   `Take` was not given is missing too, so a store the host forgot does not go unnoticed. After a
   `Take` that failed, `Remove` keeps the copies of what it did not copy: nobody has found those
   live files good.
13. **A former snapshot of the host's recipe is a snapshot.** It takes the place of a live
   store that is missing or damaged, under the same check and with the same step of the
   numbers; the decision has a reason of its own. It is a rule and not a field of `Store`: a
   host that had to choose would choose between a store that starts and one that does not.
   Only damage counts: a live store that cannot be read for another reason stays.

14. **One process uses a directory.** `Begin`, `Take` and `Remove` hold an instance lock on the
   directory while they work, so that a start does not clear the folder another process writes
   a snapshot to. It is not held in between: that would need a call to end it, and the stores'
   own locks keep a second daemon off. Where the lock file cannot be made the start goes on.
    Where the marker is gone under the process, an archive was put there: no call changes the
    directory then, as what lies in it is the next start's to decide on.
15. **A start knows again the store the last one left.** It draws a name, writes it into the store
   and then into the marker. A listed store without the marker's name is a copy somebody put
   there: it is checked whole and its numbers rise. The store carries the former name too, so a
   start cut short between the two writes raises no false alarm. `store.Snapshot` marks each
   copy as one, and an erase keeps the name. `store.Restore` says under a name of its own that
   the numbers were raised, which holds for one start. A copy beside the log of the former
   store is refused: played into it, the log would mix two moments.

## Compared with others and with before

- **matter.js** (at `2fc8945be`). Its SQLite driver is in the write-ahead log too
  (`packages/nodejs/src/storage/sqlite/platform/NodeJsSqlite.ts:27`), with `synchronous`
  NORMAL (`:28`), where this module stays at EXTRA. Its close runs
  `wal_checkpoint(TRUNCATE)` (`:35`, and `BunSqlite.ts:44` beside it, `db.exec`), the like of the closing
  checkpoint of decision 1; on Bun it clears the flag that keeps the log's file
  (`SQLITE_FCNTL_PERSIST_WAL`, `BunSqlite.ts:38-39`), which decision 1 sets. A search for "backup" in the storage folders
  of its packages (`packages/*/src/storage`) found the WAL driver and `StorageService` alone,
  and in them nothing for a directory that is archived. Its other driver keeps the snapshot
  it replaced and falls back to it when the current one cannot be read (`restore`,
  `packages/general/src/storage/wal/WalSnapshotStore.ts:78-127`): a fallback inside one store's format, without a marker, a set across stores or a target the
  host names. A change of driver renames the former directory
  (`backupSuffix`, `packages/general/src/storage/StorageService.ts:802-807`); decision 8 is the like of it
  for a change of schema.
- **connectedhomeip** (at `043d5633`). Its storage delegate has get, set, delete and exists
  (`PersistentStorageDelegate`, `src/lib/core/CHIPPersistentStorageDelegate.h:28-113`). A search of `src/lib/support`,
  `src/platform/Linux`, `src/controller`, `examples/chip-tool` and `examples/platform/linux`
  found no counterpart; the rest of the tree was not searched.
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
- **Copying a store at rest and restoring the copy,** to raise its numbers: twice the room on
  the disk, and the timed states of a store that is most often the daemon's own would go.
- **A failed `Take` that names what failed, for a second call without it:** the snapshots of
  all sound stores are made twice, a store that fails in between needs a third call, and the
  archive does not say what it lacks.
- **The former snapshot removed before the new one is made:** less room on the disk, but the
  last good copy of a store damaged since would go with it.
- **The missed stores as a result beside the error:** a host that looks at the error alone
  would take an incomplete snapshot for a whole one.
- **The identity of the file on the marker,** to see a store that was replaced by hand: inode
  numbers are not stable on every file system a daemon runs on, and each false alarm costs a
  step of the numbers.
- **A call of its own for a store the daemon made:** the host would have to know which of two
  calls a store needs after its role is built. `Opened` can tell by what lay there.
- **Refusing a migration without a copy:** an update on a full disk would keep the daemon
  down.

## Consequences

- A store of an earlier release is converted at its first start. The earlier release opens
  it after that as well.
- A node on a `StorePath` in a directory that takes no write is not promised to start:
  SQLite needs the log's index there. A `StoreDB` handle in a rollback-journal mode does.
- The names and the manifest's format are a contract with archives that exist. A change of
  the format needs a reader for the former one.
- The archive is larger during a backup: it holds each store twice. A second snapshot needs
  its room beside the first until it is whole.
- A host that takes an `*IncompleteError` for a failed backup has none while one store is
  damaged.
- An older copy put in place by hand is not seen when it is a plain copy of the file made and
  put back within one run, or when the last start could not write its name.
- Each start writes one setting into each store, and the marker.
- Updating to the first release with this package costs each store one step of its numbers:
  event numbers by 2^32, endpoint numbers by 1000 of 65534, ConfigurationVersions by 1000,
  upon which controllers read the configuration again, the counters of Check-In and
  group messages by 2^20, that of the Rotating Device Identifier by 1000, and the serial
  numbers of a controller's certificates by a number drawn.
