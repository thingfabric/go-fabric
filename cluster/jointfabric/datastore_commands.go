// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// The 20 commands, each onto its operation and answered SUCCESS or the
// operation's status — joint-fabric-datastore-server.cpp:294-786 at
// 043d5633. A command's pushes run after its answer ([Datastore]).

func badPayload(name string, fields any) error {
	return spec.Errorf(contract.StatusInvalidCommand, "JointFabricDatastore: %s payload %T", name, fields)
}

// handler adapts a typed command onto an operation.
func handler[T any](name string, run func(ctx context.Context, req T) error) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		req, ok := specserver.RequestOf[T](fields)
		if !ok {
			return nil, badPayload(name, fields)
		}
		return nil, commandError(run(ctx, req))
	}
}

// anchorOnly answers a request of a fabric other than the recorded anchor
// fabric, or of any fabric while none is recorded, UNSUPPORTED_ACCESS
// before the command runs (owner decision 129, R2-P6-sec-1103; ahead of
// connectedhomeip, whose joint-fabric-datastore-server.cpp asks no
// accessing fabric). The node's own call — the host's, under
// [contract.InternalSubject] — is not fenced; a call whose subject was
// never stated is.
func (d *Datastore) anchorOnly(h specserver.CommandHandler) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		s := contract.SubjectOf(ctx)
		if fabric, _ := s.AccessingFabric(); !s.IsInternal() && !d.admits(ctx, fabric) {
			return nil, spec.Errorf(contract.StatusUnsupportedAccess, "JointFabricDatastore: fabric %d is not the anchor fabric", fabric)
		}
		return h(ctx, fields)
	}
}

func (d *Datastore) commands() map[datatype.CommandID]specserver.CommandHandler {
	cmds := d.commandTable()
	for id, h := range cmds {
		cmds[id] = d.anchorOnly(h)
	}
	return cmds
}

