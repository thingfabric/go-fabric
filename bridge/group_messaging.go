// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/netwatch"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// GroupMessaging is the port group communication runs through: it
// authenticates a group message, names the multicast addresses the node
// must listen on, and reports the changes to both. *groups.Manager — the
// same instance GroupKeyManagement and the Groups servers use — satisfies
// it; group membership is stack state, so there is nothing for a host to
// implement here, only an instance to hand over.
type GroupMessaging interface {
	// Decode authenticates a group message ([groups.Manager.Decode]).
	Decode(ctx context.Context, datagram []byte) (*groups.Message, error)
	// Memberships lists the groups with member endpoints and their
	// multicast addresses.
	Memberships(ctx context.Context) ([]groups.Membership, error)
	// OnMembershipChanged registers a callback for a change of the
	// membership set.
	OnMembershipChanged(fn func())
	// OnGroupTableChanged registers a callback for a change of a
	// fabric's group table.
	OnGroupTableChanged(fn func(fabricIndex datatype.FabricIndex))
	// ForgetFabric drops a removed fabric's group state.
	ForgetFabric(fabricIndex datatype.FabricIndex)
	// ReportGroupMessage hands the outcome of a received group message
	// to whoever observes it — the Groupcast server while a fabric is
	// under GroupcastTesting ([groups.Manager.ReportGroupMessage]).
	ReportGroupMessage(ev groups.GroupMessageEvent)
}

var _ GroupMessaging = (*groups.Manager)(nil)

// errGroupMessagingMissing is what the noop port answers every group
// message with.
var errGroupMessagingMissing = errors.New("bridge: no group messaging attached — group message dropped")

// noopGroupMessaging drops every group message and joins nothing.
type noopGroupMessaging struct{}

func (noopGroupMessaging) Decode(context.Context, []byte) (*groups.Message, error) {
	return nil, errGroupMessagingMissing
}

func (noopGroupMessaging) Memberships(context.Context) ([]groups.Membership, error) {
	return nil, nil
}
func (noopGroupMessaging) OnMembershipChanged(func())                     {}
func (noopGroupMessaging) OnGroupTableChanged(func(datatype.FabricIndex)) {}
func (noopGroupMessaging) ForgetFabric(datatype.FabricIndex)              {}
func (noopGroupMessaging) ReportGroupMessage(groups.GroupMessageEvent)    {}

// AttachGroupMessaging wires group communication: the bridge then
// authenticates group messages through g and routes a group Invoke or
// Write to the member endpoints, keeps the socket in the multicast groups
// that have a member endpoint, reports GroupKeyManagement.GroupTable changes to
// subscribers, and hands a removed fabric to g. Pass the *groups.Manager
// GroupKeyManagement was configured with. nil reverts to the noop, which drops
// every group message — fails closed, and silently, since a group message is
// never answered. Mirrors matter.js ServerNetworkRuntime installing
// ServerGroupNetworking and the session manager's group-session path.
func (b *Bridge) AttachGroupMessaging(g GroupMessaging) {
	if g == nil {
		g = noopGroupMessaging{}
	}
	b.mu.Lock()
	b.groupMessaging = g
	attached := b.groups.attachPort()
	b.mu.Unlock()
	g.OnMembershipChanged(func() {
		if attached() {
			b.reconcileGroupMemberships()
		}
	})
	g.OnGroupTableChanged(func(datatype.FabricIndex) {
		if attached() {
			b.markGroupTableDirty()
		}
	})
	b.reconcileGroupMemberships()
}

func (b *Bridge) groupMessagingPort() GroupMessaging {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.groupMessaging == nil {
		return noopGroupMessaging{}
	}
	return b.groupMessaging
}

