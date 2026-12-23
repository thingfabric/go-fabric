// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package binding

import (
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// item is one registered entry. Its address is its identity: of two
// registrations under one key, a group resolves for the one that is
// registered.
type item struct {
	source datatype.EndpointNumber
	entry  bindingdef.TargetStruct
	key    string
}

// state is how far an entry has come. Every tracked entry is in exactly
// one.
type state uint8

const (
	// dormant: nothing observes established; the entry resolves when
	// something does.
	dormant state = iota + 1
	// connecting: a client entry that waits for its peer's session.
	connecting
	// established: resolved, and told to the observers.
	established
)

// tracked is an entry in its state.
type tracked struct {
	state state
	// item is a dormant entry.
	item *item
	// wait is a connecting entry's wait.
	wait *sessionWait
	// res is an established entry's resolution.
	res *Resolution
}

// source is what the manager tracks for one source endpoint.
type source struct {
	// groups are the registered group entries by key, in the order they
	// were registered: resolved ones and those that wait for a key.
	groups ordered.Map[string, *item]
	// entries are the entries in a state by key, in the order each came
	// into the state it is in.
	entries ordered.Map[string, tracked]
}

// table is what the manager tracks, by source endpoint, in the order the
// endpoints' first entries came. An endpoint with nothing tracked is not in
// it, and comes last when it is tracked again. The orders are matter.js's,
// which keeps a Map of such records with a Map per state
// (packages/node/src/behaviors/binding/BindingManager.ts:34-44, :62 at
// effbe2151). The manager's stateMu guards it.
type table struct {
	sources ordered.Map[datatype.EndpointNumber, *source]
}

// of is endpoint's record, a new one when it has none.
func (t *table) of(endpoint datatype.EndpointNumber) *source {
	s, ok := t.sources.Get(endpoint)
	if !ok {
		s = &source{}
		t.sources.Set(endpoint, s)
	}
	return s
}

// tidy drops endpoint's record when it holds nothing.
func (t *table) tidy(endpoint datatype.EndpointNumber) {
	if s, ok := t.sources.Get(endpoint); ok && s.groups.Len() == 0 && s.entries.Len() == 0 {
		t.sources.Delete(endpoint)
	}
}

// register keeps a group entry; one registered under its key before stays.
func (t *table) register(it *item) {
	if s := t.of(it.source); !s.groups.Has(it.key) {
		s.groups.Set(it.key, it)
	}
}

// unregister forgets the group entry under key.
func (t *table) unregister(endpoint datatype.EndpointNumber, key string) {
	if s, ok := t.sources.Get(endpoint); ok {
		s.groups.Delete(key)
		t.tidy(endpoint)
	}
}

// unregisterAll forgets endpoint's group entries.
func (t *table) unregisterAll(endpoint datatype.EndpointNumber) {
	if s, ok := t.sources.Get(endpoint); ok {
		s.groups.Clear()
		t.tidy(endpoint)
	}
}

// awaitsGroup reports whether it is the group entry registered under its key
// and still to be established.
func (t *table) awaitsGroup(it *item) bool {
	s, ok := t.sources.Get(it.source)
	if !ok {
		return false
	}
	registered, _ := s.groups.Get(it.key)
	return registered == it && t.get(it.source, it.key).state != established
}

// groupsOf are the registered group entries of a fabric, by source
// endpoint, each endpoint's in the order they were registered.
func (t *table) groupsOf(fabric datatype.FabricIndex) []*item {
	var out []*item
	for s := range t.sources.Values() {
		for it := range s.groups.Values() {
			if it.entry.FabricIndex == fabric {
				out = append(out, it)
			}
		}
	}
	return out
}

// get is the entry under key, the zero value for none.
func (t *table) get(endpoint datatype.EndpointNumber, key string) tracked {
	if s, ok := t.sources.Get(endpoint); ok {
		e, _ := s.entries.Get(key)
		return e
	}
	return tracked{}
}

// put brings the entry under key into e's state, behind every entry that is
// in a state already, and returns what it was before. An entry that is
// dormant already keeps its place.
func (t *table) put(endpoint datatype.EndpointNumber, key string, e tracked) (was tracked) {
	s := t.of(endpoint)
	was, _ = s.entries.Get(key)
	if e.state != dormant || was.state != dormant {
		s.entries.Delete(key)
	}
	s.entries.Set(key, e)
	return was
}

// take removes the entry under key and returns it, the zero value for none.
func (t *table) take(endpoint datatype.EndpointNumber, key string) tracked {
	s, ok := t.sources.Get(endpoint)
	if !ok {
		return tracked{}
	}
	e, _ := s.entries.Delete(key)
	t.tidy(endpoint)
	return e
}

// takeAll removes endpoint's entries and returns them in order. Its
// registered group entries stay.
func (t *table) takeAll(endpoint datatype.EndpointNumber) []tracked {
	s, ok := t.sources.Get(endpoint)
	if !ok {
		return nil
	}
	out := make([]tracked, 0, s.entries.Len())
	for e := range s.entries.Values() {
		out = append(out, e)
	}
	s.entries.Clear()
	t.tidy(endpoint)
	return out
}

// takeDormant removes every dormant entry and returns them by source
// endpoint, each endpoint's in the order they went dormant.
func (t *table) takeDormant() []*item {
	var out []*item
	for endpoint, s := range t.sources.All() {
		for key, e := range s.entries.All() {
			if e.state == dormant {
				out = append(out, e.item)
				s.entries.Delete(key)
			}
		}
		t.tidy(endpoint)
	}
	return out
}
