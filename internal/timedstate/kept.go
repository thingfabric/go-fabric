// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package timedstate

import (
	"context"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/contract"
)

// Taken is a state of the device that a command limited in time, as one server hands
// it to the next: a lock unlocked until its relock, a light on until its timed off.
type Taken struct {
	// Duration is the whole time the state was given, which a start that
	// finds the state still there gives it anew. Zero when it was dropped: the
	// state was seen to end before its time.
	Duration time.Duration
	// Running says that the time was running when the server closed, and
	// Remaining what is left of it: zero or less when it has run out since.
	Running   bool
	Remaining time.Duration
	// Late says that the command which limited the state ended after its server was
	// closed, and so after what the next server had carried out by then.
	Late bool
	// Resumed says that the running time is one a start gave anew, and no command's
	// own: the device's word that the state has ended ends it.
	Resumed bool
}

// Kept is a server's timed state as its [contract.KeptState]. The value stored is the
// whole duration, as [time.Duration] prints it. A start waits for the device's state,
// as the host or the restored attributes give it: a state that still holds then lasts
// the whole duration once more, one that has ended drops it.
type Kept struct {
	State *State
	// Take returns the state of a server that was closed, which keeps nothing of it. A
	// command the device still carries out then, or one that reaches the closed
	// server, limits a state later: until its next start the server runs no time for
	// it but calls late with it, holding no lock.
	Take func(ctx context.Context, late func(ctx context.Context, state Taken)) Taken
	// Continue goes on with a state another server was closed in, or, when it was not
	// Running, waits to start its Duration. A server that has carried out a command
	// since it was made or closed knows better and ignores it, but for a Late one
	// while it limits no state itself.
	Continue func(ctx context.Context, state Taken)
}

// Kind implements [contract.KeptState].
func (Kept) Kind() contract.KeptStateKind { return contract.KeptTimed }

// Value implements [contract.KeptState].
func (k Kept) Value() string { return FormatDuration(k.State.Duration()) }

// OnChange implements [contract.KeptState].
func (k Kept) OnChange(cb func(ctx context.Context)) (unsubscribe func()) { return k.State.Observe(cb) }

// Restore implements [contract.KeptState].
func (k Kept) Restore(ctx context.Context, value string) error {
	d, err := ParseDuration(value)
	if err == nil {
		k.Continue(ctx, Taken{Duration: d})
	}
	return err
}

// Precede implements [contract.KeptState]: the time runs here until the close.
func (Kept) Precede(context.Context, contract.KeptState) {}

// HandOver implements [contract.KeptState]: the successor ends the state when this
// server would have.
func (k Kept) HandOver(ctx context.Context, successor contract.KeptStateSuccessor) {
	give := func(ctx context.Context, state Taken) {
		next, running := successor()
		if next == nil {
			return
		}
		state.Running = state.Running && running
		if n, ok := next.(Kept); ok {
			n.Continue(ctx, state)
		} else if state.Duration > 0 {
			_ = next.Restore(ctx, FormatDuration(state.Duration)) // one that reads none has no use for it
		}
	}
	state := k.Take(ctx, func(ctx context.Context, state Taken) {
		state.Late = true
		give(context.WithoutCancel(ctx), state)
	})
	if state.Running || state.Duration > 0 {
		give(ctx, state)
	}
}

// Leave implements [contract.KeptState]: the time is dropped, and so is one a command
// that outlasted the close still sets.
func (k Kept) Leave(ctx context.Context) { k.Take(ctx, func(context.Context, Taken) {}) }

// Drop implements [contract.KeptState].
func (k Kept) Drop(ctx context.Context) { k.Leave(ctx) }

// FormatDuration is a kept duration as it is stored, empty for none.
func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return d.String()
}

// ParseDuration reads a stored duration.
func ParseDuration(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("timedstate: %q is no duration to keep", value)
	}
	return d, nil
}
