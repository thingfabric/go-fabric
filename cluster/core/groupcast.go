// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/groupcast/GroupcastServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/cluster/specserver"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Groupcast cluster (0x0065) identifiers, groupcast.element.ts.
const (
	// GroupcastClusterID is the Groupcast cluster id.
	GroupcastClusterID datatype.ClusterID = 0x0065

	groupcastAttrMembership         datatype.AttributeID = 0x0000
	groupcastAttrMaxMembershipCount datatype.AttributeID = 0x0001
	groupcastAttrMaxMcastAddrCount  datatype.AttributeID = 0x0002
	groupcastAttrUsedMcastAddrCount datatype.AttributeID = 0x0003
	groupcastAttrFabricUnderTest    datatype.AttributeID = 0x0004

	groupcastCmdJoinGroup             datatype.CommandID = 0x00
	groupcastCmdLeaveGroup            datatype.CommandID = 0x01
	groupcastCmdLeaveGroupResponse    datatype.CommandID = 0x02
	groupcastCmdUpdateGroupKey        datatype.CommandID = 0x03
	groupcastCmdConfigureAuxiliaryACL datatype.CommandID = 0x04
	groupcastCmdGroupcastTesting      datatype.CommandID = 0x05

	groupcastEventGroupcastTesting datatype.EventID = 0x00

	// Feature bits: Listener (LN) 0, Sender (SD) 1, PerGroup (PGA) 2.
	groupcastFeatureListener uint32 = 1 << 0
	groupcastFeatureSender   uint32 = 1 << 1
	groupcastFeaturePerGroup uint32 = 1 << 2

	// groupcastMinMembershipCount and groupcastMostMembershipCount bound
	// MaxMembershipCount: the model's "min 10" (groupcast.element.ts:38-41 at
	// 2fc8945be) and the largest even value of its type.
	groupcastMinMembershipCount  = 10
	groupcastMostMembershipCount = 0xFFFE

	// groupcastMaxGroupID is the highest group id JoinGroup accepts.
	groupcastMaxGroupID datatype.GroupID = 0xFFF7
	// groupcastKeyLength is the "16" constraint of the Key fields.
	groupcastKeyLength = 16
	// groupcastLeaveMaxEndpoints is LeaveGroup.Endpoints' "1 to 20".
	groupcastLeaveMaxEndpoints = 20
	// groupcastJoinMaxEndpoints is JoinGroup.Endpoints' "desc" constraint
	// (groupcast.element.ts:66 at 2fc8945be), which matter.js does not model:
	// at most 20 for a Listener (Core §11.27.7.1), as TC-GC-2.2 step 12 expects
	// of one with Sender too (BD-Spec-Groupcast-JoinEndpointLimit).
	// chip holds the list to kMaxCommandEndpoints, 20, on a server with
	// Listener and without Sender alone (GroupcastCluster.cpp:431-435 at the
	// harness pin: ConstraintError before the key set is looked up).
	groupcastJoinMaxEndpoints = 20

	// GroupcastTestingEnum values.
	groupcastTestingDisable        uint8 = 0
	groupcastTestingEnableListener uint8 = 1
	groupcastTestingEnableSender   uint8 = 2

	// DurationSeconds: "10 to 1200", default 60 (matter.js
	// DEFAULT_TESTING_DURATION_SECONDS, GroupcastServer.ts:83 at 2fc8945be).
	groupcastTestingDefaultSeconds uint16 = 60
	groupcastTestingMinSeconds     uint16 = 10
	groupcastTestingMaxSeconds     uint16 = 1200
)

// joinGroupRequest is the server's reading of Groupcast JoinGroup (core§11.27.7.1). A nil pointer
// or Key is a field the request left out.
type joinGroupRequest struct {
	GroupID          datatype.GroupID
	Endpoints        []datatype.EndpointNumber
	KeySetID         uint16
	Key              []byte
	UseAuxiliaryACL  *bool
	ReplaceEndpoints *bool
	McastAddrPolicy  *groupcastdef.MulticastAddrPolicyEnum
}

// leaveGroupRequest is the server's reading of Groupcast LeaveGroup (core§11.27.7.2). HasEndpoints
// tells an Endpoints list the request carried from one it left out.
type leaveGroupRequest struct {
	GroupID      datatype.GroupID
	Endpoints    []datatype.EndpointNumber
	HasEndpoints bool
}

// updateGroupKeyRequest is the server's reading of Groupcast UpdateGroupKey (core§11.27.7.4).
type updateGroupKeyRequest struct {
	GroupID  datatype.GroupID
	KeySetID uint16
	Key      []byte
}

// configureAuxiliaryACLRequest is the server's reading of Groupcast ConfigureAuxiliaryAcl
// (core§11.27.7.5).
type configureAuxiliaryACLRequest struct {
	GroupID         datatype.GroupID
	UseAuxiliaryACL bool
}

// groupcastTestingRequest is the server's reading of Groupcast GroupcastTesting (core§11.27.7.6).
type groupcastTestingRequest struct {
	TestOperation   uint8
	DurationSeconds *uint16
}

// A Groupcast command answers with a status (a StatusResponseError in
// matter.js).

func groupcastErr(code contract.Status, format string, args ...any) error {
	return spec.Errorf(code, "core: Groupcast: %s", fmt.Sprintf(format, args...))
}

// GroupcastConfig drives [NewGroupcast].
type GroupcastConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Groups is the node's group state — the instance GroupKeyManagement
	// and the Groups servers use. Required.
	Groups *groups.Manager
	// GroupKeyManagement is the root's GroupKeyManagement server,
	// configured with the same Groups. Required: Groupcast creates key
	// sets and GroupKeyMap bindings through it.
	GroupKeyManagement *GroupKeyManagement
	// AccessControl is the root's AccessControl server. Required: the
	// Listener feature needs its Auxiliary feature, which NewGroupcast
	// turns on with the group state as the provider of the auxiliary
	// entries.
	AccessControl *AccessControl
	// TestingTimer schedules the end of a GroupcastTesting period and
	// returns its cancellation; nil uses time.AfterFunc. A seam for tests.
	TestingTimer func(d time.Duration, fire func()) (stop func())
	// Clock arms the membership timers when TestingTimer is unset; nil
	// is [clock.System].
	Clock clock.Clock
	// MaxMcastAddrCount is the MaxMcastAddrCount attribute, the most
	// multicast addresses the memberships may use; 0 is
	// MaxMembershipCount, 44 by default. A node
	// overrides it as matter.js overrides GroupcastServer State
	// maxMcastAddrCount (GroupcastServer.ts:960, "Implementation-defined
	// … min 1 per spec"; GroupcastServerTest.ts:1628-1632 sets 4).
	MaxMcastAddrCount uint16
}

