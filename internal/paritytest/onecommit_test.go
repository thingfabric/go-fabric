// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package paritytest_test

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// fakeSetter is a server whose SetAttributes stores the values and tells
// its listeners fires times, each change naming names (every set id when
// nil); fail refuses the set, still leaves the value as it was.
type fakeSetter struct {
	values  map[uint32]any
	fires   int
	names   []uint32
	fail    error
	still   bool
	mu      sync.Mutex
	listens []func(contract.Change)
}

func (f *fakeSetter) MatterRead(id uint32) (any, bool) { v, ok := f.values[id]; return v, ok }

func (f *fakeSetter) SetAttributes(values map[uint32]any) error {
	if f.fail != nil {
		return f.fail
	}
	var ids []uint32
	for id, v := range values {
		if !f.still {
			f.values[id] = v
		}
		ids = append(ids, id)
	}
	if f.names != nil {
		ids = f.names
	}
	for range f.fires {
		f.mu.Lock()
		ls := append([]func(contract.Change){}, f.listens...)
		f.mu.Unlock()
		for _, l := range ls {
			l(contract.Change{Attributes: ids})
		}
	}
	return nil
}

func (f *fakeSetter) OnAttributeChange(cb func(contract.Change)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listens = append(f.listens, cb)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listens = nil
	}
}

// recTB records a helper's failures; a Fatalf ends the goroutine as
// testing's does.
type recTB struct {
	testing.TB
	mu   sync.Mutex
	msgs []string
}

func (r *recTB) Helper() {}

func (r *recTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

func (r *recTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// run calls SetIsOneCommit on its own goroutine and returns what it
// reported.
func run(name string, srv paritytest.OneCommitSetter, values map[uint32]any) []string {
	r := &recTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		paritytest.SetIsOneCommit(r, name, srv, values)
	}()
	<-done
	return r.msgs
}

// TestSetIsOneCommit: the guard passes a set told as one change of its
// attributes and fails each other case with its reason.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	fresh := func(mod func(*fakeSetter)) *fakeSetter {
		f := &fakeSetter{values: map[uint32]any{1: 1, 2: 2}, fires: 1}
		if mod != nil {
			mod(f)
		}
		return f
	}
	two := map[uint32]any{1: 10, 2: 20}
	for _, c := range []struct {
		name   string
		typ    string
		srv    *fakeSetter
		values map[uint32]any
		want   string // "" passes
	}{
		{"one change", "*paritytest_test.fakeSetter", fresh(nil), two, ""},
		{"wrong type name", "*x.Y", fresh(nil), two, "the call names"},
		{"one attribute", "*paritytest_test.fakeSetter", fresh(nil), map[uint32]any{1: 10}, "two attributes or more"},
		{"refused", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.fail = errors.New("no") }), two, "SetAttributes"},
		{"no change", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.still = true }), two, "does not change it"},
		{"two changes", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.fires = 2 }), two, "fired OnAttributeChange 2 times"},
		{"a change short of an attribute", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.names = []uint32{1} }), two, "does not name attribute 0x0002"},
	} {
		msgs := run(c.typ, c.srv, c.values)
		switch {
		case c.want == "" && len(msgs) != 0:
			t.Errorf("%s: failed with %v", c.name, msgs)
		case c.want != "" && (len(msgs) == 0 || !strings.Contains(strings.Join(msgs, "\n"), c.want)):
			t.Errorf("%s: reported %v, want %q", c.name, msgs, c.want)
		}
	}
}
