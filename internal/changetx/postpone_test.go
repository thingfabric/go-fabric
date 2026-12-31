// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx_test

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// tellUnder tells one change of c under ctx.
func tellUnder(ctx context.Context, c *changetx.Changes, o contract.Origin, id datatype.AttributeID) {
	changetx.Tell(ctx, c, o, changetx.ChangeView, []datatype.AttributeID{id})
}

// TestPostponedServersTellTogether: every server that changes under the context
// waits for the one tell, one that does not change under it waits for nothing, and
// neither does a host's own change under it or a change after the tell.
func TestPostponedServersTellTogether(t *testing.T) {
	t.Parallel()
	var a, b, other changetx.Changes
	ja, jb, jo := journalOf(&a), journalOf(&b), journalOf(&other)
	held, tell := changetx.Postpone(t.Context())
	tellUnder(held, &a, byCommand, 1)
	tellUnder(held, &a, byCommand, 2)
	tellUnder(held, &b, byCommand, 3)
	tellUnder(t.Context(), &other, byHost, 4)
	tellUnder(hostcall.Enter(held), &other, byHost, 5)
	ja.is(t, "before the tell")
	jb.is(t, "before the tell")
	jo.is(t, "a server nothing postponed", change(byHost, 4), change(byHost, 5))
	tell()
	ja.is(t, "after the tell", change(byCommand, 1), change(byCommand, 2))
	jb.is(t, "after the tell", change(byCommand, 3))
	tellUnder(held, &b, byCommand, 6)
	jb.is(t, "a later change under the context", change(byCommand, 6))
	tellUnder(nil, &b, byHost, 7) //nolint:staticcheck // a change may have no context
	jb.is(t, "a change without a context", change(byHost, 7))
}

// TestAPostponedServersListenerHoldsNoOther: while a listener of the first server
// blocks the tell, another server's changes are told by whoever comes next.
func TestAPostponedServersListenerHoldsNoOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var a, b changetx.Changes
		release := make(chan struct{})
		changetx.Listen(&a, changetx.ChangeView, func(context.Context, contract.Change) { <-release })
		jb := journalOf(&b)
		held, tell := changetx.Postpone(t.Context())
		tellUnder(held, &a, byCommand, 1)
		tellUnder(held, &b, byCommand, 2)
		go tell()
		synctest.Wait()
		tellUnder(t.Context(), &b, byHost, 3)
		jb.is(t, "beside the blocked listener", change(byCommand, 2), change(byHost, 3))
		close(release)
	})
}
