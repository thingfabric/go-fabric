// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestFabricHooksAddInRegistrationOrder (R2-P5-apinode-07): a second
// callback of a fabric hook adds to the first instead of replacing it, the
// first registered runs first, and a stopped one runs no more.
func TestFabricHooksAddInRegistrationOrder(t *testing.T) {
	t.Parallel()
	var got []string
	o := &OperationalCredentials{}
	o.OnFabricUpdated(func(context.Context, datatype.FabricIndex) { got = append(got, "facade") })
	stop := o.OnFabricUpdated(func(context.Context, datatype.FabricIndex) { got = append(got, "host") })
	o.fabricUpdated.emit(context.Background(), nil, "fabric_updated", 1)
	if !slices.Equal(got, []string{"facade", "host"}) {
		t.Fatalf("callbacks ran %v, want [facade host]", got)
	}
	got = nil
	stop()
	stop()
	o.fabricUpdated.emit(context.Background(), nil, "fabric_updated", 1)
	if !slices.Equal(got, []string{"facade"}) {
		t.Fatalf("after the host's stop ran %v, want [facade]", got)
	}
	if stopNil := o.OnFabricRemoved(nil); stopNil == nil {
		t.Fatal("OnFabricRemoved(nil) returned a nil stop")
	}
}

// TestFabricHookPanicIsContained: a callback that panics is logged under
// the core's observer message and the next one still runs with the same
// fabric — a host callback's panic does not stop what follows it.
func TestFabricHookPanicIsContained(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	o := &OperationalCredentials{log: slog.New(slog.NewTextHandler(&buf, nil))}
	var after datatype.FabricIndex
	o.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { panic("host") })
	o.OnFabricRemoved(func(_ context.Context, fi datatype.FabricIndex) { after = fi })
	o.fabricRemoved.emit(context.Background(), o.logger(), "fabric_removed", 7)
	if after != 7 {
		t.Fatalf("the callback after the panicking one saw fabric %d, want 7", after)
	}
	for _, want := range []string{"msg=" + observerPanic, "event=fabric_removed", "panic=host"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log %q lacks %q", buf.String(), want)
		}
	}
}
