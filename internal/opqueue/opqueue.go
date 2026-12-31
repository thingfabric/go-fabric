// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package opqueue is the queue a cluster server runs its operations in: a
// command, a write, a timer's run, one at a time, in the order they came.
//
// It is a mutex for work that is held over a call of the host, and so for as
// long as the host takes. A sync.Mutex waits without an end; here a wait may
// carry a context ([Queue.LockContext]), and what ends the work of the server
// need not outwait an operation that does not return ([Queue.Close]).
//
// # The order of an endpoint's queues
//
// Some servers of one endpoint call each other from inside an operation. A
// goroutine that holds one of their queues takes only such as come later in
// this list, so that no two of them can wait for each other:
//
//  1. OnOff's recall of the global scene (onoff.Server's recalling), which
//     applies a scene to every server below;
//  2. LevelControl's commands, which switch OnOff, step the engine and move
//     the colour temperature with the level;
//  3. LevelControl's transition engine, whose steps do the same;
//  4. ColorControl's commands;
//  5. ColorControl's transition engine;
//  6. OnOff's commands, writes, countdowns and scene values. Their holder
//     calls the host and the scene table, and no other server of the endpoint.
//
// ScenesManagement holds nothing while it applies a scene, and its table's lock
// is held over no server's operation. The attributes of a server are read
// without its queue, at any place. What a server makes of another's change it
// makes when the change is told, which is after the queue was let go; where the
// telling goroutine may hold a queue of the list, it tries and hands on what it
// cannot take at once (transition.Engine.TryCancelAllAt).
//
// Elsewhere one server of an endpoint calls another in one direction only: the
// camera's transports ask its streams and zones, the Joint Fabric administrator
// its datastore, the Thread border router's diagnostics its management. The
// closure, fan, thermostat and mode clusters call none.
package opqueue

import (
	"context"
	"slices"
	"sync"
)

// Queue is an operation queue; the zero value is free. It must not be copied
// after first use.
type Queue struct {
	mu   sync.Mutex
	held bool
	// waiting are the waits in the order they came; the one whose turn it is
	// is handed the queue by closing its channel.
	waiting []chan struct{}
	// ends is what a [Queue.Close] left to the holder.
	ends []func()
}

// Lock takes the queue, waiting as long as it is held.
func (q *Queue) Lock() {
	if turn := q.enter(); turn != nil {
		<-turn
	}
}

// LockContext takes the queue, waiting until ctx ends at most, whose error it
// then returns. A free queue is taken whatever ctx says: only the wait is
// ctx's.
func (q *Queue) LockContext(ctx context.Context) error {
	turn := q.enter()
	if turn == nil {
		return nil
	}
	select {
	case <-turn:
		return nil
	case <-ctx.Done():
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.Index(q.waiting, turn)
	if i < 0 { // handed over meanwhile
		return nil
	}
	q.waiting = slices.Delete(q.waiting, i, i+1)
	return ctx.Err()
}

// TryLock takes the queue if it is free.
func (q *Queue) TryLock() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.held {
		return false
	}
	q.held = true
	return true
}

// enter takes a free queue and returns nil, or returns the turn to wait for.
func (q *Queue) enter() (turn chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.held {
		q.held = true
		return nil
	}
	turn = make(chan struct{})
	q.waiting = append(q.waiting, turn)
	return turn
}

// Unlock hands the queue to the next wait, after running what a [Queue.Close]
// left to this holder. Unlocking a free queue panics, as a mutex's does.
func (q *Queue) Unlock() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.held {
		panic("opqueue: unlock of a free queue")
	}
	for len(q.ends) > 0 {
		end := q.ends[0]
		q.ends = q.ends[1:]
		q.run(end)
	}
	if len(q.waiting) == 0 {
		q.held = false
		return
	}
	turn := q.waiting[0]
	q.waiting = q.waiting[1:]
	close(turn)
}

// run calls end without the queue's own lock.
func (q *Queue) run(end func()) {
	q.mu.Unlock()
	defer q.mu.Lock()
	end()
}

// Close runs end, which stops what the operations started, as the queue's
// holder. It waits for the running operation until ctx ends at most; then it
// returns ctx's error and leaves end to that operation, which runs it before
// it lets the queue go, so before any later operation begins.
func (q *Queue) Close(ctx context.Context, end func()) error {
	if err := q.LockContext(ctx); err != nil {
		q.mu.Lock()
		if q.held {
			q.ends = append(q.ends, end)
			q.mu.Unlock()
			return err
		}
		q.held = true // let go meanwhile
		q.mu.Unlock()
	}
	defer q.Unlock()
	end()
	return nil
}
