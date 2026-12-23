// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
)

// FirstBridgedEndpoint and LastBridgedEndpoint bound the numbers a [Store]
// holds ([Record.EndpointID]) and allocates: 0 is the root, 1 the
// Aggregator, 65535 is reserved.
const (
	FirstBridgedEndpoint datatype.EndpointNumber = 2
	LastBridgedEndpoint  datatype.EndpointNumber = 65534
)

// ErrEndpointsExhausted is a [Store]'s UpsertEndpointAssigning allocating
// while every number from [FirstBridgedEndpoint] to [LastBridgedEndpoint]
// is held by a record. Only removing a source frees one; allocation then
// wraps to it (matter.js ServerEndpointStores.ts #nextFreeNumber,
// :169-183). Every store of this module returns it, and a store of the
// host's should (endpointtest.RunStore checks it).
var ErrEndpointsExhausted = errors.New("endpoint: no endpoint numbers left below 65535")

// AllocateNumber is the number a [Store] allocates for a new source, the
// rule the Store contract states, so every implementation numbers alike.
// counter is the store's persisted next number, in [FirstBridgedEndpoint,
// LastBridgedEndpoint+1]; highest is the highest number a record holds, 0
// for none; firstFree answers the lowest number in [lo, hi] no record
// holds, 0 when every one is held (it is called with lo <= hi only). A
// non-zero answer must lie in [lo, hi] and be held by no record:
// AllocateNumber returns it unchecked. A firstFree error is returned as
// is, with no number. The store persists the returned number plus one as its counter. Mirrors
// matter.js packages/node/src/storage/server/ServerEndpointStores.ts at
// effbe2151:
//
//   - the counter is the persisted next number (ServerEndpointStores.ts:13, ServerEndpointStores.ts:37-43), lifted past
//     the highest number a row holds — matter.js reserves every persisted
//     number at load (ServerEndpointStores.ts:52-60) and lifts the counter past each it claims
//     (ServerEndpointStores.ts:156-158), so a row above the counter is never reissued;
//   - from the counter, the first number no row holds, wrapping to
//     FirstBridgedEndpoint after LastBridgedEndpoint (#nextFreeNumber
//     ServerEndpointStores.ts:169-181, which goes from 0xFFFE to 1 and passes over numbers held;
//     1 is the Aggregator here);
//   - [ErrEndpointsExhausted] only when a full pass finds none (ServerEndpointStores.ts:183).
//
// Until the top of the range is reached a removed row's number is not
// reissued. Once a row holds the top number, the lift puts the counter
// past it on every allocation, so the pass wraps and takes the lowest free
// number from FirstBridgedEndpoint; matter.js keeps its in-memory counter
// after the number it last assigned (ServerEndpointStores.ts:178) and walks on from there.
func AllocateNumber(counter, highest datatype.EndpointNumber, firstFree func(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error)) (datatype.EndpointNumber, error) {
	next := max(counter, FirstBridgedEndpoint)
	if highest < LastBridgedEndpoint+1 {
		next = max(next, highest+1)
	} else {
		next = LastBridgedEndpoint + 1
	}
	free := func(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error) {
		if lo > hi {
			return 0, nil
		}
		return firstFree(lo, hi)
	}
	id, err := free(next, LastBridgedEndpoint)
	if err == nil && id == 0 {
		// The pass wraps to FirstBridgedEndpoint and ends below where it
		// started.
		id, err = free(FirstBridgedEndpoint, min(next-1, LastBridgedEndpoint))
	}
	if err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, ErrEndpointsExhausted
	}
	return id, nil
}
