// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// epochStartTime0 is the key set's EpochStartTime0, the value of
// node/groupsend_live_test.go's KeySetWrite.
const epochStartTime0 = 1_110_000

// groupRecord is what the database keeps of a group "group create" made.
// It carries no key: the epoch key lives once, in the controller's own key
// set (Groups.Set, table matter_group_keys), which
// Config.Sealer seals; a copy here, under a setting key the sealed store
// does not seal, would keep the secret in clear beside it. groupEpochKey
// reads it from there.
type groupRecord struct {
	GroupID   datatype.GroupID          `json:"groupId"`
	KeySetID  uint16                    `json:"keySetId"`
	Nodes     []uint64                  `json:"nodes"`
	Endpoints []datatype.EndpointNumber `json:"endpoints"`
}

// legacyEpochKeyField is the field a record written earlier carried the
// epoch key in; loadGroup rewrites such a record without it.
const legacyEpochKeyField = "epochKey"

func groupKey(id datatype.GroupID) string { return groupKeyPref + strconv.Itoa(int(id)) }

func loadGroup(ctx context.Context, s *stack, id datatype.GroupID) (groupRecord, error) {
	var g groupRecord
	v, ok, err := s.settings.GetSetting(ctx, store.Setting(groupKey(id)))
	if err != nil {
		return g, err
	}
	if !ok {
		return g, fmt.Errorf("group %d: create it first (group create)", id)
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(v), &fields); err != nil {
		return g, err
	}
	if _, legacy := fields[legacyEpochKeyField]; legacy {
		if err := saveGroup(ctx, s, g); err != nil {
			return g, fmt.Errorf("group %d: drop the record's key copy: %w", id, err)
		}
		// The record no longer holds the key; the file does until it is
		// scrubbed.
		if err := store.Scrub(ctx, s.db); err != nil {
			return g, fmt.Errorf("group %d: the record's key copy is gone, its bytes may remain in the database file (store.Scrub clears them): %w", id, err)
		}
	}
	return g, nil
}

// saveGroup writes g's record.
func saveGroup(ctx context.Context, s *stack, g groupRecord) error {
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return s.settings.SetSetting(ctx, store.Setting(groupKey(g.GroupID)), string(b))
}

// groupEpochKey is the epoch key of g's key set, read from the
// controller's own key set, the one copy.
func groupEpochKey(ctx context.Context, s *stack, g groupRecord) ([]byte, error) {
	ks, err := s.settings.GetGroupKeySet(ctx, s.fabric.FabricIndex, g.KeySetID)
	if err != nil {
		return nil, fmt.Errorf("group %d key set %d: %w", g.GroupID, g.KeySetID, err)
	}
	return ks.EpochKey0, nil
}

// keySetWrite is GroupKeyManagement KeySetWrite (§11.2.7.1) of one epoch
// key — node/groupsend_live_test.go's keySetWrite, in the generated
// request type.
func keySetWrite(keySet uint16, key []byte) gkmdef.KeySetWriteRequest {
	return gkmdef.KeySetWriteRequest{GroupKeySet: gkmdef.GroupKeySetStruct{
		GroupKeySetId:          keySet,
		GroupKeySecurityPolicy: gkmdef.GroupKeySecurityPolicyTrustFirst,
		EpochKey0:              spec.ValueOf(key),
		EpochStartTime0:        spec.ValueOf(uint64(epochStartTime0)),
		EpochKey1:              spec.NullOf[[]byte](),
		EpochStartTime1:        spec.NullOf[uint64](),
		EpochKey2:              spec.NullOf[[]byte](),
		EpochStartTime2:        spec.NullOf[uint64](),
	}}
}

