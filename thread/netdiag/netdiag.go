// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Package netdiag collects the diagnostics of the Thread networks around: a
// [Service] finds each network's border routers in the registry of
// thread/brdiscovery, asks one of them for the network's nodes, keeps the
// result and tells it to its observers.
//
// How a border router is asked is a [Transport], which the host hands to
// [New]. thread/otbr has the one for the REST API of an OpenThread Border
// Router (otbr.DiagnosticsTransport). Without a transport there is no service,
// and no border router gets a request.
//
// The service has the behaviour of matterjs-server's
// ThreadDiagnosticsService; notes/parity/by_design.md
// (BD-matterjs-server-ThreadDiagnostics) has where it differs. Its times are
// that service's defaults and fixed on purpose: they pace the requests to
// border routers that belong to somebody, and no host has needed others.
package netdiag

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

// Kind names the way a [Source] reaches a network.
type Kind string

// KindOTBRREST is the REST API of an OpenThread Border Router.
const KindOTBRREST Kind = "otbr-rest"

// Transport is one way to ask border routers for diagnostics. It is safe for
// concurrent use.
type Transport interface {
	// Open finds out whether br can be asked this way; ok is false, without
	// an error, for a border router that does not offer it. The service calls
	// it once per border router, and again when the source failed, when the
	// addresses changed or when a forced [Service.Fetch] finds none; for four
	// border routers at once. ctx ends after a minute, and what Open found
	// out until then does not count as an answer.
	Open(ctx context.Context, br brdiscovery.Entry) (src Source, ok bool, err error)
}

// Source is a border router that answers for its network. It holds nothing open
// between two calls of Query: the service drops one without notice when its
// border router goes, when a query failed or when the service closes.
type Source interface {
	Kind() Kind
	// ExtPANID is the network the border router says it is in.
	ExtPANID() []byte
	// Query asks for every node of the network and calls node with each
	// record as it arrives, one call at a time. It returns when all arrived,
	// it failed or ctx ended; node is not called after that. An error that
	// matches [ErrUnreachable] or [ErrProtocol] says what was wrong with the
	// border router.
	Query(ctx context.Context, node func(thread.DiagnosticResponse)) error
}

// The failures of a [Source] a [Batch] tells apart; any other is
// [ReasonTimeout].
var (
	// ErrUnreachable is a border router that did not answer.
	ErrUnreachable = errors.New("netdiag: border router unreachable")
	// ErrProtocol is an answer that makes no sense.
	ErrProtocol = errors.New("netdiag: border router answered unexpectedly")
)

// Reason says why a [Batch] is not a network's complete diagnostics.
type Reason string

// The reasons. ReasonInProgress and ReasonNoResponsesYet are those of a
// collection that still runs; the others end one.
//
// Ported from matterjs-server's ThreadDiagnosticsPartialReason
// (packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:29-81 at
// 9df552b), as [Batch] is, with one reason for a missing source and none of the
// credentials'.
const (
	// ReasonBorderRouterUnreachable: no border router with a known address
	// is in the network.
	ReasonBorderRouterUnreachable Reason = "border_router_unreachable"
	// ReasonNoSource: no transport reaches any of the network's border
	// routers.
	ReasonNoSource Reason = "no_source"
	// ReasonUnreachable and ReasonProtocol: the source failed with
	// [ErrUnreachable] or [ErrProtocol].
	ReasonUnreachable Reason = "unreachable"
	ReasonProtocol    Reason = "protocol"
	// ReasonTimeout: the collection failed in another way or took too long.
	ReasonTimeout Reason = "timeout"
	// ReasonInProgress: these are the nodes so far.
	ReasonInProgress Reason = "in_progress"
	// ReasonNoResponsesYet: no node so far.
	ReasonNoResponsesYet Reason = "no_responses_yet"
)

// Terminal reports whether r ended the collection.
func (r Reason) Terminal() bool {
	return r != "" && r != ReasonInProgress && r != ReasonNoResponsesYet
}

// Batch is the diagnostics of one network as one point of a collection had
// them.
type Batch struct {
	// ExtPANID is the network, as in [brdiscovery.Entry]: 16 upper-case hex
	// digits.
	ExtPANID    string
	NetworkName string
	CollectedAt time.Time
	// Source is how the nodes were asked; "" when nobody was.
	Source Kind
	// Nodes are the records in the order they arrived. Batches share them:
	// they are not to be changed.
	Nodes []thread.DiagnosticResponse
	// Partial is why the batch is not complete; "" for a complete one. A
	// batch a failure ended has the nodes that arrived before it.
	Partial Reason
}
