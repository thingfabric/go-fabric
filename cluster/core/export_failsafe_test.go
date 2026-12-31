// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestFailSafe is a [FailSafeContext] for the tests: every hook is nil
// until a test sets it, and may be replaced at any time. A nil starting
// hook removes nothing, a nil commit commits the terms only, a nil expiry
// hook rolls nothing back.
type TestFailSafe struct {
	mu       sync.Mutex
	starting func(ctx context.Context) []datatype.FabricIndex
	commit   func(ctx context.Context, complete func(commit func(ctx context.Context) error))
	expiry   func(ctx context.Context, e FailSafeExpiry)
	expired  func(ctx context.Context, fabricIndex datatype.FabricIndex)
	ctl      *FailSafeControl
}

// NewTestFailSafe returns a role with no hook set.
func NewTestFailSafe() *TestFailSafe { return &TestFailSafe{} }

// ExpiringFailSafe returns a role whose expiry calls fn with the fabric
// the expired fail-safe was armed for at its end (the added fabric, else
// the arming one).
func ExpiringFailSafe(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) *TestFailSafe {
	return &TestFailSafe{expired: fn}
}

// BindFailSafe implements [FailSafeContext].
func (t *TestFailSafe) BindFailSafe(c *FailSafeControl) {
	t.mu.Lock()
	t.ctl = c
	t.mu.Unlock()
}

// Control is the control the role was bound to.
func (t *TestFailSafe) Control() *FailSafeControl {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ctl
}

