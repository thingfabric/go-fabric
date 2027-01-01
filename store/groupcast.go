// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// GroupcastGroup is one row of matter_groupcast_groups: the Groupcast
// cluster's properties of one group of a fabric. Mirrors matter.js
// GroupcastServer GroupPropertiesStruct (GroupId, McastAddrPolicy,
// HasAuxiliaryAcl, FabricIndex).
type GroupcastGroup struct {
	FabricIndex datatype.FabricIndex
	GroupID     datatype.GroupID
	// McastAddrPolicy is MulticastAddrPolicyEnum: 0 IanaAddr, 1 PerGroup.
	McastAddrPolicy uint8
	// HasAuxiliaryACL reports whether the group's listener endpoints carry
	// an auxiliary access control entry.
	HasAuxiliaryACL bool
}

// UpsertGroupcastGroup inserts or replaces the row of (FabricIndex,
// GroupID). The fabric must exist (FK).
func (s *Store) UpsertGroupcastGroup(ctx context.Context, g GroupcastGroup) error {
	aux := 0
	if g.HasAuxiliaryACL {
		aux = 1
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO matter_groupcast_groups (fabric_index, group_id, mcast_addr_policy, has_auxiliary_acl)
VALUES (?, ?, ?, ?)
ON CONFLICT(fabric_index, group_id) DO UPDATE SET
    mcast_addr_policy = excluded.mcast_addr_policy,
    has_auxiliary_acl = excluded.has_auxiliary_acl`,
		g.FabricIndex, g.GroupID, g.McastAddrPolicy, aux); err != nil {
		return fmt.Errorf("store: upsert groupcast group: %w", err)
	}
	return nil
}

// RemoveGroupcastGroup deletes the row of (fabricIndex, groupID). A
// missing row is not an error.
func (s *Store) RemoveGroupcastGroup(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	if _, err := s.db.ExecContext(ctx, `
DELETE FROM matter_groupcast_groups WHERE fabric_index = ? AND group_id = ?`,
		fabricIndex, groupID); err != nil {
		return fmt.Errorf("store: remove groupcast group: %w", err)
	}
	return nil
}

// RemoveGroup deletes the group table row and the Groupcast row of
// (fabricIndex, groupID) in one transaction: a Groupcast row that outlived
// its table row would make the group a sender-only member, which the Groups
// cluster's commands no longer reach. Missing rows are no error.
func (s *Store) RemoveGroup(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: remove group: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{"matter_group_table", "matter_groupcast_groups"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE fabric_index = ? AND group_id = ?`, fabricIndex, groupID); err != nil { //nolint:gosec // the line above
			return fmt.Errorf("store: remove group: %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: remove group: %w", err)
	}
	return nil
}

// ListGroupcastGroups returns every row of fabricIndex ordered by group id.
func (s *Store) ListGroupcastGroups(ctx context.Context, fabricIndex datatype.FabricIndex) ([]GroupcastGroup, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT fabric_index, group_id, mcast_addr_policy, has_auxiliary_acl
FROM matter_groupcast_groups WHERE fabric_index = ?
ORDER BY group_id ASC`, fabricIndex)
	if err != nil {
		return nil, fmt.Errorf("store: list groupcast groups: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []GroupcastGroup
	for rows.Next() {
		var (
			g   GroupcastGroup
			aux int
		)
		if err := rows.Scan(&g.FabricIndex, &g.GroupID, &g.McastAddrPolicy, &aux); err != nil {
			return nil, fmt.Errorf("store: list groupcast groups: scan: %w", err)
		}
		g.HasAuxiliaryACL = aux != 0
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list groupcast groups: rows: %w", err)
	}
	return out, nil
}
