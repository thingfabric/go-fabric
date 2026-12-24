// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"errors"
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
)

// The refusals and failures of the operation, for errors.Is. A plan-time
// refusal comes wrapped in a [*Refusal], an apply-time failure in an
// [*ApplyError]; the device's status stays reachable with errors.As
// (*client.StatusError).
var (
	// ErrStalePlan is a write whose diff, recomputed on the fresh read,
	// is not the plan's: the lists changed since the plan was made, or since
	// the image it was made from. Read and plan again.
	ErrStalePlan = errors.New("link: the lists changed since the plan")
	// ErrACLEntriesExhausted is a plan that needs more entries on a
	// target node than its AccessControlEntriesPerFabric allows.
	ErrACLEntriesExhausted = errors.New("link: the target's access-control entries are exhausted")
	// ErrLimitsUnknown is a plan that must write a target's ACL whose
	// AccessControl limits the node did not report.
	ErrLimitsUnknown = errors.New("link: the target did not report its access-control limits")
	// ErrBindingTableFull is a Binding write the source refused with
	// RESOURCE_EXHAUSTED. Binding has no limit attribute, so this is known
	// only from the write.
	ErrBindingTableFull = errors.New("link: the source's binding table is full")
	// ErrACLFull is an ACL write a target refused with RESOURCE_EXHAUSTED
	// despite the plan's check of its limits.
	ErrACLFull = errors.New("link: the target refused the ACL as too large")
	// ErrNoClusters is a [Target] with neither Clusters nor AllClusters:
	// the zero value never yields the widest grant.
	ErrNoClusters = errors.New("link: a target names no cluster")
	// ErrConflictingClusters is a [Target] with both Clusters and
	// AllClusters.
	ErrConflictingClusters = errors.New("link: a target names clusters and all clusters")
	// ErrUnknownNode is a node the controller holds no node of, where the
	// plan or the write needs one.
	ErrUnknownNode = errors.New("link: unknown node")
	// ErrNotRead is a node of which the [State] does not carry what the plan
	// rests on: the target's ACL, or every Binding list of the source.
	ErrNotRead = errors.New("link: the state does not carry the node's lists")
	// ErrSeveralSources is a [Removal] whose links have more than one source
	// endpoint: a plan writes one Binding list.
	ErrSeveralSources = errors.New("link: the links have several source endpoints")
	// ErrGrantNeeded is a [Removal] of a grant a binding still rests on:
	// remove its link instead.
	ErrGrantNeeded = errors.New("link: a binding needs the grant")
	// ErrNotConfirmed marks the Err of a [GrantOutcome]: the write that takes
	// the grant away went out without an answer, and the node could not be
	// looked at afterwards. The grant may be gone.
	ErrNotConfirmed = errors.New("link: not confirmed")
)

// Refusal is a plan the planner refused: Err is the sentinel, Node the
// node it concerns; for [ErrACLEntriesExhausted] Needed and Limit are the
// entries the plan needs and the node's AccessControlEntriesPerFabric.
type Refusal struct {
	Node          datatype.NodeID
	Needed, Limit int
	Err           error
}

func (r *Refusal) Error() string {
	if r.Limit != 0 {
		return fmt.Sprintf("%v: node 0x%016X needs %d, allows %d", r.Err, uint64(r.Node), r.Needed, r.Limit)
	}
	return fmt.Sprintf("%v: node 0x%016X", r.Err, uint64(r.Node))
}

func (r *Refusal) Unwrap() error { return r.Err }

// Stage is the part of an apply a write belongs to.
type Stage uint8

// The stages of an apply.
const (
	// StageACL is the write of a target node's ACL.
	StageACL Stage = iota + 1
	// StageBinding is the write of the source's Binding list.
	StageBinding
	// StageCheck is the fresh look, before the first write, at the lists the
	// plan rests on: nothing was written.
	StageCheck
)

func (s Stage) String() string {
	switch s {
	case StageACL:
		return "ACL"
	case StageBinding:
		return "Binding"
	case StageCheck:
		return "check"
	}
	return "unknown"
}

// BindingOutcome is what stands of the source's Binding list after a
// failed apply.
type BindingOutcome uint8

// The outcomes of the source's Binding list.
const (
	// BindingUnchanged: the apply changed nothing on the list — it was not
	// written, or a re-read found every earlier entry and none of the plan's.
	BindingUnchanged BindingOutcome = iota + 1
	// BindingWritten: the list was written as planned (a removal whose
	// ACL write failed afterwards).
	BindingWritten
	// BindingRestored: the failed write had changed the list, and the
	// list as it was before was written back, with the entries another client
	// added since.
	BindingRestored
	// BindingPartial: the failed write changed the list and writing the
	// earlier list back failed too; it is neither.
	BindingPartial
	// BindingUnknown: the list could not be read after the failed write.
	BindingUnknown
)

func (o BindingOutcome) String() string {
	switch o {
	case BindingUnchanged:
		return "unchanged"
	case BindingWritten:
		return "written"
	case BindingRestored:
		return "restored"
	case BindingPartial:
		return "partial"
	case BindingUnknown:
		return "unknown"
	}
	return "unset"
}

// GrantOutcome is one grant of the plan after a failed apply: for a
// creation a grant the apply wrote, Stands false once it was withdrawn —
// a write refused before it went out wrote nothing and is not listed; for
// a removal a grant it was to remove, Stands false when its write failed and
// the node, looked at again, does not have the grant any more. Err is why it
// stands: the failure of its removal or withdrawal, [ErrNotConfirmed] when
// nothing tells whether it does, or [ErrGrantNeeded] for a grant left to a
// binding someone else wrote meanwhile.
type GrantOutcome struct {
	Grant  Grant
	Stands bool
	Err    error
}

// ApplyError is a failed [Operator.Apply] or [Operator.Remove]: the stage
// and node that failed, its error, and what stands — the source's Binding
// list and the plan's grants.
type ApplyError struct {
	Stage   Stage
	Node    datatype.NodeID
	Err     error
	Binding BindingOutcome
	Grants  []GrantOutcome
}

func (e *ApplyError) Error() string {
	var b strings.Builder
	what := "write on"
	if e.Stage == StageCheck {
		what = "of"
	}
	fmt.Fprintf(&b, "link: %s %s node 0x%016X: %v; binding %s", e.Stage, what, uint64(e.Node), e.Err, e.Binding)
	standing := 0
	for _, g := range e.Grants {
		if g.Stands {
			standing++
		}
	}
	if standing > 0 {
		fmt.Fprintf(&b, "; %d grant(s) stand", standing)
	}
	return b.String()
}

func (e *ApplyError) Unwrap() error { return e.Err }