// Groupcast is the Groupcast cluster server of the root endpoint, the
// counterpart of matter.js packages/node/src/behaviors/groupcast/
// GroupcastServer.ts as ServerNode.RootEndpoint installs it — with the
// Listener, Sender and PerGroup features (GroupcastServer.ts:123-125 at 2fc8945be): the
// node receives group messages for its member endpoints and keeps
// sender-only memberships for the groups it sends to
// ([groups.Manager.Sender]).
//
// It keeps no group state of its own. Membership is derived from the
// shared [groups.Manager] (Groupcast properties, group table, GroupKeyMap),
// key sets and bindings go through GroupKeyManagement, and the auxiliary
// access control entries reach AccessControl through the same manager.
type Groupcast struct {
	groups *groups.Manager
	gkm    *GroupKeyManagement
	acl    *AccessControl
	timer  func(d time.Duration, fire func()) (stop func())
	// maxMembers is MaxMembershipCount ([groupcastMaxMembership]),
	// maxMcastAddr MaxMcastAddrCount.
	maxMembers   uint16
	maxMcastAddr uint16

	// cmdMu serialises the commands: each one reads Membership, checks it
	// and then changes several sources, as one matter.js transaction does.
	cmdMu sync.Mutex

	// mu guards the fields below it except dataVersion: the endpoint, the
	// emitter, the GroupcastTesting period (fabricUnderTest, testingGen,
	// stopTesting, unlisten) and the change notifiers. It is taken inside
	// cmdMu; the timer, stopTesting, the notifiers, the emitter and unlisten
	// run outside it.
	mu              sync.RWMutex
	endpoint        datatype.EndpointNumber
	emitter         contract.EventEmitter
	fabricUnderTest datatype.FabricIndex
	testingGen      uint64
	stopTesting     func()
	unlisten        func()
	notifiers       map[uint64]func(context.Context)
	nextNotifier    uint64

	dataVersion contract.DataVersionTracker

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*Groupcast)(nil)
	_ contract.ClusterDataVersion = (*Groupcast)(nil)
	_ contract.EventReceiver      = (*Groupcast)(nil)
	_ contract.ChangeNotifier     = (*Groupcast)(nil)
	_ contract.FabricScopedState  = (*Groupcast)(nil)
)

// NewGroupcast returns the Groupcast server and registers the group state as
// AccessControl's auxiliary-ACL provider — the Listener feature requires
// the Auxiliary feature, which matter.js GroupcastServer #online enforces
// with an ImplementationError and AccessControlServer.registerAuxAclProvider
// wires.
func NewGroupcast(cfg GroupcastConfig) (*Groupcast, error) {
	if err := versiondef.Check(cfg.Version, "core.GroupcastConfig"); err != nil {
		return nil, err
	}
	switch {
	case cfg.Groups == nil:
		return nil, errors.New("core: Groupcast: group state is required")
	case cfg.GroupKeyManagement == nil:
		return nil, errors.New("core: Groupcast: GroupKeyManagement is required")
	case cfg.GroupKeyManagement.groups != cfg.Groups:
		return nil, errors.New("core: Groupcast: GroupKeyManagement must share the Groupcast group state")
	case cfg.AccessControl == nil:
		return nil, errors.New("core: Groupcast: the Listener feature requires AccessControl with the Auxiliary feature")
	}
	g := &Groupcast{
		profile: cfg.Version,
		groups:  cfg.Groups, gkm: cfg.GroupKeyManagement, acl: cfg.AccessControl, timer: cfg.TestingTimer,
		maxMembers: groupcastMaxMembership(cfg.Groups.MaxGroupsPerFabric()), maxMcastAddr: cfg.MaxMcastAddrCount,
	}
	if g.maxMcastAddr == 0 {
		g.maxMcastAddr = g.maxMembers
	}
	if g.timer == nil {
		clk := clock.Or(cfg.Clock)
		g.timer = func(d time.Duration, fire func()) func() {
			t := clk.AfterFunc(d, fire)
			return func() { t.Stop() }
		}
	}
	g.dataVersion.Bump()
	g.acl.registerAuxiliaryProvider(context.Background(), cfg.Groups)
	cfg.Groups.OnGroupcastChanged(func(ctx context.Context, _ datatype.FabricIndex) { g.changed(ctx) })
	return g, nil
}

// changed bumps the DataVersion and tells the subscribers that Membership
// or a count may have moved.
func (g *Groupcast) changed(ctx context.Context) {
	ctx = committed(ctx)
	g.dataVersion.Bump()
	g.mu.RLock()
	fns := make([]func(context.Context), 0, len(g.notifiers))
	for _, fn := range g.notifiers {
		fns = append(fns, fn)
	}
	g.mu.RUnlock()
	for _, fn := range fns {
		fn(ctx)
	}
}

// OnMatterValueChanged implements [contract.ChangeNotifier]: cb fires after
// Membership, UsedMcastAddrCount or FabricUnderTest changed, with the
// change's context without its cancellation — the command's, the group
// key change's, or the arming command's values for the end of a testing
// period.
func (g *Groupcast) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	g.mu.Lock()
	if g.notifiers == nil {
		g.notifiers = make(map[uint64]func(context.Context))
	}
	g.nextNotifier++
	id := g.nextNotifier
	g.notifiers[id] = cb
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		delete(g.notifiers, id)
		g.mu.Unlock()
	}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (g *Groupcast) MatterDataVersion() datatype.DataVersion { return g.dataVersion.Current() }

// SetMatterEventEmitter implements [contract.EventReceiver].
func (g *Groupcast) SetMatterEventEmitter(emitter contract.EventEmitter) {
	g.mu.Lock()
	g.emitter = emitter
	g.mu.Unlock()
}

// SetEndpoint stamps the endpoint the server is mounted on (the root).
func (g *Groupcast) SetEndpoint(endpoint datatype.EndpointNumber) {
	g.mu.Lock()
	g.endpoint = endpoint
	g.mu.Unlock()
}

// featureMap is Listener | Sender | PerGroup — matter.js
// GroupcastBehavior.with("Listener", "Sender", "PerGroup")
// (GroupcastServer.ts:123-125 at 2fc8945be).
func (*Groupcast) featureMap() uint32 {
	return groupcastFeatureListener | groupcastFeatureSender | groupcastFeaturePerGroup
}

