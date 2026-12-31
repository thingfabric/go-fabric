// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/hostcall"
)

// TestInCommand holds which context belongs to a running command of a
// server: the one handed out for it, or for a command invoked from it, until
// it ends, and none that was entered as a host call or handed to those told
// of a change.
func TestInCommand(t *testing.T) {
	t.Parallel()
	a, b := new(int), new(int)
	ctx, endA := hostcall.ForCommand(t.Context(), a)
	nested, endB := hostcall.ForCommand(ctx, b)
	for name, c := range map[string]struct {
		ctx  context.Context
		a, b bool
	}{
		"no command":           {t.Context(), false, false},
		"no context":           {nil, false, false},
		"handed out":           {ctx, true, false},
		"from inside another":  {nested, true, true},
		"entered":              {hostcall.Enter(nested), false, false},
		"a set handed on":      {hostcall.EnterSet(nested), true, true},
		"a set in no command":  {hostcall.EnterSet(t.Context()), false, false},
		"handed on, entered":   {hostcall.Enter(hostcall.EnterSet(nested)), false, false},
		"told of a change":     {hostcall.PastCommand(nested), false, false},
		"cancellation dropped": {context.WithoutCancel(ctx), true, false},
	} {
		if gotA, gotB := hostcall.InCommand(c.ctx, a), hostcall.InCommand(c.ctx, b); gotA != c.a || gotB != c.b {
			t.Errorf("%s: %t, %t, want %t, %t", name, gotA, gotB, c.a, c.b)
		}
	}
	endB()
	if hostcall.InCommand(nested, b) || !hostcall.InCommand(nested, a) {
		t.Error("the inner command ended: want the outer one alone")
	}
	endA()
	if hostcall.InCommand(nested, a) {
		t.Error("the outer command ended and still counts")
	}
	if ctx := t.Context(); hostcall.PastCommand(ctx) != ctx {
		t.Error("a context without a command was wrapped")
	}
}

// TestCameFrom holds that a running command is found through every host call the
// context it handed out was entered by, whatever commands these ran, and no longer
// once it ended or for those told of a change.
func TestCameFrom(t *testing.T) {
	t.Parallel()
	a, b := new(int), new(int)
	ctx, endA := hostcall.ForCommand(t.Context(), a)
	entered := hostcall.Enter(ctx)
	within, endB := hostcall.ForCommand(entered, b)
	defer endB()
	nested, endNested := hostcall.ForCommand(ctx, b)
	defer endNested()
	type spanKey struct{}
	for name, c := range map[string]struct {
		ctx  context.Context
		a, b bool
	}{
		"no command":               {t.Context(), false, false},
		"no context":               {nil, false, false},
		"handed out":               {ctx, true, false},
		"entered":                  {entered, true, false},
		"entered under a span":     {hostcall.WithHostValues(entered, context.WithValue(context.Background(), spanKey{}, 1)), true, false},
		"by a command within":      {within, true, true},
		"by a command of the port": {nested, true, true},
		"entered from that":        {hostcall.Enter(within), true, true},
		"a set handed on, entered": {hostcall.Enter(hostcall.EnterSet(within)), true, true},
		"told of a change":         {hostcall.PastCommand(ctx), false, false},
	} {
		if gotA, gotB := hostcall.CameFrom(c.ctx, a), hostcall.CameFrom(c.ctx, b); gotA != c.a || gotB != c.b {
			t.Errorf("%s: %t, %t, want %t, %t", name, gotA, gotB, c.a, c.b)
		}
	}
	if hostcall.InCommand(entered, a) || hostcall.InCommand(within, a) {
		t.Error("an entered host call is a part of the command")
	}
	endA()
	if hostcall.CameFrom(within, a) || !hostcall.CameFrom(within, b) {
		t.Error("the outer command ended: want the inner one alone")
	}
}
