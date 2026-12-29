// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// AttributeValue carries the result of a Read or the input of a Write.
// The bridge speaks cluster-native Go types ([bool], [uint8], [int16],
// …) and the IM layer is responsible only for routing — the TLV
// encoder bound to the cluster-server side does the wire-shape work.
type AttributeValue struct {
	// Value is the cluster-native Go value. Nil for unobserved /
	// nullable attributes.
	Value any
	// IsNull is true when the attribute value is explicitly null on
	// the wire (Matter NULL TLV element). Mutually exclusive with a
	// non-nil Value.
	IsNull bool
}

// DataVersionReader is the part of a [Dispatcher] that supports
// DataVersion-conditional writes: [HandleWrite] calls
// CurrentDataVersion before applying each write that carries a DataVersion
// field.
//
// Mirrors matter.js packages/protocol/src/action/server/AttributeWriteResponse.ts:261-264
// at 2fc8945be (a write whose DataVersion differs from the cluster's answers
// DataVersionMismatch before the write is dispatched), and chip
// src/app/WriteHandler.cpp:813-825 at 043d5633 (CheckWriteAllowed).
type DataVersionReader interface {
	// CurrentDataVersion returns the current DataVersion for the cluster at
	// (endpoint, clusterID). Returns (0, false) when it has no version
	// for the cluster; 0 with true is an ordinary version.
	CurrentDataVersion(ctx context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID) (datatype.DataVersion, bool)
}

// ACLChecker is the interface a [Dispatcher] implementation provides to
// gate Read, Write and Invoke calls against the AccessControl cluster's
// ACL table. A Dispatcher without one denies every request of a session
// that is not PASE (UNSUPPORTED_ACCESS), as the group path and
// [AuthorityAt] deny: a privilege nobody could verify is not held, and
// matter.js judges every peer's request by an access control that grants
// nothing without an entry (packages/node/src/behavior/context/server/
// RemoteActorContext.ts:86-87, packages/protocol/src/interaction/
// FabricAccessControl.ts:186-205 at 2fc8945be). A node that means to run
// without access control says so with a checker that grants —
// endpoint.UnenforcedACL.
//
// Mirrors connectedhomeip src/access/AccessControl.cpp:359-554 at 043d5633
// (Check, CheckACL) and the access passes of matter.js at 2fc8945be — a write's
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:222-225,
// :243-248) and an invoke's
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:263-266,
// :279-285). The IM gate calls this before attribute dispatch, so that a
// subject without access does not learn whether a path exists; chip has the
// same order (src/app/WriteHandler.cpp:769 at 043d5633).
type ACLChecker interface {
	// CheckACL returns [contract.StatusUnsupportedAccess] when the requesting fabric
	// does not hold the required privilege for (endpoint, clusterID) on
	// behalf of the requesting subject. Returns [contract.StatusSuccess] when access
	// is granted.
	//
	// subject is the requesting subject ([contract.Subject]): its Fabric
	// names a fabric (1 to 254), its NodeID and CATs — lifted from the peer
	// NOC on a CASE session — identify the peer for per-subject ACE
	// matching (Matter §9.10.5.7), and on a group message its Group is the
	// group the Group entries match. The gates ask only for a peer that is
	// not on a PASE session — a PASE session keeps its implicit grant by
	// its auth mode ([datatype.AuthModePASE]) — and refuse a subject that
	// is no peer, or has no accessing fabric, before the checker is asked
	// ([HasAccessingFabric]). An ACL entry with an empty Subjects list
	// matches any subject on the fabric.
	//
	// requiredPrivilege is the minimum Matter privilege level required:
	//   1=View, 3=Operate, 4=Manage, 5=Administer.
	CheckACL(ctx context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, requiredPrivilege datatype.Privilege) contract.Status
}

