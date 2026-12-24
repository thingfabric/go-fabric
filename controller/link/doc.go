// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package link is the controller's link operation: a unicast Binding on a
// source endpoint together with the Operate grant on the target node that
// lets the bound client reach it, planned, checked and removed as one
// operation (go-fabric#834).
//
// The core is pure and touches no network. A [State] is what is known of the
// nodes: their Binding lists, their ACLs with the limits, and which nodes the
// controller does not hold. On it [PlanLinks] turns a [Request] into the new
// lists and their diffs, [PlanRemoval] does the same for a [Removal] — any
// number of links of one source endpoint, and grants nothing needs — and
// [Evaluate] reports each binding as covered, missing or not to be judged,
// and each grant no binding needs. [MatchClusters] tells which clusters a
// link between two endpoints can name and which of them to propose.
//
// The covering rule is the one a go-fabric device enforces
// (internal/aclrule): a grant covers a link when a CASE entry names the
// source node among its subjects, its targets cover the pair and its
// privilege brings Operate. A CASE Authenticated Tag subject or a device-type
// target never covers here, because the [State] carries neither the source's
// tags nor the endpoints' device types.
//
// [Operator] works on the nodes. [Operator.Read] reads a State from them,
// [Operator.Image] takes one from the controller's images of them
// without a word to the nodes; [Operator.Apply] writes the grants on every
// target and then the Binding on the source, a removal the reverse, and
// [Operator.Remove] reads, plans and writes a removal in one call. Every
// write is client.UpdateFabricScopedList's conditional read-modify-write, and
// the diff it writes is recomputed on the fresh read and written only when it
// equals the plan's ([ErrStalePlan] otherwise), so a grant the caller did
// not approve is never written; a list the plan rests on and does not write
// is looked at before the first write. A plan is therefore as safe from an
// image that is behind as from a read. A Binding write that fails restores
// the source's list when it changed and withdraws the grants the apply added;
// the [*ApplyError] names what stands.
//
// What a node lacks in a State is never taken for empty: a target the
// controller does not hold, a grant whose subject it does not hold and a list
// it could not read are findings of their own ([TargetUnknown],
// [SubjectUnknown], [Unread], [SubjectUnread]).
//
// The entry the operation writes and edits has one shape: Operate, CASE,
// the source node as the one subject, no AuxiliaryType, every target with
// an endpoint and without a device type — one entry per source node on
// each target node, a further one only past TargetsPerAccessControlEntry.
// Every other entry, the administrator's included, round-trips untouched.
// ACL entries carry no owner, so removing a link also removes a grant of
// exactly that shape for the same pair that someone else wrote.
//
// matter.js has no such operation; the package is ahead of matter.js and
// registered as such in notes/parity/by_design.md, with connectedhomeip's
// ContentAppPlatform::ManageClientAccess
// (src/app/app-platform/ContentAppPlatform.cpp:670-861 at 043d5633) the source
// followed for the order and the entry shape.
package link
