// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func noop(context.Context, any) (any, error) { return nil, nil }

// TestNewServer_MandatoryCommandWithoutHandler: a command the
// conformance requires and the configuration gives no handler is fatal at
// construction — matter.js ValidatedElements.ts:357-371 at 2fc8945be
// ("Implementation missing").
func TestNewServer_MandatoryCommandWithoutHandler(t *testing.T) {
	t.Parallel()
	_, err := specserver.New(provdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{
		Handlers: map[datatype.CommandID]specserver.CommandHandler{provdef.CmdQueryImage: noop, provdef.CmdApplyUpdateRequest: noop},
	})
	if !errors.Is(err, specserver.ErrMissingHandler) {
		t.Fatalf("NewServer without NotifyUpdateApplied: %v, want ErrMissingHandler", err)
	}
	srv, err := specserver.New(provdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{
		provdef.CmdQueryImage: noop, provdef.CmdApplyUpdateRequest: noop, provdef.CmdNotifyUpdateApplied: noop,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !srv.Handles(provdef.CmdQueryImage) || !srv.Accepts(provdef.CmdNotifyUpdateApplied) {
		t.Fatal("a handled command is not accepted")
	}
}

// TestNewServer_UnimplementedStub: a stub's commands are matter.js's
// Behavior.unimplemented under non-strict validation — the server
// constructs, the commands stay out of AcceptedCommandList and their
// responses out of GeneratedCommandList (ValidatedElements.ts:341-343,
// :361-368; ServerBehaviorBacking.ts:123-140 at 2fc8945be) until a handler
// is registered.
func TestNewServer_UnimplementedStub(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(provdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDescribe().AcceptedCommands; len(got) != 0 {
		t.Fatalf("AcceptedCommandList %v, want empty", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Fatalf("GeneratedCommandList %v, want empty", got)
	}
	if srv.Accepts(provdef.CmdQueryImage) {
		t.Fatal("an unimplemented command is accepted")
	}
	srv.Handle(provdef.CmdQueryImage, noop)
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{provdef.CmdQueryImage}) {
		t.Fatalf("AcceptedCommandList %v after Handle", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{provdef.CmdQueryImageResponse}) {
		t.Fatalf("GeneratedCommandList %v after Handle", got)
	}
	for _, id := range []datatype.CommandID{provdef.CmdApplyUpdateRequest, provdef.CmdNotifyUpdateApplied} {
		srv.Handle(id, noop)
	}
	if got := srv.MatterDescribe().AcceptedCommands; len(got) != 3 || !srv.Handles(provdef.CmdNotifyUpdateApplied) {
		t.Fatalf("AcceptedCommandList %v with every handler", got)
	}
	// A server without stubs answers the instance's lists.
	full, err := specserver.New(provdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{
		provdef.CmdQueryImage: noop, provdef.CmdApplyUpdateRequest: noop, provdef.CmdNotifyUpdateApplied: noop,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(full.MatterDescribe().GeneratedCommands, full.Elements.MatterDescribe().GeneratedCommands) {
		t.Fatal("GeneratedCommandList differs from the instance's")
	}
}
