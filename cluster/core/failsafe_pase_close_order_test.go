// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPASESessionsCloseBeforeTheParticipants: once a role rolled the credentials
// back, the PASE sessions are closed, before it goes on with what else it reverts, a
// network driver's work among it; the close runs once, so a session opened
// meanwhile stays. A role that never got there has them closed at its end, one that
// panics too.
func TestPASESessionsCloseBeforeTheParticipants(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		role   func(ctx context.Context, ctl *core.FailSafeControl, note func(string))
		want   []string
		panics bool
	}{
		{name: "credentials, then a participant", role: func(ctx context.Context, ctl *core.FailSafeControl, note func(string)) {
			ctl.RollBackCredentials(ctx, 1)
			note("participant")
		}, want: []string{"closed", "participant"}},
		{name: "no credentials", role: func(_ context.Context, _ *core.FailSafeControl, note func(string)) {
			note("participant")
		}, want: []string{"participant", "closed"}},
		{name: "a panic before the credentials", role: func(context.Context, *core.FailSafeControl, func(string)) {
			panic("host")
		}, want: []string{"closed"}, panics: true},
		{name: "a panic of a participant", role: func(ctx context.Context, ctl *core.FailSafeControl, _ func(string)) {
			ctl.RollBackCredentials(ctx, 1)
			panic("host")
		}, want: []string{"closed"}, panics: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gc := newArmedGencomm(t)
			var got []string
			note := func(s string) { got = append(got, s) }
			gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { note("closed") }))
			gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, _ datatype.FabricIndex) { c.role(ctx, gc.Ctl(), note) })
			func() {
				defer func() {
					if r := recover(); (r != nil) != c.panics {
						t.Errorf("the expiry panicked with %v", r)
					}
				}()
				gc.Ctl().ExpireFailSafe(t.Context())
			}()
			if !slices.Equal(got, c.want) {
				t.Errorf("the expiry ran %q, want %q", got, c.want)
			}
		})
	}
}
