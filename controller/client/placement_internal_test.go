// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// passPlacement is #placeParts with #ownerFor, #closestClaimant and
// #partsAccountedFor as matter.js writes them (ClientStructure.ts:1412-1460,
// :1591-1680, #ownerFor at 2fc8945be): the owner of every open part asked for again in
// each pass, until a pass places none. It changes nothing and returns the
// parts in the order they are placed, each with its owner and the contenders.
func passPlacement(s *structure) []string {
	placed := map[*Endpoint]bool{}
	isPlaced := func(ep *Endpoint) bool { return placed[ep] || s.isPlaced(ep) }
	var parts []*Endpoint
	claimantsOf := map[*Endpoint][]*Endpoint{}
	for claimant, named := range s.partsLists.All() {
		for _, no := range named.order {
			part := s.endpoints[no]
			if part == nil || part == claimant {
				continue
			}
			if _, ok := claimantsOf[part]; !ok {
				parts = append(parts, part)
			}
			claimantsOf[part] = append(claimantsOf[part], claimant)
		}
	}
	accountedFor := func(ep *Endpoint) bool {
		for _, no := range s.partsListOf(ep).order {
			if part := s.endpoints[no]; s.isNumberOnTheNode(no) && (part == nil || !s.partsLists.Has(part)) {
				return false
			}
		}
		return true
	}
	closest := func(candidates, claimants []*Endpoint) *Endpoint {
		rank := func(c *Endpoint) []int {
			named := 0
			for _, other := range claimants {
				if other != c && s.partsListOf(c).has[other.number] {
					named++
				}
			}
			return []int{named, len(s.partsListOf(c).order), int(c.number)}
		}
		return slices.MinFunc(candidates, func(a, b *Endpoint) int { return slices.Compare(rank(a), rank(b)) })
	}
	ownerFor := func(claimants []*Endpoint) (owner *Endpoint, contenders []int) {
		var ordinary, fullFamily []*Endpoint
		for _, c := range claimants {
			if !s.isOnTheNode(c) {
				continue
			}
			comp, ok := s.compositionOf(c)
			if !ok {
				return nil, nil
			}
			if comp == schema.CompositionFullFamily {
				fullFamily = append(fullFamily, c)
			} else {
				ordinary = append(ordinary, c)
			}
		}
		all := slices.Concat(ordinary, fullFamily)
		if len(all) == 0 {
			return nil, nil
		}
		if len(ordinary) > 0 {
			owner = closest(ordinary, all)
			for _, c := range ordinary {
				if c != owner {
					contenders = append(contenders, int(c.number))
				}
			}
			return owner, contenders
		}
		owner = closest(fullFamily, all)
		if !accountedFor(owner) {
			return nil, nil
		}
		for _, c := range fullFamily {
			if c != owner && !s.partsListOf(c).has[owner.number] {
				contenders = append(contenders, int(c.number))
			}
		}
		return owner, contenders
	}
	var out []string
	for again := true; again; {
		again = false
		for _, part := range parts {
			if isPlaced(part) || !s.isOnTheNode(part) {
				continue
			}
			owner, contenders := ownerFor(claimantsOf[part])
			if owner == nil || !isPlaced(owner) {
				continue
			}
			placed[part], again = true, true
			out = append(out, fmt.Sprintf("%d:%d%v", part.number, owner.number, contenders))
		}
	}
	return out
}

// randomStructure is a structure whose endpoints list each other at random,
// some of them placed, off the node, of an unknown composition or without a
// list.
func randomStructure(t *testing.T, r *rand.Rand) *structure {
	t.Helper()
	n, _, _ := testNode(t, &MemoryStore{})
	s := n.s
	count := 2 + r.IntN(12)
	density := r.Float64()
	numbers := r.Perm(count)
	if r.IntN(3) > 0 {
		s.onTheNode = map[datatype.EndpointNumber]bool{}
	}
	for _, i := range numbers {
		no := datatype.EndpointNumber(i) //nolint:gosec // below 14
		ep := s.endpointFor(no)
		if s.onTheNode != nil && r.IntN(8) > 0 {
			s.onTheNode[no] = true
		}
		if r.IntN(10) > 0 {
			s.composition[ep] = schema.CompositionTree
			if r.IntN(2) == 0 {
				s.composition[ep] = schema.CompositionFullFamily
			}
		}
		if r.IntN(10) == 0 {
			continue
		}
		list := &partsList{has: map[datatype.EndpointNumber]bool{}}
		// A number past count names an endpoint the image does not hold.
		for _, p := range r.Perm(count + 1) {
			part := datatype.EndpointNumber(p) //nolint:gosec // below 15
			if part != 0 && r.Float64() < density {
				list.order, list.has[part] = append(list.order, part), true
			}
		}
		s.partsLists.Set(ep, list)
	}
	for no, ep := range s.endpoints {
		if no != 0 && r.IntN(6) == 0 {
			ep.owner, ep.installed = s.root, true
			s.root.children = append(s.root.children, ep)
		}
	}
	return s
}

