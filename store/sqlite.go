// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/internal/storeseam"

	// The pure-Go SQLite driver behind [OpenSQLite]. A host that hands the
	// node its own handle (node.StoreDB) picks its driver itself.
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// sqlitePragmas are applied to every connection of the pool
// [OpenSQLite] opens, as the DSN's `_pragma` parameters (a pragma set by a
// statement reaches one pooled connection only): foreign_keys carries the
// store's cascade on fabric removal, busy_timeout makes a contended write
// wait instead of failing — what the reference daemon's openDB set before
// the facade opened the file itself. synchronous(EXTRA) keeps what a commit
// confirmed: with a rollback journal the commit is the deletion of the
// journal, and EXTRA alone syncs the directory after it. Under FULL, SQLite's
// default, a power cut can bring the deleted journal's name back, and the
// next open rolls the transaction back that a peer was told had succeeded.
// The write-ahead log needs no more than FULL, which syncs the log at each
// commit and its directory entry at the first; SQLite makes no difference
// between the two there (the comment above sqlite3PagerSetFlags, in
// modernc.org/sqlite v1.64.0 lib/sqlite_g_0000000000000294.go:26699-26700), so
// one setting serves both modes.
var sqlitePragmas = []string{"foreign_keys(1)", "busy_timeout(5000)", "synchronous(EXTRA)"}

// sqliteTxLock makes every transaction begun on a pool [OpenSQLite]
// opens — except one begun with [database/sql.TxOptions].ReadOnly — a
// BEGIN IMMEDIATE (modernc.org/sqlite's `_txlock`, driver.go:201; read-only
// transactions keep a plain BEGIN, tx.go:27). The store's transactions read
// before they write: a plain BEGIN starts them as read transactions that
// upgrade on the first write, and SQLite refuses an upgrade beside another
// writer with SQLITE_BUSY *without* consulting the busy handler, because
// waiting could deadlock (endpoint/sqlitestore's UpsertEndpointAssigning
// explains the same). Taking the write lock at BEGIN makes a contended
// transaction wait out busy_timeout instead (issue 778).
const sqliteTxLock = "immediate"

// OpenSQLite opens the SQLite database file at path (created on first
// use) with the module's pure-Go driver (modernc.org/sqlite), foreign keys
// on, a busy timeout of 5 s and synchronous EXTRA on every pooled connection,
// plus the `_pragma` values in pragmas (journal_mode(WAL), for one); one of
// them that names a pragma of these replaces it. With EXTRA a transaction whose commit returned survives a
// power cut, in the rollback-journal modes too ([sqlitePragmas]). The `file:`
// URI is built with net/url, so a path holding `#`, `?` or `%` names that
// file and keeps the pragmas instead of ending the file name early; a
// relative path stays relative (no authority). The caller owns the
// handle. Every transaction that is not read-only begins IMMEDIATE
// ([sqliteTxLock]), so a transaction that reads before it writes waits
// for a concurrent writer instead of failing. A host that hands the
// module a handle of its own (node.StoreDB, controller Config.DB) should
// open it the same way. It is the module's one SQLite opener: node.StorePath,
// controller.OpenDB, fabrictest and the examples open their files with it.
//
// The file is locked to this process: an OpenSQLite of it in another
// process while a handle of this one is open is refused with a
// [*LockError] ([ErrLocked]) naming the holder's pid, as matter.js refuses
// a second process on its storage. The lock is the operating system's
// advisory lock on <path>.lock (flock, LockFileEx), which the kernel frees
// when the holder exits, a crash included; <path>.pid names the holder.
// Handles of one process share the lock (SQLite serialises them); it is
// released when the last handle and its last connection have closed.
// Where the operating system offers neither lock ([LocksInstances] is
// false) the file is opened unlocked.
//
// A file OpenSQLite creates is readable and writable by its owner only
// (0600): it holds the node's private operational keys (a controller's
// CA root key too) unencrypted. SQLite creates the -wal and -shm files
// with the database file's permissions. An existing file keeps the
// permissions it has.
func OpenSQLite(path string, pragmas ...string) (*sql.DB, error) {
	return openSQLite(path, nil, pragmas...)
}

func init() { storeseam.Open = openSQLite }

