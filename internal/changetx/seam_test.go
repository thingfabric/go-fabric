// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/outbox"
)

const (
	byHost    = contract.OriginHostSet
	byCommand = contract.OriginCommand
)

// journal is what the listeners of a [changetx.Changes] and the followers were
// told, in order, on whichever goroutine tells.
type journal struct {
	mu  sync.Mutex
	log []string
}

func journalOf(c *changetx.Changes) *journal {
	j := &journal{}
	changetx.Listen(c, changetx.ChangeView, func(_ context.Context, ch contract.Change) { j.note(change(ch.Origin, ch.Attributes...))() })
	changetx.Listen(c, changetx.ReportView, func(_ context.Context, ch contract.Change) { j.note(report(ch.Origin, ch.Attributes...))() })
	return j
}

func change(o contract.Origin, ids ...datatype.AttributeID) string {
	return fmt.Sprintf("change %v %v", o, ids)
}

func report(o contract.Origin, ids ...datatype.AttributeID) string {
	return fmt.Sprintf("report %v %v", o, ids)
}

func (j *journal) note(s string) func() {
	return func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		j.log = append(j.log, s)
	}
}

// is fails unless the journal was told want since the last call.
func (j *journal) is(t *testing.T, when string, want ...string) {
	t.Helper()
	j.mu.Lock()
	defer j.mu.Unlock()
	if !slices.Equal(j.log, want) {
		t.Errorf("%s: told %q, want %q", when, j.log, want)
	}
	j.log = nil
}

func from(id datatype.AttributeID, before, now any) contract.AttributeValue {
	return contract.AttributeValue{ID: id, New: now, Old: before, HasOld: true}
}

func panics(f func()) (did bool) {
	defer func() { did = recover() != nil }()
	f()
	return false
}

// TestEachViewHearsItsOwn: a change reaches the change listeners with its values,
// ascending whatever order the server gave them in, and the report listeners
// without; no listener has the slices of another, and one that unsubscribed hears
// nothing. No listener at all is no registration.
func TestEachViewHearsItsOwn(t *testing.T) {
	t.Parallel()
	var (
		c        changetx.Changes
		l        sync.Mutex
		changes  []contract.Change
		reported []contract.Change
	)
	changetx.Listen(&c, changetx.BothViews, nil)()
	spoil := changetx.Listen(&c, changetx.ChangeView, func(_ context.Context, ch contract.Change) {
		ch.Attributes[0], ch.Values[0].New = 99, "spoilt"
	})
	changetx.Listen(&c, changetx.ChangeView, func(_ context.Context, ch contract.Change) { changes = append(changes, ch) })
	stop := changetx.Listen(&c, changetx.ReportView, func(_ context.Context, ch contract.Change) { reported = append(reported, ch) })
	set := func() {
		st := changetx.Lock(&c, &l)
		st.NotifyValues(t.Context(), byHost, []contract.AttributeValue{from(3, "a", "b"), from(1, 1, 2)}, 2)
		st.Unlock()
	}
	set()
	ids := []datatype.AttributeID{1, 2, 3}
	if want := []contract.Change{{Attributes: ids, Origin: byHost, Values: []contract.AttributeValue{from(1, 1, 2), from(3, "a", "b")}}}; !reflect.DeepEqual(changes, want) {
		t.Errorf("the change listener heard %+v, want %+v", changes, want)
	}
	if want := []contract.Change{{Attributes: ids, Origin: byHost}}; !reflect.DeepEqual(reported, want) {
		t.Errorf("the report listener heard %+v, want %+v", reported, want)
	}
	spoil()
	stop()
	set()
	if len(changes) != 2 || len(reported) != 1 {
		t.Errorf("after the report listener left: %d changes and %d reports, want 2 and 1", len(changes), len(reported))
	}
}