// readPlain is MatterRead's read with no request behind it, a local one,
// which sees Membership whole.
// ctx carries the group port's I/O only (#814).
func (g *Groupcast) readPlain(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return g.read(ctx, attrID, false, 0, true)
}

// readScoped is MatterRead's read by its reader for the
// fabric-scoped Membership: a fabric-filtered read sees the accessing
// fabric's entries, an unfiltered one every fabric's, whole — the
// dispatcher withholds KeySetId (access "S") from the others'.
func (g *Groupcast) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, _ := subject.FabricView()
	return g.read(ctx, attrID, filtered, fabric, false)
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Groupcast.readScoped] for a reader its value depends on, and
// [Groupcast.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (g *Groupcast) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := g.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, g.profile, g.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return g.readPlain(ctx, attrID)
}

func (g *Groupcast) read(ctx context.Context, attrID datatype.AttributeID, filtered bool, fabric datatype.FabricIndex, local bool) (any, bool) {
	switch attrID {
	case groupcastAttrMembership:
		ms, err := g.groups.GroupcastMemberships(ctx)
		if err != nil {
			return nil, false
		}
		// Every entry names its key set; the dispatcher withholds it, a
		// fabric-sensitive field, from a request of another fabric.
		out := spec.List[groupcastdef.MembershipStruct]{}
		for _, m := range ms {
			if filtered && !local && m.FabricIndex != fabric {
				continue
			}
			out = append(out, groupcastdef.MembershipStruct{
				GroupId: m.GroupID, Endpoints: &m.Endpoints, KeySetId: m.KeySetID, HasAuxiliaryAcl: &m.HasAuxiliaryACL,
				McastAddrPolicy: m.McastAddrPolicy, FabricIndex: m.FabricIndex,
			})
		}
		return out, true
	case groupcastAttrMaxMembershipCount:
		return g.maxMembers, true
	case groupcastAttrMaxMcastAddrCount:
		return g.maxMcastAddr, true
	case groupcastAttrUsedMcastAddrCount:
		ms, err := g.groups.GroupcastMemberships(ctx)
		if err != nil {
			return nil, false
		}
		return usedMcastAddrCount(ms), true
	case groupcastAttrFabricUnderTest:
		g.mu.RLock()
		defer g.mu.RUnlock()
		return g.fabricUnderTest, true
	case spec.AttrFeatureMap:
		return g.featureMap(), true
	case spec.AttrClusterRevision:
		return groupcastdef.Definition(g.profile).Revision, true
	}
	return nil, false
}

// usedMcastAddrCount counts the multicast addresses a membership list
// needs: one per PerGroup group, one shared by every IanaAddr group.
// Mirrors matter.js GroupcastServer #computeUsedMcastAddrCount.
func usedMcastAddrCount(ms []groups.GroupcastMembership) uint16 {
	var perGroup uint16
	iana := false
	for _, m := range ms {
		switch m.McastAddrPolicy {
		case groupcastdef.MulticastAddrPolicyPerGroup:
			perGroup++
		case groupcastdef.MulticastAddrPolicyIanaAddr:
			iana = true
		}
	}
	if iana {
		perGroup++
	}
	return perGroup
}

// MatterWrite implements [contract.ClusterServer]: Groupcast has no
// writable attribute.
func (g *Groupcast) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, spec.Errorf(contract.StatusUnsupportedWrite, "core: Groupcast attribute 0x%04X is read-only", attrID)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's AcceptedCommands ([contract.ClusterDescription]):
// ConfigureAuxiliaryAcl has conformance LN.
//
// InvokePrivilege: JoinGroup, LeaveGroup and UpdateGroupKey need Manage ("F M"),
// ConfigureAuxiliaryAcl and GroupcastTesting Administer ("F A").
func (*Groupcast) MatterDescribe() contract.ClusterDescription { return groupcastDescription }

// groupcastDescription is [Groupcast.MatterDescribe]'s value, built once: the cluster serves the same elements on every node.
var groupcastDescription = contract.ClusterDescription{
	ID:           GroupcastClusterID,
	FilteredRead: true,
	Attributes: []datatype.AttributeID{
		groupcastAttrMembership, groupcastAttrMaxMembershipCount, groupcastAttrMaxMcastAddrCount,
		groupcastAttrUsedMcastAddrCount, groupcastAttrFabricUnderTest,
	},
	AcceptedCommands: []datatype.CommandID{
		groupcastCmdJoinGroup, groupcastCmdLeaveGroup, groupcastCmdUpdateGroupKey,
		groupcastCmdConfigureAuxiliaryACL, groupcastCmdGroupcastTesting,
	},
	GeneratedCommands: []datatype.CommandID{groupcastCmdLeaveGroupResponse},
	Events:            []datatype.EventID{groupcastEventGroupcastTesting},
	Reportable: []datatype.AttributeID{
		groupcastAttrMembership, groupcastAttrMaxMembershipCount, groupcastAttrMaxMcastAddrCount,
		groupcastAttrUsedMcastAddrCount, groupcastAttrFabricUnderTest,
	},
	InvokePrivilege: map[datatype.CommandID]datatype.Privilege{
		groupcastCmdJoinGroup:             datatype.PrivilegeManage,
		groupcastCmdLeaveGroup:            datatype.PrivilegeManage,
		groupcastCmdUpdateGroupKey:        datatype.PrivilegeManage,
		groupcastCmdConfigureAuxiliaryACL: datatype.PrivilegeAdminister,
		groupcastCmdGroupcastTesting:      datatype.PrivilegeAdminister,
	},
}

