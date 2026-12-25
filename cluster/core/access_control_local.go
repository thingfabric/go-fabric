// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// The node's own write of Acl and Extension, the whole list of every fabric
// ([AccessControl.MatterWrite] with [contract.InternalSubject]). matter.js
// lets a local actor write (packages/protocol/src/action/server/
// AccessControl.ts:359-361 at effbe2151, authorizeWrite) and takes the list
// it writes for the list of all fabrics, each entry by its own fabricIndex.
// It emits no event for it: AccessControlServer.ts:286-301
// (#handleAccessControlListChange) and :363-378
// (#handleAccessControlExtensionChange) return when relevantFabricIndex, a
// remote actor's fabric, is undefined. connectedhomeip emits none for a
// change without a subjectDescriptor either (OnEntryChanged,
// src/app/clusters/access-control-server/access-control-cluster.cpp:694-702
// at 043d5633). What is checked here and
// not there is BD-Matter-ACL-LocalWriteValidates.

// writeLocalACL is the node's write of Acl.
func (a *AccessControl) writeLocalACL(ctx context.Context, value any) ([]datatype.AttributeID, error) {
	const attr = "AccessControl.ACL"
	entries, err := writtenACL(value)
	if err != nil {
		return nil, err
	}
	for i, e := range entries {
		if err := a.validateACLEntry(i, e); err != nil {
			return nil, err
		}
	}
	byFabric, err := localEntries(attr, entries, func(e store.ACLEntry) datatype.FabricIndex { return e.FabricIndex })
	if err != nil {
		return nil, err
	}
	for fabric, part := range byFabric {
		byFabric[fabric] = stageACL(part, fabric)
	}
	return a.writeLocal(ctx, acldef.AttrAcl, func() (stored, changed bool, err error) {
		parts, err := localParts(ctx, a.store, attr, byFabric)
		if err != nil {
			return false, false, err
		}
		held := func(f datatype.FabricIndex) ([]store.ACLEntry, error) { return a.store.ListACL(ctx, f) }
		changes, err := localChanges(attr, parts, held, sameACLGrant)
		if err != nil {
			return false, false, err
		}
		standing, stored, err := storeLocalChanges(ctx, attr, changes, a.store.ReplaceACL)
		for _, c := range standing {
			a.markACLHeld(c.fabric, len(c.next) > 0)
		}
		return stored, len(standing) > 0, err
	})
}

// writeLocalExtension is the node's write of Extension. One entry per fabric
// at most holds for the node too: the store keeps one.
func (a *AccessControl) writeLocalExtension(ctx context.Context, value any) ([]datatype.AttributeID, error) {
	const attr = "AccessControl.Extension"
	written, ok := value.([]acldef.AccessControlExtensionStruct)
	if !ok {
		return nil, fmt.Errorf("%w: Extension write: value type %T not []acldef.AccessControlExtensionStruct", errAccessControlInvalidValue, value)
	}
	byFabric, err := localEntries(attr, written, func(e acldef.AccessControlExtensionStruct) datatype.FabricIndex { return e.FabricIndex })
	if err != nil {
		return nil, err
	}
	for _, fabric := range slices.Sorted(maps.Keys(byFabric)) {
		if err := validateExtensionEntries(byFabric[fabric]); err != nil {
			return nil, err
		}
		byFabric[fabric] = stageExtension(byFabric[fabric], fabric)
	}
	return a.writeLocal(ctx, acldef.AttrExtension, func() (stored, changed bool, err error) {
		parts, err := localParts(ctx, a.store, attr, byFabric)
		if err != nil {
			return false, false, err
		}
		held := func(f datatype.FabricIndex) ([]acldef.AccessControlExtensionStruct, error) {
			return a.heldExtension(ctx, f)
		}
		changes, err := localChanges(attr, parts, held, sameExtension)
		if err != nil {
			return false, false, err
		}
		standing, _, err := storeLocalChanges(ctx, attr, changes, a.persistExtension)
		// Reads serve the entries from memory, which follows the store: a
		// list that was put back was never seen.
		a.mu.Lock()
		for _, c := range standing {
			a.fabric(c.fabric).extension = c.next
		}
		a.mu.Unlock()
		return len(standing) > 0, len(standing) > 0, err
	})
}

// writeLocal runs commit under writeMu. commit answers whether it stored a
// list and whether one it stored stands. The version moves for every list
// stored, also one put back, which a read may have seen meanwhile; the change
// is reported once the lock is released, as no bridge reports a write that no
// request made.
func (a *AccessControl) writeLocal(ctx context.Context, attrID datatype.AttributeID, commit func() (stored, changed bool, err error)) ([]datatype.AttributeID, error) {
	changed, err := func() (bool, error) {
		a.writeMu.Lock()
		defer a.writeMu.Unlock()
		stored, changed, err := commit()
		if stored {
			a.dataVersion.Bump()
		}
		return changed, err
	}()
	if changed {
		a.changes.NotifyFrom(ctx, contract.OriginFrom(ctx), attrID)
	}
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}
