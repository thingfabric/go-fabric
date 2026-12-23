// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
// [Aggregator.insertLocked], [Aggregator.setLocked],
// [Aggregator.deleteLocked]); a change made any other way drops it
// ([Aggregator.dropIndexLocked]).
//
// Every endpoint's own key is indexed: an [Endpoint]'s StableKey, and
// what its String returns, stay the same while the set holds it — the
// Aggregator keys the endpoint's device binding, its reservation and its
// announcement by the string it read at the Add ([Endpoint]).
//
// The keys an endpoint serves — its own and its parts' — are indexed only
// when they cannot change behind the index: a device's own Spec
// ([deviceseam.OwnSpec]), whose own key is fixed at construction and whose
// parts change only by a move of device.Device.AddPart, which tells the
// node ([deviceseam.Host.StructureMoved]); the index is built again when
// such a move happened since it was built. Any other endpoint — a host's
// own type, whose parts may change from one Spec call to the next, a
// change a batch judges at its end (decision 585) — is "live": every
// lookup of a served key reads its Spec, as before.
type setIndex struct {
	// structure is a.structure when the index was built.
	structure uint64
	// parts are each partition's slots, in the order of its endpoints.
	parts map[*partition]*partIndex
	// held counts, per own key, the endpoints it is the key of (the set
	// holds one at most; findLocked scans when more do), and where is the
	// partition of the last one indexed.
	held  map[string]int
	where map[string]*partition
	// served counts, per key, the indexed endpoints that serve it,
	// themselves or as a part.
	served map[string]int
	// uniqueIDs counts, per UniqueID, the indexed endpoints that serve it.
	uniqueIDs map[string]int
	// live is the number of live endpoints.
	live int
	// specReads counts the Specs the index read (tests).
	specReads int
}

// partIndex is one partition's slots, parallel to its endpoints, and the
// place of each endpoint's own key.
type partIndex struct {
	slots []indexSlot
	at    map[string]int
}

// indexSlot is one endpoint of the set: its own key (none: hasKey false,
// a Spec without a StableKey) and, unless it is live, the keys it serves,
// each once, and its UniqueID.
type indexSlot struct {
	live     bool
	hasKey   bool
	key      string
	served   []string
	uniqueID string
}

// slotFrom is ep's slot from entries, its surface; a.mu is held.
func (a *Aggregator) slotFrom(ep Endpoint, entries []surfaceEntry) indexSlot {
	key, err := keyOf(entries[0].spec)
	s := indexSlot{hasKey: err == nil, key: key}
	if deviceseam.OwnSpec == nil || !deviceseam.OwnSpec(ep) || err != nil {
		s.live = true
		return s
	}
	s.uniqueID = a.n.uniqueIDOf(entries)
	s.served = make([]string, 0, len(entries))
	for i := range entries {
		if !slices.Contains(s.served, entries[i].key) {
			s.served = append(s.served, entries[i].key)
		}
	}
	return s
}

// slotOf reads ep's slot; a.mu is held.
func (a *Aggregator) slotOf(x *setIndex, ep Endpoint) indexSlot {
	x.specReads++
	return a.slotFrom(ep, surfaceEntries(ep))
}

// indexLocked returns the set's index, built when there is none or a
// device tree the node holds moved since it was built. A stopped node
// unbound its devices, so no move tells it any more: its index is built
// for the call and not kept. a.mu is held.
func (a *Aggregator) indexLocked() *setIndex {
	// Read before any Spec: a move after this read is seen at the next
	// lookup.
	now := a.structure.Load()
	if a.idx != nil && a.idx.structure == now && !a.closed {
		return a.idx
	}
	x := &setIndex{
		structure: now,
		parts:     make(map[*partition]*partIndex, len(a.parts)),
		held:      map[string]int{},
		where:     map[string]*partition{},
		served:    map[string]int{},
		uniqueIDs: map[string]int{},
	}
	for _, p := range a.parts {
		pi := &partIndex{slots: make([]indexSlot, 0, len(p.eps)), at: make(map[string]int, len(p.eps))}
		x.parts[p] = pi
		for _, ep := range p.eps {
			s := a.slotOf(x, ep)
			pi.slots = append(pi.slots, s)
			x.count(p, pi, len(pi.slots)-1, s, 1)
		}
	}
	a.indexBuilds++
	a.idx = nil
	if !a.closed {
		a.idx = x
	}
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
	}
	if s.hasKey {
		x.held[s.key] += d
		if x.held[s.key] == 0 {
			delete(x.held, s.key)
			delete(x.where, s.key)
			delete(pi.at, s.key)
		} else if d > 0 {
			x.where[s.key] = p
			pi.at[s.key] = i
		} else if x.held[s.key] == 1 {
			// One of two endpoints under the key left: the place of the
			// other is looked up, once — no call makes two.
			x.relocate(s.key, pi, i)
		}
	}
	if !s.live {
		x.uniqueIDs[s.uniqueID] += d
		if x.uniqueIDs[s.uniqueID] == 0 {
			delete(x.uniqueIDs, s.uniqueID)
		}
	}
	for _, k := range s.served {
		x.served[k] += d
		if x.served[k] == 0 {
			delete(x.served, k)
		}
	}
}

