// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestListAddMarkerParityMatterJS: a list ADD (null list index) has to follow
// a write path of its own attribute, in the same chunk or one before it in the
// interaction. Any other is BUSY, before anything else is checked, and leaves
// the marker where it was (matter.js
// packages/node/src/node/server/InteractionServer.ts:516-536, the marker
// previousProcessedAttributePath :461-463 kept across chunks, unchanged by a
// BUSY path :534, at effbe2151; issue 438).
func TestListAddMarkerParityMatterJS(t *testing.T) {
	t.Parallel()
	nodeLabel, location := holdAttr(datatype.AttributeID(holdNodeLabel)), holdAttr(datatype.AttributeID(holdLocation))
	add := func(p ConcreteAttributePath) ConcreteAttributePath {
		p.ListAppend = true
		return p
	}
	wildcardAdd := add(nodeLabel)
	wildcardAdd.HasEndpoint = false

	t.Run("answers a lone ADD with BUSY and does not write it", func(t *testing.T) {
		t.Parallel()
		d, exchange := newHoldNode()
		wantStatuses(t, "lone ADD", exchange().write(false, holdWrite{add(nodeLabel), "x"}), contract.StatusBusy)
		if _, ok := d.values[holdNodeLabel]; ok {
			t.Fatal("a BUSY ADD was written")
		}
	})

	t.Run("accepts an ADD after a write of the same attribute in the same message", func(t *testing.T) {
		t.Parallel()
		_, exchange := newHoldNode()
		wantStatuses(t, "replace then ADD", exchange().write(false,
			holdWrite{nodeLabel, ""}, holdWrite{add(nodeLabel), "a"}, holdWrite{add(nodeLabel), "b"}),
			contract.StatusSuccess, contract.StatusSuccess, contract.StatusSuccess)
	})

	t.Run("keeps the marker across the chunks of one interaction", func(t *testing.T) {
		t.Parallel()
		_, exchange := newHoldNode()
		x := exchange()
		wantStatuses(t, "first chunk", x.write(true, holdWrite{nodeLabel, ""}), contract.StatusSuccess)
		wantStatuses(t, "second chunk", x.write(false, holdWrite{add(nodeLabel), "a"}), contract.StatusSuccess)
		// A new interaction starts without a marker.
		wantStatuses(t, "next interaction", exchange().write(false, holdWrite{add(nodeLabel), "b"}), contract.StatusBusy)
	})

	t.Run("answers an ADD after another attribute's write with BUSY, and the BUSY leaves the marker", func(t *testing.T) {
		t.Parallel()
		_, exchange := newHoldNode()
		wantStatuses(t, "ADD after another attribute", exchange().write(false,
			holdWrite{location, "XX"}, holdWrite{add(nodeLabel), "a"}, holdWrite{add(location), "YY"}),
			contract.StatusSuccess, contract.StatusBusy, contract.StatusSuccess)
	})

	t.Run("answers an ADD without an endpoint with BUSY", func(t *testing.T) {
		t.Parallel()
		_, exchange := newHoldNode()
		wantStatuses(t, "wildcard ADD", exchange().write(false, holdWrite{nodeLabel, ""}, holdWrite{wildcardAdd, "a"}),
			contract.StatusSuccess, contract.StatusBusy)
	})
}
