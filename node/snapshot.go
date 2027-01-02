// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/store"
)

// ErrSnapshotUnsupported is the error of [Node.SnapshotStore] on a node
// whose state is not all in one SQLite database of its own: a
// [StorePorts] node (store/memstore, say), or a [StorePath] or [StoreDB]
// node with a Credentials or Endpoints override, whose rows the
// override keeps elsewhere. The host backs those stores up itself
// (store.Snapshot copies any SQLite handle it holds).
var ErrSnapshotUnsupported = errors.New("node: the store is not one SQLite database of the node's: no snapshot")

// SnapshotStore writes a consistent copy of the node's store to path,
// for a hot backup of a running node: the SQLite database of [StorePath]
// or [StoreDB], which holds both the credential store (fabrics,
// operational keys, ACL, groups, persisted subscriptions, settings) and
// the endpoint numbers. It is store.Snapshot on that database: one read
// transaction, beside which the running node's writers go on ([StorePath]; on
// a [StoreDB] in a rollback journal they wait under the busy timeout), the copy is compacted (no bytes of deleted rows),
// a sealed store's copy stays sealed and opens only with the same
// [Sealer], and the file appears at path atomically, replacing one that
// is there. A node started on the copy — store.Restore puts it in the
// store's place before [New] — has the fabrics, keys and endpoint numbers of the moment of
// the snapshot. The copy is the host's from then on: [Node.FactoryReset]
// erases the store, not a snapshot of it.
//
// That no writer fails holds for a [StorePath] node (store.OpenSQLite
// puts the busy timeout on every connection) and for a [StoreDB] handle
// whose every connection has a busy timeout and whose pool has a
// connection beside the snapshot's: on a handle limited to one open
// connection (sql.DB.SetMaxOpenConns(1)) a writer waits for the pool
// until its ctx ends.
//
// It runs on a built node, started or not, and waits for a Start, Stop or
// FactoryReset in progress (a Stop waits for it in turn); a ctx that ends
// first is its error. Called from a callback the node runs inside Stop or
// FactoryReset — an observer, a host hook — it waits for the lifecycle
// that waits for the callback, and returns only when its ctx ends. A
// [StorePath] node after Stop has closed its file: the error wraps
// [ErrStopped]. On a [StoreDB] node it reads the host's handle while the
// host keeps it open. A store that is not one SQLite database of the
// node's is [ErrSnapshotUnsupported]; a path that names the store's own
// file or one of its companions (-wal, -shm, -journal) is
// store.ErrSnapshotTarget. An error from the sync of path's directory
// comes after the rename: the copy is then at path.
func (n *Node) SnapshotStore(ctx context.Context, path string) error {
	if err := n.enterLifecycle(ctx); err != nil {
		return err
	}
	defer n.leaveLifecycle()
	sc := n.store
	switch {
	case sc.DB == nil:
		return fmt.Errorf("%w: the node runs on StorePorts", ErrSnapshotUnsupported)
	case !n.builtCredentials:
		return fmt.Errorf("%w: the credential store is the host's override", ErrSnapshotUnsupported)
	case !n.builtEndpoints:
		return fmt.Errorf("%w: the endpoint store is the host's override", ErrSnapshotUnsupported)
	case sc.Path != "" && n.ownedDB == nil:
		return fmt.Errorf("node: snapshot the store: %w: the store file is closed", ErrStopped)
	}
	if err := store.Snapshot(ctx, sc.DB, path); err != nil {
		return fmt.Errorf("node: snapshot the store: %w", err)
	}
	return nil
}
