// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// ClusterDescription is what a cluster server is: its cluster, the elements
// it serves, which of them it reports and how, and the access its elements
// ask for beyond the data model's. A server states it whole in
// [ClusterServer.MatterDescribe]; the dispatcher, the bridge and the node
// read the value instead of asking the server for optional capabilities,
// so a type that wraps a server carries its description or states its own
// — it cannot lose a part of it without the compiler saying so.
//
// Every list is authoritative: an element a list leaves out does not exist
// on the cluster. A nil list is an empty one — a server that lists no
// command accepts none, and every command path on it answers
// UNSUPPORTED_COMMAND. The slices and maps are the server's: a reader
// never modifies them, and a server that hands out the same value on every
// call never modifies it after the first.
type ClusterDescription struct {
	// ID identifies the cluster (0x0006 OnOff, 0x0008 LevelControl,
	// 0x0102 WindowCovering, …).
	ID datatype.ClusterID

	// Attributes are the attributes the server serves through
	// [ClusterServer.MatterRead], in id order, without the global ones the
	// dispatcher synthesises (AttributeList, AcceptedCommandList,
	// GeneratedCommandList, EventList; FeatureMap and ClusterRevision the
	// server reads itself). They expand a wildcard read (Matter §8.2.1.6)
	// and are AttributeList (§7.13.3): a read, write or subscription of
	// an attribute not listed answers UNSUPPORTED_ATTRIBUTE.
	Attributes []datatype.AttributeID

	// AcceptedCommands are the request commands [ClusterServer.MatterInvoke]
	// handles (AcceptedCommandList, §7.13.4); an invoke of another answers
	// UNSUPPORTED_COMMAND before the server is called. GeneratedCommands
	// are the responses it may send (GeneratedCommandList, §7.13.5).
	AcceptedCommands  []datatype.CommandID
	GeneratedCommands []datatype.CommandID

	// Events are the events the server may emit (EventList, §7.13).
	// They decide which event paths exist on the cluster: a path that
	// names an event not listed, and one that names any event on a server
	// that lists none, is UNSUPPORTED_EVENT. An event the server emits
	// through its [EventEmitter] is recorded and reported as emitted, so a
	// server emits only events it lists — as the generated servers do
	// (cluster/spec Server.Emit refuses an event outside EventList).
	// matter.js gives a behavior an event that records and reports only for
	// the cluster's conformant events it supports, so nothing else reaches
	// a subscriber there
	// (packages/node/src/behavior/internal/ClusterDerivation.ts:222-248 at
	// 2fc8945be, createDerivedEvents).
	Events []datatype.EventID

	// Reportable lists the attributes whose change the server reports to
	// subscribers itself (through the bridge's change notification) when
	// the host's value changes. Every one is in Attributes.
	Reportable []datatype.AttributeID

	// SelfReported are the attributes of an [AttributeChangeNotifier] that
	// decides by itself when they are reported: a quieter ("Q") attribute
	// that changes while a transition runs, such as LevelControl
	// CurrentLevel, or a value matter.js emits by hand, such as
	// RemainingTime. The bridge reports a command's effect on a cluster by
	// comparing the cluster's attributes before and after the command; it
	// leaves these out of that comparison, so their changes reach
	// subscribers only through the server's own report
	// ([AttributeReportNotifier]) — matter.js ServerBehaviorBacking reports
	// a quieter property only when its QuietEvent emits.
	SelfReported []datatype.AttributeID

	// ReadPrivilege, WritePrivilege and InvokePrivilege raise the privilege
	// (Matter §9.10.5.2: [datatype.PrivilegeView] 1, [datatype.PrivilegeOperate] 3,
	// [datatype.PrivilegeManage] 4, [datatype.PrivilegeAdminister] 5) an attribute's read or
	// write, or a command's invoke, needs above the data model's. The
	// dispatcher takes the data model's privilege of the element as the
	// floor (schema.VersionProfile.AttributeReadPrivilege, AttributeWritePrivilege,
	// InvokePrivilege, generated from parity/schema.json); an entry can only
	// raise it, never lower it. An element without an entry needs the data
	// model's privilege — for a cluster outside the model View to read,
	// Operate to write and to invoke. A value must be a requirement level
	// ([datatype.Privilege.IsRequirement]): ProxyView, 0 or a value above
	// Administer refuses the endpoint assembly
	// (endpoint.ErrPrivilegeNotRequirement). An entry counts for an element
	// the endpoint serves: one not in Attributes or AcceptedCommands, or that
	// the node's Matter version does not have, answers that it does not exist.
	ReadPrivilege   map[datatype.AttributeID]datatype.Privilege
	WritePrivilege  map[datatype.AttributeID]datatype.Privilege
	InvokePrivilege map[datatype.CommandID]datatype.Privilege

	// TimedCommands are request commands that may only be invoked inside a
	// timed interaction (the "T" access quality); one invoked outside
	// answers NEEDS_TIMED_INTERACTION. They join the module's generated
	// table (schema.VersionProfile.IsTimedInvoke), which applies to every server: a list
	// can add a command, never drop one the model marks. Mirrors matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:298-301
	// at 2fc8945be (`limits.timed && !this.session.timed`), which reads the
	// flag from the command's model for every cluster.
	TimedCommands []datatype.CommandID

	// FabricScopes state the fabric scope of the attributes the module's
	// schema snapshot does not hold: those of a vendor cluster, and the
	// manufacturer-specific attributes (a non-zero vendor prefix) a server
	// adds to a cluster of the snapshot. An attribute without an entry is
	// not fabric-scoped. For a standard attribute of a cluster of the
	// snapshot the snapshot's scope table is the whole answer and the map
	// is not read: a server cannot add, narrow or drop the scope the model
	// states. The scope applies whatever [ClusterServer.MatterRead] returns.
	FabricScopes map[datatype.AttributeID]FabricScope

	// EventAccess raises the access an event of the server needs above the
	// data model's: a privilege above View, and whether the event is
	// fabric-sensitive. An entry can only raise: an event the model holds
	// keeps its access as the floor, one it does not hold takes its cluster's
	// (View for a cluster outside the model). The bridge takes the map when it
	// installs the server and puts an event's entry on its record as the event
	// is emitted; it does not ask the server then. A privilege that is stated
	// and no requirement level refuses the assembly, as in the maps above.
	// Mirrors matter.js, which reads a served event at the limits its own
	// cluster states (packages/protocol/src/action/server/EventReadResponse.ts:168-187, #addConcrete
	// at 2fc8945be).
	EventAccess map[datatype.EventID]EventAccess

	// ReadAccess, when set, admits a request's read of an attribute only
	// under a condition of the server's own, beyond the access control list
	// — a datastore whose content is one fabric's, say. The dispatcher asks
	// it as part of the access check of a read and of every subscription
	// report, before [ClusterServer.MatterRead] runs, and only for a read a
	// request is behind (ctx carries a peer's [Subject]; the node's own
	// read, [InternalSubject], is not asked).
	//
	// A refusal is answered as the access control list's refusal is: a
	// fully concrete path (endpoint, cluster and attribute named) is
	// answered UNSUPPORTED_ACCESS, and the attribute is left out of a
	// wildcard read or report without a status. The server's read is never
	// called for a refused attribute, so nothing of its value — not even
	// that a read of it failed — reaches the requester. The global
	// attributes (AttributeList, FeatureMap, …) are asked too; a server that
	// serves them to everyone answers true for them. An attribute the endpoint
	// does not serve is not asked for.
	//
	// It covers attribute reads and reports only: the server's events go
	// out under the access control list alone, and a subscription whose
	// every path the server refuses is still accepted — its priming carries
	// the statuses. ReadAccess answers from memory where it can and must be
	// safe for concurrent use.
	ReadAccess func(ctx context.Context, attrID datatype.AttributeID) bool

	// FilteredRead marks a server whose MatterRead honours the
	// FabricFiltered flag its ctx carries: a filtered read of a
	// fabric-scoped list returns the accessing fabric's entries alone.
	// A list-append write of such a list appends to the writing fabric's
	// entries; for an entry that encodes itself (EncodeTLV, as every
	// generated struct has) the dispatcher keeps those whose FabricIndex
	// names that fabric, whatever the read returns, and for an entry that
	// does not it takes the server's filtered read as the writer's entries
	// when FilteredRead is set — and answers FAILURE when it is not: the
	// dispatcher cannot tell whose entry it is and hands the server no
	// entry it does not know to be the writer's.
	FilteredRead bool

	// KeepInstance marks a server that an endpoint materialises and that
	// holds state of its own between reads — SoilMeasurement's last reading
	// inside its limits is the case. The endpoint materialises its
	// measurement and battery servers on every endpoint.ClusterServers
	// call; a server that sets KeepInstance is built once and kept instead:
	// the endpoint hands out the same instance on every later call, and
	// across every endpoint Assembler.Assemble, for as long as the endpoint
	// stays in the topology and its materialisation source is the same
	// value. A removed endpoint drops it with the rest of its state; a new
	// source (a different value under the same endpoint.SourceKey) gets a
	// new instance, because the kept one reads the source it was built on.
	//
	// Only the servers a measurement kind's materialiser builds are kept: an
	// [EndpointSource]'s own servers are the source's to keep. A
	// host-registered measurement kind opts in by setting it in the
	// description of the servers its materialiser returns.
	KeepInstance bool
}

// ServerBase is the part of a [ClusterServer] a server without writable
// attributes or without commands embeds instead of writing a refusal: its
// MatterWrite answers UNSUPPORTED_WRITE and its MatterInvoke
// UNSUPPORTED_COMMAND. A server overrides the one it serves. The
// dispatcher refuses a write of an attribute the data model marks
// read-only, and an invoke of a command the description does not list,
// before the server is called, so ServerBase answers only what reaches it
// past those checks.
type ServerBase struct{}

// MatterWrite refuses every write with UNSUPPORTED_WRITE.
func (ServerBase) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, StatusError{Status: StatusUnsupportedWrite, Message: fmt.Sprintf("attribute 0x%04X is not writable", uint32(attrID))}
}

// MatterInvoke refuses every command with UNSUPPORTED_COMMAND.
func (ServerBase) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, StatusError{Status: StatusUnsupportedCommand, Message: fmt.Sprintf("command 0x%02X is not supported", uint32(cmdID))}
}
