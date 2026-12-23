// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package otbr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	threadborderroutermanagement "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/thread"
)

// DefaultPollInterval is how often an activation reads /node/state while
// it waits for the border router to attach.
const DefaultPollInterval = 500 * time.Millisecond

// BorderRouterConfig carries a [BorderRouter]'s settings.
type BorderRouterConfig struct {
	// Name is BorderRouterName, the border router's MeshCoP service name
	// (ThreadBorderRouterManagementDelegate.h:81-82 at 043d5633); the REST surface does
	// not serve it, so the host names it. 1 to 63 bytes.
	Name string
	// ThreadVersion is the Thread version the border router reports when
	// its own diagnostics record carries no Version TLV (the Version TLV
	// mapping, ThreadBorderRouterManagementDelegate.h:91-92 at 043d5633; 4
	// is Thread 1.3, 5 Thread 1.4). Zero is refused then.
	ThreadVersion uint16
	// PollInterval is how often an activation reads /node/state; 0 is
	// [DefaultPollInterval].
	PollInterval time.Duration
	// Clock paces the poll; the system clock when nil.
	Clock clock.Clock
	// Logger receives the diagnostics' translation notes (a field of a
	// /diagnostics entry skipped for its shape); slog.Default when nil.
	Logger *slog.Logger
}

// ErrNoThreadVersion is a border router whose diagnostics carry no
// Version, or serve none, and whose configuration names none. It matches
// [errors.ErrUnsupported]: the version is not reported, the unsupported
// case a caller such as core.NewThreadNetworkCommissioning goes on past.
var ErrNoThreadVersion = fmt.Errorf("otbr: the border router reports no Thread version: %w", errors.ErrUnsupported)

// BorderRouter is an OpenThread Border Router reached over REST as the
// cluster servers' [threadborderroutermanagement.BorderRouter]: connectedhomeip's
// GenericOpenThreadBorderRouterDelegate
// (src/platform/OpenThread/GenericThreadBorderRouterDelegate.cpp at
// 043d5633) over the REST API instead of an in-process OpenThread
// instance. It holds what that delegate keeps in its storage — whether
// the active dataset is configured (kFailsafeActiveDatasetConfigured,
// GenericThreadBorderRouterDelegate.cpp:190-194) — in memory; a border router restarted with an activation
// pending is not reverted, where chip's Init reverts one (:56-70).
type BorderRouter struct {
	c   *Client
	cfg BorderRouterConfig

	// mu guards activations and pending.
	mu sync.Mutex
	// activations numbers the activations onto a border router without an
	// active dataset, and pending holds the uncommitted ones not proven
	// unwritten: an activation adds its number, its own 4xx takes it off,
	// and a commit or a clear takes off those numbered before it started
	// (review II, R4-fsm-4303, R5-fsm-5401).
	//
	// An empty pending is chip's ActiveDatasetConfigured, narrowed to this
	// delegate's own activations (review II, R3-fsm-3350; decision 545). A
	// CommissioningComplete empties it when the border router is attached
	// and otherwise leaves it as it is. chip saves IsThreadAttached() at
	// every CommissioningComplete (GenericThreadBorderRouterDelegate.cpp:196-199,
	// called from ThreadBorderRouterManagementDelegate.h:295-299, at 043d5633);
	// over REST the border router has other writers, so a commit while it is
	// not attached must not arm the fail-safe's revert against a dataset no
	// activation of this node set.
	activations uint64
	pending     map[uint64]struct{}
}

var _ threadborderroutermanagement.BorderRouter = (*BorderRouter)(nil)

