// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package cluster_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
)

// recorder records the calls of a change and a report listener of an
// [cluster.AttributeChanges], in order.
type recorder struct{ calls []string }

func listen(c *cluster.AttributeChanges) *recorder {
	r := &recorder{}
	c.OnAttributeChange(func(ch contract.Change) {
		r.calls = append(r.calls, fmt.Sprintf("change %v %v", ch.Origin, ch.Attributes))
	})
	c.OnAttributeReport(func(ch contract.Change) {
		r.calls = append(r.calls, fmt.Sprintf("report %v %v", ch.Origin, ch.Attributes))
	})
	return r
}

func (r *recorder) take() []string { out := r.calls; r.calls = nil; return out }

// TestCommitTellsOneChange: the notifications inside a commit window reach
// the change listeners as one change — the union, ascending, each id
// once — and then the report listeners as one of theirs; a quieter's
// ChangedFrom without its report goes to the change listeners alone.
func TestCommitTellsOneChange(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	err := c.Commit(func() error {
		c.NotifyFrom(contract.OriginHostSet, 17, 3)
		c.ChangedFrom(contract.OriginHostSet, 0)
		c.NotifyFrom(contract.OriginHostSet, 3)
		if got := r.take(); len(got) != 0 {
			t.Errorf("told %v inside the window", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := contract.OriginHostSet
	want := []string{fmt.Sprintf("change %v [0 3 17]", h), fmt.Sprintf("report %v [3 17]", h)}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	c.NotifyFrom(h, 5)
	if got := r.take(); len(got) != 2 {
		t.Errorf("after the window a notification is told at once, got %v", got)
	}
}

// TestCommitNestsAndGroupsByOrigin: a Commit inside an open one joins it
// and the outermost tells; a notification of another origin is a change
// of its own, told after the first origin's in the same order — changes
// first, then reports.
func TestCommitNestsAndGroupsByOrigin(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	h, cmd := contract.OriginHostSet, contract.OriginCommand
	_ = c.Commit(func() error {
		c.NotifyFrom(h, 2)
		_ = c.Commit(func() error {
			c.NotifyFrom(cmd, 9)
			c.ReportFrom(h, 1)
			return nil
		})
		if got := r.take(); len(got) != 0 {
			t.Errorf("the inner Commit told %v", got)
		}
		return nil
	})
	want := []string{
		fmt.Sprintf("change %v [2]", h), fmt.Sprintf("change %v [9]", cmd),
		fmt.Sprintf("report %v [1 2]", h), fmt.Sprintf("report %v [9]", cmd),
	}
	if got := r.take(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
}

// TestCommitEmptyErrorAndPanic: an empty window tells nobody, a window of
// a report alone tells the report listeners alone; fn's error
// is returned and what it notified is told; a panic in fn closes the
// window, tells what was collected and goes on.
func TestCommitEmptyErrorAndPanic(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	r := listen(&c)
	if err := c.Commit(func() error { return nil }); err != nil || len(r.take()) != 0 {
		t.Errorf("an empty commit returned %v or told something", err)
	}
	if err := c.Commit(func() error { c.ReportFrom(contract.OriginHostSet, 7); return nil }); err != nil {
		t.Fatal(err)
	}
	if got, want := r.take(), []string{fmt.Sprintf("report %v [7]", contract.OriginHostSet)}; !slices.Equal(got, want) {
		t.Errorf("a commit of a report alone told %v, want %v", got, want)
	}
	boom := errors.New("boom")
	if err := c.Commit(func() error { c.NotifyFrom(contract.OriginHostSet, 1); return boom }); !errors.Is(err, boom) {
		t.Errorf("Commit returned %v, want fn's error", err)
	}
	if got := r.take(); len(got) != 2 {
		t.Errorf("a failed fn's notification told %v, want a change and a report", got)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on")
			}
		}()
		_ = c.Commit(func() error {
			c.NotifyFrom(contract.OriginHostSet, 4)
			panic("fn")
		})
	}()
	if got := r.take(); len(got) != 2 {
		t.Errorf("the panicking commit told %v, want a change and a report", got)
	}
	c.NotifyFrom(contract.OriginHostSet, 6)
	if got := r.take(); len(got) != 2 {
		t.Errorf("after the panic the window stayed open: %v", got)
	}
}
