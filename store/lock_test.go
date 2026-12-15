// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestOpenSQLiteSharesTheLockInOneProcess: handles of one process share
// the file's lock; the last close releases it.
func TestOpenSQLiteSharesTheLockInOneProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	first, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatalf("lock file while a handle is open: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("lock file after the last close: %v", err)
	}
}

// TestOpenSQLiteRefusesALiveOtherHolder: a lock whose pid file names a
// live other process is refused with that pid.
func TestOpenSQLiteRefusesALiveOtherHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	writeLock(t, path, strconv.Itoa(os.Getppid())+" othertoken")
	_, err := store.OpenSQLite(path)
	var le *store.LockError
	if !errors.As(err, &le) || !errors.Is(err, store.ErrLocked) || le.PID != os.Getppid() || le.Path != path {
		t.Fatalf("open: %v (%+v)", err, le)
	}
	if le.Error() == "" || (&store.LockError{Path: path}).Error() == le.Error() {
		t.Fatal("texts")
	}
}

// TestOpenSQLiteTakesAStaleLock: a lock without a pid file, with a pid no
// process has, or with this process's pid (a reused pid, or a lock this
// process left behind) is stale and taken over (lock-utils.ts:148-170).
func TestOpenSQLiteTakesAStaleLock(t *testing.T) {
	cases := map[string]string{
		"no pid file":   "",
		"dead pid":      strconv.Itoa(deadPID(t)),
		"reused pid":    strconv.Itoa(os.Getpid()) + " notthistoken",
		"malformed pid": "x",
	}
	for name, pid := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "matter.db")
			writeLock(t, path, pid)
			db, err := store.OpenSQLite(path)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			_ = db.Close()
		})
	}
}

// TestOpenSQLiteLockThatCannotBeCreated: a lock file that cannot be
// created — its directory is a regular file, which no user, root included,
// can create a file in — fails the open with the cause, not as locked.
func TestOpenSQLiteLockThatCannotBeCreated(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenSQLite(filepath.Join(notADir, "matter.db")); err == nil || errors.Is(err, store.ErrLocked) {
		t.Fatalf("open: %v", err)
	}
}

// writeLock leaves a lock file, and a pid file holding pid unless it is
// "".
func writeLock(t *testing.T, path, pid string) {
	t.Helper()
	if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if pid != "" {
		if err := os.WriteFile(path+".pid", []byte(pid), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// deadPID is a pid no process has: a child that has exited and was reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := os.StartProcess(exe, []string{exe, "-test.run=^$"}, &os.ProcAttr{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	return p.Pid
}

// TestOpenSQLiteLockPIDUnwritable: a pid file that cannot be written fails
// the open and leaves no lock behind.
func TestOpenSQLiteLockPIDUnwritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	if err := os.Mkdir(path+".pid", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenSQLite(path); err == nil || errors.Is(err, store.ErrLocked) {
		t.Fatalf("OpenSQLite: %v, want the pid file's error", err)
	}
	if _, err := os.Stat(path + ".lock"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lock left behind: %v", err)
	}
}