// joinGroup is Groupcast JoinGroup: the group on endpoints under the key
// set, with the auxiliary ACL entry for a member — none for a sender-only
// node — and on the address policy names, which the request always states: a
// node that is not told takes the shared one. node/groupsend_live_test.go's
// joinGroup, in the generated request type.
func joinGroup(group datatype.GroupID, keySet uint16, endpoints []datatype.EndpointNumber, aux bool, policy controller.GroupAddressPolicy) groupcastdef.JoinGroupRequest {
	req := groupcastdef.JoinGroupRequest{GroupId: group, Endpoints: endpoints, KeySetId: keySet}
	if req.Endpoints == nil {
		req.Endpoints = []datatype.EndpointNumber{}
	}
	if aux {
		req.UseAuxiliaryAcl = new(true)
	}
	req.McastAddrPolicy = new(groupcastdef.MulticastAddrPolicyPerGroup)
	if policy == controller.GroupAddressIANA {
		req.McastAddrPolicy = new(groupcastdef.MulticastAddrPolicyIanaAddr)
	}
	return req
}

// member is a node "group create" makes a member of the group.
type member struct {
	id   uint64
	node *client.Node
	// groupcast is whether the node serves Groupcast, perGroup whether that
	// has the PerGroupAddr feature. A node without Groupcast listens on the
	// group's own address and on no other.
	groupcast, perGroup bool
}

// canListenOn reports whether m can listen on the address policy names.
func (m member) canListenOn(policy controller.GroupAddressPolicy) bool {
	if policy == controller.GroupAddressIANA {
		return m.groupcast
	}
	return !m.groupcast || m.perGroup
}

// groupAddress is the address policy for --address arg: the one asked for, or,
// for auto, the group's own unless a member cannot listen on that. An address a
// member cannot listen on is an error: the group would not reach it, and no
// answer would say so.
func groupAddress(arg string, members []member) (controller.GroupAddressPolicy, error) {
	policy := controller.GroupAddressPerGroup
	switch arg {
	case addressIANA:
		policy = controller.GroupAddressIANA
	case addressAuto:
		if slices.ContainsFunc(members, func(m member) bool { return !m.canListenOn(policy) }) {
			policy = controller.GroupAddressIANA
		}
	}
	for _, m := range members {
		switch {
		case m.canListenOn(policy):
		case !m.groupcast && arg == addressAuto:
			return 0, fmt.Errorf("node %d serves no Groupcast and listens on the group's own address only, which another member cannot: they share no address", m.id)
		case !m.groupcast:
			return 0, fmt.Errorf("node %d serves no Groupcast: its groups are on their own address, not on --address %s", m.id, arg)
		default:
			return 0, fmt.Errorf("node %d has Groupcast without the PerGroupAddr feature: it listens on the shared address only (--address iana)", m.id)
		}
	}
	return policy, nil
}

// The values of --address.
const (
	addressAuto  = "auto"
	addressGroup = "group"
	addressIANA  = "iana"
)

// invoker is what a command is invoked through: a node.
type invoker interface {
	Invoke(ctx context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, opts interaction.InvokeOptions) (interaction.Result, error)
}

// invokeOK invokes a command on the root endpoint (KeySetWrite, JoinGroup)
// and wants Success.
func invokeOK(ctx context.Context, n invoker, req spec.RequestPayload) error {
	res, err := n.Invoke(ctx, 0, req, interaction.InvokeOptions{})
	if err != nil {
		return err
	}
	if res.Status != contract.StatusSuccess {
		return fmt.Errorf("status %s", res.Status)
	}
	return nil
}

// cmdGroup dispatches "group create" and "group send".
func cmdGroup(e *env, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: %s", commands["group"].usage)
	}
	e.ownNode = true
	switch args[0] {
	case "create":
		return cmdGroupCreate(e, args[1:])
	case "send":
		return cmdGroupSend(e, args[1:])
	}
	return fmt.Errorf("usage: %s", commands["group"].usage)
}

func parseList[T ~uint16 | ~uint64](s string, bits int) ([]T, error) {
	if s == "" {
		return nil, nil
	}
	var out []T
	for _, part := range strings.Split(s, ",") {
		v, err := parseUint(strings.TrimSpace(part), bits)
		if err != nil {
			return nil, fmt.Errorf("list entry %q", part)
		}
		out = append(out, T(v)) //nolint:gosec // G115: parsed at the type's width
	}
	return out, nil
}

