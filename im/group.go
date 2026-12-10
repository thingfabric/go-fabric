// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im

import (
	"context"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// CommandAuthorizer decides whether a command may run at a resolved
// (endpoint, cluster, command), returning [StatusSuccess] to proceed.
type CommandAuthorizer func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID) StatusCode

// AuthorizingInvoker is the capability a [Dispatcher] implements so a
// wildcard-endpoint command — the only shape a group command takes — can
// be dispatched to every endpoint that hosts the cluster and accepts the
// command, each location authorized before the command runs. A unicast
// dispatcher may leave it out; a [GroupDispatcher] carries it.
type AuthorizingInvoker interface {
	// InvokeAuthorized dispatches path, whose endpoint is a wildcard, to
	// every endpoint hosting path.Cluster that accepts path.Command, in
	// ascending endpoint order, skipping a location authorize denies.
	InvokeAuthorized(ctx context.Context, subject contract.Subject, path ConcreteCommandPath, fields any, authorize CommandAuthorizer) []InvokeResult
}

// GroupDispatcher is a [Dispatcher] a group message can be dispatched to:
// a group command and a group write name no endpoint, so the dispatcher
// runs them at every endpoint of the group it authorizes
// ([AuthorizingInvoker], [AuthorizingWriter]). The group handlers take
// one, so a group message to a dispatcher that cannot run it is a compile
// error, not a message answered by nothing.
type GroupDispatcher interface {
	Dispatcher
	AuthorizingWriter
	AuthorizingInvoker
}

// Group interactions answer nothing: a group message gets neither a
// response nor a StatusResponse (matter.js InteractionMessenger
// handleRequest sends no status for a group session). The handlers below
// return the status the interaction ended with only so the caller can log
// it.

// GroupInvokeReport is what a group InvokeRequest did, for the report
// Groupcast testing makes of every group message (matter.js
// InteractionServer.handleInvokeRequest emits its GroupMessageEventInfo
// from the same facts).
type GroupInvokeReport struct {
	// Status is the status the interaction ended with; nothing is sent.
	Status StatusCode
	// Processed reports that the request passed the checks that end a
	// group interaction before any command is considered (a TimedRequest
	// flag, a concrete or incomplete path, a wildcard sharing the
	// message) — in matter.js those throw before the invoke results are
	// iterated, so no outcome is reported for them.
	Processed bool
	// Requested are the command paths the request named.
	Requested []ConcreteCommandPath
	// Dispatched are the command's results on every endpoint it ran on;
	// an endpoint access control denied is not among them.
	Dispatched []InvokeResult
}

// HandleGroupInvokeRequest runs an InvokeRequest that arrived as a group
// message and returns the status it ended with; see [HandleGroupInvoke].
func HandleGroupInvokeRequest(ctx context.Context, d GroupDispatcher, subject contract.Subject, req InvokeRequest, timedRequired func(clusterID datatype.ClusterID, commandID datatype.CommandID) bool) StatusCode {
	return HandleGroupInvoke(ctx, d, subject, req, timedRequired).Status
}