func (d *Datastore) commandTable() map[datatype.CommandID]specserver.CommandHandler {
	return map[datatype.CommandID]specserver.CommandHandler{
		dsdef.CmdAddKeySet: handler("AddKeySet", func(ctx context.Context, r dsdef.AddKeySetRequest) error { // joint-fabric-datastore-server.cpp:294-315
			return d.AddGroupKeySetEntry(ctx, r.GroupKeySet)
		}),
		dsdef.CmdUpdateKeySet: handler("UpdateKeySet", func(ctx context.Context, r dsdef.UpdateKeySetRequest) error { // joint-fabric-datastore-server.cpp:317-340
			if !d.IsGroupKeySetEntryPresent(r.GroupKeySet.GroupKeySetId) { // joint-fabric-datastore-server.cpp:325
				return notFoundStatus("group key set %d is not in the datastore", r.GroupKeySet.GroupKeySetId)
			}
			return d.doAsync(ctx, func(p *syncPlan) error { return d.updateKeySetLocked(r.GroupKeySet, p) })
		}),
		dsdef.CmdRemoveKeySet: handler("RemoveKeySet", func(ctx context.Context, r dsdef.RemoveKeySetRequest) error { // joint-fabric-datastore-server.cpp:342-365
			if !d.IsGroupKeySetEntryPresent(r.GroupKeySetId) { // joint-fabric-datastore-server.cpp:350
				return notFoundStatus("group key set %d is not in the datastore", r.GroupKeySetId)
			}
			return d.RemoveGroupKeySetEntry(ctx, r.GroupKeySetId)
		}),
		dsdef.CmdAddGroup: handler("AddGroup", func(ctx context.Context, r dsdef.AddGroupRequest) error { // joint-fabric-datastore-server.cpp:367-388
			return d.AddGroup(ctx, r)
		}),
		dsdef.CmdUpdateGroup: handler("UpdateGroup", func(ctx context.Context, r dsdef.UpdateGroupRequest) error { // joint-fabric-datastore-server.cpp:390-411
			return d.doAsync(ctx, func(p *syncPlan) error { return d.updateGroupLocked(r, p) })
		}),
		dsdef.CmdRemoveGroup: handler("RemoveGroup", func(ctx context.Context, r dsdef.RemoveGroupRequest) error { // joint-fabric-datastore-server.cpp:413-434
			return d.RemoveGroup(ctx, r.GroupId)
		}),
		dsdef.CmdAddAdmin: handler("AddAdmin", func(ctx context.Context, r dsdef.AddAdminRequest) error { // joint-fabric-datastore-server.cpp:436-466
			return d.AddAdmin(ctx, dsdef.DatastoreAdministratorInformationEntryStruct(r))
		}),
		dsdef.CmdUpdateAdmin: handler("UpdateAdmin", func(ctx context.Context, r dsdef.UpdateAdminRequest) error { // joint-fabric-datastore-server.cpp:468-490
			return d.UpdateAdmin(ctx, r.NodeId, r.FriendlyName, r.Icac)
		}),
		dsdef.CmdRemoveAdmin: handler("RemoveAdmin", func(ctx context.Context, r dsdef.RemoveAdminRequest) error { // joint-fabric-datastore-server.cpp:492-514
			return d.RemoveAdmin(ctx, r.NodeId)
		}),
		dsdef.CmdAddPendingNode: handler("AddPendingNode", func(ctx context.Context, r dsdef.AddPendingNodeRequest) error { // joint-fabric-datastore-server.cpp:516-538
			return d.AddPendingNode(ctx, r.NodeId, r.FriendlyName)
		}),
		dsdef.CmdRefreshNode: handler("RefreshNode", func(ctx context.Context, r dsdef.RefreshNodeRequest) error { // joint-fabric-datastore-server.cpp:540-563
			rf, rctx, err := d.beginRefresh(ctx, r.NodeId)
			if err != nil {
				return err
			}
			bg, cancel := d.life.Detach(rctx)
			if err := d.life.Go(func() {
				defer cancel()
				_ = d.runRefresh(bg, rf)
			}); err != nil {
				// A server closed meanwhile (MatterClose) runs no refresh:
				// it ends here, as Close would have ended it.
				cancel()
				d.endRefresh(rf)
				return err
			}
			return nil
		}),
		dsdef.CmdUpdateNode: handler("UpdateNode", func(ctx context.Context, r dsdef.UpdateNodeRequest) error { // joint-fabric-datastore-server.cpp:565-585
			return d.UpdateNode(ctx, r.NodeId, r.FriendlyName)
		}),
		dsdef.CmdRemoveNode: handler("RemoveNode", func(ctx context.Context, r dsdef.RemoveNodeRequest) error { // joint-fabric-datastore-server.cpp:587-606
			return d.RemoveNode(ctx, r.NodeId)
		}),
		dsdef.CmdUpdateEndpointForNode: handler("UpdateEndpointForNode", func(ctx context.Context, r dsdef.UpdateEndpointForNodeRequest) error { // joint-fabric-datastore-server.cpp:608-632
			return d.UpdateEndpointForNode(ctx, r.NodeId, r.EndpointId, r.FriendlyName)
		}),
		dsdef.CmdAddGroupIdToEndpointForNode: handler("AddGroupIDToEndpointForNode", func(ctx context.Context, r dsdef.AddGroupIdToEndpointForNodeRequest) error { // joint-fabric-datastore-server.cpp:634-658
			return d.doAsync(ctx, func(p *syncPlan) error { return d.addGroupIDToEndpointLocked(r.NodeId, r.EndpointId, r.GroupId, p) })
		}),
		dsdef.CmdRemoveGroupIdFromEndpointForNode: handler("RemoveGroupIDFromEndpointForNode", func(ctx context.Context, r dsdef.RemoveGroupIdFromEndpointForNodeRequest) error { // joint-fabric-datastore-server.cpp:660-684
			return d.doAsync(ctx, func(p *syncPlan) error {
				return d.removeGroupIDFromEndpointLocked(r.NodeId, r.EndpointId, r.GroupId, p)
			})
		}),
		dsdef.CmdAddBindingToEndpointForNode: handler("AddBindingToEndpointForNode", func(ctx context.Context, r dsdef.AddBindingToEndpointForNodeRequest) error { // joint-fabric-datastore-server.cpp:686-710
			return d.doAsync(ctx, func(p *syncPlan) error { return d.addBindingLocked(r.NodeId, r.EndpointId, r.Binding, p) })
		}),
		dsdef.CmdRemoveBindingFromEndpointForNode: handler("RemoveBindingFromEndpointForNode", func(ctx context.Context, r dsdef.RemoveBindingFromEndpointForNodeRequest) error { // joint-fabric-datastore-server.cpp:712-736
			return d.doAsync(ctx, func(p *syncPlan) error { return d.removeBindingLocked(r.ListId, r.NodeId, r.EndpointId, p) })
		}),
		dsdef.CmdAddAclToNode: handler("AddACLToNode", func(ctx context.Context, r dsdef.AddAclToNodeRequest) error { // joint-fabric-datastore-server.cpp:738-761
			return d.doAsync(ctx, func(p *syncPlan) error { return d.addACLLocked(r.NodeId, r.AclEntry, p) })
		}),
		dsdef.CmdRemoveAclFromNode: handler("RemoveACLFromNode", func(ctx context.Context, r dsdef.RemoveAclFromNodeRequest) error { // joint-fabric-datastore-server.cpp:763-786
			return d.doAsync(ctx, func(p *syncPlan) error { return d.removeACLLocked(r.ListId, r.NodeId, p) })
		}),
	}
}
