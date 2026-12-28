// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/selection/selectBr.ts (matter.js) — pin lifts are followed function by function.

package brdiscovery

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// State is what an entry's state bitmap says of the backbone border router
// role.
type State struct {
	// BBRActive: the border router acts as a backbone border router.
	BBRActive bool
	// BBRPrimary: it is the network's primary one; meaningful with BBRActive.
	BBRPrimary bool
}

// State decodes StateBitmap: bit 7 and bit 8. Nothing is set for a bitmap
// that is unknown or not one to eight hex digits. Mirrors matter.js
// packages/thread-br-client/src/selection/selectBr.ts:27-39
// (decodeStateBitmap) at 2fc8945be.
func (e Entry) State() State {
	v, err := strconv.ParseUint(e.StateBitmap, 16, 32)
	if err != nil || len(e.StateBitmap) > 8 {
		return State{}
	}
	return State{BBRActive: v>>7&1 == 1, BBRPrimary: v>>8&1 == 1}
}

// Dialable reports whether the entry has an address that is not IPv6
// link-local. Mirrors matter.js
// packages/thread-br-client/src/selection/selectBr.ts:50-52
// (hasDialableAddress) at 2fc8945be.
func (e Entry) Dialable() bool {
	return slices.ContainsFunc(e.Addresses, func(a netip.Addr) bool { return !isLinkLocal6(a) })
}

func isLinkLocal6(a netip.Addr) bool {
	return a.Is6() && !a.Is4In6() && a.IsLinkLocalUnicast()
}

// Rank is the dialable entries, best first: an active primary backbone
// border router, then an active one, then the others; among equals one that
// has a link-local address as well, then the lower extended address. Mirrors
// matter.js packages/thread-br-client/src/selection/selectBr.ts:54-61, :82-90
// (scoreOf, rankBrs) at 2fc8945be.
func Rank(entries []Entry) []Entry {
	ranked := slices.DeleteFunc(slices.Clone(entries), func(e Entry) bool { return !e.Dialable() })
	slices.SortStableFunc(ranked, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(score(b), score(a)), strings.Compare(a.ExtAddress, b.ExtAddress))
	})
	return ranked
}

func score(e Entry) int {
	n := 0
	if st := e.State(); st.BBRActive {
		n = 2
		if st.BBRPrimary {
			n = 4
		}
	}
	if slices.ContainsFunc(e.Addresses, isLinkLocal6) {
		n++
	}
	return n
}
