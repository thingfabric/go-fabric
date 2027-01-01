// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sealseam carries the one-way seams through which the controller
// reaches the seal of the two stores it keeps on one database — store's
// and its node registry's (controller/client/sqlstore) — where one
// operation must span both: the factory reset empties both, and
// controller.Reseal moves both to a new sealer, each in one transaction. It also carries the owed scrub
// of a secret the controller itself takes out of the file: the write is the
// controller's (through controller/ca, which knows a settings port and no
// file), the mark and the scrub are store's. The owed scrub is settled through
// it at a node's start as at a controller's.
//
// Direction of the edge: packages store and controller/client/sqlstore
// install the hooks from their init; package controller calls them. The
// seam exists because each part is a step inside a transaction or a reset
// the controller composes, not an operation a host should call alone:
// exported, a step that reseals one store inside a caller's transaction
// would let a host commit one store under the new key and the other under
// the old, the state the combined Reseal exists to remove. The public
// operations stay store.Reseal and sqlstore.Reseal, each whole.
//
// The seam is module-internal, so it cannot become a consumer-visible
// surface. This package must not import store (store imports it to install
// the hooks): the sealer is threaded through as [Sealer], whose method set
// is store.Sealer's, so either converts to the other implicitly.
package sealseam

import (
	"context"
	"database/sql"
)

// Sealer is store.Sealer's method set.
type Sealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// StoreEraseTx is store.Store.Erase's transaction on tx without the commit
// and the scrub: every table emptied, the rows the schema seeds, and the owed
// scrub marked.
var StoreEraseTx func(ctx context.Context, tx *sql.Tx) error

// RegistryEraseTx deletes every node from the node registry on tx, with the
// registry's seal canary and its own mark of an owed scrub: the controller's
// factory reset, beside [StoreEraseTx], whose mark covers the one file.
var RegistryEraseTx func(ctx context.Context, tx *sql.Tx) error

// StoreResealTx is store.Reseal's transaction on tx without the commit and
// the scrub: the schema check, the key check on store's seal canary under
// old, a clear secret row refused, every sealed value moved from old to
// next, the canary last and the owed scrub marked. An error leaves tx for
// the caller to roll back.
var StoreResealTx func(ctx context.Context, tx *sql.Tx, old, next Sealer) error

// StoreDropScrubOwed deletes store's mark of an owed scrub once a
// store.Scrub of the file finished.
var StoreDropScrubOwed func(ctx context.Context, db *sql.DB) error

// StoreOweScrub records in db that the file owes a store.Scrub, under the
// mark store.Store.ScrubOwed reads. The controller calls it before a write
// that takes a secret out of a record, so a process that ends after the write
// still owes the scrub.
var StoreOweScrub func(ctx context.Context, db *sql.DB) error

// StoreSettleScrub runs the store.Scrub db owes, if it owes one, and deletes
// the mark. owed is true when it stays owed, and err says why; an error with
// owed false is a mark that could not be read.
var StoreSettleScrub func(ctx context.Context, db *sql.DB) (owed bool, err error)

// RegistryResealTx is sqlstore.Reseal's transaction on tx without the
// commit and the scrub, as [StoreResealTx] is store's: on the node
// registry's tables and its own seal canary.
var RegistryResealTx func(ctx context.Context, tx *sql.Tx, old, next Sealer) error

// RegistryDropScrubOwed deletes the node registry's mark of an owed scrub
// once a store.Scrub of the file finished.
var RegistryDropScrubOwed func(ctx context.Context, db *sql.DB) error
