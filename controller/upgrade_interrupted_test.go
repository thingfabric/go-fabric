// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"modernc.org/sqlite"

	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// errProcessEnded is what every call after the last one of a process that
// ended answers.
var errProcessEnded = errors.New("the process ended")

// endingConnector opens connections that carry out a number of statements and
// then nothing, not even a rollback: what SQLite sees of a process that is
// killed there. The next process finds the file as the last commit left it.
type endingConnector struct {
	driver.Connector
	left *int
}

func (c endingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &endingConn{Conn: conn, left: c.left}, nil
}

type endingConn struct {
	driver.Conn
	left *int
}

func (c *endingConn) step() error {
	if *c.left <= 0 {
		return errProcessEnded
	}
	*c.left--
	return nil
}

func (c *endingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.step(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *endingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.step(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *endingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.step(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *endingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.step(); err != nil {
		return nil, err
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return endingTx{Tx: tx, conn: c}, nil
}

type endingTx struct {
	driver.Tx
	conn *endingConn
}

func (t endingTx) Commit() error {
	if err := t.conn.step(); err != nil {
		return err
	}
	return t.Tx.Commit()
}

func (t endingTx) Rollback() error {
	if err := t.conn.step(); err != nil {
		return err
	}
	return t.Tx.Rollback()
}

// upgradeEnding upgrades the database at path in a process that ends after
// the given number of statements. It reports whether the upgrade finished
// before that.
func upgradeEnding(ctx context.Context, t *testing.T, path string, statements int) bool {
	t.Helper()
	dsn := url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: url.Values{
		"_pragma": {"foreign_keys(1)", "busy_timeout(5000)", "synchronous(OFF)"}, "_txlock": {"immediate"},
	}.Encode()}
	conn, err := sqlite.NewConnector(dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(endingConnector{Connector: conn, left: &statements})
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	err = applyAll(ctx, db)
	if err != nil && !errors.Is(err, errProcessEnded) {
		t.Fatalf("%d statements before the end: %v", statements, err)
	}
	return err == nil
}

func applyAll(ctx context.Context, db *sql.DB) error {
	return errors.Join(store.Apply(ctx, db, nil), sqlitestore.Apply(ctx, db), sqlstore.Apply(ctx, db, nil))
}

// TestUpgradeEndsBetweenItsSteps ends the process after every statement of
// the upgrade of each fixture in clear, of the nodes' and of the controllers'.
// The next start finishes the upgrade: the database holds, row for row, what
// one upgrade in a single run leaves. It is not parallel to the package's other
// tests: it works without a pause, and a site on a fake clock waits before each
// step for the process to be idle.
func TestUpgradeEndsBetweenItsSteps(t *testing.T) { //nolint:tparallel // its subtests run beside each other, not beside the sites
	nodes, err := filepath.Glob("../node/testdata/upgrade/*-clear.db.gz")
	if err != nil || len(nodes) == 0 {
		t.Fatalf("no fixtures of a node: %v", err)
	}
	controllers, err := filepath.Glob("testdata/upgrade/*-clear.db.gz")
	if err != nil || len(controllers) == 0 {
		t.Fatalf("no fixtures of a controller: %v", err)
	}
	for _, file := range append(nodes, controllers...) {
		kind := "controller"
		if strings.HasPrefix(file, "..") {
			kind = "node"
		}
		t.Run(kind+"/"+strings.TrimSuffix(filepath.Base(file), "-clear.db.gz"), func(t *testing.T) {
			t.Parallel()
			ctx, content := t.Context(), gunzip(t, file)
			path := filepath.Join(t.TempDir(), "upgrade.db")
			// left are the files an end left behind, with what the next start
			// made of them: many statements only read, and leave the same one.
			left := map[[sha256.Size]byte]string{}
			upgraded := func(statements int) (dump string, finished bool) {
				if err := os.WriteFile(path, content, 0o600); err != nil {
					t.Fatal(err)
				}
				finished = upgradeEnding(ctx, t, path, statements)
				file, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(file)
				if dump, ok := left[sum]; ok {
					return dump, finished
				}
				db, err := store.OpenSQLite(path, "synchronous(OFF)")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				if err := applyAll(ctx, db); err != nil {
					t.Fatalf("the start after an end at statement %d: %v", statements, err)
				}
				left[sum] = dumpDatabase(ctx, t, db)
				return left[sum], finished
			}
			want, finished := upgraded(1 << 20)
			if !finished {
				t.Fatal("the upgrade did not finish")
			}
			ends := 0
			for ; ; ends++ {
				got, finished := upgraded(ends)
				if got != want {
					t.Errorf("an end after %d statements leaves another database:\n%s", ends, firstDifference(got, want))
				}
				if finished {
					break
				}
			}
			t.Logf("%d statements, %d files", ends, len(left))
			if ends < 10 {
				t.Errorf("the upgrade took %d statements: the test ended none of its steps", ends)
			}
		})
	}
}

// dumpDatabase is the schema and every row of the database. The times of the
// writes are left out, and the ICD keys, which the upgrade seals under a
// random nonce, stand as the store opens them.
func dumpDatabase(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	query := func(q string) (columns []string, out [][]any) {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		if columns, err = rows.Columns(); err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, into := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			out = append(out, values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return columns, out
	}
	var lines []string
	_, tables := query(`SELECT name, sql FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	for _, table := range tables {
		lines = append(lines, fmt.Sprint(table[1]))
		columns, rows := query(fmt.Sprintf(`SELECT * FROM %q`, table[0]))
		for _, row := range rows {
			line := []string{fmt.Sprint(table[0])}
			for i, column := range columns {
				if strings.HasSuffix(column, "_at") || column == "icd_key" || slices.Contains(row, any("icd_management.key")) {
					continue
				}
				line = append(line, fmt.Sprintf("%s=%x", column, row[i]))
			}
			lines = append(lines, strings.Join(line, " "))
		}
	}
	registrations, err := store.New(db).ListICDRegistrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range registrations {
		lines = append(lines, fmt.Sprintf("ICD registration %d %x %x", r.FabricIndex, uint64(r.CheckInNodeID), r.Key))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func firstDifference(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for _, line := range g {
		if !slices.Contains(w, line) {
			return "only there: " + line
		}
	}
	for _, line := range w {
		if !slices.Contains(g, line) {
			return "missing: " + line
		}
	}
	return "the lines are the same"
}

func gunzip(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
