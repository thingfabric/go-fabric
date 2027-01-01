// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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
	"syscall"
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
// at 2fc8945be): a lock file created exclusively (:108-111, "wx" at :110)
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
	// exclusive: [Restore] holds it, and shares it with no handle.
	exclusive bool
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
// shares the one this process holds, and returns its release. The first
// handle finishes a [Restore] the file waits for ([finishRestore]).
func acquireLock(path string) (release func(), err error) {
	key, err := lockKey(path)
	if err != nil {
		return nil, err
	}
	held.Lock()
	defer held.Unlock()
	h := held.locks[key]
	if h != nil && h.exclusive {
		return nil, &LockError{Path: path, PID: os.Getpid()}
	}
	if h == nil {
		if h, err = lockAs(key, path); err != nil {
			return nil, err
		}
		if err := finishRestore(key, nil); err != nil {
			releaseLocked(key)
			return nil, fmt.Errorf("store: finish the restore of %q: %w", path, err)
		}
	}
	h.count++
	return releaser(key), nil
}

// acquireLockExclusive takes the instance lock of the database file at path
// for [Restore]: refused while this process holds it too. key is the file's
// absolute path with its symbolic links resolved.
func acquireLockExclusive(path string) (key string, release func(), err error) {
	if key, err = lockKey(path); err != nil {
		return "", nil, err
	}
	held.Lock()
	defer held.Unlock()
	if held.locks[key] != nil {
		return "", nil, &LockError{Path: path, PID: os.Getpid()}
	}
	h, err := lockAs(key, path)
	if err != nil {
		return "", nil, err
	}
	h.count, h.exclusive = 1, true
	return key, releaser(key), nil
}

// maxLinks bounds the links [lockKey] follows to a file that does not exist.
const maxLinks = 40

// lockKey is the key of the database file at path in held.locks: absolute, its
// symbolic links resolved, also those that lead to a file the open is yet to
// create: every later open finds that file under its own name.
func lockKey(path string) (string, error) {
	key, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("store: lock %q: %w", path, err)
	}
	for range maxLinks {
		if resolved, err := filepath.EvalSymlinks(key); err == nil {
			return resolved, nil
		}
		resolved, ok := canonical(key)
		if !ok {
			return key, nil // the open says what is wrong with the directory
		}
		target, err := os.Readlink(resolved)
		if err != nil {
			return resolved, nil //nolint:nilerr // no link: the file to create
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(resolved), target)
		}
		key = target
	}
	return "", fmt.Errorf("store: lock %q: more than %d symbolic links", path, maxLinks)
}

// lockAs takes the operating system's lock for key, held by no handle yet.
// The caller holds held.
func lockAs(key, path string) (*heldLock, error) {
	f, err := lockFile(key, path)
	if err != nil {
		return nil, err
	}
	h := &heldLock{file: f}
	held.locks[key] = h
	return h, nil
}

// releaser is the release of one handle's share, which counts once.
func releaser(key string) func() {
	return sync.OnceFunc(func() {
		held.Lock()
		defer held.Unlock()
		releaseLocked(key)
	})
}

// releaseLocked drops one handle's share of key's lock and frees the lock
// with the last; the caller holds held. The pid file goes first, while the lock is still held;
// the lock file stays: removing a file another process may be opening to
// lock would let two processes lock two different files.
func releaseLocked(key string) {
	h := held.locks[key]
	if h == nil {
		return
	}
	h.count--
	if h.count > 0 {
		return
	}
	delete(held.locks, key)
	_ = os.Remove(key + pidSuffix)
	if h.file != nil {
		_ = h.file.Close() // closing the descriptor releases the lock
	}
}

// lockFile opens <key>.lock and takes the operating system's lock on it,
// then writes the information file. Another holder is a [*LockError] that names
// path. key has the symbolic links resolved: a process that opens the file under
// another name finds the same lock.
func lockFile(key, path string) (*os.File, error) {
	if !osLocks {
		return nil, nil
	}
	f, err := os.OpenFile(key+lockSuffix, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the caller's own store path
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		// A medium that takes no write: the lock file an earlier run left is
		// locked as well when it is only read.
		if r, rerr := os.Open(key + lockSuffix); rerr == nil { //nolint:gosec // as above
			f, err = r, nil
		}
	}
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
		return nil, &LockError{Path: path, PID: readLockPID(key + pidSuffix)}
	}
	// Information only: on a full or read-only medium the lock stands without
	// it, and a refusal then names no pid. A former holder's goes, so it names
	// no wrong one.
	if err := os.WriteFile(key+pidSuffix, []byte(strconv.Itoa(os.Getpid())+" "+processToken()), 0o600); err != nil {
		_ = os.Remove(key + pidSuffix)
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
