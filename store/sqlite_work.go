// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql/driver"
	"sync"
)

// workingConn tells work of its connection's calls under way
// (internal/storeseam). A transaction counts from its begin to its end, the
// host's code between its statements included; rows count while the query
// runs, not while they are read.
type workingConn struct {
	*countedConn
	work func(delta int64)
}

func (c *workingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.work(1)
	tx, err := c.countedConn.BeginTx(ctx, opts)
	if err != nil {
		c.work(-1)
		return nil, err
	}
	return &workingTx{Tx: tx, end: sync.OnceFunc(func() { c.work(-1) })}, nil
}

func (c *workingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.work(1)
	defer c.work(-1)
	return c.countedConn.PrepareContext(ctx, query)
}

func (c *workingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.work(1)
	defer c.work(-1)
	return c.countedConn.ExecContext(ctx, query, args)
}

func (c *workingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.work(1)
	defer c.work(-1)
	return c.countedConn.QueryContext(ctx, query, args)
}

func (c *workingConn) Close() error {
	c.work(1)
	defer c.work(-1)
	return c.countedConn.Close()
}

type workingTx struct {
	driver.Tx
	end func()
}

func (t *workingTx) Commit() error {
	defer t.end()
	return t.Tx.Commit()
}

func (t *workingTx) Rollback() error {
	defer t.end()
	return t.Tx.Rollback()
}
