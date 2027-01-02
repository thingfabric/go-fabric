// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package backup keeps the stores of one data directory restorable from an archive
// that a file-level tool made of it, whatever the daemon was doing: serving, with a
// hook before and after the copy; stopped; after a start that failed; after a kill.
//
// # The recipe
//
// The live files stay in the archive. While a backup runs, a snapshot of every store
// lies beside them in [Dir] ([Directory.Take], [Directory.Remove]), for a copy of a
// file that is being written is no store. A directory a daemon has started on holds
// the file [Marker], which the archive leaves out ([Excludes]). So a start tells a
// directory that came out of an archive from its own, and [Begin] decides for each
// store which file it starts from:
//
//   - with the marker, the live store; a snapshot beside it is what a backup left,
//     and serves only where the live store is missing or damaged;
//   - without it, the snapshot, for the live files beside it are the torn copy; and
//     without a snapshot the live store, which an archive of a daemon at rest holds
//     whole, its write-ahead log included. It is checked, and a damaged one refused.
//
// A snapshot is put in place with [store.Restore], never by a rename, and a live store
// taken without the marker has its numbers raised by the same step, so that no number a
// peer remembers goes back. Where that cannot be done, [Decision].NumbersErr says so. Plain files that belong to the stores, a host's
// settings for one, are taken and restored with them ([File]): stores and settings are
// then of one moment.
//
// Stores and files come and go while a daemon runs. [Directory.Take] is given those of the
// moment, [Directory.Opened] tells of a store the daemon made, and [Directory.Forget] of
// one it deleted. One damaged store does not cost the others their backup: Take names it
// ([IncompleteError]), and the last good copy the directory has of it goes along.
//
// The package knows files, not roles: it stands on package store alone, and serves a
// node's store and a controller's alike. What a host does with it is in
// docs/guides/persistence.md.
//
// # Copies
//
// Three folders hold copies. All of them have the stores' keys in them; the folders
// are their owner's alone (0700).
//
//   - [Dir]: the snapshot of a backup that is under way, or one a restored directory
//     brought. It goes store by store with [Directory.Opened].
//   - [SetAside]: the live files restores replaced, companions included, in a folder for
//     each store and file. The next restore that replaces the same one replaces it.
//   - [BeforeMigration]: for each store the copy made before the last migration of its
//     schema, as <store>/<schema>-v<version>….db. A migration has no way back but this
//     one. While the migration has not ended, a store that was written since the copy
//     gets a second one beside it, <schema>-v<version>….latest.db.
//
// [Directory.Forget] removes a store's files from all of them. Of a store that is sealed
// ([store.NewSealed]) no copy in clear stays: [Directory.Opened] of the start that seals
// it removes them, or the next [Begin]. The same goes for a copy with the root key of a
// certificate authority that a signer keeps now.
//
// # What holds after a cut
//
// Wherever the process or the power ends, the directory is one a start decides as if
// it had not been cut:
//
//   - In [Directory.Take]: the snapshot is built in a folder with a name of its own,
//     its manifest last, and takes the name [Dir] from the one of an earlier backup with
//     two renames. An older copy that can be neither read nor linked moves over between them,
//     and the next start moves it where the process ended before. Before them that one is the snapshot; between them none has the name,
//     and the next start, which finds the new one whole, gives it to it.
//   - In a Take that fails: the earlier snapshot stays, and [Directory.Remove] leaves of it
//     what the Take has no good copy of.
//   - In [Directory.Remove]: the folder loses its name in one rename before its files go.
//   - In [Directory.Opened] and [Directory.Forget]: the manifest gives the store up
//     before its file goes. What it still names is there. What Forget has yet to remove is
//     on the marker, and the next start ends it. The marker is replaced as a
//     whole: until it lists a store the daemon made, the next start takes the store for one
//     that may be older, and raises its numbers once. It never lists a store before there
//     is one.
//   - In [Begin], before the first file is replaced: nothing has changed, the next start
//     decides the same.
//   - While files are replaced: each is the former or the restored one, whole
//     ([store.Restore]), and the former is in the set-aside folder before it goes. The
//     marker does not list them yet, but it says what is about to change, or a file of its
//     own does where there is no marker, each change under a name drawn for it; the store
//     carries the name too, written with the numbers in one transaction. The next start goes on with the files that are left: however often a
//     start ends here, a store's numbers rise by one step.
//   - After the marker is written: the live stores are the restored ones and win over
//     the snapshot, which [Directory.Opened] has yet to remove. The marker keeps what was
//     restored, and each start tells it again until that call.
//   - During the copy before a migration: the store is not migrated, and the next start
//     makes the copy again. During the migration: the copy stays as it is, and the next
//     start puts one of the store as it then is beside it.
//   - In a factory reset, which the role's next start ends: [Begin] removes the store's
//     copies before that start, and refuses the store while it cannot.
//
// On Windows directories are not synced, as in [store.Restore]: there a power cut, other
// than the end of the process, may undo a rename that was reported done.
package backup

import _ "thingfabric.dev/go-fabric/store" // the doc links above; store installs the seam