// HandleGroupInvoke runs an InvokeRequest that arrived as a group
// message. subject is the message's Group subject ([contract.AuthModeGroup]:
// its fabric and group); for any other subject — the zero value above all
// — nothing runs and the report is Success with Processed false, as for a
// group invoke none of whose paths passes (connectedhomeip
// src/app/CommandHandlerImpl.cpp:696-738 at 6170af84). timedRequired reports a
// command whose model access requires a timed interaction; may be nil.
//
// Mirrors matter.js InteractionServer.handleInvokeRequest for a group
// session and CommandInvokeResponse.process / #processWildcard /
// #wildcardTargetOf: a TimedRequest flag on a group message mismatches
// the (absent) timed interaction; every command path must leave the
// endpoint out (a concrete path is InvalidAction) and name its cluster and
// command; a wildcard path may not share the message with another
// command; the command then runs on each member endpoint of the group
// that hosts the cluster and accepts the command, where the Group subject
// holds the command's privilege and the command needs no timed
// interaction. A denied endpoint is skipped silently, as every wildcard
// expansion skips it.
func HandleGroupInvoke(ctx context.Context, d GroupDispatcher, subject contract.Subject, req InvokeRequest, timedRequired func(clusterID datatype.ClusterID, commandID datatype.CommandID) bool) GroupInvokeReport {
	if req.TimedRequest {
		return GroupInvokeReport{Status: StatusTimedRequestMismatch}
	}
	for _, inv := range req.Invokes {
		if inv.Path.HasEndpoint {
			return GroupInvokeReport{Status: StatusInvalidAction} // "Group commands cannot be concrete paths"
		}
		if !inv.Path.HasCluster || !inv.Path.HasCommand {
			return GroupInvokeReport{Status: StatusInvalidAction}
		}
	}
	if len(req.Invokes) > 1 {
		return GroupInvokeReport{Status: StatusInvalidAction} // "Wildcard path must not be used with multiple invokes"
	}
	// A subject that is no group's — the zero subject above all — is
	// processed as nothing: no path is judged, nothing runs, and the status
	// is Success, which no wire carries (a group message is not answered).
	// connectedhomeip ends a group invoke whose paths all fail with
	// Success (src/app/CommandHandlerImpl.cpp:696-738 at 6170af84).
	if !subject.IsGroup() || len(req.Invokes) == 0 {
		return GroupInvokeReport{Status: StatusSuccess}
	}
	inv := req.Invokes[0]
	report := GroupInvokeReport{Status: StatusSuccess, Processed: true, Requested: []ConcreteCommandPath{inv.Path}}
	if len(subject.Group.Endpoints) == 0 {
		return report // "No endpoints mapped to group, skipping wildcard invoke"
	}
	authorize := groupAuthorizer(ctx, d, subject)
	check := func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID) StatusCode {
		if timedRequired != nil && timedRequired(clusterID, commandID) {
			return StatusNeedsTimedInteraction
		}
		if status := authorize(endpoint, clusterID, d.MinInvokePrivilege(endpoint, clusterID, commandID)); !status.IsSuccess() {
			return status
		}
		// A group session carries no large messages: a Large Message
		// command is left out after the authority check, as a wildcard
		// path leaves it out — matter.js runs a group invoke through the
		// wildcard expansion (CommandInvokeResponse.ts:136-160 at db021da0)
		// and #wildcardTargetOf (:384-386).
		if schema.CommandLargeMessage(clusterID, commandID) {
			return StatusInvalidTransportType
		}
		return StatusSuccess
	}
	if !inv.DecodeStatus.IsSuccess() {
		// Fields that do not decode fail the command on every endpoint
		// access control lets it reach — after the access check, not
		// instead of it. matter.js CommandInvokeResponse authorises each
		// member endpoint (#processEndpointForWildcard) before
		// #invokeCommand decodes and validates the fields, so the decode
		// failure is a per-endpoint command status, and
		// InteractionServer.handleInvokeRequest reports each as a
		// GroupcastTesting outcome with AccessAllowed true (3e4c88b8,
		// #4526; Core §11.27.7.6.3). The command itself never runs: the
		// authoriser answers the decode status for an allowed endpoint,
		// which the dispatcher treats as "do not invoke".
		var allowed []datatype.EndpointNumber
		d.InvokeAuthorized(ctx, subject, inv.Path, nil, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID) StatusCode {
			if st := check(endpoint, clusterID, commandID); !st.IsSuccess() {
				return st
			}
			allowed = append(allowed, endpoint)
			return inv.DecodeStatus
		})
		report.Status = inv.DecodeStatus
		for _, ep := range allowed {
			p := inv.Path
			p.Endpoint, p.HasEndpoint = ep, true
			report.Dispatched = append(report.Dispatched, InvokeResult{Path: p, Status: inv.DecodeStatus})
		}
		return report
	}
	report.Dispatched = d.InvokeAuthorized(ctx, subject, inv.Path, inv.Fields, check)
	return report
}

