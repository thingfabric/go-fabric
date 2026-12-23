// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// TestEnterHost: a call with the context a running command of the server
// handed out changes by command; one with another server's, after the command
// ended, or without a command is the host's own. The entered context counts
// for no command.
func TestEnterHost(t *testing.T) {
	t.Parallel()
	server, other := new(int), new(int)
	running, end := hostcall.ForCommand(t.Context(), server)
	if ctx, origin := changetx.EnterHost(running, server); origin != contract.OriginCommand || hostcall.InCommand(ctx, server) {
		t.Errorf("in the command: origin %v, still in it %t", origin, hostcall.InCommand(ctx, server))
	}
	if _, origin := changetx.EnterHost(running, other); origin != contract.OriginHostSet {
		t.Errorf("another server's command: origin %v", origin)
	}
	end()
	if _, origin := changetx.EnterHost(running, server); origin != contract.OriginHostSet {
		t.Errorf("after the command: origin %v", origin)
	}
	if _, origin := changetx.EnterHost(t.Context(), server); origin != contract.OriginHostSet {
		t.Errorf("no command: origin %v", origin)
	}
}