// TestPlacementIsThatOfRepeatedPasses: the parts get the owners the
// reference's passes give them, are installed in that order, and the claims
// that contradict an owner are the same.
func TestPlacementIsThatOfRepeatedPasses(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a seeded test source
	placed := 0
	for i := range 20000 {
		s := randomStructure(t, r)
		want := passPlacement(s)
		p := newPartPlacement(s)
		p.place()
		var got []string
		for part := range s.pending.Keys() {
			got = append(got, fmt.Sprintf("%d:%d%v", part.number, part.pendingOwner.number, p.contenders(p.claimantsOf[part], part.pendingOwner)))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("structure %d: placed %v, want %v", i, got, want)
		}
		placed += len(got)
	}
	if placed < 10000 {
		t.Fatalf("%d parts placed in all, the structures are too sparse to compare anything", placed)
	}
}

// TestSettleSkipsOnlyWhatChangesNothing: a node that settles its tree with
// every report and one that does so when a list, a composition or the
// endpoints changed end in the same tree, by the same steps.
func TestSettleSkipsOnlyWhatChangesNothing(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // a seeded test source
	skipped := 0
	for i := range 300 {
		always, alwaysRec, _ := testNode(t, &MemoryStore{})
		n, rec, _ := testNode(t, &MemoryStore{})
		for step := range 12 {
			b := randomReport(r)
			always.mu.Lock()
			always.s.unsettled = true
			always.mu.Unlock()
			always.apply(wildcard, &b.r, true)
			n.apply(wildcard, &b.r, true)
			if n.s.settleSteps == 0 {
				skipped++
			}
			if got, want := tree(n), tree(always); got != want {
				t.Fatalf("sequence %d, report %d: tree %s, want %s", i, step, got, want)
			}
			if got, want := rec.take(), alwaysRec.take(); !slices.Equal(got, want) {
				t.Fatalf("sequence %d, report %d: told %v, want %v", i, step, got, want)
			}
		}
	}
	if skipped == 0 {
		t.Fatal("no report left the tree alone")
	}
}

// randomReport is a report on a few of the endpoints 0 to 7: a Descriptor
// with lists of its own, or an attribute that says nothing of the structure.
// It may come back to a cluster it left.
func randomReport(r *rand.Rand) *report {
	b := &report{}
	for range 1 + r.IntN(6) {
		ep := datatype.EndpointNumber(r.IntN(8)) //nolint:gosec // below 8
		switch r.IntN(6) {
		case 0:
			b.attr(ep, onoff.ClusterID, 0, boolNode(true), 1)
		case 1:
			b.attr(ep, descriptor.ClusterID, spec.AttrClusterRevision, uintNode(uint64(1+r.IntN(2))), 1)
		case 2:
			b.attr(0, basicinformation.ClusterID, 1, uintNode(1), 1)
		default:
			if r.IntN(3) > 0 {
				dts := []uint64{dtPlug, dtAggregator, dtBridged}
				b.attr(ep, descriptor.ClusterID, descriptor.AttrDeviceTypeList, deviceTypes(dts[r.IntN(len(dts))]), 1)
			}
			if r.IntN(3) > 0 {
				servers := []uint64{uint64(descriptor.ClusterID), uint64(onoff.ClusterID), clBridgedBI}
				b.attr(ep, descriptor.ClusterID, descriptor.AttrServerList, listNode(servers[:1+r.IntN(3)]...), 1)
			}
			var parts []uint64
			for no := range uint64(8) {
				if (ep == 0 && r.IntN(4) > 0) || r.IntN(3) == 0 {
					parts = append(parts, no)
				}
			}
			b.attr(ep, descriptor.ClusterID, descriptor.AttrPartsList, listNode(parts...), 1)
		}
	}
	return b
}