// AttributeReadPrivilegeProvider is the part of a [Dispatcher] that
// signals that a specific (endpoint, cluster, attribute)
// path requires a higher read privilege than the default View (1).
// [HandleReadRequest] calls this before dispatching each concrete ACL
// check so elevated-privilege attributes (e.g. AccessControl.ACL and
// AccessControl.Extension which require Administer per Matter §9.10.6)
// are protected even on read paths. Mirrors chip's read privilege in the
// attribute metadata
// (zzz_generated/app-common/clusters/AccessControl/Metadata.h:24-33 at
// 043d5633, kAdminister) and matter.js
// packages/model/src/standard/elements/access-control.element.ts:31, :35
// at 2fc8945be (access "RW F A").
type AttributeReadPrivilegeProvider interface {
	// MinReadPrivilege returns the minimum Matter privilege level
	// required to read attrID on (endpoint, clusterID). Return 1
	// (View) for the common case; return 5 (Administer) for
	// fabric-security-sensitive attributes like ACL/Extension.
	MinReadPrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) datatype.Privilege
}

// AttributeWritePrivilegeProvider is the part of a [Dispatcher] that
// signals that a specific (endpoint, cluster, attribute)
// path requires a higher write privilege than the default Operate (3).
// [HandleWrite] calls this before the per-write ACL check so
// elevated-privilege attributes (e.g. AccessControl.ACL / Extension which
// require Administer, or BasicInformation.NodeLabel which requires Manage)
// cannot be written by a merely-Operate subject. Mirrors the writeAccess
// bits in matter.js packages/model/src/standard/elements/*.element.ts and
// chip's per-attribute write-ACL guards.
type AttributeWritePrivilegeProvider interface {
	// MinWritePrivilege returns the minimum Matter privilege level
	// required to write attrID on (endpoint, clusterID). Return 3
	// (Operate) for the common case; return 4 (Manage) / 5 (Administer)
	// for elevated attributes.
	MinWritePrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) datatype.Privilege
}

// WriteAuthorizer decides whether the requesting subject may write the
// RESOLVED (endpoint, cluster, attribute). It returns [contract.StatusSuccess]
// when access is granted and a denial status (typically
// [contract.StatusUnsupportedAccess]) otherwise.
//
// A wildcard-endpoint write carries no endpoint on the requested path,
// so the only place its privilege can be evaluated is where the path
// resolves. Authorizing the un-expanded request instead would check a
// zero-value endpoint and then apply the value to every endpoint the
// wildcard reaches.
type WriteAuthorizer func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) contract.Status

// AuthorizingWriter is an optional interface a [Dispatcher] may implement
// so [HandleWrite] can gate every location a wildcard-endpoint
// write expands to BEFORE the value is applied. Post-hoc filtering of the
// returned results is not sufficient: a write mutates cluster state (and
// drives device commands) inside the expansion loop.
//
// Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:333-352
// (#writeAttributeForWildcard authorizes the resolved attribute at its own
// location and returns without emitting a status on denial).
type AuthorizingWriter interface {
	// WriteAuthorized behaves like [Dispatcher.Write] but consults
	// authorize for every resolved (endpoint, cluster, attribute) before
	// the value is applied. A denied location on a wildcard-endpoint path
	// is skipped silently (Matter §8.4.3.2 — a wildcard interaction
	// discloses only authorized paths); a denied concrete path yields the
	// denial status. A nil authorize dispatches exactly like Write.
	WriteAuthorized(ctx context.Context, subject contract.Subject, path ConcreteAttributePath, value AttributeValue, authorize WriteAuthorizer) []WriteResult
}

// CommandInvokePrivilegeProvider is the part of a [Dispatcher] that
// signals that a specific (endpoint, cluster, command)
// requires a higher invoke privilege than the default Operate (3).
// [HandleInvokeRequest] calls this before the per-invoke ACL check so
// administrative commands (e.g. OperationalCredentials.RemoveFabric,
// AdministratorCommissioning.OpenCommissioningWindow) cannot be invoked
// by a merely-Operate subject. Mirrors the invokeAccess bits in matter.js
// packages/model/src/standard/elements/*.element.ts and chip's
// per-command invoke-ACL guards.
type CommandInvokePrivilegeProvider interface {
	// MinInvokePrivilege returns the minimum Matter privilege level
	// required to invoke cmdID on (endpoint, clusterID). Return 3
	// (Operate) for the common case; return 4 (Manage) / 5 (Administer)
	// for elevated commands.
	MinInvokePrivilege(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) datatype.Privilege
}

