// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
)

// TestFollowLevelKeepsTheChanges: what switches while an operation of LevelControl
// runs is told at its end, and not from inside it, where a listener that calls
// LevelControl back would wait for the operation. While the operation is in a host's
// port, a switch that is not the operation's is told at once, whatever time the port
// takes, and the port's error is the operation's.
func TestFollowLevelKeepsTheChanges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, 0, onoffdef.Patch{})
		var told []any
		f.srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if v, ok := c.Value(onoffdef.AttrOnOff); ok {
				told = append(told, v)
			}
		})
		is := func(when string, want ...any) {
			t.Helper()
			synctest.Wait()
			if !slices.Equal(told, want) {
				t.Errorf("%s: told %v, want %v", when, told, want)
			}
		}
		done := f.srv.FollowLevel()
		f.srv.Set(t.Context(), true)
		is("in the operation")
		refused := errors.New("refused")
		if err := f.srv.CallLevelPort(t.Context(), func(ctx context.Context) error {
			f.srv.Set(ctx, false)
			is("the operation's own switch in the port")
			f.srv.Set(t.Context(), true)
			is("another's", true, false, true)
			return refused
		}); !errors.Is(err, refused) {
			t.Errorf("CallLevelPort = %v, want the port's error", err)
		}
		f.srv.Set(t.Context(), false)
		is("after the port", true, false, true)
		done()
		is("after the operation", true, false, true, false)
	})
}
