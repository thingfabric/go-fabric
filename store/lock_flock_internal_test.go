// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"path/filepath"
	"syscall"
	"testing"
)

// The lock is free once the last handle closed, also while a child process that is
// being started holds a copy of its descriptor.
func TestTheLockIsFreeBesideACopyOfItsDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	key, err := lockKey(path)
	if err != nil {
		t.Fatal(err)
	}
	held.Lock()
	inChild, err := syscall.Dup(int(held.locks[key].file.Fd())) //nolint:gosec // a descriptor fits an int
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(inChild) }()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = OpenSQLite(path); err != nil {
		t.Fatalf("the store opened again: %v", err)
	}
	_ = db.Close()
}
