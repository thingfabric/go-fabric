// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"

	"thingfabric.dev/go-fabric/bdx"
)

// BDXExchangeOpener opens a new exchange on the session a command arrived
// on, for a BDX transfer this node starts there. ctx is the command's, or one
// derived from it that outlives the command.
type BDXExchangeOpener func(ctx context.Context) (bdx.Exchange, error)

// invokeBDXCtxKey is the context key of [WithInvokeBDX].
type invokeBDXCtxKey struct{}

// ModuleRequestKey marks invokeBDXCtxKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (invokeBDXCtxKey) ModuleRequestKey() {}

// WithInvokeBDX returns a derived context whose command opens the exchange
// of a BDX transfer with open. The stack that received the command stamps
// it, so the exchange runs on that very session, whichever stack of the node
// keeps it.
func WithInvokeBDX(ctx context.Context, open BDXExchangeOpener) context.Context {
	if open == nil {
		return ctx
	}
	return context.WithValue(ctx, invokeBDXCtxKey{}, open)
}

// InvokeBDXFromContext returns the opener [WithInvokeBDX] stamped, nil when
// none: the command came on no secure session with a peer.
func InvokeBDXFromContext(ctx context.Context) BDXExchangeOpener {
	open, _ := ctx.Value(invokeBDXCtxKey{}).(BDXExchangeOpener)
	return open
}
