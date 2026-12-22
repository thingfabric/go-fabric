// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"errors"
)

// TestEventTriggerHandler handles GeneralDiagnostics test event triggers:
// an optional capability of a [ClusterServer], which the node collects from
// the servers of its topology, and the form of a host's own handler. The
// node asks the handlers one after the other and stops at the first that
// takes the trigger, as connectedhomeip's TestEventTriggerDelegate asks its
// handler list (src/app/TestEventTriggerDelegate.h:75-88 at 043d5633):
// matter.js has no such list, only the server's one overridable hook
// (packages/node/src/behaviors/general-diagnostics/GeneralDiagnosticsServer.ts:231-233
// at effbe2151).
//
// HandleTestEventTrigger runs trigger, the request's EventTrigger with its
// endpoint bits ([TestEventTriggerEndpointMask]). It returns nil when it
// took the trigger, an error wrapping [ErrUnknownTestEventTrigger] for one
// that is not its, and another error for one it took and could not carry
// out; a [StatusError] answers its status, any other error InvalidCommand.
// It runs on the invoke's goroutine, after the enable key was checked.
type TestEventTriggerHandler interface {
	HandleTestEventTrigger(ctx context.Context, trigger uint64) error
}

// ErrUnknownTestEventTrigger is a [TestEventTriggerHandler]'s answer to a
// trigger that is not its.
var ErrUnknownTestEventTrigger = errors.New("contract: unknown test event trigger")

// TestEventTriggerEndpointMask are the bits of a test event trigger that
// may carry an endpoint; a handler clears them before it compares its
// codes, as connectedhomeip's clearEndpointInEventTrigger does
// (src/app/TestEventTriggerDelegate.h:43-47 at 043d5633).
const TestEventTriggerEndpointMask uint64 = 0x0000_FFFF_0000_0000
