// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

const (
	// Marker is the file a start writes once it has decided. The backup leaves it
	// out, so a directory without it comes out of an archive, or is new.
	Marker = "not-in-a-backup"
	// Dir is the folder of a backup's snapshots.
	Dir = "backup-snapshot"
	// SetAside is the folder of the live files restores replaced, for each store and file
	// those of its last one.
	SetAside = "set-aside"
	// BeforeMigration is the folder of the copies made before a schema migration.
	BeforeMigration = "before-migration"
)

// A folder is made and given up under a name of its own, so that the one under its
// real name is always whole.
const (
	dirNew   = Dir + ".new"
	dirOld   = Dir + ".old"
	asideNew = SetAside + ".new"
	asideOld = SetAside + ".old"
)

// Excludes are the patterns of what a backup of the directory leaves out. A pattern is
// matched against the end of a path, name by name, with `*` for any part of one name;
// a folder that matches is left out with what is in it. They are [Marker], without
// which the recipe stands on nothing, and the file it is made in; the shared-memory
// index of a store, its lock, which Windows lets nobody read while the store is open,
// and its holder's process id, which a stop removes or a start writes anew; the
// temporary files of a snapshot, a restore and a settings file; and the copies that are
// a way back on this machine alone, [SetAside] and [BeforeMigration].
//
// Everything else belongs to the archive: [Dir], the stores and their write-ahead logs
// ("-wal"), which hold confirmed writes the store's file lacks.
func Excludes() []string {
	return []string{
		Marker, begunFile,
		"*-shm", "*.lock", "*.pid", "*.tmp-*", "*.part-*",
		Dir + ".*", Dir + ".*/*",
		SetAside + "*", SetAside + "*/*", SetAside + "*/*/*",
		BeforeMigration, BeforeMigration + "/*", BeforeMigration + "/*/*",
	}
}

// excluded reports whether a backup leaves the file name of the directory out.
func excluded(name string) bool {
	for _, p := range Excludes() {
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}

// ErrName is a name the directory cannot keep a store or a file under: one that is no
// plain file name, or that the recipe or a store's companions use.
var ErrName = errors.New("backup: not a name for a file of the directory")

// CheckName returns [ErrName] for a name [Begin] would refuse, and fail with for every
// store and file of its set. A host that takes names from its settings or its user asks it
// where the name is given.
func CheckName(name string) error { return checkName(name) }

// checkName refuses what is not the name of a file in the directory. The names of a
// manifest pass it as those of a host do: a path in one would lead out of it.
func checkName(name string) error {
	bad := name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.VolumeName(name) != "" ||
		name == Dir || name == manifestName || name == asideID || excluded(name)
	for _, suffix := range []string{"-wal", "-journal", ".lock", ".restore-pending"} {
		bad = bad || strings.HasSuffix(name, suffix)
	}
	if bad {
		return fmt.Errorf("%w: %q", ErrName, name)
	}
	return nil
}