// HandleGroupWriteRequest runs a WriteRequest that arrived as a group
// message. subject is the message's Group subject, as for
// [HandleGroupInvoke]; for any other subject nothing is written and the
// status is Success, as for [HandleGroupInvoke].
//
// Mirrors matter.js InteractionServer.handleWriteRequest for a group
// session and AttributeWriteResponse.process / #processWildcard /
// #writeAttributeForWildcard: a SuppressResponse the request leaves out
// counts as true, before any other check (a group write is never
// answered; InteractionServer.ts:410-413 at db91886c, so req's
// HasSuppressResponse decides — a hand-built WriteRequest{} is absent and
// runs); chunking together with SuppressResponse is then InvalidAction
// (:415-420, also for an absent one), a TimedRequest flag mismatches, a
// group write with an explicit SuppressResponse false is InvalidAction
// (:454-459); the writes then run in order, each
// on every member endpoint that hosts the attribute, where the attribute
// is writable, the Group subject holds its write privilege and the
// attribute has no timed quality (a group session is never timed); a path
// with WildcardPathFlags or a concrete path ends the interaction with
// InvalidAction ("Group writes can not be concrete paths") — after the
// writes before it have run, as in matter.js.
//
// A path with a null ListIndex (ADD) is applied on every member endpoint
// as an append, as connectedhomeip applies a group write's list operation
// per mapped endpoint with no rule about the attribute before it
// (src/app/WriteHandler.cpp:434 ProcessGroupAttributeDataIBs, :559
// WriteClusterData at 6170af84; its Busy rule for an ADD that does not
// follow its attribute is in the unicast loop only, :364-371). matter.js
// does not write it: its ADD rule accepts an ADD only after a concrete
// path to the same attribute
// (packages/node/src/node/server/InteractionServer.ts:511-531 at
// db021da0, the marker set for concrete paths only, :536-537), a group
// path is never concrete, so a group ADD is answered Busy, which a group
// session never sends (:550-553), and nothing is written. This follows
// connectedhomeip (owner decision 63): a list a controller chunks into a
// REPLACE and ADDs, as matter.js's own client does by default, would
// otherwise be left empty.
func HandleGroupWriteRequest(ctx context.Context, d GroupDispatcher, subject contract.Subject, req WriteRequest) StatusCode {
	return HandleGroupWrite(ctx, d, subject, req).Status
}

// GroupWriteOutcome is what [HandleGroupWrite] returns: the status of the
// group interaction and the dispatcher's results behind it.
type GroupWriteOutcome struct {
	// Status is what [HandleGroupWriteRequest] returns.
	Status StatusCode
	// Results are the results the dispatcher returned for the writes it
	// applied, every member endpoint's, in the order it returned them,
	// each with the write's verdict ([WriteResult.Commit]).
	Results []WriteResult
}

// HandleGroupWrite is [HandleGroupWriteRequest] that returns the
// dispatcher's results with the status: a group write's changes are
// reported to subscribers as a unicast write's are ([HandleWrite]) —
// matter.js writes a group path through the same commit as any other
// (AttributeWriteResponse.ts:75-78, :125-149, :278-296, :326-361 →
// :433-435 at db021da0).
func HandleGroupWrite(ctx context.Context, d GroupDispatcher, subject contract.Subject, req WriteRequest) GroupWriteOutcome {
	var out GroupWriteOutcome
	out.Status = handleGroupWrite(ctx, d, subject, req, func(rs []WriteResult) { out.Results = append(out.Results, rs...) })
	return out
}

