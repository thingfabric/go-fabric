// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// lockHolderEnv names the database file a re-executed test binary opens
// and holds until it is killed (TestMain).
const lockHolderEnv = "GOFABRIC_STORE_LOCK_HOLDER"

// TestMain runs the lock holder of the cross-process tests when the
// environment names one, else the tests.
func TestMain(m *testing.M) {
	if path := os.Getenv(lockHolderEnv); path != "" {
		holdLock(path)
		return
	}
	os.Exit(m.Run())
}

// holdLock opens path, says "ready" and blocks until its standard input
// ends or the process is killed — it never closes the handle itself.
func holdLock(path string) {
	db, err := store.OpenSQLite(path)
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	_ = db.Ping()
	fmt.Println("ready")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
}

// refusedOpen is what another process says that opens path: the error of its
// open, or "ready".
func refusedOpen(t *testing.T, path string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), lockHolderEnv+"="+path)
	out, _ := cmd.Output()
	return string(out)
}

// startHolder starts a process that holds path's lock and returns it
// once the lock is taken.
func startHolder(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), lockHolderEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("holder: %q %v", line, err)
	}
	return cmd
}

// TestOpenSQLiteSharesTheLockInOneProcess: handles of one process share
// the file's lock; the last close releases it and removes the pid file.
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
	if _, err := os.Stat(path + ".pid"); store.LocksInstances && err != nil {
		t.Fatalf("pid file while a handle is open: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".pid"); !os.IsNotExist(err) {
		t.Fatalf("pid file after the last close: %v", err)
	}
}

// TestOpenSQLiteKeepsTheLockForAConnectionInUse: DB.Close returns before
// a connection still in use closes; the lock stays until it does.
func TestOpenSQLiteKeepsTheLockForAConnectionInUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".pid"); store.LocksInstances && err != nil {
		t.Fatalf("lock released while a connection is open: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".pid"); !os.IsNotExist(err) {
		t.Fatalf("lock after the last connection closed: %v", err)
	}
}

// TestOpenSQLiteRefusesAnotherProcess: a database file another process
// holds open is refused with that process's pid; once the holder dies —
// killed, so it cleans nothing — the kernel has freed the lock and the
// pid file it left is no refusal.
func TestOpenSQLiteRefusesAnotherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	holder := startHolder(t, path)
	db, err := store.OpenSQLite(path)
	if !store.LocksInstances {
		// No instance lock here: the second process opens, as documented.
		if err != nil {
			t.Fatalf("open without a lock: %v", err)
		}
		_ = db.Close()
		return
	}
	var le *store.LockError
	if !errors.As(err, &le) || !errors.Is(err, store.ErrLocked) || le.PID != holder.Process.Pid || le.Path != path {
		t.Fatalf("open: %v (%+v)", err, le)
	}
	if (&store.LockError{Path: path}).Error() == le.Error() {
		t.Fatal("the text names no pid")
	}
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	if _, err := os.Stat(path + ".pid"); err != nil {
		t.Fatalf("the killed holder's pid file: %v", err)
	}
	db, err = store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open after the holder died: %v", err)
	}
	_ = db.Close()
}

// TestOpenSQLiteRefusesAnotherProcessUnderAnotherName: a database file opened
// through a symbolic link is the file it leads to, for another process as well.
func TestOpenSQLiteRefusesAnotherProcessUnderAnotherName(t *testing.T) {
	dir := t.TempDir()
	path, link := filepath.Join(dir, "matter.db"), filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	holder := startHolder(t, path)
	db, err := store.OpenSQLite(link)
	if err == nil {
		_ = db.Close()
	}
	if !store.LocksInstances {
		// No instance lock here: the second process opens, as documented.
		if err != nil {
			t.Fatalf("open without a lock: %v", err)
		}
		return
	}
	if le := (*store.LockError)(nil); !errors.As(err, &le) || le.PID != holder.Process.Pid || le.Path != link {
		t.Fatalf("open through the link: %v, want a refusal that names process %d", err, holder.Process.Pid)
	}
}

// TestTheFirstOpenThroughALinkLocksItsTarget: a store made through links whose file
// does not exist yet has the lock of that file, as every later open has, so that a
// restore is refused under either name and the lock's files lie beside the store.
func TestTheFirstOpenThroughALinkLocksItsTarget(t *testing.T) {
	t.Parallel()
	data, dir := t.TempDir(), t.TempDir()
	path, link, relative := filepath.Join(data, "matter.db"), filepath.Join(data, "link.db"), filepath.Join(dir, "first.db")
	if err := os.Symlink("matter.db", link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link, relative); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(relative)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(dir, "snapshot.db")
	if err := store.Snapshot(t.Context(), db, snapshot); err != nil {
		t.Fatal(err)
	}
	if !store.LocksInstances {
		return
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Errorf("no lock beside the store: %v", err)
	}
	for _, name := range []string{path, link, relative} {
		if err := store.Restore(t.Context(), snapshot, name); !errors.Is(err, store.ErrLocked) {
			t.Errorf("Restore to %s = %v, want ErrLocked", name, err)
		}
	}
}

// TestALinkThatLeadsNowhereIsNoStore: links that lead to each other end in an error,
// not in a loop.
func TestALinkThatLeadsNowhereIsNoStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	if err := errors.Join(os.Symlink(a, b), os.Symlink(b, a)); err != nil {
		t.Fatal(err)
	}
	if db, err := store.OpenSQLite(a); err == nil {
		_ = db.Close()
		t.Fatal("a link to itself was opened")
	}
}

// TestOpenSQLiteIgnoresAStalePIDFile: lock files no process holds — any
// pid, this process's own included — are no refusal.
func TestOpenSQLiteIgnoresAStalePIDFile(t *testing.T) {
	for name, pid := range map[string]string{
		"no pid file": "", "other pid": strconv.Itoa(os.Getppid()) + " token",
		"own pid": strconv.Itoa(os.Getpid()) + " token", "malformed": "x",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "matter.db")
			if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if pid != "" {
				if err := os.WriteFile(path+".pid", []byte(pid), 0o600); err != nil {
					t.Fatal(err)
				}
			}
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

// TestOpenSQLiteLockPIDUnwritable: a pid file that cannot be written — a full
// disk — does not keep the store from opening, and the lock holds without it.
func TestOpenSQLiteLockPIDUnwritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	if err := os.Mkdir(path+".pid", 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory with something in it, which no remove takes away either.
	if err := os.WriteFile(filepath.Join(path+".pid", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if store.LocksInstances {
		if out := refusedOpen(t, path); !strings.Contains(out, "in use by another instance") {
			t.Errorf("another process: %q, want the refusal", out)
		}
	}
}

// TestOpenSQLiteRefusalWithoutAReadablePID: the refusal does not depend
// on the information file — a holder whose pid file is gone, empty,
// malformed or not positive is still refused, with PID 0 and a text that
// names no pid.
func TestOpenSQLiteRefusalWithoutAReadablePID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "matter.db")
	startHolder(t, path)
	if !store.LocksInstances {
		return // no lock, no refusal: TestOpenSQLiteRefusesAnotherProcess
	}
	for name, content := range map[string]string{"missing": "", "empty": " ", "malformed": "x token", "zero": "0 token", "negative": "-4 token"} {
		if content == "" {
			if err := os.Remove(path + ".pid"); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path+".pid", []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := store.OpenSQLite(path)
		var le *store.LockError
		if !errors.As(err, &le) || le.PID != 0 || strings.Contains(le.Error(), "pid") {
			t.Errorf("%s: %v (%+v), want a refusal without a pid", name, err, le)
		}
	}
}
