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
	"thingfabric.dev/go-fabric/internal/specbase"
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

// noSetChain are the servers [SetIsOneCommit] measures whose set and its way back
// make no chain, as "*pkg.Type" with the reason.
var noSetChain = map[string]string{
	"*measurement.HeldBooleanState": "StateValue reads null until it is observed and is never set to it; its package's TestChangesFormAChain has it",
	"*switchserver.Server":          "CurrentPosition is the Source's, reported with MarkChanged",
}

// setRounds are the rounds [setsFormAChain] runs: few, for every server with a host
// set has them. The servers with an order of their own have the tables of
// TestChangesFormAChain besides.
const setRounds = 50

// setsFormAChain is [ChangesFormAChain] of a server [SetIsOneCommit] measured: the
// host sets it to values and back to what it read before.
func setsFormAChain(tb testing.TB, name string, srv OneCommitSetter, values, before map[datatype.AttributeID]any) {
	tb.Helper()
	chained, ok := srv.(ChainServer)
	if !ok || noSetChain[name] != "" {
		return
	}
	set := func(to map[datatype.AttributeID]any) error {
		return srv.SetAttributes(context.Background(), specbase.Values(to))
	}
	if err := set(before); err != nil {
		tb.Fatalf("%s: the way back, SetAttributes(%v): %v; give the server a row in TestChangesFormAChain and list it in noSetChain", name, before, err)
	}
	ChangesFormAChain(tb, name, chained, setRounds, func(i int) {
		to := values
		if i/2%2 == 1 {
			to = before
		}
		if err := set(to); err != nil {
			tb.Errorf("%s: SetAttributes(%v): %v", name, to, err)
		}
	})
}
