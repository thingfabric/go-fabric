// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/node/client/ClientNodeInteraction.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/interactionseam"
)

// The errors of a request the controller refuses before it sends
// anything: the request is the caller's to fix, not a failure of the node
// (issue 544).
var (
	// ErrRequestTooLarge is a request that does not fit one message where
	// it must: a timed or response-suppressed write, or one value that
	// fits no message — the client machinery's
	// [interaction.ErrRequestTooLarge].
	ErrRequestTooLarge = interaction.ErrRequestTooLarge
	// ErrMalformedRequest is a request the controller does not formulate,
	// such as a timed one with a negative TimedTimeout — the client
	// machinery's [interaction.ErrMalformedRequest].
	ErrMalformedRequest = interaction.ErrMalformedRequest
)

// Read reads from the peer and applies the report to the image —
// ClientNodeInteraction.read (ClientNodeInteraction.ts:80-99 at 2fc8945be):
// unless IncludeKnownVersions (:92-94), and when the read has the fabric
// filter of the cached data (injectVersionFilters,
// ClientStructure.ts:302-304), the cached versions go along as filters,
// none for a cluster with a changes-omitted attribute
// (ClientStructure.ts:327, refreshChangesOmitted set at
// ClientNodeInteraction.ts:93) and none for a cluster the caller filters
// (ClientStructure.ts:326, [structure.withKnownVersions]). The caller
// gets the report as the peer sent it, its chunks merged.
//
// A host's read returns its events in the Report only: they reach neither
// OnEvent nor the persisted event cursor — matter.js
// ClientNodeInteraction.ts:97-98 passes the request's own emitEvents,
// which a plain read leaves unset (ClientStructure.ts:426).
func (n *Node) Read(ctx context.Context, req ReadRequest) (*Report, error) {
	return n.read(ctx, req, false)
}

// read is Read with mutate's emitEvents (ClientStructure.ts:426).
func (n *Node) read(ctx context.Context, req ReadRequest, emitEvents bool) (*Report, error) {
	r := req
	n.routeICD(&r.ClientRequest)
	sc := newScope(r.Attributes, r.NoFabricFilter)
	n.mu.RLock()
	if !r.IncludeKnownVersions {
		r.DataVersionFilters = n.s.withKnownVersions(sc, r.DataVersionFilters, true)
	}
	// The versions of the answer count for this epoch only
	// (ClientStructure.ts:349-355 at 2fc8945be).
	s, sentIn := n.s, n.s.epoch
	n.mu.RUnlock()
	ia, err := n.interaction()
	if err != nil {
		return nil, err
	}
	if err := n.holdICD(ctx); err != nil {
		return nil, err
	}
	// Only from here on can a subscription's report overtake the answer.
	in := n.beginRead(s, sentIn)
	defer n.endRead(in)
	rep, err := ia.Read(ctx, r)
	if err != nil {
		return nil, err
	}
	n.noteICDActive()
	n.applyIn(ctx, sc, rep, emitEvents, in) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	return rep, nil
}

// routeICD sends a one-shot interaction with an await-mode LIT ICD over the
// network "icdLit", which has no throttle: a peer that is awake for a moment
// must not wait behind bulk traffic. Other peers, and a request with a
// network of its own, are left as they are. It works on the caller's copy, so
// a reused request does not carry the network along after a SIT⇄LIT flip.
// Mirrors matter.js ClientNodeInteraction.#awaitModeIcdRouting
// (packages/node/src/node/client/ClientNodeInteraction.ts:321-324 at
// 2fc8945be). An invoke takes routeInvoke instead.
func (n *Node) routeICD(r *interaction.ClientRequest) {
	if n.icd == nil || r.Network != "" {
		return
	}
	if w := n.icd.Wakefulness(); w != nil && w.RequiresAwait() {
		r.Network = peer.NetworkICDLit
	}
}

// holdICD holds an interaction with a sleeping LIT ICD peer until it wakes
// — matter.js ClientNodeInteraction.ts:87, :194, :219 (#holdUntilAwake,
// :333-346); a non-LIT or awake peer, and a node without an ICD client,
// pass at once. An error means that the interaction must not go out: it is
// [ErrClosed] for a node that was removed, whatever its peer does.
func (n *Node) holdICD(ctx context.Context) error {
	if n.icd == nil {
		return nil
	}
	if err := n.icd.hold(ctx); err != nil {
		return err
	}
	// Its session may still be open while the node is being removed, and a
	// hold that passed just before says nothing of that.
	if n.icd.isDeleted() {
		return ErrClosed
	}
	return nil
}