// markGroupTableDirty tells subscribers GroupKeyManagement.GroupTable
// (endpoint 0, 0x003F/0x0001) changed. matter.js's reactive state does
// this for the attribute; here the change signal comes from the group
// state.
func (b *Bridge) markGroupTableDirty() {
	if m := b.subscriptionManagerLocked(); m != nil {
		m.OnAttributeChanged(im.ConcreteAttributePath{
			Endpoint: 0, Cluster: 0x003F, Attribute: 0x0001,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
	}
}

// groupMemberships implements [groupHost].
func (b *Bridge) groupMemberships(ctx context.Context) ([]groups.Membership, error) {
	return b.groupMessagingPort().Memberships(ctx)
}

// groupContext implements [groupHost].
func (b *Bridge) groupContext() context.Context { return b.handlerContext() }

// groupLogger implements [groupHost].
func (b *Bridge) groupLogger() *slog.Logger { return b.logger }

// groupInterfaces implements [groupHost]. Nil, which says nothing about the
// interfaces, when they cannot be listed and for a socket that is not the
// kernel's: the host's interfaces are not that one's.
func (b *Bridge) groupInterfaces() map[string]string {
	b.mu.RLock()
	l := b.listener
	b.mu.RUnlock()
	if l == nil || !l.KernelSocket() {
		return nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(ifaces))
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		// An interface whose addresses cannot be read counts without them.
		addrs, _ := ifi.Addrs()
		texts := make([]string, len(addrs))
		for i, a := range addrs {
			texts[i] = a.String()
		}
		out[strconv.Itoa(ifi.Index)+" "+ifi.Name] = netwatch.Describe(ifi.HardwareAddr.String(), texts)
	}
	return out
}

// reconcileGroupMemberships runs the membership reconciler
// ([groupMembership.reconcile]).
func (b *Bridge) reconcileGroupMemberships() { b.groups.reconcile() }

// startGroupNetworking hands the started socket to the reconciler and
// joins the current memberships.
func (b *Bridge) startGroupNetworking(member multicastMember) { b.groups.start(b, member) }

// stopGroupNetworking leaves every joined address and detaches the
// socket ([groupMembership.stop]).
func (b *Bridge) stopGroupNetworking() { b.groups.stop() }

// joinedGroupAddresses returns the addresses currently joined (tests).
func (b *Bridge) joinedGroupAddresses() []string { return b.groups.joinedAddresses() }

// isGroupDatagram reports whether a datagram's Security Flags name a group
// session. The Security Flags byte is never obfuscated.
func isGroupDatagram(buf []byte) bool {
	return len(buf) >= 4 && message.SessionType(buf[3]&secFlagSessionTypeBits) == message.SessionGroup
}

// dispatchGroupMessage is the receive path of a group message. Nothing on
// it ever answers: no response, no StatusResponse and no MRP
// acknowledgement — group sessions do not support MRP (matter.js
// GroupSession.supportsMRP = false) and InteractionMessenger.handleRequest
// sends no status on a group session. A message that fails to
// authenticate, repeats a counter, or is not a group Invoke / Write is
// dropped. The returned error is for logging.
//
// Mirrors matter.js ExchangeManager #receiveMessage (group branch),
// SessionManager.groupSessionFromPacket, InteractionMessenger
// .handleRequest and InteractionServer.handleInvokeRequest /
// handleWriteRequest for a group session.
func (b *Bridge) dispatchGroupMessage(ctx context.Context, buf []byte, src peerRoute) error {
	port := b.groupMessagingPort()
	var srcIP net.IP
	if peer, ok := src.(udpRoute); ok {
		srcIP = peer.IP
	}
	msg, err := port.Decode(ctx, buf)
	if err != nil {
		b.logger.DebugContext(ctx, "matter.rx.group.drop", slog.String("src", srcString(src)), slog.Any("err", err))
		if ev, ok := decodeFailureEvent(srcIP, err); ok {
			port.ReportGroupMessage(ev)
		}
		return err
	}
	if msg.Duplicate {
		b.logger.DebugContext(ctx, "matter.rx.group.duplicate",
			slog.String("src", srcString(src)), slog.Int("group_id", int(msg.GroupID)),
			slog.Uint64("source_node_id", uint64(msg.SourceNodeID)), slog.Uint64("counter", uint64(msg.Header.MessageCounter)))
		// Mirrors the ExchangeManager DuplicateMessageError branch for a
		// group session: reported as MessageReplay, then dropped.
		port.ReportGroupMessage(groups.GroupMessageEvent{
			Result: groupcastdef.GroupcastTestResultMessageReplay, FabricIndex: msg.FabricIndex,
			GroupID: msg.GroupID, HasGroupID: true, SourceIP: srcIP,
		})
		return nil
	}
	// groups.Manager.Decode returns only a message whose protocol header
	// parses (an unparsable one fails its candidate); the check stays for a
	// GroupMessaging port of another make.
	proto, _, err := message.UnmarshalProtocolHeader(msg.Payload)
	if err != nil {
		return fmt.Errorf("group message: %w", err)
	}
	bodyOffset := protocolHeaderSize(proto)
	if bodyOffset > len(msg.Payload) {
		return fmt.Errorf("bridge: group message: protocol header consumed %d > %d bytes", bodyOffset, len(msg.Payload))
	}
	if (proto.HasVendorID && proto.VendorID != 0) || proto.ProtocolID != im.InteractionModelProtocolID || !proto.Initiator {
		b.logger.DebugContext(ctx, "matter.rx.group.not_interaction",
			slog.Int("protocol_id", int(proto.ProtocolID)), slog.Int("opcode", int(proto.Opcode)))
		return nil
	}
	if action := classifyIMOpcode(proto.Opcode, message.SessionGroup, 0); action != imGateProceed {
		// Read, Subscribe and Timed are unicast-only (§8.2.4): matter.js
		// throws InvalidAction and, on a group session, sends nothing.
		b.logger.DebugContext(ctx, "matter.rx.group.rejected_opcode", slog.Int("opcode", int(proto.Opcode)))
		return nil
	}
	dispatcher := b.groupDispatcher()
	if dispatcher == nil {
		return nil
	}
	// The group messages are handled one at a time ([Bridge.dispatch]), as long as
	// each comes back.
	ctx = sessionturn.KeepWhileDue(ctx)
	// The message's Group subject: its fabric and group. A path naming
	// another node writes nothing: this node's id on the group's fabric, as
	// the unicast write states it.
	subject := contract.Subject{
		AuthMode:    datatype.AuthModeGroup,
		Fabric:      msg.FabricIndex,
		Group:       contract.GroupSubject{GroupID: msg.GroupID, HasValidMapping: msg.HasValidMapping, Endpoints: msg.Endpoints},
		LocalNodeID: msg.LocalNodeID,
	}
	// A group request served is a server span as a unicast one is, begun
	// before the decode and ended with the request; without a tracer this
	// is a nil check.
	if b.obs.tracer.Load() != nil {
		return b.serveGroupTraced(ctx, msg, proto, bodyOffset, srcIP, src, port, dispatcher, subject)
	}
	return b.serveGroupRequest(ctx, msg, proto, bodyOffset, srcIP, src, port, dispatcher, subject)
}

// serveGroupRequest decodes a group Invoke or Write that passed
// dispatchGroupMessage's gates and runs it against dispatcher as subject.
func (b *Bridge) serveGroupRequest(ctx context.Context, msg *groups.Message, proto message.ProtocolHeader, bodyOffset int, srcIP net.IP, src peerRoute, port GroupMessaging, dispatcher im.GroupDispatcher, subject contract.Subject) error {
	t := b.imTraceOf(ctx)
	dec := tlv.NewDecoder(msg.Payload[bodyOffset:])
	var status contract.Status
	switch proto.Opcode {
	case im.OpcodeInvokeRequest:
		req, err := im.UnmarshalInvokeRequestTLV(dec, commandFieldsReader(b.definitions()))
		if err != nil {
			t.noteDecodeErrorStatus(contract.StatusInvalidAction)
			return fmt.Errorf("group invoke: %w", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Invokes)),
				slog.Bool(contract.TraceTimed, req.TimedRequest),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse))
		}
		report := b.handleGroupInvoke(contract.WithSubject(ctx, subject), dispatcher, subject, req)
		status = report.Status
		for _, ev := range invokeOutcomeEvents(msg, srcIP, report) {
			port.ReportGroupMessage(ev)
		}
	case im.OpcodeWriteRequest:
		req, err := im.UnmarshalWriteRequestTLV(dec, attributeValueReader(b.definitions()))
		if err != nil {
			t.noteDecodeErrorStatus(contract.StatusInvalidAction)
			return fmt.Errorf("group write: %w", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Writes)),
				slog.Bool(contract.TraceTimed, req.TimedRequest),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse))
		}
		subject.FabricFiltered = true
		gctx := im.WithWriteTransaction(contract.WithSubject(ctx, subject), im.NewWriteTransaction(&b.routing.writeHolds))
		// A group write is a write: a host's notifications of the
		// endpoints it reaches are held with it, and the attributes its
		// commits name are reported to subscribers as a unicast write's
		// are — matter.js writes a group path through the same commit
		// (AttributeWriteResponse.ts:285-303, :333-368 → :443-445 at
		// 2fc8945be; Datasource.ts:1672-1673, :1527 →
		// BehaviorBacking.ts:454-457 → ProtocolService.ts:134-144).
		var outcome im.GroupWriteOutcome
		b.holdWrite(gctx, writeScopeOf(req), func(gctx context.Context) []im.WriteResult {
			outcome = im.HandleGroupWrite(gctx, dispatcher, subject, req)
			return outcome.Results
		})
		b.reportWrittenAttributes(ctx, outcome.Results)
		status = outcome.Status
	default:
		return nil
	}
	t.noteStatus(status)
	b.logger.DebugContext(ctx, "matter.rx.group",
		slog.String("src", srcString(src)), slog.Int("fabric_index", int(msg.FabricIndex)),
		slog.Int("group_id", int(msg.GroupID)), slog.Int("opcode", int(proto.Opcode)),
		slog.Bool("valid_mapping", msg.HasValidMapping), slog.String("status", status.String()))
	return nil
}