// TimedCommandProvider is the [Dispatcher] capability
// [HandleInvokeRequest] consults for whether a concrete command needs a
// timed interaction: the dispatcher asks the cluster server it resolves
// (contract.ClusterDescription, answered from a generated definition's model)
// and falls back to schema.VersionProfile.IsTimedInvoke for a hand-written server or a
// path it does not resolve. Mirrors matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:298-301,
// which reads `limits.timed` from the command's model.
type TimedCommandProvider interface {
	IsTimedCommand(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) bool
}

// CommandPathChecker is the [Dispatcher] capability
// [HandleInvokeRequest] consults for a concrete command path's existence
// before the payload check: UNSUPPORTED_ENDPOINT,
// UNSUPPORTED_CLUSTER or UNSUPPORTED_COMMAND for a path the node does not
// serve, Success otherwise. A command whose payload failed to decode on a
// cluster the endpoint does not serve owes the existence status, not the
// decode one — matter.js CommandInvokeResponse.ts #processConcrete checks
// endpoint, cluster and command before it validates the request
// (TC-IDM-1.2).
type CommandPathChecker interface {
	CommandPathStatus(path ConcreteCommandPath) contract.Status
}

// Dispatcher is the cluster-server-side surface the IM layer routes
// Read / Write / Invoke requests through. Package endpoint's
// TopologyDispatcher (endpoint.TopologyDispatcher), which the bridge
// builds for its topology, is the one in this module.
//
// Implementations:
//
//   - must return [contract.StatusUnsupportedEndpoint] for endpoints the bridge
//     does not advertise.
//   - must return [contract.StatusUnsupportedCluster] when the endpoint exists
//     but the requested cluster is absent.
//   - must return [contract.StatusUnsupportedAttribute] / [contract.StatusUnsupportedCommand]
//     when the cluster exists but the requested ID is missing.
//   - should return [contract.StatusBusy] when a transient backend condition
//     prevents servicing the request.
//
// Wildcards: when a path field has its Has* flag false, the
// implementation expands across every concrete value matching. The
// returned Reads slice carries one (path, value, status) per concrete
// match.
//
// Subject: every call names the subject it serves ([contract.Subject]).
// The implementation hands it to the cluster server in the server's
// context ([contract.WithSubject]) and refuses the zero value — no subject
// — with [contract.StatusUnsupportedAccess] (a wildcard read selects nothing). A
// caller that is the node itself passes [contract.InternalSubject].
//
// Capabilities: a dispatcher carries every check the IM gates apply — the
// access check ([ACLChecker]), the read, write and invoke privileges, the
// timed quality of a command ([TimedCommandProvider]), the existence of a
// concrete attribute or command path ([AttributePathChecker],
// [CommandPathChecker]), the DataVersion of a cluster
// ([DataVersionReader]) and the qualities a wildcard path's flags skip by
// ([ElementQualities]). None of them is optional, so a dispatcher cannot
// lose a gate by leaving a method out. What a dispatcher may leave out is
// what fails visibly when it is missing: [EndpointExpander],
// [CommandTargeter], [EventPathChecker], [AuthorizingWriter] and
// [AuthorizingInvoker] for a unicast request (a wildcard write without it
// fails closed). A group message needs a [GroupDispatcher].
type Dispatcher interface {
	// Version is the profile of the Matter version the dispatcher's node is
	// at: what the handlers ask of the cluster model — an attribute's
	// order, a command's fabric scope — is that version's.
	Version() *schema.VersionProfile

	ACLChecker
	AttributeReadPrivilegeProvider
	AttributeWritePrivilegeProvider
	CommandInvokePrivilegeProvider
	TimedCommandProvider
	AttributePathChecker
	CommandPathChecker
	DataVersionReader
	ElementQualities

	// Read resolves attribute reads. The path may carry wildcards;
	// the implementation expands them to one ReadResult per match.
	Read(ctx context.Context, subject contract.Subject, path ConcreteAttributePath) []ReadResult

	// Write resolves a single attribute write. Unlike Read, write
	// paths are typically concrete; a wildcard write fans out to
	// multiple WriteResults (one per matching attribute).
	Write(ctx context.Context, subject contract.Subject, path ConcreteAttributePath, value AttributeValue) []WriteResult

	// Invoke dispatches a single command. fields is the decoded
	// cluster-native struct for the command's request payload (or
	// nil for parameterless commands). The response value is the
	// cluster-native struct for the command's response (or nil for
	// status-only commands). path is always concrete: a wildcard-endpoint
	// command reaches a dispatcher only through [AuthorizingInvoker], and
	// one that is no AuthorizingInvoker never runs it.
	Invoke(ctx context.Context, subject contract.Subject, path ConcreteCommandPath, fields any) InvokeResult
}

