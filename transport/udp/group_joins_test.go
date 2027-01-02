// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"errors"
	"log/slog"
	"maps"
	"net"
	"slices"
	"testing"
)

// fakeGroupSocket holds memberships as a kernel does: a second join on the same
// interface is refused, and so is leaving what is not held.
type fakeGroupSocket struct {
	held    map[int]bool
	refuses map[int]bool
}

func (s *fakeGroupSocket) JoinGroup(ifi *net.Interface, _ net.Addr) error {
	if s.held[ifi.Index] || s.refuses[ifi.Index] {
		return errors.New("address already in use")
	}
	s.held[ifi.Index] = true
	return nil
}

func (s *fakeGroupSocket) LeaveGroup(ifi *net.Interface, _ net.Addr) error {
	if !s.held[ifi.Index] {
		return errors.New("cannot assign requested address")
	}
	delete(s.held, ifi.Index)
	return nil
}

func interfacesOf(indexes ...int) []net.Interface {
	out := make([]net.Interface, len(indexes))
	for i, index := range indexes {
		out[i] = net.Interface{Index: index}
	}
	return out
}

// TestGroupJoinsFollowTheInterfaces: a group is joined on an interface that comes
// up later, left on one that goes, and joined anew on one that comes back.
func TestGroupJoinsFollowTheInterfaces(t *testing.T) {
	t.Parallel()
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	s := &fakeGroupSocket{held: map[int]bool{}, refuses: map[int]bool{3: true}}
	g := &groupJoins{}
	holds := func(step string, want ...int) {
		t.Helper()
		if got := slices.Sorted(maps.Keys(s.held)); !slices.Equal(got, want) {
			t.Errorf("%s: joined on %v, want %v", step, got, want)
		}
	}
	if err := g.join(s, slog.Default(), group, interfacesOf(3)); !errors.Is(err, ErrNoMulticastInterface) {
		t.Errorf("join on a refusing interface alone: %v", err)
	}
	if err := g.join(s, slog.Default(), group, interfacesOf(1, 3)); err != nil {
		t.Fatal(err)
	}
	holds("join", 1)
	if err := g.join(s, slog.Default(), group, interfacesOf(1, 2)); err != nil {
		t.Errorf("a second join: %v", err)
	}
	holds("a second join", 1, 2)
	g.rejoin(s, slog.Default(), interfacesOf(2, 4))
	holds("1 went and 4 came", 2, 4)
	g.rejoin(s, slog.Default(), nil)
	holds("none left")
	g.rejoin(s, slog.Default(), interfacesOf(1))
	holds("1 came back", 1)
	if err := g.leave(s, group); err != nil {
		t.Error(err)
	}
	holds("leave")
	g.rejoin(s, slog.Default(), interfacesOf(1, 2))
	holds("an interface after the leave")
	if err := g.leave(s, group); !errors.Is(err, ErrNoMulticastInterface) {
		t.Errorf("leave of a group not joined: %v", err)
	}
}
