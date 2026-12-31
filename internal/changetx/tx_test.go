// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// recorder records the calls of a change and a report listener of a
// [cluster.AttributeChanges], and the hooks of a Tx, in order.
type recorder struct{ calls []string }

func listen(c *cluster.AttributeChanges) *recorder {
	r := &recorder{}
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) {
		r.calls = append(r.calls, fmt.Sprintf("change %v %v", ch.Origin, ch.Attributes))
	})
	c.OnAttributeReport(func(_ context.Context, ch contract.Change) {
		r.calls = append(r.calls, fmt.Sprintf("report %v %v", ch.Origin, ch.Attributes))
	})
	return r
}

func (r *recorder) note(s string) func() { return func() { r.calls = append(r.calls, s) } }

func (r *recorder) take() []string { out := r.calls; r.calls = nil; return out }

// TestCloseTellsOneChange: what a Tx collects reaches the change listeners
// as one change — the union, ascending, each id once — and then the report
// listeners as one of theirs; the Before functions run first, once per
// key, the After functions last. A quieter's change without its
// report goes to the change listeners alone.
func TestCloseTellsOneChange(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	h := contract.OriginHostSet
	tx := changetx.Begin(context.Background(), &c)
	if !tx.Collects(&c) || tx.Collects(&cluster.AttributeChanges{}) {
		t.Error("Collects: want true for its own listener set alone")
	}
	tx.NotifyUnstated(context.Background(), h, 17, 3)
	tx.ChangedUnstated(context.Background(), h, 0)
	tx.NotifyUnstated(context.Background(), h, 3)
	tx.NotifyUnstated(context.Background(), h)
	tx.Before("srv", r.note("advance"))
	tx.Before("srv", r.note("advance again"))
	tx.After(r.note("throttle"))
	if got := r.take(); len(got) != 0 {
		t.Errorf("told %v before the close", got)
	}
	tx.Close()
	want := []string{"advance", fmt.Sprintf("change %v [0 3 17]", h), fmt.Sprintf("report %v [3 17]", h), "throttle"}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	tx.Close()
	if tx.Collects(&c) {
		t.Error("a closed Tx still collects")
	}
	// A closed Tx — one a setter wrongly kept — tells at once.
	tx.NotifyUnstated(context.Background(), h, 5)
	tx.Before("srv", r.note("late advance"))
	tx.After(r.note("late throttle"))
	want = []string{fmt.Sprintf("change %v [5]", h), fmt.Sprintf("report %v [5]", h), "late advance", "late throttle"}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("a closed Tx told %v, want %v", got, want)
	}
}

// TestGroupsByOrigin: a notification of another origin is a change of its
// own, in its place: what the first origin changes after it is another one.
// An empty Tx tells nobody, a Tx of a report alone the report listeners alone.
func TestGroupsByOrigin(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	h, cmd := contract.OriginHostSet, contract.OriginCommand
	tx := changetx.Begin(context.Background(), &c)
	tx.NotifyUnstated(context.Background(), h, 2)
	tx.NotifyUnstated(context.Background(), cmd, 9)
	tx.ReportFrom(context.Background(), h, 1)
	tx.Close()
	want := []string{
		fmt.Sprintf("change %v [2]", h), fmt.Sprintf("report %v [2]", h),
		fmt.Sprintf("change %v [9]", cmd), fmt.Sprintf("report %v [9]", cmd),
		fmt.Sprintf("report %v [1]", h),
	}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	changetx.Begin(context.Background(), &c).Close()
	if got := r.take(); len(got) != 0 {
		t.Errorf("an empty Tx told %v", got)
	}
	tx = changetx.Begin(context.Background(), &c)
	tx.ReportFrom(context.Background(), h, 7)
	tx.Close()
	if got, want := r.take(), []string{fmt.Sprintf("report %v [7]", h)}; !slices.Equal(got, want) {
		t.Errorf("a Tx of a report alone told %v, want %v", got, want)
	}
}

// TestNowAndOr: a Now Tx tells everything at once and collects for
// nobody; Or is the given Tx or a Now one; a nil Tx collects for nobody.
func TestNowAndOr(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	h := contract.OriginHostSet
	now := changetx.Or(nil, &c)
	if now.Collects(&c) {
		t.Error("a Now Tx collects")
	}
	now.ChangedUnstated(context.Background(), h, 1)
	now.ReportFrom(context.Background(), h, 2)
	now.Before("k", r.note("advance"))
	now.After(r.note("throttle"))
	now.Close()
	want := []string{fmt.Sprintf("change %v [1]", h), fmt.Sprintf("report %v [2]", h), "advance", "throttle"}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("a Now Tx told %v, want %v", got, want)
	}
	tx := changetx.Begin(context.Background(), &c)
	if changetx.Or(tx, &c) != tx {
		t.Error("Or replaced a Tx it was given")
	}
	var none *changetx.Tx
	if none.Collects(&c) {
		t.Error("a nil Tx collects")
	}
	tx.Close()
}

// TestClosePanicTellsTheRest: a hook that panics does not drop the steps
// after it — the changes, the reports, the After functions — and its panic
// goes on once every step has run; a listener's panic is contained and
// keeps the change from nobody.
func TestClosePanicTellsTheRest(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	h, cmd := contract.OriginHostSet, contract.OriginCommand
	panicked := false
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) {
		if ch.Origin == h && !panicked {
			panicked = true
			panic("listener")
		}
	})
	r := listen(&c)
	tx := changetx.Begin(context.Background(), &c)
	tx.NotifyUnstated(context.Background(), h, 1)
	tx.NotifyUnstated(context.Background(), cmd, 2)
	tx.Before("k", func() { panic("hook") })
	tx.After(r.note("throttle"))
	func() {
		defer func() {
			if p := recover(); p != "hook" {
				t.Errorf("Close raised %v, want the hook's panic", p)
			}
		}()
		tx.Close()
	}()
	want := []string{
		fmt.Sprintf("change %v [1]", h), fmt.Sprintf("report %v [1]", h),
		fmt.Sprintf("change %v [2]", cmd), fmt.Sprintf("report %v [2]", cmd), "throttle",
	}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
}

// TestAFollowersPanicIsContained: a panic of a Then call or of an After function
// ends there: the goroutine that tells, whose change it need not be, goes on, and
// so do the changes behind it.
func TestAFollowersPanicIsContained(t *testing.T) {
	t.Parallel()
	var (
		c  cluster.AttributeChanges
		mu sync.Mutex
	)
	r := listen(&c)
	st := c.Lock(&mu)
	st.Then(func() { panic("then") })
	st.Then(r.note("behind"))
	st.Unlock()
	tx := changetx.Begin(context.Background(), &c)
	tx.After(func() { panic("after") })
	tx.After(r.note("behind too"))
	tx.Close()
	tx.After(func() { panic("after the close") })
	if got, want := r.take(), []string{"behind", "behind too"}; !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
}