// openSQLite is OpenSQLite whose handle tells work, when it is set, of each
// call under way: +1 as it begins, -1 once it returned (internal/storeseam).
func openSQLite(path string, work func(delta int64), pragmas ...string) (*sql.DB, error) {
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil { //nolint:gosec // the caller's own store path
		_ = f.Close()
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("store: create sqlite %q: %w", path, err)
	}
	dsn := url.URL{
		Scheme:   "file",
		OmitHost: true, // file:rel.db and file:/abs.db — never file://rel.db, whose authority SQLite refuses
		Path:     path,
		RawQuery: url.Values{
			"_pragma": withOwnPragmas(pragmas),
			"_txlock": {sqliteTxLock},
		}.Encode(),
	}
	conn, err := sqlite.NewConnector(dsn.String())
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite %q: %w", path, err)
	}
	release, err := acquireLock(path)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(&lockedConnector{Connector: conn, release: release, work: work}), nil
}

// withOwnPragmas are the caller's pragmas and those of [sqlitePragmas] the
// caller names none for. The driver runs the list in lexicographic order, not
// in this one, so of two values for one pragma the caller's would not always
// be the last.
func withOwnPragmas(pragmas []string) []string {
	name := func(pragma string) string {
		n, _, _ := strings.Cut(strings.ReplaceAll(pragma, "=", "("), "(")
		return strings.ToLower(strings.TrimSpace(n))
	}
	out := slices.Clone(pragmas)
	for _, own := range sqlitePragmas {
		if !slices.ContainsFunc(pragmas, func(p string) bool { return name(p) == name(own) }) {
			out = append(out, own)
		}
	}
	return out
}

// lockedConnector is the connector of a database [OpenSQLite] opened: it
// releases the file's instance lock once the handle is closed and the
// last of its connections with it — database/sql's DB.Close closes the
// connector (an io.Closer) before a connection still in use returns and
// closes, and SQLite holds the file until then.
type lockedConnector struct {
	driver.Connector
	release func()
	// work, when set, hears of the calls under way ([workingConn]).
	work func(delta int64)

	mu       sync.Mutex
	open     int
	closed   bool
	released bool
}

// Connect opens a connection counted against the lock.
func (c *lockedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.work != nil {
		c.work(1)
		defer c.work(-1)
	}
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	full, ok := conn.(fullConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("store: the SQLite driver's connection %T lacks an interface database/sql uses", conn)
	}
	c.mu.Lock()
	c.open++
	c.mu.Unlock()
	counted := &countedConn{fullConn: full, owner: c}
	if c.work != nil {
		return &workingConn{countedConn: counted, work: c.work}, nil
	}
	return counted, nil
}

// Close marks the handle closed and releases the lock when no connection
// remains.
func (c *lockedConnector) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.maybeRelease()
	return nil
}

// connClosed counts one connection gone.
func (c *lockedConnector) connClosed() {
	c.mu.Lock()
	c.open--
	c.mu.Unlock()
	c.maybeRelease()
}

// maybeRelease releases the lock, once, when the handle is closed and no
// connection is open.
func (c *lockedConnector) maybeRelease() {
	c.mu.Lock()
	ready := c.closed && c.open == 0 && !c.released
	if ready {
		c.released = true
	}
	c.mu.Unlock()
	if ready {
		c.release()
	}
}

// fullConn is what database/sql uses of a modernc.org/sqlite connection:
// countedConn passes every one of them on, so wrapping hides none.
type fullConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// countedConn is a connection that tells its connector when it closes.
type countedConn struct {
	fullConn
	owner *lockedConnector
	once  sync.Once
	// readOnly: SQLite refused a write because it holds the file read-only.
	readOnly atomic.Bool
}

// ExecContext runs the statement and notes a connection that cannot write.
// SQLite opens a file read-only when the medium takes no write at that moment,
// and the connection stays so for its life; database/sql asks IsValid before
// it keeps one, so the next write gets a new connection and succeeds once the
// medium takes writes again, without a restart of the service.
func (c *countedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	res, err := c.fullConn.ExecContext(ctx, query, args)
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&0xff == sqlite3.SQLITE_READONLY {
		c.readOnly.Store(true)
	}
	return res, err
}

// IsValid is the driver's answer, and false once the connection proved
// read-only.
func (c *countedConn) IsValid() bool { return !c.readOnly.Load() && c.fullConn.IsValid() }

// Close closes the connection and counts it gone, once.
func (c *countedConn) Close() error {
	err := c.fullConn.Close()
	c.once.Do(c.owner.connClosed)
	return err
}
