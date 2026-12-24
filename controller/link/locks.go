// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// nodeLocks lets one operation at a time work on what it guards of a node.
// The zero value is ready.
type nodeLocks struct {
	mu   sync.Mutex
	held map[datatype.NodeID]*nodeLock
}

type nodeLock struct {
	// sem holds one token while an operation has the node.
	sem chan struct{}
	// users are the operations that have the node or wait for it; under
	// nodeLocks.mu. At none the lock is forgotten.
	users int
}

// acquire waits until no other operation has one of nodes, and takes them
// all; release gives them back. Every caller takes them in ascending order,
// so two that want the same nodes do not wait for each other. It calls
// waiting with a node before it blocks on it. When ctx ends first it returns
// ctx's error, the node it waited for, and holds none; it holds none either
// when waiting panics.
func (l *nodeLocks) acquire(ctx context.Context, nodes []datatype.NodeID, waiting func(datatype.NodeID)) (release func(), waited datatype.NodeID, err error) {
	nodes = slices.Clone(nodes)
	slices.Sort(nodes)
	nodes = slices.Compact(nodes)
	taken := 0
	free := func() {
		for _, id := range nodes[:taken] {
			<-l.use(id).sem
			l.leave(id, 2)
		}
	}
	all := false
	defer func() { // not taken all: ctx ended, or waiting panicked
		if !all {
			if taken < len(nodes) {
				l.leave(nodes[taken], 1)
			}
			free()
		}
	}()
	for ; taken < len(nodes); taken++ {
		id := nodes[taken]
		k := l.use(id)
		select {
		case k.sem <- struct{}{}:
			continue
		default:
		}
		waiting(id)
		select {
		case k.sem <- struct{}{}:
		case <-ctx.Done():
			return nil, id, ctx.Err()
		}
	}
	all = true
	return free, 0, nil
}

// use is the lock of id, with one more user.
func (l *nodeLocks) use(id datatype.NodeID) *nodeLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.held[id]
	if k == nil {
		k = &nodeLock{sem: make(chan struct{}, 1)}
		if l.held == nil {
			l.held = map[datatype.NodeID]*nodeLock{}
		}
		l.held[id] = k
	}
	k.users++
	return k
}

// leave takes n users off the lock of id.
func (l *nodeLocks) leave(id datatype.NodeID, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.held[id]
	if k.users -= n; k.users == 0 {
		delete(l.held, id)
	}
}
