// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spectest_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// unhandled is a server that lists a command it has no handler for.
type unhandled struct{ *fake }

func (unhandled) Handles(datatype.CommandID) bool { return false }

// UnimplementedMandatoryCommands completes
// [specserver.CommandImplementationReporter]: no mandatory stub.
func (unhandled) UnimplementedMandatoryCommands() []datatype.CommandID { return nil }

// TestCheckServerReportsAnUnhandledCommand: a server lists only commands
// it handles, as matter.js adds a command to the accepted ones only when it
// is not Behavior.unimplemented (ValidatedElements.ts:341-343 at effbe2151);
// CheckServer reports a listed command without a handler.
func TestCheckServerReportsAnUnhandledCommand(t *testing.T) {
	t.Parallel()
	inst, err := specserver.NewElements(serverDef, specserver.Selection{Features: 1})
	if err != nil {
		t.Fatal(err)
	}
	errs := run(t, func(tb *recorder) { spectest.CheckServer(tb, unhandled{&fake{Elements: inst}}, serverDef, 1) })
	wantReport(t, "unhandled", errs, "has no handler")
}
