// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"slices"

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

// Removal asks for links and grants to go, in one [Plan].
type Removal struct {
	// Links are the links to remove, all of one source endpoint
	// ([ErrSeveralSources] otherwise): their bindings and the grants nothing
	// needs once all of them are gone.
	Links []Link
	// Grants are grants to remove without a binding, as [Evaluate] finds
	// them: an [Orphan], or one of [SubjectUnknown]. They may have several
	// subjects and stand on several nodes.
	Grants []Grant
}

// Query names what [Operator.Read] reads for a [State].
type Query struct {
	// Bindings are the nodes whose Binding lists are read, of every endpoint.
	Bindings []datatype.NodeID
	// ACLs are the nodes whose ACL is read, with its limits.
	ACLs []datatype.NodeID
}

// Query is what [PlanLinks] needs to know for r.
func (r Request) Query() Query {
	q := Query{Bindings: []datatype.NodeID{r.Source.Node}}
	for _, t := range r.Targets {
		if t.Node != r.Source.Node {
			q.ACLs = appendNode(q.ACLs, t.Node)
		}
	}
	return q
}

// Query is what [PlanRemoval] needs to know for r.
func (r Removal) Query() Query {
	var q Query
	for _, l := range r.Links {
		q.Bindings = appendNode(q.Bindings, l.Source.Node)
		if l.Target.Node != l.Source.Node {
			q.ACLs = appendNode(q.ACLs, l.Target.Node)
		}
	}
	for _, g := range r.Grants {
		q.Bindings = appendNode(q.Bindings, g.Subject)
		q.ACLs = appendNode(q.ACLs, g.Target.Node)
	}
	return q
}

func (q Query) nodes() []datatype.NodeID { return slices.Concat(q.Bindings, q.ACLs) }

func appendNode(nodes []datatype.NodeID, id datatype.NodeID) []datatype.NodeID {
	if slices.Contains(nodes, id) {
		return nodes
	}
	return append(nodes, id)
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

// State is what is known of the nodes, what plans are made from and
// [Evaluate] judges: read from the nodes for a [Query] ([Operator.Read]), or
// taken from the images the controller keeps of them ([Operator.Image]).
type State struct {
	// Nodes is what is known, by node id. Of a node that is not in it nothing
	// is known.
	Nodes map[datatype.NodeID]NodeState
	// FromImage marks a State of [Operator.Image], which may be behind the
	// nodes. A plan carries the mark on ([Plan].FromImage).
	FromImage bool
}

// NodeState is what a [State] knows of one node.
type NodeState struct {
	// Unknown is a node id the controller holds no node of: it left the
	// fabric, or another controller of the fabric has it. The other fields
	// are empty then.
	Unknown bool
	// Bindings are the node's Binding lists by endpoint, the accessing
	// fabric's entries. Empty is a node without such a list, nil a node whose
	// lists are not known.
	Bindings map[datatype.EndpointNumber][]bindingdef.TargetStruct
	// UnreadBindings are the endpoints that serve Binding and whose list is
	// not known: a grant with this node as subject may be needed there.
	UnreadBindings []datatype.EndpointNumber
	// ACL is the node's ACL, the accessing fabric's entries; nil is not
	// known.
	ACL *NodeACL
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
	// Source is the source endpoint whose Binding list the plan changes; the
	// zero Endpoint for a removal of grants alone.
	Source Endpoint
	// FromImage marks a plan made from a [State] of the images. It may name a
	// change the nodes do not need any more; [Operator.Apply] then refuses it
	// ([ErrStalePlan]).
	FromImage bool
	// Bindings is the source endpoint's list after the plan.
	Bindings []bindingdef.TargetStruct
	// AddedBindings and RemovedBindings are its diff.
	AddedBindings, RemovedBindings []bindingdef.TargetStruct
	// ACL holds a [NodePlan] for every target node whose ACL changes, in
	// ascending node order.
	ACL []NodePlan
	// UnknownTargets are, in a removal, the target nodes the controller
	// holds no node of, ascending: the links' bindings go, and whether a
	// grant stands on such a node could not be looked at.
	UnknownTargets []datatype.NodeID

	after   State                      // of a removal: the state with its bindings gone
	removal *Removal                   // what a removal was asked for; nil for a creation
	links   []Link                     // every link asked for, or removed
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

// nodes are the nodes p reads or writes.
func (p Plan) nodes() []datatype.NodeID {
	if p.Removal() {
		return p.removal.Query().nodes()
	}
	return append(targetNodes(p.links), p.Source.Node)
}

// Removal reports a plan of [PlanRemoval].
func (p Plan) Removal() bool { return p.removal != nil }

// FindingKind classifies a [Finding].
type FindingKind uint8

// The kinds of [Finding].
const (
	// Covered is a unicast binding a grant on its target covers.
	Covered FindingKind = iota + 1
	// Missing is a unicast binding no grant on its target covers.
	Missing
	// Orphan is a grant of the operation's shape that no binding of its
	// subject needs. [Removal].Grants removes it.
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
	// TargetUnknown is a unicast binding onto a node the controller holds no
	// node of ([NodeState].Unknown). [Removal].Links removes it.
	TargetUnknown
	// SubjectUnknown is a grant of the operation's shape for a subject the
	// controller holds no node of. Whether something needs it cannot be
	// looked at: the subject may have left the fabric, and it may be a node
	// or a controller another controller of the fabric commissioned.
	// [Removal].Grants removes it.
	SubjectUnknown
	// SubjectUnread is a grant of the operation's shape that no binding the
	// [State] carries needs, for a subject whose Binding lists it does not
	// carry, or not all of them.
	SubjectUnread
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
	case TargetUnknown:
		return "target unknown"
	case SubjectUnknown:
		return "subject unknown"
	case SubjectUnread:
		return "subject unread"
	}
	return "unknown"
}

// Finding is one result of [Evaluate].
type Finding struct {
	Kind FindingKind
	// Link is the binding's link; of a Skipped binding only its Source.
	Link Link
	// Binding is the binding as the list holds it.
	Binding bindingdef.TargetStruct
	// Grant is the grant of an Orphan, SubjectUnknown or SubjectUnread, which
	// have neither Link nor Binding.
	Grant Grant
}
