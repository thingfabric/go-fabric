// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
)

// Endpoint is one endpoint of one node.
type Endpoint struct {
	Node     datatype.NodeID
	Endpoint datatype.EndpointNumber
}

// Target is one target endpoint of a [Request]: the clusters the source
// binds to on it, or with AllClusters a binding without a cluster, which
// is granted endpoint-wide. Exactly one of the two is set: empty Clusters
// without AllClusters is [ErrNoClusters], both set [ErrConflictingClusters].
type Target struct {
	Endpoint
	Clusters    []datatype.ClusterID
	AllClusters bool
}

// Request asks for links from Source to each of Targets.
type Request struct {
	Source  Endpoint
	Targets []Target
}

// Link is one unicast binding of a source endpoint: Cluster nil is a
// binding without a cluster, granted endpoint-wide.
type Link struct {
	Source, Target Endpoint
	Cluster        *datatype.ClusterID
}

// Grant is one target of an access-control entry the operation writes:
// Subject (the source node) may Operate Cluster on Target, the whole
// endpoint when Cluster is nil.
type Grant struct {
	Subject datatype.NodeID
	Target  Endpoint
	Cluster *datatype.ClusterID
}

// State is what a plan is made from, as [Operator.Read] reads it.
type State struct {
	// Bindings are the source node's Binding lists by endpoint, the
	// accessing fabric's entries: the source endpoint's is the one a plan
	// changes, the others tell which grants another endpoint's binding
	// still needs.
	Bindings map[datatype.EndpointNumber][]bindingdef.TargetStruct
	// ACL is each target node's ACL, the accessing fabric's entries.
	ACL map[datatype.NodeID]NodeACL
}

// NodeACL is one node's ACL and its limits.
type NodeACL struct {
	Entries []acldef.AccessControlEntryStruct
	Limits  Limits
}

// Limits are a node's AccessControl limits (attributes 0x0002–0x0004).
// Zero is a limit the node did not report: a plan that must write the
// node's ACL is then refused with [ErrLimitsUnknown], never planned
// against an assumed minimum.
type Limits struct {
	SubjectsPerEntry uint16
	TargetsPerEntry  uint16
	EntriesPerFabric uint16
}

func (l Limits) known() bool {
	return l.SubjectsPerEntry != 0 && l.TargetsPerEntry != 0 && l.EntriesPerFabric != 0
}

// Plan is what [PlanLinks] or [PlanRemoval] computed: the new lists, their
// diffs, and the intent [Operator.Apply] recomputes them from on the
// fresh read.
type Plan struct {
	// Source is the source endpoint whose Binding list the plan changes.
	Source Endpoint
	// Bindings is the source endpoint's list after the plan.
	Bindings []bindingdef.TargetStruct
	// AddedBindings and RemovedBindings are its diff.
	AddedBindings, RemovedBindings []bindingdef.TargetStruct
	// ACL holds a [NodePlan] for every target node whose ACL changes, in
	// ascending node order.
	ACL []NodePlan

	removal bool
	links   []Link                     // creation: every link the request asks for
	link    Link                       // removal: the link removed
	intents map[datatype.NodeID]intent // per target node, what its ACL write recomputes
}

// NodePlan is one target node's part of a [Plan].
type NodePlan struct {
	Node datatype.NodeID
	// Entries is the node's ACL after the plan.
	Entries []acldef.AccessControlEntryStruct
	// Added and Removed are the grants its diff adds and removes.
	Added, Removed []Grant
}

// Empty reports a plan that writes nothing: every link it was asked for
// stands, or none it was asked to remove does.
func (p Plan) Empty() bool {
	return len(p.AddedBindings) == 0 && len(p.RemovedBindings) == 0 && len(p.ACL) == 0
}

// Removal reports a plan of [PlanRemoval].
func (p Plan) Removal() bool { return p.removal }

// FindingKind classifies a [Finding].
type FindingKind uint8

// The kinds of [Finding].
const (
	// Covered is a unicast binding a grant on its target covers.
	Covered FindingKind = iota + 1
	// Missing is a unicast binding no grant on its target covers.
	Missing
	// Orphan is a grant of the operation's shape that no binding of the
	// source node needs.
	Orphan
	// Skipped is a binding the operation does not judge: a group binding,
	// or one without a node and an endpoint.
	Skipped
	// Unread is a unicast binding whose target's ACL the [State] does not
	// carry.
	Unread
	// Local is a unicast binding onto the source's own node: the source
	// dispatches it locally, with no session, so it needs no grant.
	Local
)

func (k FindingKind) String() string {
	switch k {
	case Covered:
		return "covered"
	case Missing:
		return "missing"
	case Orphan:
		return "orphan"
	case Skipped:
		return "skipped"
	case Unread:
		return "unread"
	case Local:
		return "local"
	}
	return "unknown"
}

// Finding is one result of [Evaluate].
type Finding struct {
	Kind FindingKind
	// Link is the binding's link (Covered, Missing, Unread, Local).
	Link Link
	// Binding is the binding as the list holds it (every kind but Orphan).
	Binding bindingdef.TargetStruct
	// Grant is the grant no binding needs (Orphan).
	Grant Grant
}