// NewBorderRouter returns c as a border router.
func NewBorderRouter(c *Client, cfg BorderRouterConfig) (*BorderRouter, error) {
	if c == nil {
		return nil, errors.New("otbr: no client")
	}
	if n := len(cfg.Name); n == 0 || n > 63 {
		return nil, fmt.Errorf("otbr: a border router name of %d bytes, want 1 to 63", n)
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	cfg.Clock = clock.Or(cfg.Clock)
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &BorderRouter{c: c, cfg: cfg, pending: map[uint64]struct{}{}}, nil
}

// Client is the border router's REST client.
func (b *BorderRouter) Client() *Client { return b.c }

// BorderRouterName implements [threadborderroutermanagement.BorderRouter].
func (b *BorderRouter) BorderRouterName(context.Context) string { return b.cfg.Name }

// BorderAgentID implements [threadborderroutermanagement.BorderRouter]: /node/ba-id
// (GetBorderAgentId, GenericThreadBorderRouterDelegate.cpp:72-92).
func (b *BorderRouter) BorderAgentID(ctx context.Context) ([]byte, error) {
	return b.c.BorderAgentID(ctx)
}

// ThreadVersion implements [threadborderroutermanagement.BorderRouter]: the Version of the
// border router's own diagnostics record, the configured one when the
// border router serves no /diagnostics ([CodeUnsupported], matching
// [errors.ErrUnsupported]) or no Version
// in its record (GetThreadVersion, GenericThreadBorderRouterDelegate.cpp:94-97, reads otThreadGetVersion).
// Every other failure of the read — a cancelled ctx, a transport or
// protocol error — is the error, never the configured value.
func (b *BorderRouter) ThreadVersion(ctx context.Context) (uint16, error) {
	d, err := b.Diagnostics(ctx)
	if err != nil {
		return 0, err
	}
	if d.Self != nil && d.Self.Version != nil {
		return *d.Self.Version, nil
	}
	if b.cfg.ThreadVersion == 0 {
		return 0, ErrNoThreadVersion
	}
	return b.cfg.ThreadVersion, nil
}

// InterfaceEnabled implements [threadborderroutermanagement.BorderRouter]: the role is not
// disabled (GetInterfaceEnabled, GenericThreadBorderRouterDelegate.cpp:99-105, reads otIp6IsEnabled).
func (b *BorderRouter) InterfaceEnabled(ctx context.Context) (bool, error) {
	role, err := b.c.State(ctx)
	if err != nil {
		return false, err
	}
	return role != thread.RoleDisabled, nil
}

// Dataset implements [threadborderroutermanagement.BorderRouter]: /node/dataset/active or
// /pending, nil for none (GetDataset, GenericThreadBorderRouterDelegate.cpp:107-131).
func (b *BorderRouter) Dataset(ctx context.Context, pending bool) ([]byte, error) {
	if pending {
		return b.c.PendingDataset(ctx)
	}
	return b.c.ActiveDataset(ctx)
}

// SetActiveDataset implements [threadborderroutermanagement.BorderRouter]: chip's
// SetActiveDataset (GenericThreadBorderRouterDelegate.cpp:133-149) attaches the border router to the dataset
// and completes on kConnectivity_Established (:151-163). Over REST: an
// activation onto a border router without an active dataset marks the
// dataset not configured (SaveActiveDatasetConfigured(false), :137); the
// Thread interface is disabled first when a dataset is active, since the
// OTBR refuses to replace it in place (409, OtbrRestClient.ts:421-422);
// then PUT /node/dataset/active, PUT /node/state "enable", and /node/state
// is read every PollInterval until the role is attached — or ctx ends,
// which the fail-safe's expiry does. The empty dataset clears the active
// one, as chip attaches an empty dataset to clear it
// (GenericThreadBorderRouterDelegate.cpp:211-219). A PUT
// the border router refuses with a 4xx wrote nothing and takes only this
// activation off the uncommitted ones, ahead of chip (review II,
// R4-fsm-4302, R5-fsm-5401; decision 545); a transport failure or a 5xx
// leaves the revert owed, as chip leaves the flag on every error
// (GenericThreadBorderRouterDelegate.cpp:137-146).
//
// ot-br-posix does not store the TLVs of the PUT as they are: it lays them
// over the active dataset, or over one it draws for a new network when there
// is none (src/rest/rest_web_server.cpp:934-986 at 9e1af51c44fe). A TLV the
// request lacks keeps the value it had there, so ActiveDataset can return more
// than was set, where chip replaces the dataset.
func (b *BorderRouter) SetActiveDataset(ctx context.Context, dataset []byte) error {
	current, err := b.c.ActiveDataset(ctx)
	if err != nil {
		return err
	}
	if len(dataset) == 0 {
		return b.clear(ctx)
	}
	var activation uint64
	if current == nil {
		b.mu.Lock()
		b.activations++
		activation = b.activations
		b.pending[activation] = struct{}{}
		b.mu.Unlock()
	} else if bytes.Equal(current, dataset) {
		if role, err := b.c.State(ctx); err == nil && role.Attached() {
			return nil
		}
	}
	if current != nil {
		if err := b.c.setState(ctx, false); err != nil {
			return err
		}
	}
	if err := b.c.setDataset(ctx, false, dataset); err != nil {
		if current == nil && refused(err) {
			// The border router refused the PUT: nothing of this
			// activation was written, so it takes only itself off — an
			// other activation still uncommitted keeps its revert, and
			// overlapping refused ones each take themselves off (review
			// II, R4-fsm-4302, R5-fsm-5401).
			b.mu.Lock()
			delete(b.pending, activation)
			b.mu.Unlock()
		}
		return b.reenable(ctx, current != nil, err)
	}
	if err := b.c.setState(ctx, true); err != nil {
		return b.reenable(ctx, current != nil, err)
	}
	return b.awaitAttached(ctx)
}

// refused reports whether err is a 4xx answer of the border router: the
// request was refused and nothing it carried was written. A transport
// failure, a timeout or a 5xx (which something in front of the border
// router may answer) does not prove that, and leaves the revert owed.
func refused(err error) bool {
	var oe *Error
	return errors.As(err, &oe) && oe.HTTPStatus >= 400 && oe.HTTPStatus < 500
}

// settle takes off the activations numbered up to since, those that
// started before the commit or the clear that read it; an activation that
// started after is still uncommitted (review II,
// R4-fsm-4303, R5-fsm-5401).
func (b *BorderRouter) settle(since uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.pending, func(n uint64, _ struct{}) bool { return n <= since })
}

