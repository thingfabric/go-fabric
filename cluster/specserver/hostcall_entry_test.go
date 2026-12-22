// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// hostValueKey is a host's own context key: an entry keeps its value.
type hostValueKey struct{}

// foreignServer is a server of the HEPA cluster that is no
// *specserver.Server — a self-held or a kit server — implementing the
// interfaces the free dispatchers reach: it records the context each one
// is called with.
type foreignServer struct {
	*specserver.Server
	got      map[string]context.Context
	listener func(context.Context, contract.Change)
}

func (f *foreignServer) SetAttributes(ctx context.Context, _ specserver.Patch) error {
	f.got["SetAttributes"] = ctx
	return nil
}

func (f *foreignServer) RestoreAttributes(ctx context.Context, _ specserver.Patch) error {
	f.got["RestoreAttributes"] = ctx
	return nil
}

func (f *foreignServer) MarkChanged(ctx context.Context, _ ...datatype.AttributeID) error {
	f.got["MarkChanged"] = ctx
	return nil
}

func (f *foreignServer) EmitEvent(ctx context.Context, _ datatype.EventID, _ any) error {
	f.got["EmitEvent"] = ctx
	return nil
}

func (f *foreignServer) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	f.listener = cb
	return func() { f.listener = nil }
}

// requestCtx is a controller request's context handed back by a host: a
// module request value (the origin) beside a host value, cancelled.
func requestCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := contract.WithOrigin(context.WithValue(t.Context(), hostValueKey{}, "host"), contract.OriginControllerWrite)
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

// checkEntered fails unless ctx is a host call's entered context: the
// host's value kept, the module's request value masked, no cancellation.
func checkEntered(ctx context.Context, t *testing.T, name string) {
	t.Helper()
	switch {
	case ctx == nil:
		t.Errorf("%s: not called", name)
	case ctx.Value(hostValueKey{}) != "host":
		t.Errorf("%s: the host's value is gone", name)
	case contract.OriginFrom(ctx) != contract.OriginHostSet:
		t.Errorf("%s: the module's request value reached the server (origin %v); a host call is the host's (K1)", name, contract.OriginFrom(ctx))
	case ctx.Err() != nil:
		t.Errorf("%s: the context carries the request's cancellation (%v)", name, ctx.Err())
	}
}

// TestFreeDispatchersEnterForAnyServer: SetPatch, MarkChanged, EmitEvent
// and RestorePatch enter the host's context before a server that is no
// *specserver.Server sees it, so owner decision K1 holds by construction
// and not by each implementer's discipline.
func TestFreeDispatchersEnterForAnyServer(t *testing.T) {
	t.Parallel()
	f := &foreignServer{Server: hepaServer(t, specserver.Config{}), got: map[string]context.Context{}}
	patch := hepa.Patch{}
	if err := specserver.SetPatch(requestCtx(t), f, patch); err != nil {
		t.Fatal(err)
	}
	if err := specserver.MarkChanged(requestCtx(t), f, hepa.AttrCondition); err != nil {
		t.Fatal(err)
	}
	if err := specserver.EmitEvent(requestCtx(t), f, 0, nil); err != nil {
		t.Fatal(err)
	}
	if handled, err := specserver.RestorePatch(requestCtx(t), f, patch); !handled || err != nil {
		t.Fatalf("RestorePatch: handled %v, %v", handled, err)
	}
	for _, name := range []string{"SetAttributes", "MarkChanged", "EmitEvent", "RestoreAttributes"} {
		checkEntered(f.got[name], t, name)
	}
}

// TestFreeDispatchersRefuseAServerWithoutTheInterface: a server without
// EmitEvent is ErrNoEvents, one without RestoreAttributes is not handled.
func TestFreeDispatchersRefuseAServerWithoutTheInterface(t *testing.T) {
	t.Parallel()
	var bare struct{ contract.ClusterServer }
	if err := specserver.EmitEvent(t.Context(), bare, 0, nil); err != specserver.ErrNoEvents { //nolint:errorlint // the sentinel itself
		t.Errorf("EmitEvent on a server without it: %v, want ErrNoEvents", err)
	}
	if handled, err := specserver.RestorePatch(t.Context(), bare, hepa.Patch{}); handled || err != nil {
		t.Errorf("RestorePatch on a server without it: handled %v, %v", handled, err)
	}
}

// TestOnChangedAsyncDeliversTheEnteredContext: the queued delivery keeps
// the change's host values and masks its module request values — the
// request has ended when the queue runs fn — while the change's origin
// still reaches fn through the Change.
func TestOnChangedAsyncDeliversTheEnteredContext(t *testing.T) {
	t.Parallel()
	f := &foreignServer{Server: hepaServer(t, specserver.Config{}), got: map[string]context.Context{}}
	q := &inlineQueue{}
	typed, err := wrapseam.Of[hepa.Server](f, q)
	if err != nil {
		t.Fatal(err)
	}
	var gotCtx context.Context
	var gotChange contract.Change
	unsub := specserver.OnChangedAsync(typed.Wrapper, func(ctx context.Context, _ hepaState, c contract.Change) { gotCtx, gotChange = ctx, c })
	defer unsub()
	if f.listener == nil {
		t.Fatal("OnChangedAsync did not subscribe")
	}
	f.listener(requestCtx(t), contract.Change{Attributes: []datatype.AttributeID{hepa.AttrCondition}, Origin: contract.OriginControllerWrite})
	q.drain()
	checkEntered(gotCtx, t, "OnChangedAsync")
	if gotChange.Origin != contract.OriginControllerWrite {
		t.Errorf("Change.Origin = %v, want the controller write's", gotChange.Origin)
	}
}
