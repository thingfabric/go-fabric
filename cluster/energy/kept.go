// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// keptObservers are those a server tells of a change of its kept state
// ([contract.StateKeeper]).
type keptObservers struct {
	mu   sync.Mutex
	next uint64
	fns  map[uint64]func(ctx context.Context)
}

// observe implements OnMatterKeptState.
func (o *keptObservers) observe(fn func(ctx context.Context)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fns == nil {
		o.fns = map[uint64]func(context.Context){}
	}
	id := o.next
	o.next++
	o.fns[id] = fn
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.fns, id)
	}
}

// tell calls the observers. The caller holds no lock: each reads the state.
func (o *keptObservers) tell(ctx context.Context) {
	o.mu.Lock()
	tell := make([]func(context.Context), 0, len(o.fns))
	for _, id := range slices.Sorted(maps.Keys(o.fns)) {
		tell = append(tell, o.fns[id])
	}
	o.mu.Unlock()
	for _, fn := range tell {
		fn(ctx)
	}
}

// encodeKept is v as the store keeps it, empty for the zero value.
func encodeKept[T comparable](v T) string {
	var none T
	if v == none {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil { // fields of numbers and flags
		return ""
	}
	return string(b)
}

// decodeKept reads what encodeKept wrote.
func decodeKept[T comparable](state string) (v T, err error) {
	if state == "" {
		return v, nil
	}
	if err := json.Unmarshal([]byte(state), &v); err != nil {
		var none T
		return none, fmt.Errorf("energy: the kept state: %w", err)
	}
	return v, nil
}
