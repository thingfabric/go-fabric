// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// The instance lock of a database file [OpenSQLite] opens: a second
// process on the same file is refused at open instead of both writing it.
//
// The lock is the operating system's advisory lock on <path>.lock (flock
// on unix, LockFileEx on Windows), held for as long as a handle of this
// process is open. The kernel frees it when the holder exits, however it
// exits, so a crashed holder leaves nothing to clean and a reused pid
// refuses nothing. Beside it <path>.pid holds "<pid> <token>" — for the
// refusal's message and the startup report only, never read to decide.
//
// matter.js's storage lock is a pid file (packages/nodejs/src/fs/lock-utils.ts
// at effbe2151): a lock file created exclusively (:108-111, "wx" at :110)
// and a pid file holding "pid token" (:15-16, :80-106), a live other
// holder refused with its pid (:138-140), staleness judged from the pid
// file (:148-170) and a stale lock taken again once (:117-135). Here the
// kernel decides — a crashed holder whose pid a later process reuses
// refuses nothing — and the handles of one process share the lock
// (notes/parity/by_design.md BD-Matter-StoreInstanceLock, a divergence).

// lockSuffix and pidSuffix name the lock's two files after the database
// file.
const (
	lockSuffix = ".lock"
	pidSuffix  = ".pid"
)

// ErrLocked is a database file another instance holds open: [OpenSQLite]'s
// refusal, as a [*LockError].
var ErrLocked = errors.New("store: the database is locked by another instance")

// LockError is [OpenSQLite]'s refusal of a database file whose instance
// lock another process holds: errors.Is(err, [ErrLocked]) holds.
type LockError struct {
	// Path is the database file.
	Path string
	// PID is the holder's process id as its pid file states it, 0 when
	// the file was not readable.
	PID int
}

func (e *LockError) Error() string {
	if e.PID == 0 {
		return fmt.Sprintf("store: %q is in use by another instance", e.Path)
	}
	return fmt.Sprintf("store: %q is in use by another instance (pid %d)", e.Path, e.PID)
}

// Is reports target == [ErrLocked].
func (e *LockError) Is(target error) bool { return target == ErrLocked }

// LocksInstances reports whether [OpenSQLite] takes the instance lock on
// this operating system; where it does not, a second process on the same
// file is not refused.
const LocksInstances = osLocks

// heldLock is a lock this process holds: its open lock file and the
// number of handles that share it.
type heldLock struct {
	file  *os.File
	count int
}

// held are the locks this process holds, by the database file's absolute
// path.
var held = struct {
	sync.Mutex
	locks map[string]*heldLock
}{locks: map[string]*heldLock{}}

// processToken is a random value unique to this process, written beside
// the pid in the information file.
var processToken = sync.OnceValue(func() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
})

// acquireLock takes the instance lock of the database file at path, or
// shares the one this process holds, and returns its release.
func acquireLock(path string) (release func(), err error) {
	key, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: lock %q: %w", path, err)
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	held.Lock()
	defer held.Unlock()
	h := held.locks[key]
	if h == nil {
		f, err := lockFile(path)
		if err != nil {
			return nil, err
		}
		h = &heldLock{file: f}
		held.locks[key] = h
	}
	h.count++
	var once sync.Once
	return func() { once.Do(func() { releaseLock(key, path) }) }, nil
}

// releaseLock drops one handle's share of key's lock and frees the lock
// with the last. The pid file goes first, while the lock is still held;
// the lock file stays: removing a file another process may be opening to
// lock would let two processes lock two different files.
func releaseLock(key, path string) {
	held.Lock()
	defer held.Unlock()
	h := held.locks[key]
	if h == nil {
		return
	}
	h.count--
	if h.count > 0 {
		return
	}
	delete(held.locks, key)
	_ = os.Remove(path + pidSuffix)
	if h.file != nil {
		_ = h.file.Close() // closing the descriptor releases the lock
	}
}

// lockFile opens <path>.lock and takes the operating system's lock on it,
// then writes the information file. Another holder is a [*LockError].
func lockFile(path string) (*os.File, error) {
	if !osLocks {
		return nil, nil
	}
	f, err := os.OpenFile(path+lockSuffix, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the caller's own store path
	if err != nil {
		return nil, fmt.Errorf("store: lock %q: %w", path, err)
	}
	held, err := lockFD(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("store: lock %q: %w", path, err)
	}
	if held {
		_ = f.Close()
		return nil, &LockError{Path: path, PID: readLockPID(path + pidSuffix)}
	}
	if err := os.WriteFile(path+pidSuffix, []byte(strconv.Itoa(os.Getpid())+" "+processToken()), 0o600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("store: lock %q: %w", path, err)
	}
	return f, nil
}

// readLockPID is the pid an information file states, 0 when it is
// missing or holds none.
func readLockPID(pidPath string) int {
	b, err := os.ReadFile(pidPath) //nolint:gosec // the caller's own store path
	if err != nil {
		return 0
	}
	parts := strings.Fields(string(b))
	if len(parts) == 0 {
		return 0
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
