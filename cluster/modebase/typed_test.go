// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTheChangesOrigin is the origin audit of the ModeBase server: a
// host's Set reports OriginHostSet, a ChangeToMode OriginCommand, a
// controller's write of the read-only CurrentMode nothing.
func TestTheChangesOrigin(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		return newRun(t, &changer{})
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			one := uint8(1)
			if err := wrapseam.Wrap[rvcrunmode.Server](srv).Set(context.Background(), rvcrunmode.Patch{CurrentMode: &one}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, rvcrunmode.ChangeToModeRequest{NewMode: 1}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrCurrentMode, uint8(1)); err == nil {
				tb.Fatal("a write of the read-only CurrentMode succeeded")
			}
		}},
	)
}

// TestTypedServer drives the server through the generated typed form.
func TestTypedServer(t *testing.T) {
	t.Parallel()
	c := &changer{}
	srv := newRun(t, c)
	typed := wrapseam.Wrap[rvcrunmode.Server](srv)
	if st := typed.Get(context.Background()); len(st.SupportedModes) != len(runModes) || len(st.SupportedModes[0].ModeTags) != 1 {
		t.Errorf("SupportedModes read back as %+v", st.SupportedModes)
	}
	nine := uint8(9)
	if err := typed.Set(context.Background(), rvcrunmode.Patch{CurrentMode: &nine}); !errors.Is(err, modebase.ErrUnsupportedMode) {
		t.Errorf("Set of an unsupported mode: %v, want ErrUnsupportedMode", err)
	}
	modes := []rvcrunmode.ModeOptionStruct{
		{Label: "x", ModeTags: []rvcrunmode.ModeTagStruct{{Value: rvcrunmode.ModeTagIdle}}},
		{Label: "y", Mode: 1, ModeTags: []rvcrunmode.ModeTagStruct{{Value: rvcrunmode.ModeTagCleaning}}},
	}
	if err := typed.Set(context.Background(), rvcrunmode.Patch{SupportedModes: &modes}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of SupportedModes: %v, want ErrNotHeld", err)
	}
	if err := typed.Set(context.Background(), rvcrunmode.Patch{}); err != nil {
		t.Errorf("an empty Set: %v", err)
	}
	if err := typed.HandleChangeToMode(func(context.Context, rvcrunmode.ChangeToModeRequest) (rvcrunmode.ChangeToModeResponse, error) {
		return rvcrunmode.ChangeToModeResponse{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, rvcrunmode.ChangeToModeRequest{NewMode: 2}); err != nil {
		t.Errorf("ChangeToMode through the host handler: %v", err)
	}
	if len(c.asked) != 0 {
		t.Errorf("the changer was asked %v, want nothing", c.asked)
	}
	if err := typed.OnWrite(func(context.Context, rvcrunmode.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Errorf("OnWrite: %v", err)
	}
	if err := srv.Emit(context.Background(), 1, 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit of an event ModeBase does not define: %v, want ErrNotEmitted", err)
	}
}
