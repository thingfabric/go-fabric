// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package storeseam opens a SQLite store that tells of its calls under way. A
// fabrictest site counts them as its host's work: a goroutine that waits for
// the disk, or for SQLite's lock while another handle waits for the disk, is in
// no state the site could see, and its clock would run to a peer's timeout.
// And it tells a node whether the file it is to open exists, and carries the steps
// of store/backup that hold a file's instance lock across more than one operation.
//
// Direction of the edge: package store installs them from its inits,
// controller/client/sqlstore its entries of Schemas and Secrets, and controller/ca one
// of Secrets; package fabrictest calls Open,
// package node FileExists, package store/backup the rest. Typed form (ADR 0035).
package storeseam

import (
	"context"
	"database/sql"
)

// Open is store.OpenSQLite with work called with +1 as a call to the database
// begins and with -1 once it returned; a transaction is one call from its begin
// to its end. Package store sets it.
var Open func(path string, work func(delta int64), pragmas ...string) (*sql.DB, error)

// FileExists reports whether store.OpenSQLite would find a database file with
// content at path, one a decided store.Restore is to put there included, or begin
// one.
// Package store sets it.
var FileExists func(path string) (bool, error)

// Held is a database file under its instance lock, held against every handle, of
// this process too. A start holds the files of a directory while it decides what
// each of them begins from (store/backup).
type Held struct {
	// Path is the file with its symbolic links resolved.
	Path string
	// Restore is store.Restore under the lock that is held. The restored file carries
	// decision, a name for what the restore belongs to. steps, when set, is told
	// each step before it runs; its true ends the restore there, as the end of the
	// process would (a test's).
	Restore func(ctx context.Context, snapshot, decision string, steps func(step string) (interrupt bool)) error
	// RestoredFor reports whether the file carries decision: a Restore put it there, or
	// Raise raised it.
	RestoredFor func(ctx context.Context, decision string) (bool, error)
	// Open opens the file in the mode it has, as store.OpenSQLite does but for the
	// lock. The caller closes the handle before Release.
	Open func() (*sql.DB, error)
	// Release frees the lock.
	Release func()
}

// Hold takes the instance lock of the database file at path, finishes a decided
// store.Restore of it, and removes what a snapshot or a restore that was cut short
// left beside it. A file that is open is a *store.LockError. Package store sets it.
var Hold func(path string) (*Held, error)

// CheckSnapshot is the check store.Restore makes of a snapshot: a whole database, of
// no newer release, without a begun factory reset. Package store sets it.
var CheckSnapshot func(ctx context.Context, path string) error

// CheckStore judges the database file behind db as a store that is in place: whole
// says that it is a database SQLite finds no fault in, empty that it holds no table.
// An err is a check that could not be made, which says nothing about the file.
// Package store sets it.
var CheckStore func(ctx context.Context, db *sql.DB) (whole, empty bool, err error)

// Raise raises the numbers of a store that must not go back as store.Restore does, in
// place and in one transaction, and leaves decision in it. A store that carries decision
// is left as it is. Package store sets it.
var Raise func(ctx context.Context, db *sql.DB, decision string) error

// The marks of a store that no start has given one.
const (
	// MarkCopy is the mark of a copy store.Snapshot made.
	MarkCopy = "copy"
	// MarkRestored begins the mark of a store store.Restore put in place, or whose numbers
	// Raise raised; a blank and a name drawn for it follow.
	MarkRestored = "restored"
)

// StartMark is the mark of the store in db, "" for none; can is false for a database
// without a place for one. Package store sets it.
var StartMark func(ctx context.Context, db *sql.DB) (mark string, can bool, err error)

// StartMarkAlone is StartMark of the database file at path without the log or journal beside
// it, which it leaves as they are. Package store sets it.
var StartMarkAlone func(ctx context.Context, path string) (mark string, err error)

// MarkStart writes the mark of the store in db, which is of no newer release; can is as
// for StartMark. Package store sets it.
var MarkStart func(ctx context.Context, db *sql.DB, mark string) (can bool, err error)

// ResetPending reports whether a factory reset of the store was begun and is for the
// next start to finish. Package store sets it.
var ResetPending func(ctx context.Context, db *sql.DB) (bool, error)

// Schema is one of the schemas a database of the module may hold.
type Schema struct {
	// Name is a word for a file name.
	Name string
	// State tells what db holds of the schema: there is false for a database without
	// it, version is the one stamped in it, 0 for none, and due says that the open of
	// a role would migrate it.
	State func(ctx context.Context, db *sql.DB) (there bool, version int64, due bool, err error)
}

// Schemas are the schemas whose packages this program links. Each package adds its
// own from its init, so a program knows those it can migrate.
var Schemas []Schema

// SecretState is what a database holds of one kind of secret.
type SecretState int

const (
	// SecretNone says that the database has no place for the secret.
	SecretNone SecretState = iota
	// SecretClear says that whoever reads the file may read the secret.
	SecretClear
	// SecretScrubOwed says that the secret is sealed or has left the database, but its former
	// bytes may still be in the file.
	SecretScrubOwed
	// SecretSafe says that the file does not give the secret away.
	SecretSafe
)

// Secret is a kind of secret a database of the module may hold.
type Secret struct {
	// State judges db, whatever release wrote it, and writes nothing.
	State func(ctx context.Context, db *sql.DB) (SecretState, error)
}

// Secrets are the kinds whose packages this program links, added from their inits.
var Secrets []Secret

// Look reads the database file at path, which no handle has open, its log or journal
// included, and leaves it and its companions as they are. Package store sets it.
var Look func(ctx context.Context, path string, read func(db *sql.DB) error) error