// FailSafeStarting implements [FailSafeContext].
func (t *TestFailSafe) FailSafeStarting(ctx context.Context) []datatype.FabricIndex {
	t.mu.Lock()
	fn := t.starting
	t.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// FailSafeCommit implements [FailSafeContext].
func (t *TestFailSafe) FailSafeCommit(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	t.mu.Lock()
	fn := t.commit
	t.mu.Unlock()
	if fn == nil {
		complete(nil)
		return
	}
	fn(ctx, complete)
}

// FailSafeExpired implements [FailSafeContext]: the fabric hook, then the
// expiry hook.
func (t *TestFailSafe) FailSafeExpired(ctx context.Context, e FailSafeExpiry) {
	t.mu.Lock()
	expired, expiry := t.expired, t.expiry
	t.mu.Unlock()
	if expired != nil {
		fabric := e.AddedFabric
		if fabric == 0 {
			fabric = e.ArmedFabric
		}
		expired(ctx, fabric)
	}
	if expiry != nil {
		expiry(ctx, e)
	}
}

// testRole is g's role as a *TestFailSafe; the server was built with one.
func (g *GeneralCommissioning) testRole() *TestFailSafe {
	r, ok := g.failSafeCtx.(*TestFailSafe)
	if !ok {
		panic("core test: the GeneralCommissioning server was not built with a *TestFailSafe")
	}
	return r
}

// SetOnFailSafeStartingForTest sets the role's starting hook.
func (g *GeneralCommissioning) SetOnFailSafeStartingForTest(fn func(ctx context.Context) (removedFabrics []datatype.FabricIndex)) {
	r := g.testRole()
	r.mu.Lock()
	r.starting = fn
	r.mu.Unlock()
}

// SetFailSafeCommitForTest sets the role's commit.
func (g *GeneralCommissioning) SetFailSafeCommitForTest(fn func(ctx context.Context, complete func(commit func(ctx context.Context) error))) {
	r := g.testRole()
	r.mu.Lock()
	r.commit = fn
	r.mu.Unlock()
}

// SetOnFailSafeExpiryForTest sets the role's expiry hook.
func (g *GeneralCommissioning) SetOnFailSafeExpiryForTest(fn func(ctx context.Context, e FailSafeExpiry)) {
	r := g.testRole()
	r.mu.Lock()
	r.expiry = fn
	r.mu.Unlock()
}

// SetOnFailSafeExpiredForTest sets the role's fabric expiry hook.
func (g *GeneralCommissioning) SetOnFailSafeExpiredForTest(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) {
	r := g.testRole()
	r.mu.Lock()
	r.expired = fn
	r.mu.Unlock()
}

// Ctl is the control of g's fail-safe, as its role holds it.
func (g *GeneralCommissioning) Ctl() *FailSafeControl { return &FailSafeControl{g: g} }

// TestSessions is a [contract.CommissioningSessions] port for the tests:
// each method runs its hook when set.
type TestSessions struct {
	mu         sync.Mutex
	closer     func(ctx context.Context) []datatype.SessionID
	tracker    func(ctx context.Context, started bool)
	end        func()
	windowOpen func() bool
	complete   func()
}

// CloseFailSafeSessions implements [contract.CommissioningSessions].
func (s *TestSessions) CloseFailSafeSessions(ctx context.Context) []datatype.SessionID {
	s.mu.Lock()
	fn := s.closer
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// TrackFailSafeAttempt implements [contract.CommissioningSessions].
func (s *TestSessions) TrackFailSafeAttempt(ctx context.Context, started bool) {
	s.mu.Lock()
	fn := s.tracker
	s.mu.Unlock()
	if fn != nil {
		fn(ctx, started)
	}
}

// EndCommissioning implements [contract.CommissioningSessions].
func (s *TestSessions) EndCommissioning() {
	s.mu.Lock()
	fn := s.end
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// CommissioningWindowOpen implements [contract.CommissioningSessions].
func (s *TestSessions) CommissioningWindowOpen() bool {
	s.mu.Lock()
	fn := s.windowOpen
	s.mu.Unlock()
	return fn != nil && fn()
}

// CloseCommissioningSessions implements [contract.CommissioningSessions].
func (s *TestSessions) CloseCommissioningSessions() {
	s.mu.Lock()
	fn := s.complete
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// testSessions is g's port as a *TestSessions, attached on first use.
func (g *GeneralCommissioning) testSessions() *TestSessions {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = &TestSessions{}
	}
	s, ok := g.sessions.(*TestSessions)
	if !ok {
		panic("core test: the GeneralCommissioning server has another CommissioningSessions port")
	}
	return s
}

// SetFailSafeSessionCloserForTest sets the port's fail-safe session closer.
func (g *GeneralCommissioning) SetFailSafeSessionCloserForTest(fn func(ctx context.Context) (closed []datatype.SessionID)) {
	s := g.testSessions()
	s.mu.Lock()
	s.closer = fn
	s.mu.Unlock()
}

// SetFailSafeAttemptTrackerForTest sets the port's attempt tracker.
func (g *GeneralCommissioning) SetFailSafeAttemptTrackerForTest(fn func(ctx context.Context, started bool)) {
	s := g.testSessions()
	s.mu.Lock()
	s.tracker = fn
	s.mu.Unlock()
}

// SetOnCommissionedForTest sets the port's EndCommissioning.
func (g *GeneralCommissioning) SetOnCommissionedForTest(fn func()) {
	s := g.testSessions()
	s.mu.Lock()
	s.end = fn
	s.mu.Unlock()
}

// SetCommissioningCompleteSessionCloserForTest sets the port's completion
// closer.
func (g *GeneralCommissioning) SetCommissioningCompleteSessionCloserForTest(fn func()) {
	s := g.testSessions()
	s.mu.Lock()
	s.complete = fn
	s.mu.Unlock()
}

// SetIsCommissioningWindowOpenForTest sets the port's window predicate.
func (g *GeneralCommissioning) SetIsCommissioningWindowOpenForTest(fn func() bool) {
	s := g.testSessions()
	s.mu.Lock()
	s.windowOpen = fn
	s.mu.Unlock()
}

// FixedFailSafe is the control of a server of its own whose fail-safe is
// armed, or not, for fabric. The server's clock stands still, so nothing but
// an operation of the control moves it.
func FixedFailSafe(fabric datatype.FabricIndex, armed bool) *FailSafeControl {
	role := NewTestFailSafe()
	if _, err := NewGeneralCommissioning(GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: NewTestBasicInformation(), FailSafeContext: role, Clock: clocktest.New(time.Unix(0, 0))}); err != nil {
		panic(err)
	}
	c := role.Control()
	if armed {
		if err := c.ArmFailSafeFor(context.Background(), 60, fabric); err != nil {
			panic(err)
		}
	}
	return c
}

// FuncFailSafe is [FixedFailSafe] with another read: what the fail-safe is
// armed for is fn's to say, so AddNOC's re-stamp does not show.
func FuncFailSafe(fn func() (datatype.FabricIndex, bool)) *FailSafeControl {
	return &FailSafeControl{g: readFailSafe{failSafeServer: FixedFailSafe(0, false).g, read: fn}}
}

type readFailSafe struct {
	failSafeServer
	read func() (datatype.FabricIndex, bool)
}

func (f readFailSafe) FailSafeFabric() (datatype.FabricIndex, bool) { return f.read() }

// ReplaceFailSafeForTest replaces o's fail-safe control, for the tests
// that move the window mid-test.
func (o *OperationalCredentials) ReplaceFailSafeForTest(c *FailSafeControl) { o.failSafe = c }

// Close is the fail-safe's close for the tests that close the server
// directly ([FailSafeControl.Close] is the role's).
func (g *GeneralCommissioning) Close(ctx context.Context) error { return g.close(ctx) }

// PrepareFreshFailSafe, CommitFailSafe, OnFailSafeExpiry and
// ClearPendingState reach the fail-safe operations of an
// OperationalCredentials server directly, for the tests that drive them
// without a role ([FailSafeControl.PrepareCredentials],
// [FailSafeControl.CommitCredentials], [FailSafeControl.RollBackCredentials]
// are the role's).
func (o *OperationalCredentials) PrepareFreshFailSafe(ctx context.Context) []datatype.FabricIndex {
	return o.prepareFreshFailSafe(ctx)
}

func (o *OperationalCredentials) CommitFailSafe(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	o.commitFailSafe(ctx, complete)
}

func (o *OperationalCredentials) OnFailSafeExpiry(ctx context.Context, fabricIndex datatype.FabricIndex) {
	o.onFailSafeExpiry(ctx, fabricIndex)()
}

func (o *OperationalCredentials) ClearPendingState() {
	_ = o.prepareFreshFailSafe(context.Background())
}

// SetControllerForTest, SetIsFailSafeArmedForTest,
// SetVendorIDResolverForTest and SetFabricCounterForTest replace what the
// configuration and the one attach fix, for the tests that swap them on
// one server.
func (a *AdministratorCommissioning) SetControllerForTest(c WindowController) {
	a.mu.Lock()
	a.controller = c
	a.mu.Unlock()
}

func (a *AdministratorCommissioning) SetIsFailSafeArmedForTest(fn func() bool) {
	a.mu.Lock()
	a.isFailSafeArmed = fn
	a.mu.Unlock()
}

func (a *AdministratorCommissioning) SetVendorIDResolverForTest(r VendorIDResolver) {
	a.mu.Lock()
	a.vendorResolver = r
	a.mu.Unlock()
}

func (a *AdministratorCommissioning) SetFabricCounterForTest(fc FabricCounter) {
	a.mu.Lock()
	a.fabricCounter = fc
	a.mu.Unlock()
}

// NewAdministratorCommissioningForTest is [NewAdministratorCommissioning]
// for a test that cannot take its error: it panics on one.
func NewAdministratorCommissioningForTest(cfg AdministratorCommissioningConfig) *AdministratorCommissioning {
	a, err := NewAdministratorCommissioning(cfg)
	if err != nil {
		panic(err)
	}
	return a
}

// ErrGencommArmFabricUnsettled exposes errGencommArmFabricUnsettled to the
// external tests: the error an arm from a fabric's session gets when the
// new fail-safe context removed that fabric or could not settle its row,
// which the Interaction Model answers as FAILURE.
var ErrGencommArmFabricUnsettled = errGencommArmFabricUnsettled

// NewTestBasicInformation is the BasicInformation server a
// GeneralCommissioning server needs, with Location "XX" and no store.
func NewTestBasicInformation() *BasicInformation {
	b, err := NewBasicInformation(BasicInformationConfig{
		Version:    versiontest.Profile(),
		VendorName: "test", VendorID: 0xFFF1, ProductName: "test", ProductID: 0x8000, UniqueID: "test",
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		panic(err)
	}
	return b
}