// MatterInvoke implements [contract.ClusterServer]. Every command is
// fabric-scoped; without an accessing fabric it answers UnsupportedAccess.
func (g *Groupcast) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return nil, groupcastErr(contract.StatusUnsupportedAccess, "command requires an accessing fabric")
	}
	g.cmdMu.Lock()
	defer g.cmdMu.Unlock()
	g.acl.beginAuxiliaryBatch(ctx)
	defer g.acl.endAuxiliaryBatch(ctx)
	switch cmdID {
	case groupcastCmdJoinGroup:
		req, ok := joinGroupRequestFrom(fields)
		if !ok {
			return nil, groupcastErr(contract.StatusInvalidCommand, "JoinGroupRequest expected, got %T", fields)
		}
		return nil, g.joinGroup(ctx, fabric, req)
	case groupcastCmdLeaveGroup:
		req, ok := leaveGroupRequestFrom(fields)
		if !ok {
			return nil, groupcastErr(contract.StatusInvalidCommand, "LeaveGroupRequest expected, got %T", fields)
		}
		return g.leaveGroup(ctx, fabric, req)
	case groupcastCmdUpdateGroupKey:
		req, ok := updateGroupKeyRequestFrom(fields)
		if !ok {
			return nil, groupcastErr(contract.StatusInvalidCommand, "UpdateGroupKeyRequest expected, got %T", fields)
		}
		return nil, g.updateGroupKey(ctx, fabric, req)
	case groupcastCmdConfigureAuxiliaryACL:
		req, ok := configureAuxiliaryACLRequestFrom(fields)
		if !ok {
			return nil, groupcastErr(contract.StatusInvalidCommand, "ConfigureAuxiliaryAclRequest expected, got %T", fields)
		}
		return nil, g.configureAuxiliaryACL(ctx, fabric, req)
	case groupcastCmdGroupcastTesting:
		req, ok := groupcastTestingRequestFrom(fields)
		if !ok {
			return nil, groupcastErr(contract.StatusInvalidCommand, "GroupcastTestingRequest expected, got %T", fields)
		}
		return nil, g.groupcastTesting(ctx, fabric, req)
	}
	return nil, im.UnsupportedCommandf("core: Groupcast command 0x%02X not supported", cmdID)
}

// requireAdmin refuses a key or an auxiliary-ACL field without Administer.
// Mirrors matter.js GroupcastServer #requireAdmin ("Admin privilege
// required for key or ACL operations", UnsupportedAccess).
func (g *Groupcast) requireAdmin(ctx context.Context) error {
	g.mu.RLock()
	ep := g.endpoint
	g.mu.RUnlock()
	if !im.AuthorityAt(ctx, ep, GroupcastClusterID, datatype.PrivilegeAdminister).IsSuccess() {
		return groupcastErr(contract.StatusUnsupportedAccess, "a key or an auxiliary ACL takes the Administer privilege")
	}
	return nil
}

// memberOf returns the fabric's Membership entry of groupID.
func memberOf(ms []groups.GroupcastMembership, fabric datatype.FabricIndex, groupID datatype.GroupID) (groups.GroupcastMembership, bool) {
	for _, m := range ms {
		if m.FabricIndex == fabric && m.GroupID == groupID {
			return m, true
		}
	}
	return groups.GroupcastMembership{}, false
}

// joinGroup mirrors matter.js GroupcastServer.joinGroup. The model
// constraints come first (GroupId and KeySetId "min 1", Key "16", the
// MulticastAddrPolicyEnum values), then the server's own checks in its
// order. Everything that can still fail is checked before the first change
// lands, so a refused join leaves nothing behind but — as in matter.js,
// whose key store a failed transaction does not roll back — a key set it
// already created.
func (g *Groupcast) joinGroup(ctx context.Context, fabric datatype.FabricIndex, req joinGroupRequest) error {
	if err := g.validateJoin(ctx, req); err != nil {
		return err
	}
	policy := groupcastdef.MulticastAddrPolicyIanaAddr
	if req.McastAddrPolicy != nil {
		policy = *req.McastAddrPolicy
	}
	ms, err := g.groups.GroupcastMemberships(ctx)
	if err != nil {
		return fmt.Errorf("core: Groupcast.JoinGroup: %w", err)
	}
	existing, isMember := memberOf(ms, fabric, req.GroupID)
	if err := g.checkJoinCapacity(ms, fabric, req.GroupID, isMember, policy); err != nil {
		return err
	}

	if err := g.applyKeySet(ctx, fabric, req.KeySetID, req.Key); err != nil {
		return err
	}

	// The group table must take a new group — when the join leaves it an
	// endpoint: an empty target writes nothing there (sender-only,
	// GroupcastServer.ts:313-328 at 2fc8945be) — and GroupKeyMap the binding; both
	// refusals are known before anything changes.
	table, err := g.groups.GroupTable(ctx, fabric)
	if err != nil {
		return fmt.Errorf("core: Groupcast.JoinGroup: %w", err)
	}
	// The entry's name carries over; a new group has none (nil), which
	// leaves GroupName out of its GroupTable entry. Mirrors matter.js
	// packages/node/src/behaviors/groupcast/GroupcastServer.ts:317, :326 at
	// 2fc8945be (existing?.groupName into addEndpointForGroup).
	var name *string
	inTable := false
	for _, e := range table {
		if e.GroupID == req.GroupID {
			name, inTable = e.GroupName, true
		}
	}
	if !inTable && len(joinTarget(req, existing.Endpoints)) > 0 && len(table) >= g.groups.MaxGroupsPerFabric() {
		return groupcastErr(contract.StatusResourceExhausted, "fabric %d has no room for another group, it takes %d", fabric, g.groups.MaxGroupsPerFabric())
	}
	if err := g.gkm.checkGroupKeyMapping(ctx, fabric, req.GroupID, req.KeySetID); err != nil {
		return err
	}

	// The policy lands before the endpoints, so the endpoint-driven
	// multicast join binds the group's own address up front instead of
	// joining the default one and rebinding. Mirrors matter.js, whose
	// sync of the fabric's groups installs the policies before the
	// endpoints
	// (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:153-155,
	// :173-183 at 2fc8945be); the auxiliary-ACL flag follows with the
	// properties at the end (GroupcastServer.ts:332-335).
	if err := g.groups.UpdateGroupProperties(ctx, fabric, req.GroupID, func(p *groups.GroupProperties) { p.McastAddrPolicy = policy }); err != nil {
		return g.groupStateErr("JoinGroup", err)
	}
	if err := g.mirrorEndpoints(ctx, fabric, req, existing.Endpoints, name); err != nil {
		return err
	}
	if err := g.gkm.setGroupKeyMapping(ctx, fabric, req.GroupID, req.KeySetID); err != nil {
		return err
	}
	if err := g.groups.UpdateGroupProperties(ctx, fabric, req.GroupID, func(p *groups.GroupProperties) {
		p.McastAddrPolicy = policy
		if req.UseAuxiliaryACL != nil {
			p.HasAuxiliaryACL = *req.UseAuxiliaryACL
		}
	}); err != nil {
		return g.groupStateErr("JoinGroup", err)
	}
	return nil
}