// TestValuesOutOfOrderAreSorted: with every attribute stated, and none beside
// them, the order of a [contract.Change] is still the ids'.
func TestValuesOutOfOrderAreSorted(t *testing.T) {
	t.Parallel()
	got := changetx.Change(byHost, []contract.AttributeValue{from(3, 0, 1), from(1, 0, 1)}, nil)
	want := contract.Change{Attributes: []datatype.AttributeID{1, 3}, Origin: byHost, Values: []contract.AttributeValue{from(1, 0, 1), from(3, 0, 1)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Change = %+v, want %+v", got, want)
	}
}

// TestAHoldTellsWhenItEnds: what is stored in a hold is told by its Unlock, in the
// order queued. The hold of [changetx.Lock] has released its lock by then, so that a
// listener can read the server; that of [changetx.Locked] leaves the lock to
// the one who took it. A hold that ended takes nothing more: its place in the order
// of the stores is gone.
func TestAHoldTellsWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		var c changetx.Changes
		var l sync.Mutex
		free := false
		changetx.Listen(&c, changetx.ChangeView, func(context.Context, contract.Change) {
			if free = l.TryLock(); free {
				l.Unlock()
			}
		})
		j := journalOf(&c)
		take := changetx.Lock
		if !own {
			l.Lock()
			take = changetx.Locked
		}
		st := take(&c, &l)
		st.ChangedValues(t.Context(), byHost, []contract.AttributeValue{from(1, 1, 2)})
		st.Then(j.note("event"))
		st.ReportFrom(t.Context(), byHost, 1)
		j.is(t, "in the hold")
		st.Unlock()
		j.is(t, "after it", change(byHost, 1), "event", report(byHost, 1))
		if free != own {
			t.Errorf("the hold took the lock %t: free while a listener runs %t", own, free)
		}
		if !own {
			l.Unlock()
		}
		if !panics(st.Unlock) || !panics(func() { st.Then(func() {}) }) {
			t.Error("a hold that ended was used again")
		}
		j.is(t, "a hold that ended")
	}
}

// TestAPauseKeepsTheStores: what is stored in a pause is told by the last pause
// that ends, and who settles meanwhile waits for it.
func TestAPauseKeepsTheStores(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c changetx.Changes
		j := journalOf(&c)
		outer, inner := changetx.Pause(&c), changetx.Pause(&c)
		changetx.Tell(t.Context(), &c, byHost, changetx.BothViews, []datatype.AttributeID{2, 1, 2})
		settled := false
		go func() { changetx.Settle(t.Context(), &c); settled = true }()
		inner()
		synctest.Wait()
		j.is(t, "in the outer pause")
		if settled {
			t.Error("Settle returned before the change was told")
		}
		outer()
		synctest.Wait()
		j.is(t, "after both", change(byHost, 1, 2), report(byHost, 1, 2))
		if !settled {
			t.Error("Settle still waits")
		}
	})
}

// TestAPortKeepsTheCommandsOwn: while a host's port runs in a pause, a change made
// with the context it was handed is the command's and waits for its end; one made with
// another is told while the port runs, for it is no business of the command. The
// port's error is the caller's.
func TestAPortKeepsTheCommandsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c changetx.Changes
		j := journalOf(&c)
		tell := func(ctx context.Context, o contract.Origin, id datatype.AttributeID) {
			changetx.Tell(ctx, &c, o, changetx.ChangeView, []datatype.AttributeID{id})
			synctest.Wait()
		}
		refused := errors.New("refused")
		resume := changetx.Pause(&c)
		err := changetx.CallPort(t.Context(), &c, func(ctx context.Context) error {
			tell(ctx, byCommand, 1)
			j.is(t, "the port's own change")
			tell(t.Context(), byHost, 2)
			j.is(t, "another act's", change(byCommand, 1), change(byHost, 2))
			tell(ctx, byCommand, 3)
			return refused
		})
		if err != refused { //nolint:errorlint // the port's error itself
			t.Errorf("CallPort = %v, want the port's error", err)
		}
		tell(t.Context(), byHost, 4)
		j.is(t, "after the port, in the pause")
		resume()
		j.is(t, "after the pause", change(byCommand, 3), change(byHost, 4))
	})
}

