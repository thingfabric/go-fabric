// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// ChainServer is the server [ChangesFormAChain] measures.
type ChainServer interface {
	contract.AttributeChangeNotifier
	contract.ChangeSettler
	MatterRead(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool)
}

// chainActs are the changes each of the two goroutines makes in a round.
const chainActs = 10

// ChangesFormAChain is a guard: the changes of srv are told in the order they
// were stored, with the values of their store. In each of rounds two goroutines
// change srv at the same time, each by calling act chainActs times with numbers
// no other call gets. After the round every old value a change stated for an
// attribute was the new value of the change of it told before — the value read
// before the first round for the first one —, and the last new value is the one
// srv holds.
//
// A change told out of order, or with a value read outside the hold that stored
// it, breaks the chain only when the goroutines meet there, so the guard finds it
// in some rounds; it accepts none. Attributes a change does not state are no part
// of it; it fails when nothing was stated.
func ChangesFormAChain(tb testing.TB, name string, srv ChainServer, rounds int, act func(i int)) {
	tb.Helper()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var (
		mu     sync.Mutex
		told   int
		broken int
		held   = map[datatype.AttributeID]any{}
		first  string
	)
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		defer mu.Unlock()
		for _, v := range c.Values {
			if last, ok := held[v.ID]; ok && v.HasOld && !reflect.DeepEqual(v.Old, last) {
				broken++
				if first == "" {
					first = Show(contract.Change{Values: []contract.AttributeValue{{ID: v.ID, New: last}}}, c)
				}
			}
			held[v.ID] = v.New
			told++
		}
	})()
	stale := 0
	for round := range rounds {
		start := make(chan struct{})
		var both sync.WaitGroup
		for g := range 2 {
			both.Go(func() {
				<-start
				for k := range chainActs {
					act(2*(round*chainActs+k) + g)
				}
			})
		}
		close(start)
		both.Wait()
		srv.SettleChanges(ctx)
		mu.Lock()
		for id, last := range held {
			if now, _ := srv.MatterRead(ctx, id); !reflect.DeepEqual(now, last) {
				stale++
				if first == "" {
					first = Show(contract.Change{Values: []contract.AttributeValue{{ID: id, New: now, Old: last, HasOld: true}}})
				}
				held[id] = now
			}
		}
		mu.Unlock()
	}
	if told == 0 {
		tb.Fatalf("%s: no change stated a value: nothing was measured", name)
	}
	if broken+stale > 0 {
		tb.Errorf("%s: %d of %d changes told were not from the value of the one before, and after %d of %d rounds the last value told was not the one held; the first:%s", name, broken, told, stale, rounds, first)
	}
}