// epochKey is --key over its sources ([secret]): 16 bytes in hex, or new
// random ones for "random" and without any. The value is not in an error.
func epochKey(arg string) ([]byte, error) {
	arg, err := secret("--key", arg, groupKeyEnv)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	if arg = strings.TrimSpace(arg); arg == "" || arg == "random" {
		_, _ = rand.Read(key)
		return key, nil
	}
	if key, err = hex.DecodeString(strings.TrimPrefix(arg, "hex:")); err != nil || len(key) != 16 {
		return nil, errors.New("--key: want 16 bytes in hex or random")
	}
	return key, nil
}

// cmdGroupCreate provisions a group: the key set and the group's
// membership on every node (GroupKeyManagement KeySetWrite, Groupcast
// JoinGroup with the auxiliary ACL entry on the endpoints — or, on a node
// whose ServerList lacks Groupcast, legacyJoin), and the group with its key
// set and address policy in the controller's own tables, as the sender
// (Groups.Set) — the provisioning of TestLiveGroupSend
// (node/groupsend_live_test.go).
func cmdGroupCreate(e *env, args []string) error {
	var keyArg, nodesArg, epsArg, keySetArg, addressArg string
	pos, err := parseArgs(e, "group create", args, func(fs *flag.FlagSet) {
		fs.StringVar(&keyArg, "key", "", "the 16-byte epoch key in hex, or @file, or random; default $"+groupKeyEnv+", else random"+argumentsAreVisible)
		fs.StringVar(&nodesArg, "nodes", "", "the member nodes, comma-separated")
		fs.StringVar(&epsArg, "endpoints", "", "the endpoints of each member, comma-separated")
		fs.StringVar(&keySetArg, "keyset", "", "the key set id (default the group id)")
		fs.StringVar(&addressArg, "address", addressAuto, "the multicast address the members listen on: group (the group's own), iana (FF05::FA, Groupcast members only) or auto (the group's own, or iana when a member has no other)")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: %s", commands["group"].usage)
	}
	gid, err := parseU16(pos[0])
	if err != nil || gid == 0 {
		return fmt.Errorf("group id %q", pos[0])
	}
	g := groupRecord{GroupID: datatype.GroupID(gid), KeySetID: gid}
	if keySetArg != "" {
		ks, err := parseU16(keySetArg)
		if err != nil || ks == 0 {
			return fmt.Errorf("--keyset %q (0 is the IPK's)", keySetArg)
		}
		g.KeySetID = ks
	}
	if !slices.Contains([]string{addressAuto, addressGroup, addressIANA}, addressArg) {
		return fmt.Errorf("--address %q: want auto, group or iana", addressArg)
	}
	key, err := epochKey(keyArg)
	if err != nil {
		return err
	}
	if g.Nodes, err = parseList[uint64](nodesArg, 64); err != nil {
		return err
	}
	if g.Endpoints, err = parseList[datatype.EndpointNumber](epsArg, 16); err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		members := make([]member, 0, len(g.Nodes))
		for _, id := range g.Nodes {
			m := member{id: id}
			var err error
			if m.node, _, err = s.node(strconv.FormatUint(id, 10)); err != nil {
				return err
			}
			if m.groupcast, m.perGroup, err = groupcastOf(ctx, m.node); err != nil {
				return fmt.Errorf("node %d: %w", id, err)
			}
			members = append(members, m)
		}
		policy, err := groupAddress(addressArg, members)
		if err != nil {
			return err
		}
		for _, m := range members {
			id, n := m.id, m.node
			if err := invokeOK(ctx, n, keySetWrite(g.KeySetID, key)); err != nil {
				return fmt.Errorf("node %d KeySetWrite: %w", id, err)
			}
			how := "Groupcast"
			if m.groupcast {
				if err := invokeOK(ctx, n, joinGroup(g.GroupID, g.KeySetID, g.Endpoints, true, policy)); err != nil {
					return fmt.Errorf("node %d JoinGroup: %w", id, err)
				}
			} else {
				how = "Groups"
				if err := legacyJoin(ctx, n, g); err != nil {
					return fmt.Errorf("node %d: %w", id, err)
				}
			}
			e.printf("node %d joined group %d on endpoints %v (%s)\n", id, g.GroupID, g.Endpoints, how)
		}
		// The controller keeps the key set itself: it is the sender.
		if err := s.ctl.Groups().Set(ctx, controller.Group{
			ID:            g.GroupID,
			KeySet:        controller.GroupKeySet{GroupKeySetID: g.KeySetID, EpochKey0: key, EpochStart0: epochStartTime0},
			AddressPolicy: policy,
		}); err != nil {
			return fmt.Errorf("the controller's key set: %w", err)
		}
		if err := saveGroup(ctx, s, g); err != nil {
			return err
		}
		e.printf("group %d created with key set %d, address %s\n", g.GroupID, g.KeySetID, policy)
		return nil
	})
}