// TestTheHoldsOfASetAreOneChange: what the holds of a host set store is told once,
// at its close, from the first value to the last, and what follows it behind it; a
// hold of the set after its close tells by itself.
func TestTheHoldsOfASetAreOneChange(t *testing.T) {
	t.Parallel()
	var c changetx.Changes
	var l sync.Mutex
	j := journalOf(&c)
	var values []contract.AttributeValue
	changetx.Listen(&c, changetx.ChangeView, func(_ context.Context, ch contract.Change) { values = ch.Values })
	tx := changetx.Begin(t.Context(), &c)
	st := tx.Lock(&l)
	st.NotifyValues(t.Context(), byHost, []contract.AttributeValue{from(1, "a", "b")})
	st.Unlock()
	l.Lock()
	st = tx.Locked(&l)
	st.NotifyValues(t.Context(), byHost, []contract.AttributeValue{from(1, "b", "c")})
	st.Then(j.note("event"))
	st.Unlock()
	l.Unlock()
	j.is(t, "in the set")
	tx.Close()
	j.is(t, "after it", change(byHost, 1), report(byHost, 1), "event")
	if want := []contract.AttributeValue{from(1, "a", "c")}; !reflect.DeepEqual(values, want) {
		t.Errorf("the change states %+v, want %+v", values, want)
	}
	st = tx.Lock(&l)
	st.NotifyValues(t.Context(), byHost, []contract.AttributeValue{from(1, "c", "d")})
	st.Then(j.note("late event"))
	st.Unlock()
	j.is(t, "after the close", change(byHost, 1), report(byHost, 1), "late event")
}

// TestWhatAWriteWithholdsStaysApart: changes stored while a controller's write is
// open are not one act: each is told by itself at the close, with its own origin, also
// two in a row of one origin.
func TestWhatAWriteWithholdsStaysApart(t *testing.T) {
	t.Parallel()
	var c changetx.Changes
	var l sync.Mutex
	j := journalOf(&c)
	tx := changetx.Withhold(&c)
	for i, o := range []contract.Origin{byHost, byHost, byCommand} {
		st := tx.Lock(&l)
		st.ChangedValues(t.Context(), o, []contract.AttributeValue{from(1, i, i+1)})
		st.Unlock()
	}
	j.is(t, "in the write")
	tx.Close()
	j.is(t, "after it", change(byHost, 1), change(byHost, 1), change(byCommand, 1))
}

// TestALateListenerLosesNoValue: changes beyond what waits for a listener that does
// not return become one, from the first value to the last, of no origin when theirs
// differ, and with the attributes that were told without a value. The listener beside
// it hears each.
func TestALateListenerLosesNoValue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c changetx.Changes
		var l sync.Mutex
		letGo := make(chan struct{})
		var late []contract.Change
		changetx.Listen(&c, changetx.ChangeView, func(_ context.Context, ch contract.Change) {
			<-letGo
			late = append(late, ch)
		})
		heard := 0
		changetx.Listen(&c, changetx.ChangeView, func(context.Context, contract.Change) { heard++ })
		store := func(o contract.Origin, before, now int) {
			st := changetx.Lock(&c, &l)
			st.ChangedValues(t.Context(), o, []contract.AttributeValue{from(1, before, now)})
			st.Unlock()
		}
		const all = 1 + outbox.LaneBound + 1
		for i := range all {
			store(byHost, i, i+1)
		}
		store(byCommand, all, all+1)
		changetx.Tell(t.Context(), &c, byCommand, changetx.ChangeView, []datatype.AttributeID{2})
		if heard != all+2 {
			t.Errorf("the other listener heard %d changes, want %d", heard, all+2)
		}
		close(letGo)
		synctest.Wait()
		if len(late) != 1+outbox.LaneBound {
			t.Fatalf("the late listener heard %d changes, want %d", len(late), 1+outbox.LaneBound)
		}
		last := late[outbox.LaneBound]
		want := contract.Change{
			Attributes: []datatype.AttributeID{1, 2}, Origin: contract.OriginUnknown,
			Values: []contract.AttributeValue{from(1, outbox.LaneBound, all+1)},
		}
		if !reflect.DeepEqual(last, want) {
			t.Errorf("the last is %+v, want %+v", last, want)
		}
	})
}