// handleGroupWrite runs the group write, handing every dispatcher result
// to record.
func handleGroupWrite(ctx context.Context, d GroupDispatcher, subject contract.Subject, req WriteRequest, record func([]WriteResult)) StatusCode { //nolint:gocyclo // the group write's per-path gates in matter.js order
	// A group write is never answered, so an absent SuppressResponse
	// counts as true — first, before the MoreChunkedMessages check.
	// Mirrors matter.js
	// packages/node/src/node/server/InteractionServer.ts:410-413 at
	// db91886c (session type Group and suppressResponse undefined → true).
	if !req.HasSuppressResponse {
		req.SuppressResponse, req.HasSuppressResponse = true, true
	}
	if req.MoreChunkedMessages && req.SuppressResponse {
		return StatusInvalidAction
	}
	if req.TimedRequest {
		return StatusTimedRequestMismatch
	}
	if !req.SuppressResponse {
		return StatusInvalidAction
	}
	// A subject that is no group's — the zero subject above all — writes
	// nothing: no path is judged, nothing is written, and the status is
	// Success, as for a group invoke ([HandleGroupInvoke]).
	if !subject.IsGroup() {
		return StatusSuccess
	}
	// A group session is never timed: the dispatcher skips an attribute
	// with the timed quality, as matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:343-345
	// at db021da0 does on the wildcard path a group write takes.
	subject.Timed = false
	authorize := groupAuthorizer(ctx, d, subject)
	tx := writeTransactionFromContext(ctx)
	fabricIndex, _ := subject.AccessingFabric()
	localNodeID := subject.LocalNodeID
	for _, w := range req.Writes {
		// WildcardPathFlags belong to Read and Subscribe: the element
		// ends the interaction with InvalidAction, after the writes
		// before it (AttributeWriteResponse.ts:59-66, the check every
		// element of process() runs first).
		if w.Path.WildcardPathFlags != 0 {
			return StatusInvalidAction
		}
		// A wildcard path naming another node is dropped without a status
		// (matter.js
		// packages/protocol/src/action/server/AttributeWriteResponse.ts:121-123
		// at db021da0, #processWildcard); a concrete one ends the group
		// interaction below whatever node it names (:75-78).
		concrete := w.Path.HasEndpoint && w.Path.HasCluster && w.Path.HasAttribute
		if !concrete && w.Path.HasNode && w.Path.Node != localNodeID {
			continue
		}
		if w.Path.HasEndpoint {
			return StatusInvalidAction
		}
		if !w.Path.HasCluster || !w.Path.HasAttribute {
			return StatusInvalidAction
		}
		if len(subject.Group.Endpoints) == 0 {
			continue // "No endpoints mapped to group, skipping"
		}
		groupAuthorize := func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) StatusCode {
			// A group write skips an attribute a chunked write holds
			// (matter.js AttributeWriteResponse.ts:355-358).
			if tx.heldByOther(fabricIndex, endpoint, clusterID, attrID) {
				return StatusBusy
			}
			return authorize(endpoint, clusterID, d.MinWritePrivilege(endpoint, clusterID, attrID))
		}
		// A numeric ListIndex, and a value its attribute's type cannot
		// decode, ends the interaction where the value would be written
		// ([valueGate]).
		if gate := valueGateFor(w); gate != nil {
			record(d.WriteAuthorized(ctx, subject, w.Path, w.Value, gate.wrap(groupAuthorize)))
			if gate.reached {
				return gate.status
			}
			continue
		}
		record(d.WriteAuthorized(ctx, subject, w.Path, w.Value, groupAuthorize))
	}
	return StatusSuccess
}

// groupAuthorizer returns the access check of a group message: the
// endpoint must be a member of the group, and the dispatcher's ACL must
// grant the Group subject the privilege there — the subject itself reaches
// the checker, its group the Group entries match.
func groupAuthorizer(ctx context.Context, d Dispatcher, subject contract.Subject) func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege uint8) StatusCode {
	return func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege uint8) StatusCode {
		if !slices.Contains(subject.Group.Endpoints, endpoint) {
			return StatusUnsupportedEndpoint
		}
		return checkSubjectACL(ctx, d, subject, endpoint, clusterID, privilege)
	}
}