// entangled is a report whose lists cost the most to settle: claimants
// endpoints that name the same parts and each other, a chain of depth
// endpoints reported from its end, and a pair that names each other. entries
// is the number of its PartsList entries.
func entangled(claimants, parts, depth int) (b *report, entries int) {
	b = &report{}
	add := func(ep int, dt uint64, list []uint64) {
		b.attr(datatype.EndpointNumber(ep), descriptor.ClusterID, descriptor.AttrDeviceTypeList, deviceTypes(dt), 1) //nolint:gosec // a small test count
		b.attr(datatype.EndpointNumber(ep), descriptor.ClusterID, descriptor.AttrPartsList, listNode(list...), 1)    //nolint:gosec // a small test count
		entries += len(list)
	}
	span := func(from, n int) []uint64 {
		out := make([]uint64, n)
		for i := range out {
			out[i] = uint64(from + i) //nolint:gosec // a small test count
		}
		return out
	}
	chain, claimant, part := 1, 1+depth, 1+depth+claimants
	pair := part + parts
	for ep := chain + depth - 1; ep >= chain; ep-- {
		list := span(ep+1, 1)
		if ep == chain+depth-1 {
			list = span(claimant, claimants)
		}
		add(ep, dtPlug, list)
	}
	for i := range claimants {
		add(claimant+i, dtPlug, append(span(claimant, min(claimants, 40)), span(part, parts)...))
	}
	add(pair, dtPlug, append(span(pair+1, 1), span(part, parts)...))
	add(pair+1, dtPlug, append(span(pair, 1), span(part, parts)...))
	add(0, dtRootNode, span(1, pair+1))
	return b, entries
}

// TestSettlingTheTreeCostsWhatTheListsHold: the work of placing the parts
// grows with the entries of the lists, each at most a word per 64 lists, not
// with the claimants of a part squared, the depth of the tree or the parts
// that stay open; a report that changes no list
// does none of it, and loading the image does it once.
func TestSettlingTheTreeCostsWhatTheListsHold(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, _, _ := testNode(t, st)
	b, entries := entangled(1000, 10, 60)
	n.apply(wildcard, &b.r, true)
	bound := entries * (8 + n.s.partsLists.Len()/64)
	if got := n.s.settleSteps; got == 0 || got > bound {
		t.Errorf("the report took %d steps for %d list entries, want at most %d", got, entries, bound)
	}
	n.apply(wildcard, &(&report{}).attr(1, onoff.ClusterID, 0, boolNode(true), 1).r, true)
	n.apply(wildcard, &(&report{}).attr(1, onoff.ClusterID, 0, boolNode(false), 1).r, true)
	if got := n.s.settleSteps; got != 0 {
		t.Errorf("a report without a list took %d steps, want none", got)
	}
	loaded, _, _ := loadedNode(t, st)
	if got := loaded.s.settleSteps; got == 0 || got > bound {
		t.Errorf("loading took %d steps for %d list entries, want at most %d", got, entries, bound)
	}
	if got, want := tree(loaded), tree(n); got != want {
		t.Error("the loaded tree is another one")
	}
}

// TestReportComesBackToACluster: a report that brings a cluster in several
// runs leaves it with the shape of its last values, on an endpoint it
// installs and on one installed before.
func TestReportComesBackToACluster(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	again := func(revision, attribute uint64) *report {
		b := &report{}
		b.attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(1), 1)
		b.attr(1, descriptor.ClusterID, descriptor.AttrDeviceTypeList, deviceTypes(dtPlug), 1)
		for i := range uint64(3) {
			b.attr(1, onoff.ClusterID, spec.AttrClusterRevision, uintNode(revision+i), 1)
			b.attr(0, basicinformation.ClusterID, 1, uintNode(1), 1)
			b.attr(1, onoff.ClusterID, datatype.AttributeID(attribute+i), boolNode(true), 1) //nolint:gosec // a small test id
			b.attr(0, basicinformation.ClusterID, 1, uintNode(2), 1)
		}
		return b
	}
	check := func(revision uint16, attributes ...datatype.AttributeID) {
		t.Helper()
		c := n.s.endpoints[1].clusters[onoff.ClusterID]
		if c.current == nil || c.current != c.injected || c.pending != nil {
			t.Fatalf("current %p, injected %p, pending %p", c.current, c.injected, c.pending)
		}
		if c.current.revision != revision || !slices.Equal(c.current.attributes, attributes) {
			t.Fatalf("revision %d with %v, want %d with %v", c.current.revision, c.current.attributes, revision, attributes)
		}
	}
	n.apply(wildcard, &again(1, 0).r, true)
	check(3, 0, 1, 2, spec.AttrClusterRevision)
	n.apply(wildcard, &again(4, 0x10).r, true)
	check(6, 0, 1, 2, 0x10, 0x11, 0x12, spec.AttrClusterRevision)
}
