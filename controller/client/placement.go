// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"cmp"
	"log/slog"
	"math/bits"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// partPlacement is one run of [structure.placeParts]: it gives every part whose
// owner can be told that owner, with the outcome of matter.js's #placeParts,
// #ownerFor, #closestClaimant and #partsAccountedFor (ClientStructure.ts:1412-1460,
// :1591-1680, #ownerFor at 2fc8945be), the order of the installs included.
//
// The work is the module's own. matter.js asks for the owner of every open
// part again in each pass over the parts, until a pass places none, and ranks
// each claimant by looking up every other one in its list. How many passes,
// parts and claimants there are is the peer's choice, and the node's lock is
// held meanwhile. Here the owner of a part is worked out once — it follows
// from the lists alone, not from what is placed — the parts are placed from
// the placed owners down, and the ranks are counted on indexed lists
// (BD-Matter-ClientStructure-PlacementCounted).
type partPlacement struct {
	s *structure
	// claimantsOf are the endpoints that list a part, parts the parts in
	// the order the lists name them.
	parts       []*Endpoint
	claimantsOf map[*Endpoint][]*Endpoint
	// index numbers the endpoints that have a list, for claims and marks.
	index map[datatype.EndpointNumber]int
	// claims are, per endpoint ranked so far, the endpoints with a list that
	// its own list names.
	claims map[*Endpoint]claimedEndpoints
	// marks is the set of claimants of the part being decided.
	marks []uint64
	// accounted is [partPlacement.partsAccountedFor] per endpoint asked for.
	accounted map[*Endpoint]bool
	// steps counts the list entries, claimants and set words looked at.
	steps int
}

// claimedEndpoints is a set of indexes: as a list, or as a bit set once the
// list is longer than that would be.
type claimedEndpoints struct {
	list []int
	set  []uint64
}

// newPartPlacement collects the claims the lists make. An endpoint naming itself
// claims nothing there. matter.js counts it among the claimants of its own
// number, where it can become the owner its placing waits for.
func newPartPlacement(s *structure) *partPlacement {
	p := &partPlacement{
		s:           s,
		claimantsOf: map[*Endpoint][]*Endpoint{},
		index:       make(map[datatype.EndpointNumber]int, s.partsLists.Len()),
		claims:      map[*Endpoint]claimedEndpoints{},
		marks:       make([]uint64, (s.partsLists.Len()+63)/64),
		accounted:   map[*Endpoint]bool{},
	}
	for claimant, named := range s.partsLists.All() {
		p.index[claimant.number] = len(p.index)
		p.steps += len(named.order)
		for _, partNo := range named.order {
			part := s.endpoints[partNo]
			if part == nil || part == claimant {
				continue
			}
			if _, ok := p.claimantsOf[part]; !ok {
				p.parts = append(p.parts, part)
			}
			p.claimantsOf[part] = append(p.claimantsOf[part], claimant)
		}
	}
	return p
}

// place queues the installs. The order is the one passes over the parts give:
// a part follows its owner in the same pass when it stands behind it in parts,
// else in the next one.
func (p *partPlacement) place() {
	type open struct {
		part, owner *Endpoint
		at, pass    int
	}
	below := map[*Endpoint][]*open{}
	var queue []*open
	for at, part := range p.parts {
		if p.s.isPlaced(part) || !p.s.isOnTheNode(part) {
			continue
		}
		owner := p.ownerFor(p.claimantsOf[part])
		if owner == nil {
			continue
		}
		o := &open{part: part, owner: owner, at: at}
		if p.s.isPlaced(owner) {
			queue = append(queue, o)
			continue
		}
		below[owner] = append(below[owner], o)
	}
	for next := 0; next < len(queue); next++ {
		o := queue[next]
		p.steps++
		for _, child := range below[o.part] {
			child.pass = o.pass
			if child.at < o.at {
				child.pass++
			}
			queue = append(queue, child)
		}
	}
	slices.SortFunc(queue, func(a, b *open) int { return cmp.Or(cmp.Compare(a.pass, b.pass), cmp.Compare(a.at, b.at)) })
	for _, o := range queue {
		if others := p.contenders(p.claimantsOf[o.part], o.owner); len(others) > 0 {
			p.s.log.Warn("matter.controller.client.several_parents", slog.Int("parent", int(o.owner.number)), slog.Int("part", int(o.part.number)),
				slog.Any("also_named_by", others), slog.String("reason", "one endpoint only can be the parent"))
		}
		o.part.pendingOwner = o.owner
		p.s.schedule(o.part, "install")
	}
}

