// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// counter is a server of one or two attributes, stored in a hold of its lock.
type counter struct {
	cluster.AttributeChanges
	mu     sync.Mutex
	values [2]int
}

// set stores v for the attribute id and tells it through tx, nil outside a host
// set.
func (c *counter) set(ctx context.Context, tx *changetx.Tx, id datatype.AttributeID, v int) {
	st := changetx.Or(tx, c).Lock(&c.mu)
	defer st.Unlock()
	old := c.values[id]
	c.values[id] = v
	st.NotifyValues(ctx, contract.OriginHostSet, []contract.AttributeValue{{ID: id, New: v, Old: old, HasOld: true}})
}

// told records the changes of c as "attribute: old>new".
type told struct {
	mu   sync.Mutex
	list []string
}

func (l *told) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, s)
}

func (l *told) change(c contract.Change) {
	parts := make([]string, 0, len(c.Values))
	for _, v := range c.Values {
		parts = append(parts, fmt.Sprintf("%d:%v>%v", v.ID, v.Old, v.New))
	}
	l.add(strings.Join(parts, " "))
}

func (l *told) is(t *testing.T, want ...string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Equal(l.list, want) {
		t.Errorf("told %q, want %q", l.list, want)
	}
}

// TestAStoreIsLeftToTheOneTelling: while a listener holds up one change, another
// goroutine stores the next and returns; the first tells both in order. A
// settling caller waits for them, or until its context ends.
func TestAStoreIsLeftToTheOneTelling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c counter
		var l told
		blocked := make(chan struct{})
		c.OnAttributeChange(func(_ context.Context, ch contract.Change) {
			if ch.Values[0].New == 1 {
				<-blocked
			}
			l.change(ch)
		})
		go c.set(t.Context(), nil, 0, 1)
		synctest.Wait()
		c.set(t.Context(), nil, 0, 2) // returns although the listener is blocked
		l.is(t)
		ctx, cancel := context.WithCancel(t.Context())
		settled := false
		go func() { c.SettleChanges(t.Context()); settled = true }()
		go func() { c.SettleChanges(ctx); l.add("gave up") }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		l.is(t, "gave up")
		if settled {
			t.Error("SettleChanges returned before the changes were told")
		}
		close(blocked)
		synctest.Wait()
		l.is(t, "gave up", "0:0>1", "0:1>2")
		if !settled {
			t.Error("SettleChanges still waits after the changes were told")
		}
	})
}

// TestPausedChangesWaitForTheTurn: what is stored while the server's changes are
// paused, a host set and what other goroutines store included, is told when the
// last pause ends, in the order of the stores.
func TestPausedChangesWaitForTheTurn(t *testing.T) {
	t.Parallel()
	var c counter
	var l told
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) { l.change(ch) })
	command, step := c.PauseChanges(), c.PauseChanges()
	tx := changetx.Begin(t.Context(), &c)
	c.set(t.Context(), tx, 0, 1)
	tx.Close()
	var wg sync.WaitGroup
	wg.Go(func() { c.set(context.Background(), nil, 1, 5) })
	wg.Wait()
	command()
	l.is(t)
	step()
	l.is(t, "0:0>1", "1:0>5")
	c.set(t.Context(), nil, 0, 2)
	l.is(t, "0:0>1", "1:0>5", "0:1>2")
}

// TestAListenerMayChangeTheServer: a listener that sets the server that tells
// it, and another one that sets the first in turn, does not wait: every listener
// hears its change after the one it was told, in the order of the stores.
func TestAListenerMayChangeTheServer(t *testing.T) {
	t.Parallel()
	var a, b counter
	var first, second, other told
	a.OnAttributeChange(func(ctx context.Context, ch contract.Change) {
		first.change(ch)
		if ch.Values[0].New == 1 {
			a.set(ctx, nil, 0, 2)
			b.set(ctx, nil, 0, 7)
		}
	})
	a.OnAttributeChange(func(_ context.Context, ch contract.Change) { second.change(ch) })
	b.OnAttributeChange(func(ctx context.Context, ch contract.Change) {
		other.change(ch)
		a.set(ctx, nil, 0, 3)
	})
	a.set(t.Context(), nil, 0, 1)
	first.is(t, "0:0>1", "0:1>2", "0:2>3")
	second.is(t, "0:0>1", "0:1>2", "0:2>3")
	other.is(t, "0:0>7")
}

// TestAHostSetKeepsThePlacesOfItsStores: the stores of a host set are one change
// when nothing came between them, and two around what another goroutine stored
// there. The version advances once, before any of it is told.
func TestAHostSetKeepsThePlacesOfItsStores(t *testing.T) {
	t.Parallel()
	for _, contended := range []bool{false, true} {
		var c counter
		var l told
		c.OnAttributeChange(func(_ context.Context, ch contract.Change) { l.change(ch) })
		tx := changetx.Begin(t.Context(), &c)
		tx.Before(&c, func() { l.add("version") })
		c.set(t.Context(), tx, 0, 1)
		if contended {
			done := make(chan struct{})
			go func() { defer close(done); c.set(t.Context(), nil, 0, 5) }()
			<-done
		}
		c.set(t.Context(), tx, 0, 2)
		c.set(t.Context(), tx, 1, 9)
		l.is(t)
		tx.Close()
		if contended {
			l.is(t, "version", "0:0>1", "0:1>5", "0:5>2 1:0>9")
		} else {
			l.is(t, "version", "0:0>2 1:0>9")
		}
	}
}

// TestThenKeepsItsPlace: a call queued in a hold runs behind the change of the
// hold and ahead of the next one, with the lock free; a report stands where it
// was queued.
func TestThenKeepsItsPlace(t *testing.T) {
	t.Parallel()
	var c counter
	var l told
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) { l.change(ch) })
	c.OnAttributeReport(func(_ context.Context, ch contract.Change) { l.add(fmt.Sprintf("report %v", ch.Attributes)) })
	st := c.Lock(&c.mu)
	st.ChangedValues(t.Context(), contract.OriginHostSet, []contract.AttributeValue{{ID: 0, New: 1, Old: 0, HasOld: true}})
	st.Then(func() { c.set(t.Context(), nil, 0, 2); l.add("event") })
	st.ReportFrom(t.Context(), contract.OriginHostSet, 0)
	l.is(t)
	st.Unlock()
	l.is(t, "0:0>1", "event", "report [0]", "0:0>2", "report [0]")
}

// TestAHoldEndsWithUnlock: nothing is told through a hold that ended.
func TestAHoldEndsWithUnlock(t *testing.T) {
	t.Parallel()
	var c counter
	st := c.Lock(&c.mu)
	st.Unlock()
	for name, use := range map[string]func(){
		"NotifyValues":  func() { st.NotifyValues(t.Context(), contract.OriginHostSet, nil, 1) },
		"ChangedValues": func() { st.ChangedValues(t.Context(), contract.OriginHostSet, nil, 1) },
		"ReportFrom":    func() { st.ReportFrom(t.Context(), contract.OriginHostSet, 1) },
		"Then":          func() { st.Then(func() {}) },
		"Unlock":        st.Unlock,
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s after Unlock did not panic", name)
				}
			}()
			use()
		}()
	}
}
