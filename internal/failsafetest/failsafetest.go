// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package failsafetest is test support for the fail-safe role of the root's
// GeneralCommissioning server ([core.FailSafeContext]): a role whose hooks
// a test sets, and the servers built with it. The node facade plays the
// role in production (node/root.go); a test outside cluster/core that
// builds a GeneralCommissioning or OperationalCredentials server of its own
// plays it with this one.
package failsafetest

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// Role is a [core.FailSafeContext] whose hooks are nil until a test sets
// them: a nil starting hook removes nothing, a nil commit commits the
// terms only, a nil expiry rolls nothing back.
type Role struct {
	mu       sync.Mutex
	starting func(ctx context.Context) []datatype.FabricIndex
	commit   func(ctx context.Context, complete func(commit func(ctx context.Context) error))
	expiry   func(ctx context.Context, e core.FailSafeExpiry)
	ctl      *core.FailSafeControl
}

var _ core.FailSafeContext = (*Role)(nil)

// BindFailSafe implements [core.FailSafeContext].
func (r *Role) BindFailSafe(c *core.FailSafeControl) {
	r.mu.Lock()
	r.ctl = c
	r.mu.Unlock()
}

// Control is the control of the fail-safe of the server built with r.
func (r *Role) Control() *core.FailSafeControl {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ctl
}

// OnStarting sets the hook [Role.FailSafeStarting] runs.
func (r *Role) OnStarting(fn func(ctx context.Context) []datatype.FabricIndex) {
	r.mu.Lock()
	r.starting = fn
	r.mu.Unlock()
}

// OnCommit sets the commit [Role.FailSafeCommit] runs.
func (r *Role) OnCommit(fn func(ctx context.Context, complete func(commit func(ctx context.Context) error))) {
	r.mu.Lock()
	r.commit = fn
	r.mu.Unlock()
}

// OnExpiry sets the hook [Role.FailSafeExpired] runs.
func (r *Role) OnExpiry(fn func(ctx context.Context, e core.FailSafeExpiry)) {
	r.mu.Lock()
	r.expiry = fn
	r.mu.Unlock()
}

// FailSafeStarting implements [core.FailSafeContext].
func (r *Role) FailSafeStarting(ctx context.Context) []datatype.FabricIndex {
	r.mu.Lock()
	fn := r.starting
	r.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// FailSafeCommit implements [core.FailSafeContext].
func (r *Role) FailSafeCommit(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	r.mu.Lock()
	fn := r.commit
	r.mu.Unlock()
	if fn == nil {
		complete(nil)
		return
	}
	fn(ctx, complete)
}

// FailSafeExpired implements [core.FailSafeContext].
func (r *Role) FailSafeExpired(ctx context.Context, e core.FailSafeExpiry) {
	r.mu.Lock()
	fn := r.expiry
	r.mu.Unlock()
	if fn != nil {
		fn(ctx, e)
	}
}

// GeneralCommissioning builds a server with cfg and a new [Role], which it
// returns with the server; cfg.FailSafeContext is replaced.
func GeneralCommissioning(t testing.TB, cfg core.GeneralCommissioningConfig) (*core.GeneralCommissioning, *Role) {
	t.Helper()
	r := &Role{}
	cfg.FailSafeContext = r
	gc, err := core.NewGeneralCommissioning(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return gc, r
}

// Control is the control of a disarmed fail-safe of a server no one
// reaches: an OperationalCredentials server built with it answers every
// NOC command FailsafeRequired until the test arms it
// ([core.FailSafeControl.ArmFailSafeFor]).
func Control(t testing.TB) *core.FailSafeControl {
	t.Helper()
	_, r := GeneralCommissioning(t, core.GeneralCommissioningConfig{})
	return r.Control()
}
