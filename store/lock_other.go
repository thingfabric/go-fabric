// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package store

import "os"

// osLocks: no instance lock on this operating system (illumos, for one);
// OpenSQLite opens without it and the startup report says so.
const osLocks = false

// lockFD is never called where osLocks is false.
func lockFD(*os.File) (held bool, err error) { return false, nil }

// unlockFD is never called where osLocks is false.
func unlockFD(*os.File) {}
