// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/store"
)

// The controller's group sender on its one identity. A group message is
// sealed with the fabric's operational group key and sent to the group's
// multicast address by a node of the fabric; matter.js's controller is
// such a node — a ServerNode with the ControllerBehavior
// (ControllerBehavior.ts:43-50 at db91886c) that serves GroupKeyManagement
// and sends through its own interface. matterjs-server composes its
// controller so (packages/ws-controller/src/controller/ControllerNode.ts:33
// at 0bd06f2). Until phase 37 the reference controller
// ran a second node for it (BD-chip-ControllerCLI-OwnNode); now the
// controller holds the key sets it writes to the members in its own
// database and sends as RootNodeID through its own socket.

// openGroups composes the manager and gives it the controller's socket,
// or [Config.GroupTransport].
func (c *Controller) openGroups(ctx context.Context, cfg Config, log *slog.Logger) error {
	// The own fabric row the key sets hang on is settled in New, before the
	// socket opens (ensureFabricRow).
	st := c.st
	m, err := groups.NewManager(st, log)
	if err != nil {
		return err
	}
	m.SetClock(c.clock)
	if cfg.GroupTransport != nil {
		m.SetTransport(cfg.GroupTransport)
	} else {
		m.SetTransport(c.udp)
	}
	if err := m.Load(ctx); err != nil {
		return err
	}
	c.groups = m
	return nil
}

// ensureFabricRow keeps the controller's own fabric in the node tables of
// its database, at the commissioner's fabric index and with RootNodeID as
// the node id — the row the group key sets hang on. A row left by the
// former own node (the same fabric, that node's id) is taken over; a row
// of another fabric at that index is a configuration error.
func (c *Controller) ensureFabricRow(ctx context.Context, st *store.Store) error {
	idx := c.fabricIndex()
	rec, err := st.GetFabric(ctx, idx)
	switch {
	case errors.Is(err, store.ErrFabricNotFound):
		var compressed [8]byte
		if hf, ok := c.fabric.Lookup(c.fabric.AddressOf(c.fabric.RootNodeID)); ok && hf.Identity != nil {
			compressed = hf.Identity.CompressedFabricID
		}
		_, err = st.AddFabric(ctx, store.FabricRecord{
			FabricIndex: idx, FabricID: c.fabric.FabricID, NodeID: c.fabric.RootNodeID, RootPublicKey: c.fabric.RootPublicKey,
			RootCert: c.fabric.CA.RootCert(), VendorID: c.fabric.RootVendorID, Label: c.fabric.CurrentLabel(), CompressedID: compressed,
		})
		return err
	case err != nil:
		return err
	case rec.FabricID != c.fabric.FabricID:
		return fmt.Errorf("%w: the database holds another fabric at index %d", ErrConfiguration, idx)
	case rec.NodeID != c.fabric.RootNodeID:
		// The row's resumption records were made under the former own
		// node's id; the controller's CASE client reads this table
		// (handshake.StoreResumption), and a resumption with one of them
		// would hand the peer a session it takes for that node. They go
		// with the take-over, as a node deletes a fabric's records when its
		// identity on the fabric changes (review II, Fable P-4).
		if err := st.RemoveResumptionsByFabric(ctx, idx); err != nil {
			return err
		}
		return st.UpdateFabricNodeID(ctx, idx, c.fabric.RootNodeID)
	}
	return nil
}

// Groups is the controller's group manager: the key sets it holds for the
// groups it created and the senders over them ([groups.Manager.Sender]).
// Nil once Close has begun.
func (c *Controller) Groups() *groups.Manager {
	st, _ := c.open()
	return st.groups
}

// SetGroupKey keeps a key set in the controller's own tables and maps
// groupID to it — what KeySetWrite and a GroupKeyMap write do on a
// member node — so that [Groups] can send to the group. The caller writes
// the same key set to the members. On a closed controller it writes
// nothing and returns [ErrConfiguration]. An invalid key set — EpochKey0
// not 16 bytes, or EpochKey1 / EpochKey2 present and not 16 bytes — is
// refused by the store and nothing is written.
func (c *Controller) SetGroupKey(ctx context.Context, keySet store.GroupKeySet, groupID datatype.GroupID) error {
	mgr, fabricIndex, err := c.writeGroupKey(ctx, keySet, groupID)
	if err != nil {
		return err
	}
	// Reload runs the groupcast observers synchronously, outside the
	// closed gate: an observer that closes the controller, or calls a
	// gated accessor while a Close waits for the gate, would otherwise
	// wait for the read lock this call holds (review II, R2-P6-conc-2301).
	// Close never closes the manager — it detaches its transport and lets
	// it go — so reloading the one taken under the gate is harmless.
	return mgr.Reload(ctx, fabricIndex)
}

// writeGroupKey writes the key set and its mapping under the closed gate
// and returns the group manager they are for. Close takes closeMu before
// it lets the group manager go, so no write lands on a closed controller
// (review II, R2-P1-ctl-06).
func (c *Controller) writeGroupKey(ctx context.Context, keySet store.GroupKeySet, groupID datatype.GroupID) (*groups.Manager, datatype.FabricIndex, error) {
	c.closeMu.RLock()
	defer c.closeMu.RUnlock()
	if c.closed || c.groups == nil {
		return nil, 0, errClosed
	}
	st := c.st
	keySet.FabricIndex = c.fabricIndex()
	if err := st.UpsertGroupKeySet(ctx, keySet); err != nil {
		return nil, 0, err
	}
	if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: keySet.FabricIndex, GroupID: groupID, GroupKeySetID: keySet.GroupKeySetID}); err != nil {
		return nil, 0, err
	}
	return c.groups, keySet.FabricIndex, nil
}