// cmdGroupSend sends a group command from the controller, as RootNodeID:
// Groups.Invoke — TestLiveGroupSend's send (node/groupsend_live_test.go).
func cmdGroupSend(e *env, args []string) error {
	pos, err := parseArgs(e, "group send", args, nil)
	if err != nil {
		return err
	}
	if len(pos) < 2 || len(pos) > 3 {
		return fmt.Errorf("usage: %s", commands["group"].usage)
	}
	gid, err := parseU16(pos[0])
	if err != nil || gid == 0 {
		return fmt.Errorf("group id %q", pos[0])
	}
	if strings.Count(pos[1], "/") != 1 {
		return errors.New("a group command is <Cluster>/<Command>")
	}
	p, err := parsePath("*/" + pos[1])
	if err != nil {
		return err
	}
	_, req, cmd, err := p.commandPath(true)
	if err != nil {
		return errors.New("a group command is <Cluster>/<Command>")
	}
	fields, err := commandFields(cmd, pos[2:])
	if err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		req.Fields = fields
		err := s.ctl.Groups().Invoke(ctx, datatype.GroupID(gid), req, controller.GroupRequestOptions{})
		if errors.Is(err, controller.ErrGroupNoKey) {
			return fmt.Errorf("group %d: %w (group create keeps the controller's key set)", gid, err)
		}
		if err != nil {
			return fmt.Errorf("group send: %w", err)
		}
		e.printf("sent to group %d from node %d\n", gid, s.ctl.Fabric().RootNodeID)
		return nil
	})
}

// groupcastOf reports whether n serves Groupcast, and with the PerGroupAddr
// feature.
func groupcastOf(ctx context.Context, n *client.Node) (served, perGroup bool, err error) {
	if served, err = servesGroupcast(ctx, n); err != nil {
		return false, false, fmt.Errorf("ServerList: %w", err)
	}
	if !served {
		return false, false, nil
	}
	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: groupcastdef.ClusterID, Attribute: spec.AttrFeatureMap, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	rep, err := n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{path}, IncludeKnownVersions: true})
	if err != nil {
		return false, false, fmt.Errorf("the FeatureMap of Groupcast: %w", err)
	}
	v, ok := rep.Value(0, groupcastdef.ClusterID, spec.AttrFeatureMap)
	if !ok {
		return false, false, errors.New("the FeatureMap of Groupcast is not answered")
	}
	return true, v.El.Uint&uint64(groupcastdef.FeaturePerGroup) != 0, nil
}

// servesGroupcast reports whether the root's Descriptor ServerList names
// Groupcast (0x0065), the Matter 1.5 group membership cluster.
func servesGroupcast(ctx context.Context, n *client.Node) (bool, error) {
	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: descdef.ClusterID, Attribute: descdef.AttrServerList, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	rep, err := n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{path}, IncludeKnownVersions: true})
	if err != nil {
		return false, err
	}
	v, ok := rep.Value(0, descdef.ClusterID, descdef.AttrServerList)
	if !ok {
		return false, errors.New("no ServerList")
	}
	for _, c := range v.Children {
		if c.El.Uint == uint64(groupcastdef.ClusterID) {
			return true, nil
		}
	}
	return false, nil
}

