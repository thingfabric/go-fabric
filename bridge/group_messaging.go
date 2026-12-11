// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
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
// Write to the member endpoints, joins the multicast address of every
// group with a member endpoint (and leaves it when the group goes),
// reports GroupKeyManagement.GroupTable changes to subscribers, and hands
// a removed fabric to g. Pass the *groups.Manager GroupKeyManagement was
// configured with. nil reverts to the noop, which drops every group
// message — fails closed, and silently, since a group message is never
// answered. Mirrors matter.js ServerNetworkRuntime installing
// ServerGroupNetworking and the session manager's group-session path.
func (b *Bridge) AttachGroupMessaging(g GroupMessaging) {
	if g == nil {
		g = noopGroupMessaging{}
	}
	b.mu.Lock()
	b.groupMessaging = g
	b.mu.Unlock()
	g.OnMembershipChanged(func() {
		if b.groupMessagingPort() == g {
			b.reconcileGroupMemberships()
		}
	})
	g.OnGroupTableChanged(func(datatype.FabricIndex) {
		if b.groupMessagingPort() == g {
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

// multicastMember is the socket side of a group membership —
// *udp.Listener in production.
type multicastMember interface {
	JoinGroup(group net.IP) error
	LeaveGroup(group net.IP) error
}

// groupJoinRetryInterval is how long a failed join waits before the next
// attempt. Mirrors matter.js ServerGroupNetworking JOIN_RETRY_INTERVAL.
const groupJoinRetryInterval = 30 * time.Second

// reconcileGroupMemberships brings the socket's multicast memberships in
// line with the groups that have member endpoints: it leaves addresses no
// group uses any more and joins the missing ones, and schedules a retry
// when a join failed. An address stays joined while any fabric's group
// uses it.
//
// Runs serialized, and holds groupNetMu only to take its snapshot and to
// commit what the network did — never across the port
// (GroupMessaging.Memberships) or the socket (JoinGroup, LeaveGroup;
// ADR 0026 principle 6, review #112). A request while a run is active
// marks the run to repeat and returns at once, so a port that calls back
// into the bridge during Memberships — whose change fires
// OnMembershipChanged, which lands here — does not deadlock, and its
// change is applied by the run in progress before that run returns.
// The run decides "settled" and gives up its claim (groupReconciling)
// in one critical section, so a request after that decision starts a
// run of its own instead of trusting one that is about to return.
// Mirrors matter.js packages/node/src/behavior/system/network/
// ServerGroupNetworking.ts:105-158 at db91886c (#reconcile sets
// #reconcileRequested and starts one run; #reconcileUntilSettled repeats
// while it is set). Two differences: matter.js's #reconcile returns the
// run's promise, so an observer can await it (:113, :210, :214), while a
// Go caller that finds a run in progress returns at once — a caller
// re-entering from the port must not wait for the run it is part of;
// and a run that stop overtakes finishes its pass on the detached socket
// and then returns, where matter.js stops joining once it is closed
// (:148) — stop waits for that run and leaves every address it joined.
//
// A failed join logs at info the first time and at debug while the same
// address keeps failing; the streak ends when the join succeeds or the
// address is no longer wanted, so the next failure logs at info again.
// Mirrors matter.js ServerGroupNetworking.ts:39-40 (#failedJoins),
// :137-141 (an address no longer wanted leaves the set) and :160-177
// (#join: info on the first failure, debug on its repeats, the set
// cleared on success).
func (b *Bridge) reconcileGroupMemberships() {
	b.groupNetMu.Lock()
	b.groupReconcileRequested = true
	if b.groupReconciling != nil {
		b.groupNetMu.Unlock()
		return // the run in progress repeats
	}
	done := make(chan struct{})
	b.groupReconciling = done
	b.groupNetMu.Unlock()
	settled := false
	defer func() {
		if settled {
			return
		}
		// A panic in the port or the socket: give up the claim so the
		// next request and stop do not wait for this run.
		b.groupNetMu.Lock()
		b.groupReconciling = nil
		b.groupNetMu.Unlock()
		close(done)
	}()
	failed := false
	for {
		b.groupNetMu.Lock()
		member := b.groupMember
		if !b.groupReconcileRequested || member == nil {
			// Settled, or not started (Start reconciles once the socket
			// exists) or stopped.
			if failed && member != nil && b.groupJoinRetry == nil {
				b.groupJoinRetry = b.clk().AfterFunc(groupJoinRetryInterval, func() {
					b.groupNetMu.Lock()
					b.groupJoinRetry = nil
					b.groupNetMu.Unlock()
					b.reconcileGroupMemberships()
				})
			}
			// Settled and unclaimed in the same critical section: a
			// request after the check starts its own run (review B-2).
			b.groupReconciling = nil
			settled = true
			hook := b.groupSettledHook
			b.groupNetMu.Unlock()
			close(done)
			if hook != nil {
				hook()
			}
			return
		}
		b.groupReconcileRequested = false
		joined := maps.Clone(b.groupJoined)
		b.groupNetMu.Unlock()
		failed = b.reconcileGroupMembershipsOnce(member, joined)
	}
}

// reconcileGroupMembershipsOnce is one run of
// [Bridge.reconcileGroupMemberships] against member, the socket, and
// joined, the addresses joined when the run began. It reads the wanted
// addresses from the port and calls the socket with groupNetMu released,
// and commits each outcome under it. It reports whether a join failed.
func (b *Bridge) reconcileGroupMembershipsOnce(member multicastMember, joined map[string]net.IP) bool {
	ctx, cancel := clock.WithTimeout(context.Background(), b.clk(), 5*time.Second)
	defer cancel()
	memberships, err := b.groupMessagingPort().Memberships(ctx)
	if err != nil {
		b.logger.Warn("matter.groups.memberships", slog.Any("err", err))
		return false
	}
	wanted := make(map[string]net.IP, len(memberships))
	for _, m := range memberships {
		wanted[m.Address.String()] = m.Address
	}
	b.groupNetMu.Lock()
	for key := range b.groupJoinFailed {
		if _, ok := wanted[key]; !ok {
			delete(b.groupJoinFailed, key)
		}
	}
	b.groupNetMu.Unlock()
	for key, addr := range joined {
		if _, ok := wanted[key]; ok {
			continue
		}
		if err := member.LeaveGroup(addr); err != nil {
			b.logger.Warn("matter.groups.leave", slog.String("address", key), slog.Any("err", err))
			continue
		}
		b.groupNetMu.Lock()
		delete(b.groupJoined, key)
		b.groupNetMu.Unlock()
		b.logger.Debug("matter.groups.left", slog.String("address", key))
	}
	failed := false
	for key, addr := range wanted {
		if _, ok := joined[key]; ok {
			continue
		}
		if err := member.JoinGroup(addr); err != nil {
			failed = true
			level := slog.LevelInfo
			b.groupNetMu.Lock()
			if _, streak := b.groupJoinFailed[key]; streak {
				level = slog.LevelDebug
			}
			if b.groupJoinFailed == nil {
				b.groupJoinFailed = make(map[string]struct{})
			}
			b.groupJoinFailed[key] = struct{}{}
			b.groupNetMu.Unlock()
			b.logger.Log(ctx, level, "matter.groups.join_failed",
				slog.String("address", key), slog.Any("err", err),
				slog.Duration("retry_in", groupJoinRetryInterval))
			continue
		}
		b.groupNetMu.Lock()
		delete(b.groupJoinFailed, key)
		if b.groupJoined == nil {
			b.groupJoined = make(map[string]net.IP)
		}
		b.groupJoined[key] = addr
		b.groupNetMu.Unlock()
		b.logger.Debug("matter.groups.joined", slog.String("address", key))
	}
	return failed
}

// startGroupNetworking hands the started socket to the reconciler and
// joins the current memberships.
func (b *Bridge) startGroupNetworking(member multicastMember) {
	b.groupNetMu.Lock()
	b.groupMember = member
	b.groupNetMu.Unlock()
	b.reconcileGroupMemberships()
}

// stopGroupNetworking leaves every joined address and detaches the
// socket. Mirrors ServerGroupNetworking.close (:233-247): a socket left
// with active memberships can hang on close. The socket is detached, then
// a run in progress is waited for (`await this.#reconciling`), and the
// joined set is taken under groupNetMu; the leaves — calls on the network
// — run after it is released (ADR 0026 P6: snapshot, release, call).
func (b *Bridge) stopGroupNetworking() {
	b.groupNetMu.Lock()
	if b.groupJoinRetry != nil {
		b.groupJoinRetry.Stop()
		b.groupJoinRetry = nil
	}
	member, running := b.groupMember, b.groupReconciling
	b.groupMember = nil
	b.groupNetMu.Unlock()
	if running != nil {
		<-running
	}
	b.groupNetMu.Lock()
	joined := b.groupJoined
	b.groupJoined = nil
	b.groupJoinFailed = nil
	b.groupNetMu.Unlock()
	if member == nil {
		return
	}
	for key, addr := range joined {
		if err := member.LeaveGroup(addr); err != nil {
			b.logger.Debug("matter.groups.leave_on_stop", slog.String("address", key), slog.Any("err", err))
		}
	}
}

// joinedGroupAddresses returns the addresses currently joined (tests).
func (b *Bridge) joinedGroupAddresses() []string {
	b.groupNetMu.Lock()
	defer b.groupNetMu.Unlock()
	out := make([]string, 0, len(b.groupJoined))
	for k := range b.groupJoined {
		out = append(out, k)
	}
	return out
}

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
func (b *Bridge) dispatchGroupMessage(ctx context.Context, buf []byte, src *net.UDPAddr) error {
	port := b.groupMessagingPort()
	var srcIP net.IP
	if src != nil {
		srcIP = src.IP
	}
	msg, err := port.Decode(ctx, buf)
	if err != nil {
		b.logger.Debug("matter.rx.group.drop", slog.String("src", srcString(src)), slog.Any("err", err))
		if ev, ok := decodeFailureEvent(srcIP, err); ok {
			port.ReportGroupMessage(ev)
		}
		return err
	}
	if msg.Duplicate {
		b.logger.Debug("matter.rx.group.duplicate",
			slog.String("src", srcString(src)), slog.Int("group_id", int(msg.GroupID)),
			slog.Uint64("source_node_id", uint64(msg.SourceNodeID)), slog.Uint64("counter", uint64(msg.Header.MessageCounter)))
		// Mirrors the ExchangeManager DuplicateMessageError branch for a
		// group session: reported as MessageReplay, then dropped.
		port.ReportGroupMessage(groups.GroupMessageEvent{
			Result: groups.TestResultMessageReplay, FabricIndex: msg.FabricIndex,
			GroupID: msg.GroupID, HasGroupID: true, SourceIP: srcIP,
		})
		return nil
	}
	// groups.Manager.Decode returns only a message whose protocol header
	// parses (an unparsable one fails its candidate, review II,
	// F-db021da0-35); the check stays for a GroupMessaging port of
	// another make.
	proto, _, err := message.UnmarshalProtocolHeader(msg.Payload)
	if err != nil {
		return fmt.Errorf("group message: %w", err)
	}
	bodyOffset := protocolHeaderSize(proto)
	if bodyOffset > len(msg.Payload) {
		return fmt.Errorf("bridge: group message: protocol header consumed %d > %d bytes", bodyOffset, len(msg.Payload))
	}
	if (proto.HasVendorID && proto.VendorID != 0) || proto.ProtocolID != im.InteractionModelProtocolID || !proto.Initiator {
		b.logger.Debug("matter.rx.group.not_interaction",
			slog.Int("protocol_id", int(proto.ProtocolID)), slog.Int("opcode", int(proto.Opcode)))
		return nil
	}
	if action := classifyIMOpcode(proto.Opcode, message.SessionGroup, 0); action != imGateProceed {
		// Read, Subscribe and Timed are unicast-only (§8.5.7): matter.js
		// throws InvalidAction and, on a group session, sends nothing.
		b.logger.Debug("matter.rx.group.rejected_opcode", slog.Int("opcode", int(proto.Opcode)))
		return nil
	}
	dispatcher := b.groupDispatcher()
	if dispatcher == nil {
		return nil
	}
	// The message's Group subject: its fabric and group. A path naming
	// another node writes nothing: this node's id on the group's fabric, as
	// the unicast write states it (review II, R2-P4-imwrite-02).
	subject := contract.Subject{
		AuthMode:    datatype.AuthModeGroup,
		Fabric:      msg.FabricIndex,
		Group:       contract.GroupSubject{GroupID: msg.GroupID, HasValidMapping: msg.HasValidMapping, Endpoints: msg.Endpoints},
		LocalNodeID: msg.LocalNodeID,
	}
	dec := tlv.NewDecoder(msg.Payload[bodyOffset:])
	var status im.StatusCode
	switch proto.Opcode {
	case im.OpcodeInvokeRequest:
		req, err := im.UnmarshalInvokeRequestTLV(dec, commandFieldsReader)
		if err != nil {
			return fmt.Errorf("group invoke: %w", err)
		}
		report := b.handleGroupInvoke(contract.WithSubject(ctx, subject), dispatcher, subject, req)
		status = report.Status
		for _, ev := range invokeOutcomeEvents(msg, srcIP, report) {
			port.ReportGroupMessage(ev)
		}
	case im.OpcodeWriteRequest:
		req, err := im.UnmarshalWriteRequestTLV(dec, attributeValueReader)
		if err != nil {
			return fmt.Errorf("group write: %w", err)
		}
		subject.FabricFiltered = true
		gctx := im.WithWriteTransaction(contract.WithSubject(ctx, subject), im.NewWriteTransaction(&b.routing.writeHolds))
		// A group write is a write: a host's notifications of the
		// endpoints it reaches are held with it, and the attributes its
		// commits name are reported to subscribers as a unicast write's
		// are — matter.js writes a group path through the same commit
		// (AttributeWriteResponse.ts:278-296, :326-361 → :433-435 at
		// db021da0; Datasource.ts:1456-1457, :1319 →
		// BehaviorBacking.ts:434-437 → ProtocolService.ts:120-130).
		var outcome im.GroupWriteOutcome
		b.holdWrite(writeScopeOf(req), func() []im.WriteResult {
			outcome = im.HandleGroupWrite(gctx, dispatcher, subject, req)
			return outcome.Results
		})
		b.reportWrittenAttributes(outcome.Results)
		status = outcome.Status
	default:
		return nil
	}
	b.logger.Debug("matter.rx.group",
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
// (packages/protocol/src/session/SessionManager.ts:811-820 at db021da0),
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
// GroupSession.ts:431-433 at db021da0). matter.js's FailedAuth branch
// after dispatch covers a GroupKeyMap that changed between decode and
// dispatch (packages/node/src/node/server/InteractionServer.ts:1071-1081
// at db021da0); here the mapping Decode checked is the one the dispatcher
// evaluates (groups.Message.HasValidMapping), so the branch has no case.
func invokeOutcomeEvents(msg *groups.Message, srcIP net.IP, report im.GroupInvokeReport) []groups.GroupMessageEvent {
	if !report.Processed {
		return nil
	}
	base := groups.GroupMessageEvent{
		Result: groups.TestResultSuccess, FabricIndex: msg.FabricIndex,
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
// the subscribers (R2-P6-par-0401) — matter.js runs a group invoke per
// endpoint through the same command and commit as a concrete one
// (CommandInvokeResponse.ts:330-358, :493 at db021da0).
func (b *Bridge) handleGroupInvoke(ctx context.Context, d im.GroupDispatcher, subject contract.Subject, req im.InvokeRequest) im.GroupInvokeReport {
	before := b.snapshotInvokedClusters(ctx, d, req)
	defer b.reportInvokeChanges(ctx, d, before)
	return im.HandleGroupInvoke(ctx, d, subject, req, schema.IsTimedInvoke)
}

// groupDispatcher is the dispatcher a group message runs against, typed as
// one that can run it ([im.GroupDispatcher]), or nil before Start.
func (b *Bridge) groupDispatcher() im.GroupDispatcher {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dispatcher == nil {
		return nil
	}
	return b.dispatcher
}
