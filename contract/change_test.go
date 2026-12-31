// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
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

// TestChangeShowsNoValue: a Change or an entry of it names its attributes and
// none of its values, whatever prints, logs or marshals it: alone, in a struct
// or in a slice.
func TestChangeShowsNoValue(t *testing.T) {
	t.Parallel()
	const secret, former = "s3cret", "f0rmer"
	c := contract.Change{Attributes: []datatype.AttributeID{0x1F}, Origin: contract.OriginCommand, Values: []contract.AttributeValue{
		{ID: 0x1F, New: []string{secret}, Old: former, HasOld: true},
	}}
	outputs := map[string]func(v any) string{
		"json": func(v any) string {
			out, err := json.Marshal(v)
			if err != nil {
				t.Error(err)
			}
			return string(out)
		},
		"slog text": func(v any) string {
			var out bytes.Buffer
			slog.New(slog.NewTextHandler(&out, nil)).Info("changed", "v", v)
			return out.String()
		},
		"slog json": func(v any) string {
			var out bytes.Buffer
			slog.New(slog.NewJSONHandler(&out, nil)).Info("changed", "v", v)
			return out.String()
		},
	}
	for _, verb := range []string{"%v", "%+v", "%s", "%q", "%x", "%#v", "%d"} {
		outputs[verb] = func(v any) string { return fmt.Sprintf(verb, v) }
	}
	for name, show := range outputs {
		for _, v := range []any{
			c, &c,
			struct{ Change contract.Change }{c},
			[]contract.Change{c},
			c.Values[0], &c.Values[0],
			struct{ Value contract.AttributeValue }{c.Values[0]},
			c.Values,
		} {
			s := show(v)
			for _, hidden := range []string{secret, former, fmt.Sprintf("%x", secret), fmt.Sprintf("%x", former)} {
				if strings.Contains(s, hidden) {
					t.Errorf("%s shows a value of a %T: %s", name, v, s)
				}
			}
			if !strings.Contains(s, "31") {
				t.Errorf("%s of a %T does not name the attribute: %s", name, v, s)
			}
		}
	}
	if s := fmt.Sprintf("%#v", c); s != "{attributes:[31] origin:command values:1}" {
		t.Errorf("%%#v = %q", s)
	}
	if out, err := json.Marshal(c); err != nil || string(out) != `{"attributes":[31],"origin":"command","values":1}` {
		t.Errorf("json %s, %v", out, err)
	}
}