// relocate records the place of the one slot under key other than the
// one at i of gone, which is leaving.
func (x *setIndex) relocate(key string, gone *partIndex, i int) {
	delete(gone.at, key)
	for p, pi := range x.parts {
		for j := range pi.slots {
			if (pi == gone && j == i) || !pi.slots[j].hasKey || pi.slots[j].key != key {
				continue
			}
			x.where[key] = p
			pi.at[key] = j
			return
		}
	}
}

// slotFor is ep's slot: from entries when they were computed after read,
// the structure count read before them, and nothing moved since —
// otherwise read again; a.mu is held.
func (a *Aggregator) slotFor(x *setIndex, ep Endpoint, entries []surfaceEntry, read uint64) indexSlot {
	if entries != nil && read == x.structure {
		return a.slotFrom(ep, entries)
	}
	return a.slotOf(x, ep)
}

// appendLocked puts ep at the end of p; entries are its surface, computed
// after a.structure read read (nil: none). a.mu is held.
func (a *Aggregator) appendLocked(p *partition, ep Endpoint, entries []surfaceEntry, read uint64) {
	x := a.indexLocked()
	p.eps = append(p.eps, ep)
	pi := x.partOf(p)
	s := a.slotFor(x, ep, entries, read)
	pi.slots = append(pi.slots, s)
	x.count(p, pi, len(pi.slots)-1, s, 1)
}

// insertLocked puts ep at i of p; a.mu is held.
func (a *Aggregator) insertLocked(p *partition, i int, ep Endpoint) {
	x := a.indexLocked()
	p.eps = slices.Insert(p.eps, i, ep)
	pi := x.partOf(p)
	s := a.slotOf(x, ep)
	pi.slots = slices.Insert(pi.slots, i, s)
	x.renumber(pi, i+1, 1)
	x.count(p, pi, i, s, 1)
}

// setLocked puts ep in the place of the endpoint at i of p; entries and
// read as for appendLocked. a.mu is held.
func (a *Aggregator) setLocked(p *partition, i int, ep Endpoint, entries []surfaceEntry, read uint64) {
	x := a.indexLocked()
	p.eps[i] = ep
	pi := x.partOf(p)
	x.count(p, pi, i, pi.slots[i], -1)
	s := a.slotFor(x, ep, entries, read)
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
	x.renumber(pi, i, -1)
}

// renumber moves the place of each own key from slot from on by d, the
// slots having moved by d.
func (x *setIndex) renumber(pi *partIndex, from, d int) {
	for j := from; j < len(pi.slots); j++ {
		if s := pi.slots[j]; s.hasKey && pi.at[s.key] == j-d {
			pi.at[s.key] = j
		}
	}
}

// find is findLocked's answer from the index; ok false when only a scan
// can tell: more than one endpoint holds key.
func (x *setIndex) find(key string) (part *partition, idx int, ok bool) {
	switch x.held[key] {
	case 0:
		return nil, -1, true
	case 1:
		// The place is checked: after one of two endpoints under key
		// left, where may name the one that left.
		p := x.where[key]
		if pi := x.parts[p]; pi != nil {
			if i, ok := pi.at[key]; ok && i < len(pi.slots) && pi.slots[i].hasKey && pi.slots[i].key == key {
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

// hasUniqueIDExceptAt reports whether an indexed endpoint other than the one
// at i of part serves uid.
func (x *setIndex) hasUniqueIDExceptAt(uid string, part *partition, i int) bool {
	n := x.uniqueIDs[uid]
	if n > 0 && part != nil {
		if s := x.partOf(part).slots[i]; !s.live && s.uniqueID == uid {
			n--
		}
	}
	return n > 0
}
