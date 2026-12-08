// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract

import (
	"context"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// AuthMode is how the subject of an Interaction Model request was
// authenticated. The zero value [AuthModeNone] is no authentication: a
// [Subject] with it is no subject, and every gate refuses it.
type AuthMode uint8

const (
	// AuthModeNone is the zero value: no subject. Every gate refuses it.
	AuthModeNone AuthMode = iota
	// AuthModeInternal is the node itself — a local actor, not a peer: a
	// host's own read of its servers, a server's read of a sibling. It sees
	// every fabric's entries whole and is never asked of access control;
	// the Interaction Model gates, which serve peers, refuse it. It is
	// matter.js's LocalActorSession, which carries no subject and bypasses
	// access control (packages/protocol/src/action/server/AccessControl.ts:206-209
	// at db91886c), and connectedhomeip's kInternalDeviceAccess
	// (src/access/AuthMode.h:28-35 at 6170af84).
	AuthModeInternal
	// AuthModePASE is a commissioning session. It carries the implicit
	// Administer privilege by its auth mode alone, whatever its fabric: an
	// AddNOC adopts the session onto the new fabric and the grant stays —
	// connectedhomeip src/access/AccessControl.cpp:434-440 at 6170af84
	// (authMode kPase grants Administer).
	AuthModePASE
	// AuthModeCASE is an operational session: the peer's operational node
	// id and CASE Authenticated Tags come from its NOC.
	AuthModeCASE
	// AuthModeGroup is a group message: only Group access control entries
	// apply, and their subject is the group id ([Subject.Group]).
	AuthModeGroup
)

// String returns the auth mode's name.
func (m AuthMode) String() string {
	switch m {
	case AuthModeNone:
		return "none"
	case AuthModeInternal:
		return "internal"
	case AuthModePASE:
		return "PASE"
	case AuthModeCASE:
		return "CASE"
	case AuthModeGroup:
		return "group"
	default:
		return "unknown"
	}
}

// GroupSubject is the subject of a group message: the destination group,
// whether the key that authenticated the message is the one GroupKeyMap
// maps the group to, and the local endpoints that are members of the
// group.
type GroupSubject struct {
	GroupID         datatype.GroupID
	HasValidMapping bool
	Endpoints       []datatype.EndpointNumber
}

// Subject is who an Interaction Model request acts for and the facts of
// the session and the interaction it arrived in: one value, handed to the
// access-control gates as a parameter (the im package's handlers and its
// Dispatcher and ACLChecker) and to a cluster server in the request's
// context ([WithSubject], [SubjectOf]).
//
// Its members are matter.js's RemoteActorSession
// (packages/protocol/src/action/server/AccessControl.ts:162-201 at
// db91886c: the fabric :173, the subject :179, fabricFiltered :184, timed
// :189, largeMessage :200) and connectedhomeip's SubjectDescriptor
// (src/access/SubjectDescriptor.h:30-49 at 6170af84: fabricIndex :33,
// authMode :36, subject :41, cats :44); a group's subject is matter.js's
// Subject.Group (Subject.ts:40-45).
//
// The zero value is no subject ([AuthModeNone]) and fails closed at every
// gate: a request whose subject was never stated is refused, not served as
// if nobody asked.
type Subject struct {
	// AuthMode is how the subject was authenticated.
	AuthMode AuthMode
	// Fabric is the accessing fabric: the fabric of the session the request
	// arrived on. 0 is a session without a fabric — a PASE session before
	// AddNOC.
	Fabric datatype.FabricIndex
	// NodeID is the peer's operational node id on a CASE session, 0
	// otherwise.
	NodeID datatype.NodeID
	// CATs are the CASE Authenticated Tags of the peer's NOC on a CASE
	// session, nil otherwise.
	CATs []uint32
	// Group is the group a group message was sent to; set with
	// [AuthModeGroup] only.
	Group GroupSubject
	// LocalNodeID is this node's operational node id on Fabric — 0 for a
	// session without a fabric. A request path that names another node is
	// not this node's to answer.
	LocalNodeID datatype.NodeID
	// FabricFiltered is the request's FabricFiltered flag: a fabric-scoped
	// list is read down to Fabric's entries.
	FabricFiltered bool
	// Timed reports that the request runs inside a valid timed interaction:
	// a TimedRequest preceded it on the exchange and its window has not
	// expired.
	Timed bool
	// LargeMessage reports that the session carries Large Messages — true
	// on a TCP session, false on UDP and BLE.
	LargeMessage bool
	// MaxPayload is the largest payload one message of the request's
	// exchange carries; 0 when the transport did not say.
	MaxPayload int
}

// InternalSubject returns the subject of the node itself ([AuthModeInternal]):
// a local read or write that no peer asked for, which sees every fabric's
// entries whole.
func InternalSubject() Subject {
	return Subject{AuthMode: AuthModeInternal}
}

// IsInternal reports whether s is the node itself ([AuthModeInternal]).
func (s Subject) IsInternal() bool { return s.AuthMode == AuthModeInternal }

// IsPASE reports whether s arrived over a commissioning session
// ([AuthModePASE]) — the one source of the implicit Administer grant.
func (s Subject) IsPASE() bool { return s.AuthMode == AuthModePASE }

// IsGroup reports whether s is a group message ([AuthModeGroup]).
func (s Subject) IsGroup() bool { return s.AuthMode == AuthModeGroup }

// IsPeer reports whether s is a peer the access-control gates judge: a
// PASE, CASE or group subject. The zero value and the node itself are not.
func (s Subject) IsPeer() bool {
	switch s.AuthMode {
	case AuthModePASE, AuthModeCASE, AuthModeGroup:
		return true
	default:
		return false
	}
}

// AccessingFabric reports the fabric s accesses the node from — chip's
// accessing fabric index (src/app/CommandHandler.h:182 at 6170af84,
// GetAccessingFabricIndex) — and whether s is a peer ([Subject.IsPeer]) that has one
// to report. A CASE or group subject reports its fabric; a PASE subject
// reports 0 until AddNOC adopts its session onto the new fabric, then
// that fabric, with ok true either way: whether the subject is PASE is
// [Subject.IsPASE]'s answer, never fabric 0's. The node itself, the zero
// value and any other subject that is not a peer report (0, false),
// whatever their Fabric field holds, so a server that keys a command on
// the accessing fabric reads the same fabric for them as for a subject
// without one. Where [Subject.FabricView] reads a fabric-scoped list,
// AccessingFabric is what a command, a write or a fail-safe check keys on.
func (s Subject) AccessingFabric() (fabric datatype.FabricIndex, ok bool) {
	if !s.IsPeer() {
		return 0, false
	}
	return s.Fabric, true
}

// FabricView reports how a server reads a fabric-scoped list for s, the
// one reading every server applies: request is false for the node itself
// ([AuthModeInternal]), which reads every fabric's entries whole; a peer
// reads as a request, filtered to fabric when its FabricFiltered flag is
// set. Any other subject — the zero value, a subject nobody stated — reads
// as a request filtered to fabric 0, which owns no entry: it sees an empty
// list, whatever its FabricFiltered field says.
func (s Subject) FabricView() (fabric datatype.FabricIndex, filtered, request bool) {
	switch {
	case s.IsInternal():
		return 0, false, false
	case s.IsPeer():
		return s.Fabric, s.FabricFiltered, true
	default:
		return 0, true, true
	}
}

// subjectKey is the context key of [WithSubject].
type subjectKey struct{}

// WithSubject returns ctx carrying s for the cluster server that serves the
// request. The endpoint dispatcher stamps it before it calls a server; a
// host stamps it only to call its own server as a request would — or, with
// [InternalSubject], as the node itself. The CATs and the group's
// endpoints are copied.
func WithSubject(ctx context.Context, s Subject) context.Context {
	s.CATs = slices.Clone(s.CATs)
	s.Group.Endpoints = slices.Clone(s.Group.Endpoints)
	return context.WithValue(ctx, subjectKey{}, s)
}

// SubjectOf returns the subject ctx carries ([WithSubject]). Without one it
// returns the zero value — no subject — which fails closed: it has no
// fabric, no node, no privilege, and it is not the node itself, so a server
// reads a fabric-scoped list for it as a request filtered to no fabric
// ([Subject.FabricView]) and shows no entry, and the access-checked writes
// refuse it. A caller that means the node itself says so with
// [InternalSubject].
func SubjectOf(ctx context.Context) Subject {
	s, _ := ctx.Value(subjectKey{}).(Subject)
	return s
}
