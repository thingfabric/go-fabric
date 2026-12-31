// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestNotifyValues: NotifyValues tells one change of stated and unstated
// attributes, in the order of the ids and each once; every change listener
// has its own lists, a report listener the ids alone. ChangedValues tells no
// report listener, and a change of nothing nobody.
func TestNotifyValues(t *testing.T) {
	t.Parallel()
	var (
		c             cluster.AttributeChanges
		mu            sync.Mutex
		told, reports []contract.Change
	)
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) {
		ch.Attributes[0], ch.Values[0] = 0xFF, contract.AttributeValue{} // its own
	})
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) { told = append(told, ch) })
	c.OnAttributeReport(func(_ context.Context, ch contract.Change) { reports = append(reports, ch) })

	h := contract.OriginHostSet
	st := c.Lock(&mu)
	st.NotifyValues(t.Context(), h, []contract.AttributeValue{{ID: 5, New: nil, Old: "x", HasOld: true}, {ID: 2, New: "y"}}, 3)
	st.NotifyValues(t.Context(), h, []contract.AttributeValue{{ID: 2, New: "z", Old: "y", HasOld: true}, {ID: 4, New: 1}, {ID: 2, New: "w", Old: "z", HasOld: true}, {ID: 4, New: 2}}, 4)
	st.NotifyValues(t.Context(), h, nil)
	st.ChangedValues(t.Context(), h, nil)
	st.ChangedValues(t.Context(), h, []contract.AttributeValue{{ID: 1, New: true, Old: false, HasOld: true}})
	st.Unlock()

	want := []contract.Change{
		{Attributes: []datatype.AttributeID{2, 3, 5}, Origin: h, Values: []contract.AttributeValue{{ID: 2, New: "y"}, {ID: 5, Old: "x", HasOld: true}}},
		{Attributes: []datatype.AttributeID{2, 4}, Origin: h, Values: []contract.AttributeValue{{ID: 2, New: "w", Old: "y", HasOld: true}}},
		{Attributes: []datatype.AttributeID{1}, Origin: h, Values: []contract.AttributeValue{{ID: 1, New: true, Old: false, HasOld: true}}},
	}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("told %#v, want %#v", told, want)
	}
	if want := []contract.Change{{Attributes: want[0].Attributes, Origin: h}, {Attributes: want[1].Attributes, Origin: h}}; !reflect.DeepEqual(reports, want) {
		t.Errorf("reported %#v, want %#v", reports, want)
	}
}
