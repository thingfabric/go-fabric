// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"slices"

	"thingfabric.dev/go-fabric/internal/deviceseam"
)

// setIndex is what the Aggregator's set says about its keys, kept beside
// the set so that a lookup of a key — [Aggregator.findLocked], which
// endpoint holds it, and [Aggregator.servesExceptAtLocked], whether one
// serves it — does not call every endpoint's Spec: a batch of n Adds made
// n such lookups over a growing set, quadratic in n (issue #694). a.mu
// guards it; it is built at the first lookup and kept in step by every
// change of a partition's endpoints ([Aggregator.appendLocked],
// [Aggregator.setLocked], [Aggregator.deleteLocked]); a change made any
// other way drops it ([Aggregator.dropIndexLocked]).
//
// It reads an endpoint's Spec only when its keys cannot change behind
// it: a device's own Spec ([deviceseam.OwnSpec]), whose keys are its
// StableKey, fixed at construction (device.New refuses none), and its
// parts', which change only by a move of device.Device.AddPart; such a
// move into or out of a tree the node holds moves [deviceseam.Structure]
// on, and the index is built again when it moved since it was built. Any
// other endpoint — a host's own type, whose Spec may answer differently
// at each call — is "live": every lookup reads its Spec as before, so the
// answers are the ones a scan of every Spec gives.
type setIndex struct {
	// structure is deviceseam.Structure when the index was built.
	structure uint64
	// parts are each partition's slots, in the order of its endpoints.
	parts map[*partition]*partIndex
	// held counts, per key, the indexed endpoints whose own key it is
	// (the set holds one at most; findLocked scans when more do), and
	// where is the partition of the last one indexed.
	held  map[string]int
	where map[string]*partition
	// served counts, per key, the indexed endpoints that serve it,
	// themselves or as a part.
	served map[string]int
	// live is the number of endpoints not indexed.
	live int
}

// partIndex is one partition's slots, parallel to its endpoints, and the
// place of each indexed endpoint's own key.
type partIndex struct {
	slots []indexSlot
	at    map[string]int
}

// indexSlot is one endpoint of the set: live, or its own key and the
// keys it serves, each once.
type indexSlot struct {
	live   bool
	key    string
	served []string
}

// structureNow is deviceseam.Structure, 0 before package device installed
// it (no device was built then, so no device tree changed either).
func structureNow() uint64 {
	if deviceseam.Structure == nil {
		return 0
	}
	return deviceseam.Structure()
}

// slotOf reads ep's slot. structure is read before it, so a move after
// the read is seen at the next lookup; a.mu is held.
func slotOf(ep Endpoint) indexSlot {
	if deviceseam.OwnSpec == nil || !deviceseam.OwnSpec(ep) {
		return indexSlot{live: true}
	}
	entries := surfaceEntries(ep)
	key, err := keyOf(entries[0].spec)
	if err != nil {
		return indexSlot{live: true}
	}
	served := make([]string, 0, len(entries))
	for i := range entries {
		if !slices.Contains(served, entries[i].key) {
			served = append(served, entries[i].key)
		}
	}
	return indexSlot{key: key, served: served}
}

// indexLocked returns the set's index, built when there is none or a
// device tree the node holds changed since it was built; a.mu is held.
func (a *Aggregator) indexLocked() *setIndex {
	now := structureNow()
	if a.idx != nil && a.idx.structure == now {
		return a.idx
	}
	x := &setIndex{
		structure: now,
		parts:     make(map[*partition]*partIndex, len(a.parts)),
		held:      map[string]int{},
		where:     map[string]*partition{},
		served:    map[string]int{},
	}
	for _, p := range a.parts {
		pi := &partIndex{slots: make([]indexSlot, 0, len(p.eps)), at: make(map[string]int, len(p.eps))}
		x.parts[p] = pi
		for _, ep := range p.eps {
			s := slotOf(ep)
			pi.slots = append(pi.slots, s)
			x.count(p, pi, len(pi.slots)-1, s, 1)
		}
	}
	a.idx = x
	return x
}

// dropIndexLocked drops the index: the set changed without it; a.mu is
// held.
func (a *Aggregator) dropIndexLocked() { a.idx = nil }

// partOf returns p's slots, made for a partition created since the
// index was built.
func (x *setIndex) partOf(p *partition) *partIndex {
	pi := x.parts[p]
	if pi == nil {
		pi = &partIndex{at: map[string]int{}}
		x.parts[p] = pi
	}
	return pi
}

// count adds (d 1) or takes away (d -1) the slot s at i of p.
func (x *setIndex) count(p *partition, pi *partIndex, i int, s indexSlot, d int) {
	if s.live {
		x.live += d
		return
	}
	x.held[s.key] += d
	if x.held[s.key] == 0 {
		delete(x.held, s.key)
		delete(x.where, s.key)
		delete(pi.at, s.key)
	} else if d > 0 {
		x.where[s.key] = p
		pi.at[s.key] = i
	}
	for _, k := range s.served {
		x.served[k] += d
		if x.served[k] == 0 {
			delete(x.served, k)
		}
	}
}

// appendLocked puts ep at the end of p; a.mu is held.
func (a *Aggregator) appendLocked(p *partition, ep Endpoint) {
	x := a.indexLocked()
	p.eps = append(p.eps, ep)
	pi := x.partOf(p)
	s := slotOf(ep)
	pi.slots = append(pi.slots, s)
	x.count(p, pi, len(pi.slots)-1, s, 1)
}

// setLocked puts ep in the place of the endpoint at i of p; a.mu is
// held.
func (a *Aggregator) setLocked(p *partition, i int, ep Endpoint) {
	x := a.indexLocked()
	p.eps[i] = ep
	pi := x.partOf(p)
	x.count(p, pi, i, pi.slots[i], -1)
	s := slotOf(ep)
	pi.slots[i] = s
	x.count(p, pi, i, s, 1)
}

// deleteLocked takes the endpoint at i out of p; a.mu is held.
func (a *Aggregator) deleteLocked(p *partition, i int) {
	x := a.indexLocked()
	p.eps = slices.Delete(p.eps, i, i+1)
	pi := x.partOf(p)
	x.count(p, pi, i, pi.slots[i], -1)
	pi.slots = slices.Delete(pi.slots, i, i+1)
	for j := i; j < len(pi.slots); j++ {
		if s := pi.slots[j]; !s.live && pi.at[s.key] == j+1 {
			pi.at[s.key] = j
		}
	}
}

// find is findLocked's answer from the index; ok false when only a scan
// can tell: a live endpoint may hold key, or more than one endpoint does.
func (x *setIndex) find(key string) (part *partition, idx int, ok bool) {
	if x.live > 0 {
		return nil, -1, false
	}
	switch x.held[key] {
	case 0:
		return nil, -1, true
	case 1:
		// The place is checked: after one of two endpoints under key
		// left, where may name the one that left.
		p := x.where[key]
		if pi := x.parts[p]; pi != nil {
			if i, ok := pi.at[key]; ok && i < len(pi.slots) && !pi.slots[i].live && pi.slots[i].key == key {
				return p, i, true
			}
		}
	}
	return nil, -1, false
}

// servesExceptAt is servesExceptAtLocked's answer for the indexed
// endpoints: whether one other than the one at i of part serves key.
func (x *setIndex) servesExceptAt(key string, part *partition, i int) bool {
	n := x.served[key]
	if n > 0 && part != nil {
		if s := x.partOf(part).slots[i]; !s.live && slices.Contains(s.served, key) {
			n--
		}
	}
	return n > 0
}
