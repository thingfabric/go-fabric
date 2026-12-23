// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// EnterHost enters a host's call that changes server
// (internal/hostcall.Enter) and says whose change it makes: a command's when
// ctx is the one that command of server handed the host
// (internal/hostcall.ForCommand) and the command still runs, the host's
// otherwise.
func EnterHost(ctx context.Context, server any) (context.Context, contract.Origin) {
	origin := contract.OriginHostSet
	if hostcall.InCommand(ctx, server) {
		origin = contract.OriginCommand
	}
	return hostcall.Enter(ctx), origin
}
