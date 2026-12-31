// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// chainSetter is a fakeSetter that stores and tells in one hold, so its changes
// form a chain; from its set number breaks on, broken changes what it does.
type chainSetter struct {
	fakeSetter
	hold   sync.Mutex
	sets   int
	breaks int
	broken func(*chainSetter) error
}

func (*chainSetter) SettleChanges(context.Context) {}

func (s *chainSetter) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	s.hold.Lock()
	defer s.hold.Unlock()
	if s.sets++; s.broken != nil && s.sets >= s.breaks {
		if err := s.broken(s); err != nil {
			return err
		}
	}
	return s.fakeSetter.SetAttributes(ctx, patch)
}

// newChain is a chainSetter that breaks with broken at its set number breaks.
func newChain(breaks int, broken func(*chainSetter) error) *chainSetter {
	return &chainSetter{fakeSetter: fakeSetter{values: map[datatype.AttributeID]any{1: 0}, fires: 1}, breaks: breaks, broken: broken}
}

// The ways a server breaks its chain.
var (
	noValues = func(s *chainSetter) error { s.state = func(c *contract.Change) { c.Values = nil }; return nil }
	wrongOld = func(s *chainSetter) error {
		s.state = func(c *contract.Change) { c.Values[0].Old = "not told" }
		return nil
	}
	untold   = func(s *chainSetter) error { s.fires = 0; return nil }
	refusing = func(*chainSetter) error { return errors.New("refused") }
)

// failures runs guard on its own goroutine, which a Fatalf ends, and returns what
// it reported.
func failures(guard func(tb testing.TB)) string {
	r := &recTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		guard(r)
	}()
	<-done
	return strings.Join(r.msgs, "\n")
}

// holds fails unless got is empty for want "", and contains want otherwise.
func holds(t *testing.T, name, got, want string) {
	t.Helper()
	if want == "" && got != "" || !strings.Contains(got, want) {
		t.Errorf("%s: the guard reported %q, want %q", name, got, want)
	}
}

// TestChangesFormAChain: the guard passes a server that tells its changes in the
// order of the stores, and fails one whose change starts from another value than the
// one told before, one that ends on a value nobody was told, and one that states
// nothing, which measures nothing.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	const rounds = 3
	for _, c := range []struct {
		name string
		srv  *chainSetter
		want string
	}{
		{"in order", newChain(0, nil), ""},
		{"an old value nobody was told", newChain(2, wrongOld), `1: "not told" -> `},
		{"a last store untold", newChain(2, untold), "after 3 of 3 rounds the last value told was not the one held"},
		{"no values", newChain(0, noValues), "nothing was measured"},
	} {
		got := failures(func(tb testing.TB) {
			tb.Helper()
			paritytest.ChangesFormAChain(tb, "fake", c.srv, rounds, func(i int) {
				if err := c.srv.SetAttributes(t.Context(), specbase.Values(map[datatype.AttributeID]any{1: i + 1})); err != nil {
					t.Error(err)
				}
			})
		})
		holds(t, c.name, got, c.want)
	}
}

// TestSetIsOneCommitChains: a server whose one set is one commit is held to the chain
// of its sets as well: the first set is the measured one, the second its way back.
func TestSetIsOneCommitChains(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		srv  *chainSetter
		want string
	}{
		{"in order", newChain(0, nil), ""},
		{"no way back", newChain(2, refusing), "the way back"},
		{"a refusal later", newChain(3, refusing), "SetAttributes(map[1:10]): refused"},
		{"out of the chain", newChain(3, wrongOld), "were not from the value of the one before"},
	} {
		holds(t, c.name, failures(func(tb testing.TB) {
			tb.Helper()
			paritytest.SetIsOneCommit(tb, "*paritytest_test.chainSetter", c.srv, map[datatype.AttributeID]any{1: 10})
		}), c.want)
	}
}

// TestShow: a failure prints what no verb does, the values, and an old one the
// change does not know as such.
func TestShow(t *testing.T) {
	t.Parallel()
	if got := paritytest.Show(); got != "nothing" {
		t.Errorf("Show() = %q", got)
	}
	got := paritytest.Show(contract.Change{Attributes: []datatype.AttributeID{1, 2}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{
		{ID: 1, New: uint8(2), Old: "a", HasOld: true}, {ID: 2, New: "b"},
	}})
	for _, want := range []string{`"a" -> 0x2`, `? -> "b"`} {
		if !strings.Contains(got, want) {
			t.Errorf("Show = %q, want it to state %q", got, want)
		}
	}
}
