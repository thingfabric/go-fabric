// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/store"
)

// SnapshotStore writes a consistent copy of the controller's database
// ([Config].DB: the fabric, the CA, the paired nodes) to path, for a hot
// backup of a running controller. It is store.Snapshot on that database:
// one read transaction, beside which the controller's writers go on ([OpenDB];
// on a database in a rollback journal they wait under the busy timeout), the copy is compacted (no bytes of deleted
// rows), a database sealed with [Config].Sealer stays sealed in the copy
// and opens only with the same sealer, and the file appears at path
// atomically, replacing one that is there. A controller built on the
// copy — store.Restore puts it in the database's place before [New] — has
// the fabric and the nodes of the moment of the snapshot;
// [Controller.Erase] erases the database, not a copy of it. That no writer fails needs a busy timeout on every
// connection of [Config].DB ([OpenDB] sets it) and a pool with a
// connection beside the snapshot's. A path that names the database's own
// file or one of its companions is store.ErrSnapshotTarget; an error from
// the sync of path's directory comes after the rename, the copy is then
// at path. Once Close has begun it returns an error wrapping [ErrClosed];
// the database stays the host's, which may copy it with store.Snapshot
// itself.
func (c *Controller) SnapshotStore(ctx context.Context, path string) error {
	if _, ok := c.open(); !ok {
		return ErrClosed
	}
	if err := store.Snapshot(ctx, c.db, path); err != nil {
		return fmt.Errorf("controller: snapshot the store: %w", err)
	}
	return nil
}