// validateJoin applies the model constraints and the request checks of
// JoinGroup in matter.js's order: GroupId and KeySetId "min 1", Key "16",
// the MulticastAddrPolicyEnum values, then the GroupId range, Administer
// for a key or UseAuxiliaryAcl and the endpoint ids; the number of endpoints,
// which matter.js does not check (BD-Spec-Groupcast-JoinEndpointLimit), stands
// before their ids. An empty endpoint
// list is legal: with the Sender feature it joins the group sender-only
// (GroupcastServer.ts:265-268 at 2fc8945be refuses it only without Sender).
func (g *Groupcast) validateJoin(ctx context.Context, req joinGroupRequest) error {
	if req.GroupID < 1 || req.KeySetID < 1 || (req.Key != nil && len(req.Key) != groupcastKeyLength) {
		return groupcastErr(contract.StatusConstraintError, "JoinGroup: GroupId and KeySetId must be at least 1, Key 16 bytes")
	}
	if req.McastAddrPolicy != nil && *req.McastAddrPolicy != groupcastdef.MulticastAddrPolicyIanaAddr && *req.McastAddrPolicy != groupcastdef.MulticastAddrPolicyPerGroup {
		return groupcastErr(contract.StatusConstraintError, "JoinGroup: McastAddrPolicy %d is no MulticastAddrPolicyEnum value", *req.McastAddrPolicy)
	}
	if req.GroupID > groupcastMaxGroupID {
		return groupcastErr(contract.StatusConstraintError, "Invalid group ID")
	}
	if req.Key != nil || req.UseAuxiliaryACL != nil {
		if err := g.requireAdmin(ctx); err != nil {
			return err
		}
	}
	if len(req.Endpoints) > groupcastJoinMaxEndpoints {
		return groupcastErr(contract.StatusConstraintError, "JoinGroup: Endpoints lists more than %d endpoints", groupcastJoinMaxEndpoints)
	}
	for _, ep := range req.Endpoints {
		if ep == 0 || ep > 0xFFFE {
			return groupcastErr(contract.StatusUnsupportedEndpoint, "Endpoint %d is invalid", ep)
		}
	}
	return nil
}

// joinTarget is the endpoint set a JoinGroup leaves the group with: the
// request's endpoints with ReplaceEndpoints, else the current ones merged
// with them. Mirrors GroupcastServer.ts:318 at 2fc8945be.
func joinTarget(req joinGroupRequest, current []datatype.EndpointNumber) []datatype.EndpointNumber {
	if req.ReplaceEndpoints != nil && *req.ReplaceEndpoints {
		return req.Endpoints
	}
	target := slices.Clone(current)
	for _, ep := range req.Endpoints {
		if !slices.Contains(target, ep) {
			target = append(target, ep)
		}
	}
	return target
}

// groupcastMaxMembership is MaxMembershipCount for a node whose fabrics may hold
// maxGroups groups each: twice that, so that half of it, the quota of one fabric,
// is the group limit. 44 for the default 22, as the constant matter.js states
// with that reason (packages/node/src/behaviors/groupcast/GroupcastServer.ts:953-958
// at 2fc8945be, maxMembershipCount).
func groupcastMaxMembership(maxGroups int) uint16 {
	return uint16(min(max(2*maxGroups, groupcastMinMembershipCount), groupcastMostMembershipCount)) //nolint:gosec // bounded to an uint16
}

// checkJoinCapacity applies the membership limits — per fabric
// floor(MaxMembershipCount/2), in total MaxMembershipCount, for a new group
// only — and MaxMcastAddrCount for the address the join would use.
func (g *Groupcast) checkJoinCapacity(ms []groups.GroupcastMembership, fabric datatype.FabricIndex, groupID datatype.GroupID, isMember bool, policy groupcastdef.MulticastAddrPolicyEnum) error {
	if !isMember {
		perFabric := 0
		for _, m := range ms {
			if m.FabricIndex == fabric {
				perFabric++
			}
		}
		if perFabric >= int(g.maxMembers/2) {
			return groupcastErr(contract.StatusResourceExhausted, "Per-fabric membership limit reached")
		}
		if len(ms) >= int(g.maxMembers) {
			return groupcastErr(contract.StatusResourceExhausted, "Total membership limit reached")
		}
	}
	projected := slices.DeleteFunc(slices.Clone(ms), func(m groups.GroupcastMembership) bool {
		return m.FabricIndex == fabric && m.GroupID == groupID
	})
	projected = append(projected, groups.GroupcastMembership{McastAddrPolicy: policy})
	if n := usedMcastAddrCount(projected); n > g.maxMcastAddr && n > usedMcastAddrCount(ms) {
		return groupcastErr(contract.StatusResourceExhausted, "MaxMcastAddrCount limit reached")
	}
	return nil
}

// mirrorEndpoints writes the Listener's endpoints into the group table:
// merged with the current ones, or replacing them with ReplaceEndpoints.
// The new endpoints join before the dropped ones leave, so a replace never
// empties the group on the way (which would prune its properties); the end
// state is the one matter.js's remove-then-add produces. A replace with an
// empty list does empty it, and keeps it sender-only: matter.js marks it
// retainedSenderOnly (GroupcastServer.ts:339-342, :319 at 2fc8945be) so the
// groupTable$Changed prune spares its properties (:708-712).
func (g *Groupcast) mirrorEndpoints(ctx context.Context, fabric datatype.FabricIndex, req joinGroupRequest, current []datatype.EndpointNumber, name *string) error {
	for _, ep := range req.Endpoints {
		if err := g.groups.AddEndpointForGroup(ctx, fabric, req.GroupID, ep, name); err != nil {
			return g.groupStateErr("JoinGroup", err)
		}
	}
	if req.ReplaceEndpoints == nil || !*req.ReplaceEndpoints {
		return nil
	}
	keepsSenderOnly := len(req.Endpoints) == 0 && len(current) > 0
	for _, ep := range current {
		if slices.Contains(req.Endpoints, ep) {
			continue
		}
		var err error
		if keepsSenderOnly {
			_, err = g.groups.RemoveEndpointRetainingSender(ctx, fabric, ep, req.GroupID)
		} else {
			_, err = g.groups.RemoveEndpoint(ctx, fabric, ep, req.GroupID, false)
		}
		if err != nil {
			return g.groupStateErr("JoinGroup", err)
		}
	}
	return nil
}

// groupStateErr maps a group-state failure to its status.
func (g *Groupcast) groupStateErr(cmd string, err error) error {
	if errors.Is(err, groups.ErrResourceExhausted) {
		return groupcastErr(contract.StatusResourceExhausted, "%s: %v", cmd, err)
	}
	return fmt.Errorf("core: Groupcast.%s: %w", cmd, err)
}

