// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package storeimage is test support: databases that begin with their schema.
// Creating the tables takes most of the time a store needs to open, under the
// race detector tens of milliseconds, and a test binary opens hundreds.
package storeimage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"thingfabric.dev/go-fabric/store"
)

// Template is an empty database with a schema, made once and copied.
type Template struct {
	apply []func(context.Context, *sql.DB) error
	image func() ([]byte, error)
}

// NewTemplate is the template of the schemas apply creates, in order. It is
// made when the first copy is.
func NewTemplate(apply ...func(context.Context, *sql.DB) error) *Template {
	t := &Template{apply: apply}
	t.image = sync.OnceValues(t.create)
	return t
}

// New is apply for [NewTemplate], of a schema whose upgrade logs what it takes out of
// a database: a new one holds nothing to take out.
func New(apply func(context.Context, *sql.DB, *slog.Logger) error) func(context.Context, *sql.DB) error {
	return func(ctx context.Context, db *sql.DB) error { return apply(ctx, db, nil) }
}

// Create writes the database to path, a file that does not exist. Its reader
// applies the schemas as to any database: they find their tables.
func (t *Template) Create(path string) error {
	image, err := t.image()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: a test's own file
	if err != nil {
		return fmt.Errorf("storeimage: %w", err)
	}
	_, err = f.Write(image)
	return errors.Join(err, f.Close())
}

// create makes the image. The journal is SQLite's default, so the file is
// whole once the handle is closed; a reader sets its own.
func (t *Template) create() (image []byte, err error) {
	dir, err := os.MkdirTemp("", "storeimage")
	if err != nil {
		return nil, fmt.Errorf("storeimage: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "template.db")
	db, err := store.OpenSQLite(path, "synchronous(OFF)")
	if err != nil {
		return nil, fmt.Errorf("storeimage: %w", err)
	}
	for _, apply := range t.apply {
		if err := apply(context.Background(), db); err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("storeimage: %w", err)
	}
	return os.ReadFile(path) //nolint:gosec // G304: written above
}