// reenable is the step back of an activation that disabled the Thread
// interface and then failed: the interface is enabled again — once, on
// the client's own bound, also when the activation's context has ended —
// so the border router is not left off the network it was on, which
// RevertActiveDataset would not restore while a dataset is configured
// (review II, R2-P6-err-2025). The error is the activation's, joined with
// the re-enable's.
func (b *BorderRouter) reenable(ctx context.Context, disabled bool, err error) error {
	if !disabled {
		return err
	}
	if rerr := b.c.setState(context.WithoutCancel(ctx), true); rerr != nil {
		return errors.Join(err, fmt.Errorf("otbr: re-enable the Thread interface: %w", rerr))
	}
	return err
}

// awaitAttached reads /node/state until the border router is attached
// (ADR 0027 decision 4: the REST surface has no attach callback).
func (b *BorderRouter) awaitAttached(ctx context.Context) error {
	tick := b.cfg.Clock.NewTicker(b.cfg.PollInterval)
	defer tick.Stop()
	for {
		role, err := b.c.State(ctx)
		if err == nil && role.Attached() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("otbr: the border router did not attach (role %q): %w", role, ctx.Err())
		case <-tick.C():
		}
	}
}

// clear disables the Thread interface and deletes the active dataset; on
// success nothing is left armed: the dataset is deleted or, without that
// route, left in place with the interface disabled. An activation that started
// while the clear ran keeps its flag (review II, R4-doc-4304,
// R4-fsm-4303).
func (b *BorderRouter) clear(ctx context.Context) error {
	b.mu.Lock()
	since := b.activations
	b.mu.Unlock()
	if err := b.c.setState(ctx, false); err != nil {
		return err
	}
	if err := b.c.deleteActiveDataset(ctx); err != nil {
		// ot-br-posix has GET and PUT on /node/dataset/active and no DELETE,
		// which matter.js's deleteActiveDataset (OtbrRestClient.ts:428-433)
		// sends. It answers 405 (src/rest/rest_web_server.cpp:175-176,
		// rest_web_server.cpp:1550-1570 at 9e1af51c44fe), a build from
		// 2a0ea49 (2025-06) to before c07d31c (2026-08) 404. chip's revert attaches an
		// empty dataset (GenericThreadBorderRouterDelegate.cpp:201-218), which
		// REST cannot express, so the revert ends with the interface disabled
		// and the dataset left in place.
		var oe *Error
		if !errors.As(err, &oe) || oe.Code != CodeNotAllowed && oe.Code != CodeUnsupported {
			return err
		}
	}
	// Nothing is left armed: the dataset is deleted or, without the route,
	// left in place with the interface disabled.
	b.settle(since)
	return nil
}