// applyKeySet validates or creates the key set a command names: with a key
// the set must not exist yet and is created, without one it must exist.
// Mirrors matter.js GroupcastServer #applyKeySet.
func (g *Groupcast) applyKeySet(ctx context.Context, fabric datatype.FabricIndex, keySetID uint16, key []byte) error {
	exists, err := g.gkm.validateKeySetID(ctx, fabric, keySetID)
	if err != nil {
		return err
	}
	if key != nil {
		if exists {
			return groupcastErr(contract.StatusAlreadyExists, "KeySet %d already exists for fabric", keySetID)
		}
		return g.gkm.createKeySetForGroupcast(ctx, fabric, keySetID, key)
	}
	if !exists {
		return groupcastErr(contract.StatusNotFound, "KeySet %d not found for fabric", keySetID)
	}
	return nil
}

// leaveGroup mirrors matter.js GroupcastServer.leaveGroup with 0d30528a:
// GroupID 0 applies the request — its Endpoints included — to every group
// of the fabric (NotFound when it has none); the response names the
// removed endpoints of a single group and none for the wildcard.
func (g *Groupcast) leaveGroup(ctx context.Context, fabric datatype.FabricIndex, req leaveGroupRequest) (any, error) {
	if req.HasEndpoints && (len(req.Endpoints) == 0 || len(req.Endpoints) > groupcastLeaveMaxEndpoints) {
		return nil, groupcastErr(contract.StatusConstraintError, "LeaveGroup: Endpoints must list 1 to %d endpoints", groupcastLeaveMaxEndpoints)
	}
	ms, err := g.groups.GroupcastMemberships(ctx)
	if err != nil {
		return nil, fmt.Errorf("core: Groupcast.LeaveGroup: %w", err)
	}
	var ids []datatype.GroupID
	if req.GroupID == 0 {
		for _, m := range ms {
			if m.FabricIndex == fabric {
				ids = append(ids, m.GroupID)
			}
		}
		if len(ids) == 0 {
			return nil, groupcastErr(contract.StatusNotFound, "No groups to leave")
		}
	} else {
		ids = []datatype.GroupID{req.GroupID}
	}
	var removed []datatype.EndpointNumber
	for _, id := range ids {
		entry, ok := memberOf(ms, fabric, id)
		if !ok {
			return nil, groupcastErr(contract.StatusNotFound, "Group %d not found", id)
		}
		r, err := g.leave(ctx, fabric, entry, req)
		if err != nil {
			return nil, err
		}
		removed = r
	}
	if req.GroupID == 0 {
		return groupcastdef.LeaveGroupResponse{Endpoints: []datatype.EndpointNumber{}}, nil
	}
	if removed == nil {
		removed = []datatype.EndpointNumber{}
	}
	return groupcastdef.LeaveGroupResponse{GroupId: req.GroupID, Endpoints: removed}, nil
}

// leave takes endpoints out of one group. Without an endpoint list all go,
// and the group is removed with its binding and its
// properties; a list that removes the last endpoint keeps the group as a
// sender-only member (the Sender feature's kKeepGroupIfEmpty). Mirrors
// matter.js GroupcastServer #leave (GroupcastServer.ts:378-419 at
// 2fc8945be): :390-392 all endpoints and the entry; :394-401 the listed
// ones, the group kept sender-only when none remains and one was removed;
// :404-408 its properties written first, with the entry's policy, so a
// group the Groups cluster created stays a member; :409-416 the removals.
func (g *Groupcast) leave(ctx context.Context, fabric datatype.FabricIndex, entry groups.GroupcastMembership, req leaveGroupRequest) ([]datatype.EndpointNumber, error) {
	var (
		removed         []datatype.EndpointNumber
		entryRemoved    bool
		keepsSenderOnly bool
	)
	if !req.HasEndpoints {
		removed = slices.Clone(entry.Endpoints)
		entryRemoved = true
	} else {
		for _, ep := range req.Endpoints {
			if slices.Contains(entry.Endpoints, ep) {
				removed = append(removed, ep)
			}
		}
		remaining := slices.DeleteFunc(slices.Clone(entry.Endpoints), func(ep datatype.EndpointNumber) bool { return slices.Contains(req.Endpoints, ep) })
		keepsSenderOnly = len(remaining) == 0 && len(removed) > 0
	}
	if keepsSenderOnly {
		if err := g.groups.UpdateGroupProperties(ctx, fabric, entry.GroupID, func(p *groups.GroupProperties) { p.McastAddrPolicy = entry.McastAddrPolicy }); err != nil {
			return nil, g.groupStateErr("LeaveGroup", err)
		}
	}
	for _, ep := range removed {
		var err error
		if keepsSenderOnly {
			_, err = g.groups.RemoveEndpointRetainingSender(ctx, fabric, ep, entry.GroupID)
		} else {
			_, err = g.groups.RemoveEndpoint(ctx, fabric, ep, entry.GroupID, false)
		}
		if err != nil {
			return nil, g.groupStateErr("LeaveGroup", err)
		}
	}
	if entryRemoved {
		if err := g.gkm.removeGroupKeyMapping(ctx, fabric, entry.GroupID); err != nil {
			return nil, err
		}
		if err := g.groups.RemoveGroupProperties(ctx, fabric, entry.GroupID); err != nil {
			return nil, g.groupStateErr("LeaveGroup", err)
		}
	}
	return removed, nil
}

// updateGroupKey mirrors matter.js GroupcastServer.updateGroupKey.
func (g *Groupcast) updateGroupKey(ctx context.Context, fabric datatype.FabricIndex, req updateGroupKeyRequest) error {
	if req.GroupID < 1 || req.KeySetID < 1 || (req.Key != nil && len(req.Key) != groupcastKeyLength) {
		return groupcastErr(contract.StatusConstraintError, "UpdateGroupKey: GroupId and KeySetId must be at least 1, Key 16 bytes")
	}
	if req.Key != nil {
		if err := g.requireAdmin(ctx); err != nil {
			return err
		}
	}
	ms, err := g.groups.GroupcastMemberships(ctx)
	if err != nil {
		return fmt.Errorf("core: Groupcast.UpdateGroupKey: %w", err)
	}
	if _, ok := memberOf(ms, fabric, req.GroupID); !ok {
		return groupcastErr(contract.StatusNotFound, "Group %d not found", req.GroupID)
	}
	if err := g.applyKeySet(ctx, fabric, req.KeySetID, req.Key); err != nil {
		return err
	}
	return g.gkm.setGroupKeyMapping(ctx, fabric, req.GroupID, req.KeySetID)
}

