// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// appendEntry adds v to a fabric-scoped list attribute (Binding, ACL,
// GroupKeyMap) through the client's typed read-modify-write
// ([client.UpdateFabricScopedList]): the fabric's entries read, v appended,
// the list written back without any FabricIndex, which the device fills
// in. present, when set, reports an existing entry that already is the one
// to add: the list is then left as it is.
func appendEntry[T spec.Encodable, P interface {
	*T
	DecodeTLV(spec.Node) error
}](ctx context.Context, n *client.Node, path im.ConcreteAttributePath, v T, present func(T) bool) error {
	err := client.UpdateFabricScopedList[T, P](ctx, n, path, func(es []T) ([]T, error) {
		if present != nil && slices.ContainsFunc(es, present) {
			return nil, errPresent
		}
		return append(es, v), nil
	})
	if errors.Is(err, errPresent) {
		return nil
	}
	return err
}

// errPresent ends an [appendEntry] whose entry is there already.
var errPresent = errors.New("the entry is present")

// listPath is the path of a list attribute 0x0000 (Binding, ACL,
// GroupKeyMap — each its cluster's first attribute).
func listPath(ep datatype.EndpointNumber, cluster datatype.ClusterID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// cmdBind writes a Binding entry on the source node's endpoint and what
// the binding needs to work — the steps of TestLiveBinding
// (node/binding_live_test.go): for a node target the ACL entry on the
// target granting the source Operate on the endpoint (step 7), for a group
// the group's key set and GroupKeyMap entry on the source (the group
// entry's provisioning there).
func cmdBind(e *env, args []string) error {
	var to, groupArg string
	pos, err := parseArgs(e, "bind", args, func(fs *flag.FlagSet) {
		fs.StringVar(&to, "to", "", "the target: <node>/<endpoint>[/<Cluster>]")
		fs.StringVar(&groupArg, "group", "", "a group target: the group id")
	})
	if err != nil {
		return err
	}
	if err := wantArgs("bind", pos, 2, 2); err != nil {
		return err
	}
	if (to == "") == (groupArg == "") {
		return fmt.Errorf("usage: %s", commands["bind"].usage)
	}
	srcEP, err := parseU16(pos[1])
	if err != nil {
		return fmt.Errorf("endpoint %q", pos[1])
	}
	return withStack(e, func(s *stack) error {
		src, srcID, err := s.node(pos[0])
		if err != nil {
			return err
		}
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		if groupArg != "" {
			return bindGroup(ctx, e, s, src, datatype.EndpointNumber(srcEP), groupArg)
		}
		parts := strings.Split(to, "/")
		if len(parts) < 2 || len(parts) > 3 {
			return fmt.Errorf("--to %q: want <node>/<endpoint>[/<Cluster>]", to)
		}
		dst, dstID, err := s.node(parts[0])
		if err != nil {
			return err
		}
		dstRaw, err := parseU16(parts[1])
		dstEP := datatype.EndpointNumber(dstRaw)
		if err != nil {
			return fmt.Errorf("--to endpoint %q", parts[1])
		}
		target := bindingdef.TargetStruct{Node: &dstID, Endpoint: &dstEP}
		aclTarget := acldef.AccessControlTargetStruct{
			Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(dstEP), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
		}
		if len(parts) == 3 {
			cid, _, err := lookupCluster(parts[2])
			if err != nil {
				return err
			}
			target.Cluster, aclTarget.Cluster = &cid, spec.ValueOf(cid)
		}
		if err := appendEntry(ctx, src, listPath(datatype.EndpointNumber(srcEP), bindingdef.ClusterID), target, nil); err != nil {
			return fmt.Errorf("the Binding on node %d: %w", srcID, err)
		}
		// The operator entry of node/binding_live_test.go's aclList: the
		// source node may Operate the target endpoint over CASE.
		entry := acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{uint64(srcID)}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{aclTarget}),
		}
		if err := appendEntry(ctx, dst, listPath(0, acldef.ClusterID), entry, nil); err != nil {
			return fmt.Errorf("ACL on node %d: %w", dstID, err)
		}
		e.printf("bound node %d endpoint %d to node %d endpoint %d\n", srcID, srcEP, dstID, dstEP)
		return nil
	})
}

func bindGroup(ctx context.Context, e *env, s *stack, src *client.Node, srcEP datatype.EndpointNumber, groupArg string) error {
	gidRaw, err := parseU16(groupArg)
	gid := datatype.GroupID(gidRaw)
	if err != nil || gid == 0 {
		return fmt.Errorf("--group %q", groupArg)
	}
	g, err := loadGroup(ctx, s, gid)
	if err != nil {
		return err
	}
	key, err := groupEpochKey(ctx, s, g)
	if err != nil {
		return err
	}
	if err := invokeOK(ctx, src, keySetWrite(g.KeySetID, key)); err != nil {
		return fmt.Errorf("KeySetWrite: %w", err)
	}
	if err := appendEntry(ctx, src, listPath(0, gkmdef.ClusterID), gkmdef.GroupKeyMapStruct{GroupId: gid, GroupKeySetId: g.KeySetID}, mapsGroup(gid)); err != nil {
		return fmt.Errorf("GroupKeyMap: %w", err)
	}
	if err := appendEntry(ctx, src, listPath(srcEP, bindingdef.ClusterID), bindingdef.TargetStruct{Group: &gid}, nil); err != nil {
		return fmt.Errorf("the Binding: %w", err)
	}
	addr, _ := src.PeerAddress()
	e.printf("bound node %d endpoint %d to group %s\n", addr.NodeID, srcEP, strconv.FormatUint(uint64(gid), 10))
	return nil
}

// mapsGroup reports a GroupKeyMap entry of the group: a group maps to one
// key set per fabric, so a second entry is refused (Groupcast JoinGroup
// may have written it already).
func mapsGroup(gid datatype.GroupID) func(gkmdef.GroupKeyMapStruct) bool {
	return func(e gkmdef.GroupKeyMapStruct) bool { return e.GroupId == gid }
}
