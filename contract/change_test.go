// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestOriginOnTheContext: a request's context carries its origin; one
// without is the host's.
func TestOriginOnTheContext(t *testing.T) {
	t.Parallel()
	ctx := contract.WithOrigin(context.Background(), contract.OriginControllerWrite)
	if o := contract.OriginFrom(ctx); o != contract.OriginControllerWrite {
		t.Errorf("stamped %v, want controller write", o)
	}
	if o := contract.OriginFrom(context.Background()); o != contract.OriginHostSet {
		t.Errorf("unstamped %v, want host set", o)
	}
	var none context.Context
	if o := contract.OriginFrom(none); o != contract.OriginHostSet {
		t.Errorf("nil context %v, want host set", o)
	}
	for o, want := range map[contract.Origin]string{
		contract.OriginUnknown: "unknown", contract.OriginHostSet: "host set",
		contract.OriginControllerWrite: "controller write", contract.OriginCommand: "command",
	} {
		if o.String() != want {
			t.Errorf("%d.String() = %q, want %q", o, o.String(), want)
		}
	}
}

// TestChangeValues: a stated null is a value, an attribute without an entry
// has none, and an entry says whether it knows the old value.
func TestChangeValues(t *testing.T) {
	t.Parallel()
	c := contract.Change{Attributes: []datatype.AttributeID{1, 2, 3}, Values: []contract.AttributeValue{
		{ID: 1, New: nil, Old: uint8(4), HasOld: true},
		{ID: 3, New: uint8(7)},
	}}
	for _, want := range []struct {
		id          datatype.AttributeID
		now, old    any
		ok, oldOK   bool
		description string
	}{
		{1, nil, uint8(4), true, true, "to null"},
		{2, nil, nil, false, false, "not stated"},
		{3, uint8(7), nil, true, false, "without an old value"},
		{4, nil, nil, false, false, "not changed"},
	} {
		if v, ok := c.Value(want.id); v != want.now || ok != want.ok {
			t.Errorf("%s: Value = %v, %t; want %v, %t", want.description, v, ok, want.now, want.ok)
		}
		if v, ok := c.Old(want.id); v != want.old || ok != want.oldOK {
			t.Errorf("%s: Old = %v, %t; want %v, %t", want.description, v, ok, want.old, want.oldOK)
		}
	}
}

// TestChangeShowsNoValue: a Change or an entry of it that is printed or
// logged names its attributes and none of its values.
func TestChangeShowsNoValue(t *testing.T) {
	t.Parallel()
	const secret, former = "s3cret", "f0rmer"
	c := contract.Change{Attributes: []datatype.AttributeID{0x1F}, Origin: contract.OriginCommand, Values: []contract.AttributeValue{
		{ID: 0x1F, New: []string{secret}, Old: former, HasOld: true},
	}}
	inside := struct{ Change contract.Change }{c}
	var out bytes.Buffer
	for _, v := range []any{c, &c, inside, c.Values, c.Values[0]} {
		fmt.Fprintf(&out, "%v %+v %s\n", v, v, v)
	}
	for _, h := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
		slog.New(h).Info("changed", "change", c, "value", c.Values[0])
	}
	if s := out.String(); strings.Contains(s, secret) || strings.Contains(s, former) {
		t.Errorf("a value is shown:\n%s", s)
	}
	if s := c.String(); s != "{attributes:[31] origin:command values:1}" {
		t.Errorf("String() = %q", s)
	}
}