// AwaitAwake waits until the node can hear an interaction: for a long-idle-time
// node that sleeps until its next Check-In, [WithICDAwaitTimeout]
// honoured; every other node, and one that is awake, passes at once. Read,
// Write and Invoke wait the same way on their own. It is for a caller whose
// request is made of something that ages while it waits, such as the time.
// A node that does not wake in time is an [*ICDPeerAsleepError], one whose
// registration ends while it sleeps, or that is removed, an
// [*ICDPeerNotAwaitedError]. nil says that a request can go out now: the node
// woke, or it left the LIT mode, in which alone it has to be waited for.
func (n *Node) AwaitAwake(ctx context.Context) error { return n.holdICD(ctx) }

// noteICDActive records the peer's answer (NodeSession.ts:374-379).
func (n *Node) noteICDActive() {
	if n.icd != nil {
		n.icd.noteActive()
	}
}

// Subscribe subscribes through the node — ClientNodeInteraction.subscribe
// (ClientNodeInteraction.ts:119-182 at 2fc8945be): the cached versions go
// along as filters (:123-124, :136, no changes-omitted refresh), as for a
// read none for a cluster the caller filters and none with the other
// fabric filter than the cache's ([structure.withKnownVersions]); the
// interval bounds are the node's for the request's (:137-141); each
// report is applied to the image before req.Updated sees it (:147-159),
// its store writes and hooks on the node's job queue, off the report's
// exchange (ClientStructure.ts:431-453); a sustained subscription's
// re-subscriptions send the versions then current
// (ClientNodeInteraction.ts:161-168) and the event minimum past the highest
// event it delivered itself, the request's own event filters until then
// (SustainedSubscription.ts:379-384).
//
// A sustained subscription's re-subscription starts from the caller's own
// filters, runs the caller's RefreshRequest on them, then injects the
// versions, and its reports are applied by the scope of the request that
// produced them. Mirrors matter.js
// packages/node/src/node/client/ClientNodeInteraction.ts:119-182 at
// 2fc8945be (callerRefresh :125, sent :129-132, refreshRequest :162-168).
// With IncludeKnownVersions no version goes along, in the first request
// nor in a re-subscription's (withKnownVersions, :123-124).
//
// A host's subscription returns its events in its reports only (see Read);
// only the default subscription emits them.
func (n *Node) Subscribe(ctx context.Context, sr SubscribeRequest) (*Subscription, error) {
	return n.subscribe(ctx, sr, nil)
}