// decodeFailureEvent is the report of a group message that no candidate
// key passed: it names no fabric and carries the candidate fabrics and
// the group the message names with its owner, for the listener to report
// on its own fabric ([groups.DecodeError.Event]). Any other failure (a
// malformed message, an unattached port) is not reported. Mirrors matter.js
// SessionManager.groupSessionFromPacket's catch block
// (packages/protocol/src/session/SessionManager.ts:911-920 at 2fc8945be),
// which reports a GroupSessionDecodeError only.
func decodeFailureEvent(srcIP net.IP, err error) (groups.GroupMessageEvent, bool) {
	var rejected *groups.DecodeError
	if !errors.As(err, &rejected) {
		return groups.GroupMessageEvent{}, false
	}
	return rejected.Event(srcIP), true
}

// invokeOutcomeEvents are the reports of a processed group Invoke: one
// Success with AccessAllowed per endpoint the command ran on; without any,
// one Success per requested path whose AccessAllowed is false when the
// group has member endpoints (access control filtered them all) and
// absent when it has none. Mirrors matter.js
// InteractionServer.handleInvokeRequest for a group session. A message
// whose key its group is not mapped to never gets here: it fails in
// [groups.Manager.Decode] and is reported by decodeFailureEvent (matter.js
// GroupSession.ts:439-441 at 2fc8945be). matter.js's FailedAuth branch
// after dispatch covers a GroupKeyMap that changed between decode and
// dispatch (packages/node/src/node/server/InteractionServer.ts:1076-1086
// at 2fc8945be); here the mapping Decode checked is the one the dispatcher
// evaluates (groups.Message.HasValidMapping), so the branch has no case.
func invokeOutcomeEvents(msg *groups.Message, srcIP net.IP, report im.GroupInvokeReport) []groups.GroupMessageEvent {
	if !report.Processed {
		return nil
	}
	base := groups.GroupMessageEvent{
		Result: groupcastdef.GroupcastTestResultSuccess, FabricIndex: msg.FabricIndex,
		GroupID: msg.GroupID, HasGroupID: true, SourceIP: srcIP,
	}
	var out []groups.GroupMessageEvent
	if len(report.Dispatched) > 0 {
		allowed := true
		for _, res := range report.Dispatched {
			ev := base
			// A dispatched command ran on an endpoint: its path is concrete.
			ev.HasPath, ev.HasEndpoint = true, true
			ev.EndpointID, ev.ClusterID, ev.ElementID = res.Path.Endpoint, res.Path.Cluster, res.Path.Command
			if len(report.Requested) > 0 {
				ev.ClusterID, ev.ElementID = report.Requested[0].Cluster, report.Requested[0].Command
			}
			ev.AccessAllowed = &allowed
			out = append(out, ev)
		}
		return out
	}
	var accessAllowed *bool
	if len(msg.Endpoints) > 0 {
		denied := false
		accessAllowed = &denied
	}
	for _, p := range report.Requested {
		ev := base
		// A group command names no endpoint.
		ev.HasPath, ev.HasEndpoint = true, false
		ev.ClusterID, ev.ElementID = p.Cluster, p.Command
		ev.AccessAllowed = accessAllowed
		out = append(out, ev)
	}
	return out
}

// handleGroupInvoke runs a group command as one commit per cluster it
// reaches, as a unicast invoke runs ([Bridge.snapshotInvokedClusters],
// [Bridge.reportInvokeChanges]): a change its servers make without a
// notification of their own advances the cluster's DataVersion and reaches
// the subscribers — matter.js runs a group invoke per endpoint through the
// same command and commit as a concrete one
// (CommandInvokeResponse.ts:336-364, :499 at 2fc8945be).
func (b *Bridge) handleGroupInvoke(ctx context.Context, d im.GroupDispatcher, subject contract.Subject, req im.InvokeRequest) im.GroupInvokeReport {
	commits := b.snapshotInvokedClusters(ctx, d, req)
	defer b.reportInvokeChanges(ctx, d, commits)
	return im.HandleGroupInvoke(b.whileDue(ctx, commits), d, subject, req)
}

// groupDispatcher is the dispatcher of one group message, typed as one that can
// run it ([im.GroupDispatcher]), as [Bridge.requestDispatcher] is a unicast
// request's; nil before Start.
func (b *Bridge) groupDispatcher() im.GroupDispatcher {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dispatcher == nil {
		return nil
	}
	return b.dispatcher.ForRequest()
}
