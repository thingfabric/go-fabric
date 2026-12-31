// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package failsafetest is test support for the fail-safe role of the root's
// GeneralCommissioning server ([core.FailSafeContext]): a role whose hooks
// a test sets, and the servers built with it. The node facade plays the
// role in production (node/root.go); a test outside cluster/core that
// builds a GeneralCommissioning or OperationalCredentials server of its own
// plays it with this one.
package failsafetest

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// Role is a [core.FailSafeContext] for tests outside cluster/core: its
// start removes nothing, its commit commits the terms only, and its expiry
// runs the hook a test sets ([Role.OnExpiry]) and then rolls the credentials back,
// as a role does.
type Role struct {
	mu     sync.Mutex
	expiry func(ctx context.Context, e core.FailSafeExpiry)
	ctl    *core.FailSafeControl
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

// OnExpiry sets the hook [Role.FailSafeExpired] runs.
func (r *Role) OnExpiry(fn func(ctx context.Context, e core.FailSafeExpiry)) {
	r.mu.Lock()
	r.expiry = fn
	r.mu.Unlock()
}

// FailSafeStarting implements [core.FailSafeContext].
func (*Role) FailSafeStarting(context.Context) []datatype.FabricIndex { return nil }

// FailSafeCommit implements [core.FailSafeContext].
func (*Role) FailSafeCommit(_ context.Context, complete func(commit func(ctx context.Context) error)) {
	complete(nil)
}

// FailSafeExpired implements [core.FailSafeContext].
func (r *Role) FailSafeExpired(ctx context.Context, e core.FailSafeExpiry) {
	r.mu.Lock()
	fn, ctl := r.expiry, r.ctl
	r.mu.Unlock()
	if fn != nil {
		fn(ctx, e)
	}
	ctl.RollBackCredentials(ctx, e.ArmedFabric)
}

// BasicInformation builds the BasicInformation server a GeneralCommissioning
// server needs, with Location "XX" and no store.
func BasicInformation(tb testing.TB) *core.BasicInformation {
	tb.Helper()
	b, err := core.NewBasicInformation(core.BasicInformationConfig{
		Version:    versiontest.Profile(),
		VendorName: "test", VendorID: 0xFFF1, ProductName: "test", ProductID: 0x8000, UniqueID: "failsafetest",
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// GeneralCommissioning builds a server with cfg and a new [Role], which it
// returns with the server; cfg.FailSafeContext is replaced, and
// cfg.BasicInformation when it is nil ([BasicInformation]).
func GeneralCommissioning(tb testing.TB, cfg core.GeneralCommissioningConfig) (*core.GeneralCommissioning, *Role) {
	tb.Helper()
	r := &Role{}
	cfg.FailSafeContext = r
	if cfg.BasicInformation == nil {
		cfg.BasicInformation = BasicInformation(tb)
	}
	gc, err := core.NewGeneralCommissioning(cfg)
	if err != nil {
		tb.Fatal(err)
	}
	return gc, r
}

// Control is the control of a disarmed fail-safe of a server no one
// reaches: an OperationalCredentials server built with it answers every
// NOC command FailsafeRequired until the test arms it
// ([core.FailSafeControl.ArmFailSafeFor]).
func Control(tb testing.TB) *core.FailSafeControl {
	tb.Helper()
	_, r := GeneralCommissioning(tb, core.GeneralCommissioningConfig{Version: versiontest.Profile(), Logger: slog.New(slog.DiscardHandler)})
	return r.Control()
}
