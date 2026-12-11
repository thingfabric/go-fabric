// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// unlistedCluster has a mandatory command (0, status) and an optional one
// (1) answered by a response command (0x10).
var unlistedCluster = &spec.Cluster{
	ID: 0xFFF1_FC05, Name: "Unlisted", Revision: 1,
	Commands: []spec.Command{
		{ID: 0, Name: "Mandatory", Direction: spec.Request, Response: "status", Conformance: op(schema.ConfMandatory), Access: spec.Access{Write: datatype.PrivilegeOperate}},
		{ID: 1, Name: "Optional", Direction: spec.Request, Response: "OptionalResponse", Conformance: op(schema.ConfOptional), Access: spec.Access{Write: datatype.PrivilegeOperate}},
		{ID: 0x10, Name: "OptionalResponse", Direction: spec.Response, Conformance: op(schema.ConfMandatory)},
	},
}

// TestOptionalCommandListedOnlyWithHandler: an optional command the server
// declares (specserver.Selection.Commands) without a handler is refused at
// construction, naming the command, unless the server is the generated
// behavior (Config.Unimplemented) — before, it dropped out of
// AcceptedCommandList with no word (review II, phase 5b). With
// Unimplemented it is in neither AcceptedCommandList nor — its response —
// GeneratedCommandList and answers UNSUPPORTED_COMMAND, until Handle
// registers it; nil takes it out again. It is no unimplemented mandatory
// command (R2-P5-apispec-04).
func TestOptionalCommandListedOnlyWithHandler(t *testing.T) {
	_, err := specserver.New(unlistedCluster, specserver.Selection{Commands: []datatype.CommandID{1}}, specserver.Config{
		Handlers: map[datatype.CommandID]specserver.CommandHandler{0: noop},
	})
	if !errors.Is(err, specserver.ErrMissingHandler) || !strings.Contains(err.Error(), "Optional (0x01)") {
		t.Errorf("an optional command selected without a handler = %v, want ErrMissingHandler naming Optional (0x01)", err)
	}
	if _, err := specserver.New(unlistedCluster, specserver.Selection{Commands: []datatype.CommandID{1}}, specserver.Config{
		Handlers: map[datatype.CommandID]specserver.CommandHandler{0: noop, 1: noop},
	}); err != nil {
		t.Errorf("an optional command selected with its handler: %v", err)
	}
	srv, err := specserver.New(unlistedCluster, specserver.Selection{Commands: []datatype.CommandID{1}}, specserver.Config{
		Handlers:      map[datatype.CommandID]specserver.CommandHandler{0: noop},
		Unimplemented: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lists := func(wantAccepted, wantGenerated []datatype.CommandID) {
		t.Helper()
		if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, wantAccepted) {
			t.Errorf("AcceptedCommandList %v, want %v", got, wantAccepted)
		}
		if got := srv.MatterDescribe().GeneratedCommands; !slices.Equal(got, wantGenerated) {
			t.Errorf("GeneratedCommandList %v, want %v", got, wantGenerated)
		}
	}
	lists([]datatype.CommandID{0}, []datatype.CommandID{})
	if srv.Accepts(1) {
		t.Error("Accepts(1) without a handler")
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 1, nil); statusOf(err) != im.StatusUnsupportedCommand {
		t.Errorf("invoke without a handler: %v", err)
	}
	if got := srv.UnimplementedMandatoryCommands(); len(got) != 0 {
		t.Errorf("UnimplementedMandatoryCommands %v", got)
	}
	if err := srv.Handle(1, noop); err != nil {
		t.Fatal(err)
	}
	lists([]datatype.CommandID{0, 1}, []datatype.CommandID{0x10})
	if err := srv.Handle(1, nil); err != nil {
		t.Fatal(err)
	}
	lists([]datatype.CommandID{0}, []datatype.CommandID{})
}
