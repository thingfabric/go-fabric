// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package storeseam opens a SQLite store that tells of its calls under way. A
// fabrictest site counts them as its host's work: a goroutine that waits for
// the disk, or for SQLite's lock while another handle waits for the disk, is in
// no state the site could see, and its clock would run to a peer's timeout.
// And it tells a node whether the file it is to open exists.
//
// Direction of the edge: package store installs both from its init; package
// fabrictest calls Open, package node FileExists. Typed form (ADR 0035).
package storeseam

import "database/sql"

// Open is store.OpenSQLite with work called with +1 as a call to the database
// begins and with -1 once it returned; a transaction is one call from its begin
// to its end. Package store sets it.
var Open func(path string, work func(delta int64), pragmas ...string) (*sql.DB, error)

// FileExists reports whether store.OpenSQLite would find a database file with
// content at path, one a decided store.Restore is to put there included, or begin
// one.
// Package store sets it.
var FileExists func(path string) (bool, error)
