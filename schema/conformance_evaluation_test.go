// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema_test

import (
	"testing"

	"thingfabric.dev/go-fabric/schema"
)

// revised is a context that knows the revision it judges.
type revised struct {
	ctx
	revision uint16
}

func (r revised) Revision() uint16 { return r.revision }

// TestConformanceOfAServerAndAClient holds what each kind of expression
// makes of its element for a server and for a client that meets it on a
// peer. The feature On is selected, Off is not, and Field is no feature.
func TestConformanceOfAServerAndAClient(t *testing.T) {
	t.Parallel()
	const (
		none = schema.ApplicabilityNone
		opt  = schema.ApplicabilityOptional
		cond = schema.ApplicabilityConditional
		mand = schema.ApplicabilityMandatory
	)
	expr := func(op schema.ConformanceOp, args ...schema.Conformance) schema.Conformance {
		return schema.Conformance{Op: op, Args: args}
	}
	name := func(n string) schema.Conformance { return schema.Conformance{Op: schema.ConfName, Name: n} }
	on, off, field := name("On"), name("Off"), name("Field")
	since := func(rev int) schema.Conformance { return schema.Conformance{Op: schema.ConfRevision, Rev: rev} }
	m, o, p, d, x, z := expr(schema.ConfMandatory), expr(schema.ConfOptional), expr(schema.ConfProvisional), expr(schema.ConfDeprecated), expr(schema.ConfDisallowed), expr(schema.ConfObsolete)
	known := set("On", "Off")
	features := ctx{defined: known, supported: set("On")}
	for _, c := range []struct {
		name           string
		c              schema.Conformance
		server, client schema.Applicability
		mandatory      bool
	}{
		{"nothing stated", schema.Conformance{}, opt, opt, false},
		{"M", m, mand, mand, true},
		{"O", o, opt, opt, false},
		{"P", p, opt, opt, false},
		{"D", d, none, opt, false},
		{"Z", z, none, opt, false},
		{"X", x, none, none, false},
		{"described", expr(schema.ConfDesc), cond, cond, false},
		{"On", on, mand, mand, false},
		{"Off", off, none, none, false},
		{"Field", field, cond, cond, false},
		{"[On]", expr(schema.ConfOptionalIf, on), opt, opt, false},
		{"[Off]", expr(schema.ConfOptionalIf, off), none, none, false},
		{"[]", expr(schema.ConfOptionalIf), cond, cond, false},
		{"!On", expr(schema.ConfNot, on), none, none, false},
		{"!Off", expr(schema.ConfNot, off), mand, mand, false},
		{"!Field", expr(schema.ConfNot, field), cond, cond, false},
		{"On & On", expr(schema.ConfAnd, on, on), mand, mand, false},
		{"On & Off", expr(schema.ConfAnd, on, off), none, none, false},
		{"On & Field", expr(schema.ConfAnd, on, field), cond, cond, false},
		{"On & nothing", expr(schema.ConfAnd, on), cond, cond, false},
		{"Off | Off", expr(schema.ConfOr, off, off), none, none, false},
		{"Field | On", expr(schema.ConfOr, field, on), mand, mand, false},
		{"Off | Field", expr(schema.ConfOr, off, field), cond, cond, false},
		{"On ^ Off", expr(schema.ConfXor, on, off), cond, cond, false},
		{"O.a", schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1}, Args: []schema.Conformance{o}}, opt, opt, false},
		{"Rev >= v2", since(2), mand, mand, false},
		{"Rev >= v3", since(3), none, none, false},
		{"!Rev >= v3", expr(schema.ConfNot, since(3)), mand, mand, false},
		{"Off, M", expr(schema.ConfOtherwise, off, m), mand, mand, true},
		{"P, M", expr(schema.ConfOtherwise, p, m), opt, opt, false},
		{"Off, Field, [On]", expr(schema.ConfOtherwise, off, field, expr(schema.ConfOptionalIf, on)), cond, cond, false},
		{"[On], Off", expr(schema.ConfOtherwise, expr(schema.ConfOptionalIf, on), off), opt, opt, false},
		{"Off, D", expr(schema.ConfOtherwise, off, d), none, none, false},
		{"D, Off", expr(schema.ConfOtherwise, d, off), none, opt, false},
	} {
		at := revised{ctx: features, revision: 2}
		if s, cl := c.c.Applicability(at), c.c.ApplicabilityDeprecatedOptional(at); s != c.server || cl != c.client {
			t.Errorf("%s: %d for a server and %d for a client, want %d and %d", c.name, s, cl, c.server, c.client)
		}
		if got := c.c.IsMandatory(); got != c.mandatory {
			t.Errorf("%s: mandatory %t", c.name, got)
		}
		if got := c.c.IsDisallowed(); got != (c.name == "X") {
			t.Errorf("%s: disallowed %t", c.name, got)
		}
	}
	// Without a revision its condition stays open; revision 0 is the first.
	if a := since(1).Applicability(features); a != cond {
		t.Errorf("a revision condition without a revision: %d, want conditional", a)
	}
	if a := since(1).Applicability(revised{ctx: features}); a != mand {
		t.Errorf("Rev >= v1 at no stated revision: %d, want mandatory", a)
	}
}
