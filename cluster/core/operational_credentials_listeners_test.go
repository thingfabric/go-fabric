// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"slices"
	"testing"
)

// TestOpcredsListenersRunInRegistrationOrder: the listeners of a change of
// the credentials lists run in the order they were registered, a stopped one
// no more, and one that panics keeps the change from none after it.
func TestOpcredsListenersRunInRegistrationOrder(t *testing.T) {
	t.Parallel()
	type key struct{}
	o := &OperationalCredentials{}
	var got, want []int
	var stop func()
	for i := range 16 {
		s := o.OnMatterValueChanged(func(ctx context.Context) {
			if ctx.Value(key{}) != "change" || ctx.Err() != nil {
				t.Errorf("listener %d: ctx value %v, err %v; want the change's values without its end", i, ctx.Value(key{}), ctx.Err())
			}
			got = append(got, i)
			if i == 5 {
				panic("host")
			}
		})
		if i == 3 {
			stop = s
			continue
		}
		want = append(want, i)
	}
	stop()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "change"))
	cancel()
	o.notifyChanged(ctx)
	if !slices.Equal(got, want) {
		t.Fatalf("listeners ran %v, want %v", got, want)
	}
}