// ownerFor picks the owner of a part among those that list it, nil while it
// cannot be told. Off-node claimants do not count, and one that has not told
// its composition leaves the part open. An endpoint that lists its children
// beats one that lists all its descendants; within a kind
// [partPlacement.closest] decides, and a full-family owner is taken only when the
// parts below it are known ([partPlacement.partsAccountedFor]). #ownerFor,
// ClientStructure.ts:1591-1631 at 2fc8945be.
func (p *partPlacement) ownerFor(claimants []*Endpoint) *Endpoint {
	ordinary, fullFamily, ok := p.split(claimants)
	switch {
	case !ok:
		return nil
	case len(ordinary) > 0:
		return p.closest(ordinary, claimants)
	case len(fullFamily) > 0:
		if owner := p.closest(fullFamily, claimants); p.partsAccountedFor(owner) {
			return owner
		}
	}
	return nil
}

// split sorts the claimants on the node by what their lists mean; ok is false
// while one has not told.
func (p *partPlacement) split(claimants []*Endpoint) (ordinary, fullFamily []*Endpoint, ok bool) {
	for _, c := range claimants {
		p.steps++
		if !p.s.isOnTheNode(c) {
			continue
		}
		switch comp, known := p.s.compositionOf(c); {
		case !known:
			return nil, nil, false
		case comp == schema.CompositionFullFamily:
			fullFamily = append(fullFamily, c)
		default:
			ordinary = append(ordinary, c)
		}
	}
	return ordinary, fullFamily, true
}

// contenders are the numbers of the claimants that contradict owner: beside an
// owner that lists its children every other such one, else every full-family
// claimant whose list leaves the owner out (ClientStructure.ts:1620-1628, contenders at
// 2fc8945be).
func (p *partPlacement) contenders(claimants []*Endpoint, owner *Endpoint) []int {
	ordinary, fullFamily, _ := p.split(claimants)
	var out []int
	for _, c := range ordinary {
		if c != owner {
			out = append(out, int(c.number))
		}
	}
	if len(ordinary) > 0 {
		return out
	}
	for _, c := range fullFamily {
		if c != owner && !p.s.partsListOf(c).has[owner.number] {
			out = append(out, int(c.number))
		}
	}
	return out
}

// closest ranks the candidates by how many of the claimants on the node their
// list includes, then by its length, then by their number, the lowest first.
// The rank comes from the lists' content, so two orders of the same reports
// end in one tree. #closestClaimant, ClientStructure.ts:1640-1661 at 2fc8945be.
func (p *partPlacement) closest(candidates, claimants []*Endpoint) *Endpoint {
	if len(candidates) == 1 {
		return candidates[0]
	}
	clear(p.marks)
	p.steps += len(p.marks)
	for _, c := range claimants {
		if p.s.isOnTheNode(c) {
			i := p.index[c.number]
			p.marks[i/64] |= 1 << (i % 64)
		}
	}
	rank := func(c *Endpoint) [3]int {
		return [3]int{p.markedIn(p.claimsOf(c)), len(p.s.partsListOf(c).order), int(c.number)}
	}
	closest, closestRank := candidates[0], rank(candidates[0])
	for _, c := range candidates[1:] {
		if r := rank(c); slices.Compare(r[:], closestRank[:]) < 0 {
			closest, closestRank = c, r
		}
	}
	return closest
}

// claimsOf are the endpoints with a list of their own that c's list names, c
// left out.
func (p *partPlacement) claimsOf(c *Endpoint) claimedEndpoints {
	if known, ok := p.claims[c]; ok {
		return known
	}
	var out claimedEndpoints
	order := p.s.partsListOf(c).order
	p.steps += len(order)
	for _, no := range order {
		if i, ok := p.index[no]; ok && no != c.number {
			out.list = append(out.list, i)
		}
	}
	if len(out.list) > len(p.marks) {
		out.set = make([]uint64, len(p.marks))
		for _, i := range out.list {
			out.set[i/64] |= 1 << (i % 64)
		}
		out.list = nil
	}
	p.claims[c] = out
	return out
}

// markedIn counts the marked endpoints of c.
func (p *partPlacement) markedIn(c claimedEndpoints) (n int) {
	p.steps += 1 + len(c.list) + len(c.set)
	for _, i := range c.list {
		n += int(p.marks[i/64] >> (i % 64) & 1)
	}
	for w, set := range c.set {
		n += bits.OnesCount64(set & p.marks[w])
	}
	return n
}

// partsAccountedFor: the PartsLists of ep's parts are all in. Parts off the
// node are passed over. ClientStructure.ts:1668-1680, #partsAccountedFor at 2fc8945be.
func (p *partPlacement) partsAccountedFor(ep *Endpoint) bool {
	known, ok := p.accounted[ep]
	if ok {
		return known
	}
	order := p.s.partsListOf(ep).order
	p.steps += len(order)
	known = !slices.ContainsFunc(order, func(no datatype.EndpointNumber) bool {
		if !p.s.isNumberOnTheNode(no) {
			return false
		}
		part := p.s.endpoints[no]
		return part == nil || !p.s.partsLists.Has(part)
	})
	p.accounted[ep] = known
	return known
}
