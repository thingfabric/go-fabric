// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// The instance lock of a database file [OpenSQLite] opens: a second
// process on the same file is refused at open instead of both writing it.
//
// It mirrors matter.js's storage lock (packages/nodejs/src/fs/lock-utils.ts
// at db91886c): a lock file created exclusively and a pid file holding
// "<pid> <token>" beside it (:15-16, :80-106), a lock held by a live other
// process refused with its pid (:136-140), and a stale lock — no pid
// file, an owner that no longer exists, a pid reused with another token —
// cleaned and taken again once (:117-135, :148-170). matter.js locks the
// storage directory (matter.lock, matter.pid); a store here is one file,
// so the two files are named after it: <path>.lock and <path>.pid.
// matter.js refuses this process too ("already locked by this process",
// :136-137); here the handles of one process share the lock
// (notes/parity/by_design.md BD-Matter-StoreInstanceLock).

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
	// PID is the holder's process id, 0 when the lock was taken between
	// the cleaning of a stale lock and the retry.
	PID int
}

func (e *LockError) Error() string {
	if e.PID == 0 {
		return fmt.Sprintf("store: %q is locked by another process (lock reclaimed during retry)", e.Path)
	}
	return fmt.Sprintf("store: %q is locked by another process (pid %d)", e.Path, e.PID)
}

// Is reports target == [ErrLocked].
func (e *LockError) Is(target error) bool { return target == ErrLocked }

// held are the locks this process holds, by the database file's absolute
// path, with the number of handles that share each.
var held = struct {
	sync.Mutex
	locks map[string]int
}{locks: map[string]int{}}

// processToken is a random value unique to this process, written beside
// the pid so a reused pid (a container's entrypoint after a restart) is
// told apart from this process (lock-utils.ts:18-22).
var processToken = sync.OnceValue(func() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
})

// lockInfo is a pid file's content.
type lockInfo struct {
	pid   int
	token string
}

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
	if held.locks[key] == 0 {
		if err := lockFile(path); err != nil {
			return nil, err
		}
	}
	held.locks[key]++
	return func() {
		held.Lock()
		defer held.Unlock()
		held.locks[key]--
		if held.locks[key] > 0 {
			return
		}
		delete(held.locks, key)
		// The lock file first: a pid file left behind is overwritten by
		// the next holder, a lock file left behind needs the stale check
		// (lock-utils.ts:98-102).
		_ = os.Remove(path + lockSuffix)
		_ = os.Remove(path + pidSuffix)
	}, nil
}

// lockFile creates the lock's files for the database file at path.
func lockFile(path string) error {
	lockPath, pidPath := path+lockSuffix, path+pidSuffix
	if err := createExclusive(lockPath); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("store: lock %q: %w", path, err)
		}
		info, found := readLockInfo(pidPath)
		if !staleLock(info, found) {
			return &LockError{Path: path, PID: info.pid}
		}
		_ = os.Remove(pidPath)
		_ = os.Remove(lockPath)
		if err := createExclusive(lockPath); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return &LockError{Path: path}
			}
			return fmt.Errorf("store: lock %q: %w", path, err)
		}
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+" "+processToken()), 0o600); err != nil {
		_ = os.Remove(lockPath)
		return fmt.Errorf("store: lock %q: %w", path, err)
	}
	return nil
}

// createExclusive creates name and fails when it exists.
func createExclusive(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the caller's own store path
	if err != nil {
		return err
	}
	return f.Close()
}

// readLockInfo reads a pid file: "<pid> <token>", the token absent in
// an old-format file; found is false for a file that is missing or does
// not hold a pid.
func readLockInfo(pidPath string) (info lockInfo, found bool) {
	b, err := os.ReadFile(pidPath) //nolint:gosec // the caller's own store path
	if err != nil {
		return lockInfo{}, false
	}
	parts := strings.Fields(string(b))
	if len(parts) == 0 {
		return lockInfo{}, false
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid <= 0 {
		return lockInfo{}, false
	}
	info.pid = pid
	if len(parts) > 1 {
		info.token = parts[1]
	}
	return info, true
}

// staleLock reports a lock no live holder has: no pid file (the owner
// died before it wrote one), this process's pid — with another token the
// pid was reused (lock-utils.ts:148-170); with this process's token the
// lock is one this process left behind, since it holds none of the file
// ([held]) — or a pid no process has.
func staleLock(info lockInfo, found bool) bool {
	switch {
	case !found:
		return true
	case info.pid == os.Getpid():
		return true
	default:
		return !processAlive(info.pid)
	}
}