// ReadResult is one (path, value, status) tuple produced by a Read.
// Wildcard reads fan out into multiple ReadResults — one per
// (endpoint, cluster, attribute) match.
type ReadResult struct {
	Path   ConcreteAttributePath
	Value  AttributeValue
	Status contract.Status
	// DataVersion carries the per-cluster DataVersion that the cluster
	// reported at read time when HasDataVersion is set; 0 is then an
	// ordinary version, as every value is in matter.js
	// (packages/node/src/behavior/state/managed/Datasource.ts:763,
	// :861-863). endpoint.TopologyDispatcher reports one for every
	// cluster instance.
	DataVersion datatype.DataVersion
	// HasDataVersion reports that DataVersion is the cluster's version.
	// Without it the result has no version: it is never left out for a
	// DataVersionFilter, and its AttributeDataIB carries 0.
	HasDataVersion bool
	// FabricScope, when set, is the scope of a request's read of a
	// fabric-scoped list attribute: Value is what the server returned,
	// every fabric's entries whole, and the scope is applied to it when it
	// is encoded ([MaskFabricScoped]; [AttributeReport.FabricScope]).
	// endpoint.TopologyDispatcher sets it for every server on a request; a
	// read with no request behind it has none and reads the value whole.
	FabricScope *FabricScope
}

// WriteResult is one (path, status) pair produced by a Write.
type WriteResult struct {
	Path   ConcreteAttributePath
	Status contract.Status
	// ClusterStatus carries the cluster-specific status byte from
	// Matter §10.6.17 StatusIB. Surfaced when a cluster server
	// returns an error that implements [MatterClusterStatusError]
	// (e.g. AdministratorCommissioning §11.19.6.1 PAKEParameterError
	// = 0x02). Zero + HasClusterStatus=false means "no cluster-specific
	// status" — wire encoding omits the ClusterStatus tag.
	ClusterStatus    uint8
	HasClusterStatus bool
	// Commit is the verdict of a successful write: the attributes of the
	// cluster it changed ([WriteCommit]). nil means the dispatcher gave
	// no verdict, and the written attribute is taken to have changed; a
	// Commit whose Changed is empty is a write that changed nothing. A
	// refused write carries none. endpoint.TopologyDispatcher gives one
	// for every write it applies.
	Commit *WriteCommit
}

// WriteCommit is the verdict of one applied write: the ids of the
// written cluster's attributes the write changed, on the endpoint and
// cluster of [WriteResult.Path]. The written attribute is among them only
// when its value moved; another attribute the write moved with it is
// named when the server names it (contract.ClusterServer.MatterWrite) —
// specserver.Server names a sibling its Sink set inside the write. An empty Changed is a write that changed nothing: no
// DataVersion advance and no report. It is matter.js's per-commit change
// list (packages/node/src/behavior/state/managed/Datasource.ts:1692-1700
// at 2fc8945be, a name noted only when its value differs; :1527, the list
// handed on), carried in the result instead of an observer.
type WriteCommit struct {
	Changed []datatype.AttributeID
}

// InvokeResult is the outcome of a single command dispatch.
type InvokeResult struct {
	Path     ConcreteCommandPath
	Response any // cluster-native response struct or nil for status-only
	Status   contract.Status
	// ClusterStatus carries the cluster-specific status byte per
	// Matter §10.6.17 — see [WriteResult.ClusterStatus] for the
	// envelope semantics.
	ClusterStatus    uint8
	HasClusterStatus bool
}
