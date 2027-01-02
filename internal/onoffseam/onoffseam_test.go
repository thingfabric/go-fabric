// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoffseam_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/onoffseam"
)

// TestTakeHoldsForOneSwitch: the call in the Sink's place is found once, by
// the switch it was made for; what follows from that switch, and a host call
// under its context, do not find it.
func TestTakeHoldsForOneSwitch(t *testing.T) {
	t.Parallel()
	if _, d := onoffseam.Take(t.Context()); d != nil {
		t.Errorf("a call on a plain context: %v", d)
	}
	answer := errors.New("the device's")
	ctx := onoffseam.With(t.Context(), func(context.Context) error { return answer })
	if _, d := onoffseam.Take(hostcall.Enter(ctx)); d != nil {
		t.Error("a host call finds the module's device")
	}
	rest, d := onoffseam.Take(ctx)
	if d == nil || !errors.Is(d.Call(rest), answer) {
		t.Fatalf("Take = %v, want the call put on the context", d)
	}
	if _, again := onoffseam.Take(rest); again != nil {
		t.Error("the call is found a second time")
	}
}

// TestAuthorOfASwitch: a switch names who made it; a host call under its
// context does not.
func TestAuthorOfASwitch(t *testing.T) {
	t.Parallel()
	ctx := onoffseam.WithAuthor(t.Context(), "level")
	if onoffseam.AuthorOf(ctx) != "level" || onoffseam.AuthorOf(t.Context()) != nil || onoffseam.AuthorOf(hostcall.Enter(ctx)) != nil {
		t.Error("the author is the switch's alone")
	}
}

// TestThenHoldsForOneSwitch: what a switch is asked with is found once, by that
// switch, and says whether it was asked. A host call under its context does not
// find it.
func TestThenHoldsForOneSwitch(t *testing.T) {
	t.Parallel()
	if _, none := onoffseam.TakeThen(t.Context()); none != nil || none.Asked() {
		t.Errorf("a question on a plain context: %v", none)
	}
	answer := errors.New("the writer's")
	ctx, then := onoffseam.WithThen(t.Context(), func(context.Context) error { return answer })
	if onoffseam.ThenOf(hostcall.Enter(ctx)) != nil {
		t.Error("a host call finds the module's question")
	}
	rest, taken := onoffseam.TakeThen(ctx)
	if taken != then || then.Asked() || onoffseam.ThenOf(rest) != nil {
		t.Fatalf("TakeThen = %v, asked %t; want the question put on the context, once", taken, then.Asked())
	}
	if !errors.Is(taken.Ask(rest), answer) || !then.Asked() {
		t.Error("the question is not asked")
	}
}

// TestTakeBackIsBoundedByItsOwnLimit: switching back outlives the command's context and
// ends after TakeBackLimit; what the host answers is the answer, a panic an error that
// carries it.
func TestTakeBackIsBoundedByItsOwnLimit(t *testing.T) {
	t.Parallel()
	type key struct{}
	ended, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "kept"))
	cancel()
	clk := clocktest.New(time.Unix(1000, 0))
	err := onoffseam.TakeBack(ended, clk, func(ctx context.Context) error {
		if ctx.Err() != nil || ctx.Value(key{}) != "kept" {
			t.Errorf("context ended %v, value %v; want the command's values alone", ctx.Err(), ctx.Value(key{}))
		}
		clk.Advance(onoffseam.TakeBackLimit)
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a host that does not answer: %v, want the limit", err)
	}
	if err := onoffseam.TakeBack(ended, clk, func(context.Context) error { return nil }); err != nil {
		t.Errorf("a host that switches back: %v", err)
	}
	if err := onoffseam.TakeBack(ended, clk, func(context.Context) error { panic("broken") }); !observe.Panicked(err) {
		t.Errorf("a host that panics: %v, want its panic", err)
	}
}

// TestStaysNamesBothAndKeepsThePanic: a switch that stays answers the refusal, with why
// it was not taken back; the panic of either is carried on.
func TestStaysNamesBothAndKeepsThePanic(t *testing.T) {
	t.Parallel()
	refusal, back := errors.New("no such level"), errors.New("stuck")
	broken := observe.Caught(func() error { panic("broken") })
	for name, tc := range map[string]struct {
		refusal, back, is error
		panicked          bool
	}{
		"two errors":              {refusal, back, refusal, false},
		"a panic switching back":  {refusal, broken, broken, true},
		"a panic as the refusal":  {broken, back, broken, true},
		"a panic as both of them": {broken, broken, broken, true},
	} {
		err := onoffseam.Stays(tc.refusal, tc.back)
		if !errors.Is(err, tc.is) || observe.Panicked(err) != tc.panicked ||
			!strings.Contains(err.Error(), tc.refusal.Error()) || !strings.Contains(err.Error(), tc.back.Error()) {
			t.Errorf("%s: %v, panicked %t", name, err, observe.Panicked(err))
		}
	}
}