// subscribe is Subscribe with mutate's emitEvents, evaluated per report
// (NetworkClient.ts:172, emitEvents: isCurrent); nil emits nothing.
func (n *Node) subscribe(ctx context.Context, sr SubscribeRequest, emitEvents func() bool) (*Subscription, error) {
	req := sr
	withKnownVersions := func(sc scope, filters []DataVersionFilter) []DataVersionFilter {
		if sr.IncludeKnownVersions {
			return filters
		}
		return n.s.withKnownVersions(sc, filters, false)
	}
	callerFilters := slices.Clone(req.DataVersionFilters)
	// sentMu guards sent and sentIn, the scope and the cache epoch the next
	// report is applied by, which a re-subscription's RefreshRequest
	// replaces (ClientNodeInteraction.ts:128-132, :162-168 at 2fc8945be).
	var sentMu sync.Mutex
	sent := newScope(req.Attributes, req.NoFabricFilter)
	r := req
	n.mu.RLock()
	r.DataVersionFilters = withKnownVersions(sent, callerFilters)
	sentIn := n.s.epoch
	n.mu.RUnlock()
	floor, ceiling := n.IntervalBounds(req.MinIntervalFloor, req.MaxIntervalCeiling)
	r.MinIntervalFloor, r.MaxIntervalCeiling = Interval(floor), Interval(ceiling)
	r.Updated = func(ctx context.Context, rep *Report) error { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		sentMu.Lock()
		sc, in := sent, sentIn
		sentMu.Unlock()
		// The image changes now and the caller's Updated sees it; the
		// store writes and the hooks run on the node's job queue, so the
		// report's final StatusResponse waits for neither
		// (ClientStructure.ts:417-439; the caller's updated iterates the mutate
		// inline, ClientNodeInteraction.ts:147-158).
		n.applyDeferred(ctx, sc, rep, emitEvents != nil && emitEvents(), in)
		if req.Updated != nil {
			return req.Updated(ctx, rep)
		}
		return nil
	}
	refresh := func(x SubscribeRequest) SubscribeRequest {
		x.DataVersionFilters = slices.Clone(callerFilters)
		if req.Sustain.RefreshRequest != nil {
			x = req.Sustain.RefreshRequest(x)
		}
		sc := newScope(x.Attributes, x.NoFabricFilter)
		// The event filters stay the request's: the sustained
		// subscription raises them past the highest event it delivered
		// itself (requestNewEvents). Mirrors matter.js
		// ClientNodeInteraction.ts:162-168 (refresh touches the version
		// filters only) and SustainedSubscription.ts:379-384; the
		// node-wide cursor here replaced a host's own filters.
		n.mu.RLock()
		in := n.s.epoch
		x.DataVersionFilters = withKnownVersions(sc, x.DataVersionFilters)
		n.mu.RUnlock()
		sentMu.Lock()
		sent, sentIn = sc, in
		sentMu.Unlock()
		return x
	}
	if req.Sustain != nil {
		sustain := *req.Sustain
		sustain.RefreshRequest = refresh
		r.Sustain = &sustain
	}
	ia, err := n.interaction()
	if err != nil {
		return nil, err
	}
	n.mu.RLock()
	out := n.requests
	n.mu.RUnlock()
	return out.subscribe(ctx, ia, r)
}

// requests sends a node's subscriptions, and the RemoveFabric that ends its
// membership, to its peer. A RemoveFabric that never went out fails with a
// [*notSentError].
type requests interface {
	subscribe(ctx context.Context, ia *interaction.Interaction, r SubscribeRequest) (*Subscription, error)
	removeFabric(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) (Result, error)
}

// peerRequests sends over the node's interaction.
type peerRequests struct{}

func (peerRequests) subscribe(ctx context.Context, ia *interaction.Interaction, r SubscribeRequest) (*Subscription, error) {
	return ia.Subscribe(ctx, r)
}

func (peerRequests) removeFabric(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) (Result, error) {
	var sent atomic.Bool
	res, err := n.Invoke(interactionseam.WithInvokeSent(ctx, func() { sent.Store(true) }), 0,
		operationalcredentials.RemoveFabricRequest{FabricIndex: fabricIndex}, InvokeOptions{NoBatch: true}) // a batch does not tell when it went out
	if err != nil && !sent.Load() {
		err = &notSentError{err}
	}
	return res, err
}

// notSentError is the error of a request the peer was never sent.
type notSentError struct{ error }

func (e *notSentError) Unwrap() error { return e.error }

// Read, Subscribe, Write and Invoke fail with [ErrNotCommissioned] on a
// node a [Registry] holds before it is commissioned: it has no peer yet.
// Read, Write and Invoke fail with a [*PeerUnreachableError] when no
// session with the peer came up within the connection timeout, with
// an [*ICDPeerAsleepError] when a LIT ICD peer did not wake, and with an
// [*ICDPeerNotAwaitedError] when its registration ended while they waited: in
// these cases, as with ErrNotCommissioned, the request was never sent.
// Subscribe does not wait for a peer that sleeps; a sustained subscription
// goes on with its attempts after the registration's end, since it is what
// brings a registration back. A node that was removed refuses Read, Write and
// Invoke with [ErrClosed], from the moment its removal begins.

