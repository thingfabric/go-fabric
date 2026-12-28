// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/logattrs"
)

// The debug lines of an invoke, sent and served: one for each command and one
// for each answer, both with the peer, the session and the exchange. A
// command's fields are in none of them, since they may be a secret.

// loggedExchange is x as a log line names it.
func loggedExchange(x *exchange.Exchange) logattrs.Exchange {
	s := x.Session()
	return logattrs.Exchange{FabricIndex: s.FabricIndex(), NodeID: s.PeerNodeID(), SessionID: s.ID(), ExchangeID: x.ID()}
}

// commandAttrs are the attributes of a command path; a path without an endpoint
// has none.
func commandAttrs(path im.CommandPath) []slog.Attr {
	var attrs []slog.Attr
	if p, ok := path.(im.ConcreteCommandPath); ok {
		attrs = append(attrs, slog.Int("endpoint", int(p.Endpoint)))
	}
	return append(attrs, slog.Uint64("cluster", uint64(path.ClusterID())), slog.Uint64("command", uint64(path.CommandID())))
}

// answerAttrs are the attributes of one answer: the path it names, which for
// an answer with data is the response command's, and its status.
func answerAttrs(e im.InvokeResponseEntry) []slog.Attr {
	status := contract.StatusSuccess
	if e.IsStatus {
		status = e.Status.Status
	}
	return append(commandAttrs(e.Path), slog.String("status", status.String()))
}

// logInvokes logs the commands of an InvokeRequest that is about to go out on
// x.
func (c *Interaction) logInvokes(ctx context.Context, x *exchange.Exchange, invokes []im.CommandInvocation) {
	if !c.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	for _, inv := range invokes {
		c.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.invoke", loggedExchange(x).Attrs(commandAttrs(inv.Path)...)...)
	}
}

// logInvokeResponses logs the answers one InvokeResponse on x brought.
func (c *Interaction) logInvokeResponses(ctx context.Context, x *exchange.Exchange, resp im.InvokeResponse) {
	if !c.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	for _, e := range resp.Responses {
		c.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.invoke_response", loggedExchange(x).Attrs(answerAttrs(e)...)...)
	}
}

// logInvokeRefused logs the StatusResponse the peer answered an InvokeRequest
// on x with, a status for the whole request; any other err is no answer and
// logs nothing.
func (c *Interaction) logInvokeRefused(ctx context.Context, x *exchange.Exchange, err error) {
	var refused *StatusError
	if !c.log.Enabled(ctx, slog.LevelDebug) || !errors.As(err, &refused) || !refused.Received {
		return
	}
	c.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.invoke_response", loggedExchange(x).Attrs(slog.String("status", refused.Status.String()))...)
}

// logInvokes logs the commands of the InvokeRequest ctx serves.
func (s *Server) logInvokes(ctx context.Context, req im.InvokeRequest) {
	r, ok := logattrs.RequestFrom(ctx)
	if !ok || !s.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	for _, inv := range req.Invokes {
		s.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.server.invoke", r.Attrs(commandAttrs(inv.Path)...)...)
	}
}

// logInvokeResponses logs the answers to the InvokeRequest ctx serves, also
// those a suppressed response keeps from the peer.
func (s *Server) logInvokeResponses(ctx context.Context, resp im.InvokeResponse) {
	r, ok := logattrs.RequestFrom(ctx)
	if !ok || !s.log.Enabled(ctx, slog.LevelDebug) {
		return
	}
	for _, e := range resp.Responses {
		s.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.server.invoke_response", r.Attrs(answerAttrs(e)...)...)
	}
}

// logInvokeRefused logs the one status the InvokeRequest ctx serves is answered
// with as a whole.
func (s *Server) logInvokeRefused(ctx context.Context, status contract.Status) {
	if r, ok := logattrs.RequestFrom(ctx); ok && s.log.Enabled(ctx, slog.LevelDebug) {
		s.log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.interaction.server.invoke_response", r.Attrs(slog.String("status", status.String()))...)
	}
}
