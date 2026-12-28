// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package logattrs states the peer, the session, the exchange and the request
// a log line is about, under the keys of docs/guides/observability.md: the
// client stack, the BDX responder and the cluster servers name one exchange
// with the same attributes, so a reader can correlate their lines.
package logattrs

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
)

// Exchange is one exchange with a peer: the peer's node on one of this node's
// fabrics, this node's id of the session, and the exchange id.
type Exchange struct {
	FabricIndex datatype.FabricIndex
	NodeID      datatype.NodeID
	SessionID   datatype.SessionID
	ExchangeID  datatype.ExchangeID
}

// Attrs are the exchange's attributes with more after them, in a slice of the
// caller's own.
func (e Exchange) Attrs(more ...slog.Attr) []slog.Attr {
	return append(append(make([]slog.Attr, 0, 5+len(more)),
		slog.Int("fabric_index", int(e.FabricIndex)), slog.Uint64("node_id", uint64(e.NodeID)),
		slog.Int("session_id", int(e.SessionID)), slog.Int("exchange_id", int(e.ExchangeID))), more...)
}

// Request is a request a peer sent: the exchange it came on and the counter of
// the message that brought it, which its answer's line states too.
type Request struct {
	Exchange
	// MessageID is the message counter, nil where the stack that received the
	// message does not hand it on.
	MessageID *datatype.MessageCounter
}

// Attrs are the request's attributes with more after them, in a slice of the
// caller's own.
func (r Request) Attrs(more ...slog.Attr) []slog.Attr {
	attrs := r.Exchange.Attrs()
	if r.MessageID != nil {
		attrs = append(attrs, slog.Uint64("message_id", uint64(*r.MessageID)))
	}
	return append(attrs, more...)
}

type requestKey struct{}

// ModuleRequestKey marks requestKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (requestKey) ModuleRequestKey() {}

// WithRequest returns ctx carrying the request it serves, for the lines of the
// cluster server that carries the command out.
func WithRequest(ctx context.Context, r Request) context.Context {
	return context.WithValue(ctx, requestKey{}, r)
}

// RequestFrom is the request [WithRequest] put into ctx, false without one.
func RequestFrom(ctx context.Context) (Request, bool) {
	r, ok := ctx.Value(requestKey{}).(Request)
	return r, ok
}