// addGroupOK judges an AddGroup answer: an AddGroupResponse whose Status
// (context tag 0) is Success, for the group asked — decoded by tag
// (groupsdef.AddGroupResponse.DecodeTLV), not by the members' position;
// TestGroupMessaging.yaml:145-150 expects Status 0.
func addGroupOK(res interaction.Result, groupID datatype.GroupID) error {
	if !res.HasFields || res.Command != groupsdef.CmdAddGroupResponse {
		return fmt.Errorf("no AddGroupResponse (status %s, command 0x%02X)", res.Status, res.Command)
	}
	var rsp groupsdef.AddGroupResponse
	if err := rsp.DecodeTLV(res.Fields); err != nil {
		return fmt.Errorf("AddGroupResponse: %w", err)
	}
	if rsp.Status != contract.StatusSuccess {
		return fmt.Errorf("status %s", rsp.Status)
	}
	if rsp.GroupId != groupID {
		return fmt.Errorf("AddGroupResponse for group %d, want %d", rsp.GroupId, groupID)
	}
	return nil
}

// legacyJoin provisions a node without Groupcast the way chip's
// TestGroupMessaging.yaml does at 043d5633 (src/app/tests/suites/TestGroupMessaging.yaml:84-211, the IsLegacyGroupsRevision steps): after
// the KeySetWrite (TrustFirst, TestGroupMessaging.yaml:84-102) the GroupKeyMap entry group →
// key set (TestGroupMessaging.yaml:122-132), Groups AddGroup on each endpoint
// (TestGroupMessaging.yaml:134-168), and an ACL entry for the group
// (TestGroupMessaging.yaml:188-211). The ACL entry here is narrower than
// the YAML's "any group can manage": AuthMode Group granting the group
// Operate on the member endpoints. Its subject is the bare group id — the
// wire form chip stores (src/app/server/AclStorage.cpp:162-171 converts
// the internal 0xFFFFFFFFFFFF0000|group node id to GroupIdFromNodeId) and
// the one cluster/core's AccessControl accepts (0x0001..0xFFFF).
func legacyJoin(ctx context.Context, n *client.Node, g groupRecord) error {
	gid := uint64(g.GroupID)
	if err := appendEntry(ctx, n, listPath(0, gkmdef.ClusterID),
		gkmdef.GroupKeyMapStruct{GroupId: g.GroupID, GroupKeySetId: g.KeySetID}, mapsGroup(g.GroupID)); err != nil {
		return fmt.Errorf("GroupKeyMap: %w", err)
	}
	name := "group " + strconv.Itoa(int(g.GroupID))
	targets := make([]acldef.AccessControlTargetStruct, 0, len(g.Endpoints))
	for _, ep := range g.Endpoints {
		res, err := n.Invoke(ctx, ep,
			groupsdef.AddGroupRequest{GroupId: g.GroupID, GroupName: name}, interaction.InvokeOptions{})
		if err != nil {
			return fmt.Errorf("AddGroup on endpoint %d: %w", ep, err)
		}
		if err := addGroupOK(res, g.GroupID); err != nil {
			return fmt.Errorf("AddGroup on endpoint %d: %w", ep, err)
		}
		targets = append(targets, acldef.AccessControlTargetStruct{
			Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(ep), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
		})
	}
	entry := acldef.AccessControlEntryStruct{
		Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeGroup,
		Subjects: spec.ValueOf([]uint64{gid}), Targets: spec.ValueOf(targets),
	}
	if err := appendEntry(ctx, n, listPath(0, acldef.ClusterID), entry, nil); err != nil {
		return fmt.Errorf("ACL: %w", err)
	}
	return nil
}