// configureAuxiliaryACL mirrors matter.js GroupcastServer
// .configureAuxiliaryAcl.
func (g *Groupcast) configureAuxiliaryACL(ctx context.Context, fabric datatype.FabricIndex, req configureAuxiliaryACLRequest) error {
	ms, err := g.groups.GroupcastMemberships(ctx)
	if err != nil {
		return fmt.Errorf("core: Groupcast.ConfigureAuxiliaryAcl: %w", err)
	}
	if _, ok := memberOf(ms, fabric, req.GroupID); !ok {
		return groupcastErr(contract.StatusNotFound, "Group %d not found", req.GroupID)
	}
	if err := g.groups.UpdateGroupProperties(ctx, fabric, req.GroupID, func(p *groups.GroupProperties) { p.HasAuxiliaryACL = req.UseAuxiliaryACL }); err != nil {
		return g.groupStateErr("ConfigureAuxiliaryAcl", err)
	}
	return nil
}

// groupcastTesting mirrors matter.js GroupcastServer.groupcastTesting
// (GroupcastServer.ts:455-475, the expiry :478-481, at 2fc8945be): DisableTesting clears
// FabricUnderTest; EnableListenerTesting and EnableSenderTesting alike put
// the accessing fabric under test for DurationSeconds (60 by default, :83)
// and report every received group message as a GroupcastTesting event
// meanwhile. The sender side of the event (messages this node sends) is
// not reported. FabricUnderTest is one value for the node: any fabric's
// command replaces or clears it, and removing the fabric under test ends the
// test ([Groupcast.MatterDropFabric]).
func (g *Groupcast) groupcastTesting(ctx context.Context, fabric datatype.FabricIndex, req groupcastTestingRequest) error {
	switch req.TestOperation {
	case groupcastTestingDisable, groupcastTestingEnableListener, groupcastTestingEnableSender:
	default:
		return groupcastErr(contract.StatusConstraintError, "TestOperation %d is no GroupcastTestingEnum value", req.TestOperation)
	}
	seconds := groupcastTestingDefaultSeconds
	if req.DurationSeconds != nil {
		seconds = *req.DurationSeconds
		if seconds < groupcastTestingMinSeconds || seconds > groupcastTestingMaxSeconds {
			return groupcastErr(contract.StatusConstraintError, "DurationSeconds %d is outside 10 to 1200", seconds)
		}
	}
	// The timer is the embedder's: it is stopped and armed outside g.mu,
	// which its callback takes, and the generation keeps a late one out. The
	// period starts before its timer, so that one that fires at once ends it.
	g.mu.Lock()
	gen, stop := g.supersedeTestingLocked()
	g.mu.Unlock()
	stop()
	if req.TestOperation == groupcastTestingDisable {
		g.setFabricUnderTest(ctx, 0, gen)
		return nil
	}
	g.setFabricUnderTest(ctx, fabric, gen)
	// The period's end reports under the host values of the command that
	// armed it, none of its request's (hostcall.Enter).
	armed := hostcall.Enter(ctx)
	timer := g.timer(time.Duration(seconds)*time.Second, observe.Contained(nil, "matter.groupcast.panic", "testing_period", func() { g.setFabricUnderTest(armed, 0, gen) }))
	g.mu.Lock()
	if gen == g.testingGen {
		g.stopTesting, timer = timer, nil
	}
	g.mu.Unlock()
	if timer != nil { // superseded meanwhile
		timer()
	}
	return nil
}

// supersedeTestingLocked ends the claim of the running test period on
// FabricUnderTest: gen is the generation of whoever sets it next, stop stops
// the period's timer. The caller holds mu and calls stop without it.
func (g *Groupcast) supersedeTestingLocked() (gen uint64, stop func()) {
	stop, g.stopTesting = g.stopTesting, nil
	if stop == nil {
		stop = func() {}
	}
	g.testingGen++
	return g.testingGen, stop
}

// MatterDropFabric implements [contract.FabricScopedState]: the test period
// of a fabric that is gone ends with it. matter.js leaves it to its timer
// (BD-Matter-FabricEndsItsWork).
func (g *Groupcast) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	g.mu.Lock()
	if fabricIndex == datatype.NoFabric || g.fabricUnderTest != fabricIndex {
		g.mu.Unlock()
		return nil
	}
	gen, stop := g.supersedeTestingLocked()
	g.mu.Unlock()
	stop()
	g.setFabricUnderTest(ctx, datatype.NoFabric, gen)
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabric
// under test. What else a fabric has of Groupcast is the group manager's.
func (g *Groupcast) MatterHeldFabrics() []datatype.FabricIndex {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.fabricUnderTest == datatype.NoFabric {
		return nil
	}
	return []datatype.FabricIndex{g.fabricUnderTest}
}

// setFabricUnderTest changes FabricUnderTest unless a later
// GroupcastTesting superseded generation gen, and follows the group
// message reports while a fabric is under test. Mirrors matter.js
// #handleFabricUnderTestChanged / #attachGroupMessageListener.
func (g *Groupcast) setFabricUnderTest(ctx context.Context, fabric datatype.FabricIndex, gen uint64) {
	g.mu.Lock()
	if gen != g.testingGen {
		g.mu.Unlock()
		return
	}
	changed := g.fabricUnderTest != fabric
	g.fabricUnderTest = fabric
	var unlisten func()
	if fabric == 0 && g.unlisten != nil {
		unlisten, g.unlisten = g.unlisten, nil
	}
	listen := fabric != 0 && g.unlisten == nil
	g.mu.Unlock()
	if unlisten != nil {
		unlisten()
	}
	if listen {
		un := g.groups.OnGroupMessage(g.onGroupMessage)
		g.mu.Lock()
		if g.unlisten == nil && g.fabricUnderTest != 0 {
			g.unlisten = un
			un = nil
		}
		g.mu.Unlock()
		if un != nil {
			un()
		}
	}
	if changed {
		g.changed(ctx)
	}
}

