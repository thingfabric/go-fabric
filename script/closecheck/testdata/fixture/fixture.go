// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture is the closecheck guard's negative case.
package fixture

import (
	"context"
	"sync"
)

// Unbounded starts a goroutine and closes without a context: flagged.
type Unbounded struct{ wg sync.WaitGroup }

func (u *Unbounded) Start() {
	u.wg.Add(1)
	run := func() { go u.wg.Done() }
	run()
}

func (u *Unbounded) Close() { u.wg.Wait() }

// Bounded starts one and closes with a context: passes.
type Bounded struct{ done chan struct{} }

func (b *Bounded) Start() { go close(b.done) }

func (b *Bounded) Close(ctx context.Context) error {
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Handle starts nothing: its Close needs no context.
type Handle struct{}

func (Handle) Close() error { return nil }

// Spawn is a function, not a type's method: not judged.
func Spawn() { go func() {}() }