// Write writes to the peer — ClientNodeInteraction.write
// (ClientNodeInteraction.ts:188-199 at 2fc8945be). The image changes when the peer
// reports the new value, not through the write (matter.js's RemoteWriter
// settles the values the peer accepts in the cache, and a declined
// attribute rolls the transaction back, RemoteWriteParticipant.ts:59-110;
// BD-Matter-ClientNode-WriteNotThroughCache).
func (n *Node) Write(ctx context.Context, writes []WriteRequest, opts WriteOptions) (WriteStatuses, error) {
	ia, err := n.interaction()
	if err != nil {
		return nil, err
	}
	if err := n.holdICD(ctx); err != nil {
		return nil, err
	}
	n.routeICD(&opts.ClientRequest)
	st, err := ia.Write(ctx, writes, opts)
	if err == nil {
		n.noteICDActive()
	}
	return st, err
}

// routeInvoke sends a command that names no network through the
// unthrottled "unlimited" profile: the caller manages command traffic
// itself, and the LIT wake is the hold before it (holdICD), not the
// icdLit routing a read or write takes. Mirrors matter.js
// ClientNodeInteraction.invoke
// (packages/node/src/node/client/ClientNodeInteraction.ts:213-216 at
// 2fc8945be: `if (request.network === undefined) request = { ...request,
// network: "unlimited" }`), where #awaitModeIcdRouting is applied to read
// (:81-84) and write (:189-192) only. A caller that named a network keeps
// it. Applied to the caller's copy.
func routeInvoke(r *interaction.ClientRequest) {
	if r.Network == "" {
		r.Network = peer.NetworkUnlimited
	}
}

// Invoke invokes the command req names on endpoint ep of the peer —
// ClientNodeInteraction.invoke (ClientNodeInteraction.ts:212-225 at
// 2fc8945be). req is a generated <Command>Request or a
// [spec.CustomRequest]; the path is derived from ep and req
// ([interaction.Interaction.Invoke]).
func (n *Node) Invoke(ctx context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, opts InvokeOptions) (Result, error) {
	if req == nil {
		return Result{}, interaction.ErrNoCommands // before the ICD hold
	}
	ia, err := n.interaction()
	if err != nil {
		return Result{}, err
	}
	if err := n.holdICD(ctx); err != nil {
		return Result{}, err
	}
	routeInvoke(&opts.ClientRequest)
	res, err := ia.Invoke(ctx, ep, req, opts)
	if err == nil {
		n.noteICDActive()
	}
	return res, err
}

// InvokeBatch invokes several commands on the peer and returns one
// [Result] per command, in their order, a command's own status in its
// Result (NoCommandResponse for one the peer did not answer). The commands
// go in batches of the peer's [Node.MaxPathsPerInvoke], each batch on an
// exchange of its own, in parallel — matter.js ClientInteraction.invoke
// with #invokeWithSplitting (packages/protocol/src/action/client/ClientInteraction.ts:676-747
// at 2fc8945be) behind ClientNodeInteraction.invoke
// (packages/node/src/node/client/ClientNodeInteraction.ts). A batch's
// exchange failure is the error and the Err of each of its commands'
// Results; the Results of the other batches stand.
func (n *Node) InvokeBatch(ctx context.Context, cmds []CommandRequest, opts InvokeOptions) ([]Result, error) {
	for i, c := range cmds {
		if c.Request == nil {
			return nil, fmt.Errorf("%w: command %d has no request", interaction.ErrNoCommands, i) // before the ICD hold
		}
	}
	if len(cmds) == 0 {
		return nil, interaction.ErrNoCommands
	}
	ia, err := n.interaction()
	if err != nil {
		return nil, err
	}
	if err := n.holdICD(ctx); err != nil {
		return nil, err
	}
	routeInvoke(&opts.ClientRequest)
	res, err := ia.InvokeBatch(ctx, cmds, n.MaxPathsPerInvoke(), opts)
	if err == nil {
		n.noteICDActive()
	}
	return res, err
}

// MaxPathsPerInvoke is the number of commands the peer takes in one
// InvokeRequest: the MaxPathsPerInvoke of its session parameters, 1 when
// it reported none or the node has no peer — matter.js
// PeerExchangeProvider.maxPathsPerInvoke
// (packages/protocol/src/peer/PeerExchangeProvider.ts:31-33 at 2fc8945be)
// and ClientInteraction's fallback of 1 (ClientInteraction.ts:731 at
// 2fc8945be).
func (n *Node) MaxPathsPerInvoke() int {
	p := n.peer()
	if p == nil {
		return 1
	}
	return max(int(p.SessionParameters().MaxPathsPerInvoke), 1)
}
