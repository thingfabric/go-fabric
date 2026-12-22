// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// AuthorityFunc answers whether the subject of a request holds privilege
// at (endpoint, clusterID): [contract.StatusSuccess] when it does, the denial status
// otherwise.
type AuthorityFunc func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status

type authorityCtxKey struct{}

// ModuleRequestKey marks authorityCtxKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (authorityCtxKey) ModuleRequestKey() {}

// WithAuthority stamps the access check of the request ctx belongs to.
// [HandleInvokeRequest] stamps it before a command runs; a test of a
// cluster server stamps its own.
func WithAuthority(ctx context.Context, fn AuthorityFunc) context.Context {
	return context.WithValue(ctx, authorityCtxKey{}, fn)
}

// AuthorityAt reports whether the subject of the request ctx belongs to
// holds privilege at (endpoint, clusterID). A cluster server calls it when a
// command needs more than the command's own privilege for part of its
// request — Groupcast's JoinGroup with a key, say, which requires
// Administer although the command needs Manage. Without a stamped check it
// denies: a privilege nobody could verify is not held.
//
// Mirrors matter.js `session.authorityAt(AccessLevel, location)`
// (packages/protocol/src/action/server/AccessControl.ts), which
// GroupcastServer #requireAdmin evaluates.
func AuthorityAt(ctx context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	fn, ok := ctx.Value(authorityCtxKey{}).(AuthorityFunc)
	if !ok || fn == nil {
		return contract.StatusUnsupportedAccess
	}
	return fn(endpoint, clusterID, privilege)
}

// LookupAuthority returns the access check [WithAuthority] stamped on ctx;
// ok is false when none is — a request whose access is not checked (a PASE
// session's, a local caller's), which [AuthorityAt] cannot tell from a
// denial. [NewReadReports] stamps
// the subject's read check, so a dispatcher authorises a location before
// it reads the server there (R2-P6-bound-0405), as matter.js authorises a
// location before it reads the value (AttributeReadResponse.ts:250, :272
// at effbe2151).
func LookupAuthority(ctx context.Context) (AuthorityFunc, bool) {
	fn, ok := ctx.Value(authorityCtxKey{}).(AuthorityFunc)
	return fn, ok && fn != nil
}

type commandPathCtxKey struct{}

// ModuleRequestKey marks commandPathCtxKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (commandPathCtxKey) ModuleRequestKey() {}

// WithCommandPath stamps the concrete path of the command ctx belongs to:
// the endpoint dispatcher stamps it before a cluster server's MatterInvoke
// runs, so a server that checks a privilege for part of its request
// ([AuthorityAt]) names the location the command runs at.
//
// Mirrors the location matter.js builds from the invoking endpoint for
// `context.authorityAt(writeLevel, location)` (packages/node/src/behaviors/
// thermostat/AtomicWriteHandler.ts:195-201 at effbe2151).
func WithCommandPath(ctx context.Context, path ConcreteCommandPath) context.Context {
	return context.WithValue(ctx, commandPathCtxKey{}, path)
}

// CommandPathFromContext returns the path [WithCommandPath] stamped; ok is
// false outside a dispatched command.
func CommandPathFromContext(ctx context.Context) (path ConcreteCommandPath, ok bool) {
	path, ok = ctx.Value(commandPathCtxKey{}).(ConcreteCommandPath)
	return path, ok
}