// onGroupMessage turns a group message outcome into a GroupcastTesting
// event for the fabric under test. An authenticated message (the event
// names its fabric) is reported only when that is the fabric under test.
// A message no candidate key passed names no fabric and is always
// reported on the fabric under test, with FailedAuth when a key of that
// fabric was a candidate and NoAvailableKey otherwise
// (GroupMessageEvent.ResultFor), and without its group id. The
// destination address is derived from the group id — the datagram's own
// is not available — and the fabric that owns it: the fabric under test
// for an authenticated message or a plain header's id; for a rejected one
// whose id a candidate key authenticated, that key's fabric. It is that
// fabric's address for the group when its group table holds endpoints
// for the group (the address the node joined), the shared IANA address
// otherwise — also for a fabric that is gone. Mirrors matter.js
// GroupcastServer #onGroupMessage and #arrivalAddress
// (packages/node/src/behaviors/groupcast/GroupcastServer.ts:508-539,
// :565-571 at 2fc8945be).
func (g *Groupcast) onGroupMessage(ev groups.GroupMessageEvent) {
	g.mu.RLock()
	fut, emitter, endpoint := g.fabricUnderTest, g.emitter, g.endpoint
	g.mu.RUnlock()
	if fut == 0 || emitter == nil {
		return
	}
	rejected := ev.FabricIndex == 0
	owner, groupForAddress, haveGroup := fut, ev.GroupID, ev.HasGroupID
	if rejected {
		groupForAddress, haveGroup = ev.HeaderGroupID, ev.HasHeaderGroupID
		if ev.HeaderGroupFabricIndex != 0 {
			owner = ev.HeaderGroupFabricIndex
		}
	} else if ev.FabricIndex != fut {
		return
	}
	ctx := context.Background()
	dest := groups.IANAGroupcastAddress
	if haveGroup {
		if table, err := g.groups.GroupTable(ctx, owner); err == nil &&
			slices.ContainsFunc(table, func(e groups.TableEntry) bool { return e.GroupID == groupForAddress && len(e.Endpoints) > 0 }) {
			if addr, err := g.groups.MulticastAddressFor(ctx, owner, groupForAddress); err == nil {
				dest = addr
			}
		}
	}
	if rejected {
		emitter.MatterEmitEvent(ctx, endpoint, GroupcastClusterID, groupcastEventGroupcastTesting, groupcastdef.GroupcastTestingEvent{
			SourceIpAddress:      ipv6EventAddress(ev.SourceIP),
			DestinationIpAddress: ipv6EventAddress(dest),
			GroupcastTestResult:  ev.ResultFor(fut),
			FabricIndex:          fut,
		}, contract.EventPriorityInfo)
		return
	}
	out := groupcastdef.GroupcastTestingEvent{
		SourceIpAddress:      ipv6EventAddress(ev.SourceIP),
		DestinationIpAddress: ipv6EventAddress(dest),
		GroupcastTestResult:  ev.Result,
		AccessAllowed:        ev.AccessAllowed,
		FabricIndex:          fut,
	}
	if ev.HasGroupID {
		gid := ev.GroupID
		out.GroupId = &gid
	}
	if ev.HasPath {
		cl, el := ev.ClusterID, uint32(ev.ElementID)
		out.ClusterId, out.ElementId = &cl, &el
		if ev.HasEndpoint {
			ep := ev.EndpointID
			out.EndpointId = &ep
		}
	}
	emitter.MatterEmitEvent(ctx, endpoint, GroupcastClusterID, groupcastEventGroupcastTesting, out, contract.EventPriorityInfo)
}

// ipv6EventAddress is the 16-byte ipv6adr of an IPv6 address; an IPv4
// sender has none. Mirrors matter.js toIpv6EventAddress.
func ipv6EventAddress(ip net.IP) *[]byte {
	if ip == nil || ip.To4() != nil {
		return nil
	}
	v6 := ip.To16()
	if v6 == nil {
		return nil
	}
	out := slices.Clone([]byte(v6))
	return &out
}

// Close stops a running GroupcastTesting period and its report listener.
// Mirrors matter.js GroupcastServer [Symbol.asyncDispose].
func (g *Groupcast) Close() {
	g.mu.Lock()
	g.testingGen++ // a period being armed now stops its timer itself
	stop, unlisten := g.stopTesting, g.unlisten
	g.stopTesting, g.unlisten = nil, nil
	g.mu.Unlock()
	if stop != nil {
		stop()
	}
	if unlisten != nil {
		unlisten()
	}
}

// The Groupcast server takes its requests as the generated groupcast types,
// by value or by pointer (specserver.RequestOf), and nothing else. Each
// converter below reads one into the struct the handler is written against,
// field for field as the bridge's hand reader did: an optional field left
// out is nil, a present Key a non-nil copy, a present endpoint list a
// non-nil one.

func endpointsOf(in []datatype.EndpointNumber) []datatype.EndpointNumber {
	return append([]datatype.EndpointNumber{}, in...)
}

func joinGroupRequestFrom(fields any) (joinGroupRequest, bool) {
	r, ok := specserver.RequestOf[groupcastdef.JoinGroupRequest](fields)
	out := joinGroupRequest{
		GroupID:          r.GroupId,
		Endpoints:        endpointsOf(r.Endpoints),
		KeySetID:         r.KeySetId,
		UseAuxiliaryACL:  r.UseAuxiliaryAcl,
		ReplaceEndpoints: r.ReplaceEndpoints,
		McastAddrPolicy:  r.McastAddrPolicy,
	}
	if r.Key != nil {
		out.Key = append([]byte{}, *r.Key...)
	}
	return out, ok
}

func leaveGroupRequestFrom(fields any) (leaveGroupRequest, bool) {
	r, ok := specserver.RequestOf[groupcastdef.LeaveGroupRequest](fields)
	out := leaveGroupRequest{GroupID: r.GroupId}
	if r.Endpoints != nil {
		out.Endpoints, out.HasEndpoints = endpointsOf(*r.Endpoints), true
	}
	return out, ok
}

func updateGroupKeyRequestFrom(fields any) (updateGroupKeyRequest, bool) {
	r, ok := specserver.RequestOf[groupcastdef.UpdateGroupKeyRequest](fields)
	out := updateGroupKeyRequest{GroupID: r.GroupId, KeySetID: r.KeySetId}
	if r.Key != nil {
		out.Key = append([]byte{}, *r.Key...)
	}
	return out, ok
}

func configureAuxiliaryACLRequestFrom(fields any) (configureAuxiliaryACLRequest, bool) {
	r, ok := specserver.RequestOf[groupcastdef.ConfigureAuxiliaryAclRequest](fields)
	return configureAuxiliaryACLRequest{GroupID: r.GroupId, UseAuxiliaryACL: r.UseAuxiliaryAcl}, ok
}

func groupcastTestingRequestFrom(fields any) (groupcastTestingRequest, bool) {
	r, ok := specserver.RequestOf[groupcastdef.GroupcastTestingRequest](fields)
	return groupcastTestingRequest{TestOperation: uint8(r.TestOperation), DurationSeconds: r.DurationSeconds}, ok
}