// CommitActiveDataset implements [threadborderroutermanagement.BorderRouter]: an uncommitted
// activation is committed when the border router is attached
// (CommitActiveDataset, GenericThreadBorderRouterDelegate.cpp:196-199). A border router found not attached
// leaves the flag as it is: only an activation of this delegate leaves
// the dataset to the fail-safe's revert (review II, R3-fsm-3350). An
// activation that started after the commit began stays uncommitted
// (review II, R5-fsm-5401).
func (b *BorderRouter) CommitActiveDataset(ctx context.Context) error {
	b.mu.Lock()
	since := b.activations
	b.mu.Unlock()
	role, err := b.c.State(ctx)
	if err != nil {
		return err
	}
	if !role.Attached() {
		return nil
	}
	b.settle(since)
	return nil
}

// RevertActiveDataset implements [threadborderroutermanagement.BorderRouter]: a dataset an
// activation of this delegate set onto a border router that had none, and
// that no CommissioningComplete committed, is cleared (RevertActiveDataset,
// GenericThreadBorderRouterDelegate.cpp:201-222); otherwise nothing changes. A clear that succeeded leaves
// nothing armed, unless an activation started while it ran.
func (b *BorderRouter) RevertActiveDataset(ctx context.Context) error {
	b.mu.Lock()
	configured := len(b.pending) == 0
	b.mu.Unlock()
	if configured {
		return nil
	}
	return b.clear(ctx)
}

// SetPendingDataset implements [threadborderroutermanagement.BorderRouter]: PUT
// /node/dataset/pending (SetPendingDataset, GenericThreadBorderRouterDelegate.cpp:224-240).
func (b *BorderRouter) SetPendingDataset(ctx context.Context, dataset []byte) error {
	return b.c.setDataset(ctx, true, dataset)
}

// Diagnostics implements [threadborderroutermanagement.BorderRouter]: the node from /node,
// the mesh from /diagnostics (each entry translated, one that is not an
// object skipped) and the border router's own record among them, found by
// its extended address or its RLOC16. A border router that serves no
// /diagnostics ([CodeUnsupported]) has no records; /node failing, and
// every other failure of /diagnostics — a cancelled ctx included — is the
// error.
func (b *BorderRouter) Diagnostics(ctx context.Context) (thread.NodeDiagnostics, error) {
	node, err := b.c.Node(ctx)
	if err != nil {
		return thread.NodeDiagnostics{}, err
	}
	out := thread.NodeDiagnostics{
		Role: thread.DeviceRole(node.State), ExtAddress: node.ExtAddress, Rloc16: node.Rloc16, LeaderData: node.LeaderData,
	}
	out.Mesh, err = b.c.diagnostics(ctx, b.cfg.Logger)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return out, nil // a border router without /diagnostics still reports its node
	case err != nil:
		return thread.NodeDiagnostics{}, err
	}
	for i := range out.Mesh {
		r := &out.Mesh[i]
		if bytes.Equal(r.ExtMACAddress, node.ExtAddress) || (len(r.ExtMACAddress) == 0 && r.Rloc16 != nil && *r.Rloc16 == node.Rloc16) {
			self := *r
			out.Self = &self
			break
		}
	}
	return out, nil
}
