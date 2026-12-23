// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package chiptool

import (
	"strings"
	"testing"
	"unicode"
)

// This file carries no build tag: the verdicts the data-model sweep
// (datamodel_test.go) judges the daemon by are held in every
// `go test ./...`, not only in the harness run that applies them.

// conformance is the verdict of one conformance string under a FeatureMap.
type conformance int

const (
	confUnknown    conformance = iota // an expression this evaluator does not model
	confMandatory                     // must be present
	confOptional                      // may be present
	confDisallowed                    // must be absent
)

// evalConformance evaluates a matter.js conformance string for the features
// a cluster advertises. It models the shapes that decide presence — "M",
// "O", "X", "D", "P", a feature expression with !, &, | and parentheses,
// and a bracketed (optional) feature expression — and answers confUnknown for
// anything else (revision guards, choice sets like "O.a+", "desc"), which the
// sweep then does not assert on. Under-asserting is the safe direction: a
// wrong "must be absent" would fail a correct device.
//
// The first top-level comma-separated clause that applies wins, as in the
// specification's otherwise-conformance. A "P" at the head of a list does
// not decide it: the terms after it state the conformance the element has
// once it is no longer provisional, so they keep their condition and make
// the element optional at most, never mandatory. Mirrors matter.js
// packages/model/src/aspects/Conformance.ts computeApplicability
// (:923-959 at effbe2151; a bare "P" is optional, :989-990).
func evalConformance(expr string, features map[string]bool) conformance {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return confUnknown
	}
	if expr == "P" {
		return confOptional
	}
	mandatory := confMandatory
	for _, clause := range splitTopLevel(expr, ',') {
		clause = strings.TrimSpace(clause)
		switch clause {
		case "M":
			return mandatory
		case "O":
			return confOptional
		case "P":
			mandatory = confOptional
			continue
		case "X", "D":
			return confDisallowed
		}
		optional := false
		if strings.HasPrefix(clause, "[") && strings.HasSuffix(clause, "]") {
			optional = true
			clause = clause[1 : len(clause)-1]
		}
		v, ok := evalFeatureExpr(clause, features)
		if !ok {
			return confUnknown
		}
		if v {
			if optional {
				return confOptional
			}
			return mandatory
		}
		// False: fall through to the next clause; with none left, the
		// element is disallowed.
	}
	return confDisallowed
}

// splitTopLevel splits on sep outside brackets and parentheses.
func splitTopLevel(s string, sep rune) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case sep:
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// evalFeatureExpr evaluates an expression over feature names with !, &, |
// and parentheses. ok is false for anything else.
func evalFeatureExpr(expr string, features map[string]bool) (value, ok bool) {
	p := &featureParser{src: strings.TrimSpace(expr), features: features}
	v, ok := p.or()
	p.skip()
	if !ok || p.pos != len(p.src) {
		return false, false
	}
	return v, true
}

type featureParser struct {
	src      string
	pos      int
	features map[string]bool
}

func (p *featureParser) skip() {
	for p.pos < len(p.src) && p.src[p.pos] == ' ' {
		p.pos++
	}
}

func (p *featureParser) or() (value, ok bool) {
	v, ok := p.and()
	for ok {
		p.skip()
		if p.pos < len(p.src) && p.src[p.pos] == '|' {
			p.pos++
			r, rok := p.and()
			v, ok = v || r, rok
			continue
		}
		break
	}
	return v, ok
}

func (p *featureParser) and() (value, ok bool) {
	v, ok := p.unary()
	for ok {
		p.skip()
		if p.pos < len(p.src) && p.src[p.pos] == '&' {
			p.pos++
			r, rok := p.unary()
			v, ok = v && r, rok
			continue
		}
		break
	}
	return v, ok
}

func (p *featureParser) unary() (value, ok bool) {
	p.skip()
	if p.pos >= len(p.src) {
		return false, false
	}
	switch c := p.src[p.pos]; {
	case c == '!':
		p.pos++
		v, ok := p.unary()
		return !v, ok
	case c == '(':
		p.pos++
		v, ok := p.or()
		p.skip()
		if !ok || p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return false, false
		}
		p.pos++
		return v, true
	case unicode.IsUpper(rune(c)):
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsUpper(rune(p.src[p.pos])) || unicode.IsDigit(rune(p.src[p.pos])) || p.src[p.pos] == '_') {
			p.pos++
		}
		name := p.src[start:p.pos]
		set, known := p.features[name]
		if !known {
			// Not a feature of this cluster: an attribute name or some
			// other condition this evaluator does not model.
			return false, false
		}
		return set, true
	}
	return false, false
}

// TestEvalConformance holds the sweep's evaluator to matter.js's
// computeApplicability (packages/model/src/aspects/Conformance.ts:911-1000
// at effbe2151) for the shapes it models. The provisional rows are those of
// AmbientContextSensing and ThreadNetworkDiagnostics, which the sweep
// reported as disallowed on a daemon that serves them.
func TestEvalConformance(t *testing.T) {
	t.Parallel()
	features := map[string]bool{"HA": true, "OI": true, "OC": false, "AUD": false}
	for _, c := range []struct {
		expr string
		want conformance
	}{
		{"M", confMandatory},
		{"O", confOptional},
		{"X", confDisallowed},
		{"D", confDisallowed},
		{"P", confOptional},
		{"HA", confMandatory},
		{"AUD", confDisallowed},
		{"[HA]", confOptional},
		{"[AUD]", confDisallowed},
		{"AUD, O", confOptional},
		{"O, D", confOptional},
		{"P, M", confOptional},
		{"P, HA", confOptional},
		{"P, HA | OI | AUD", confOptional},
		{"P, [HA & OI]", confOptional},
		// The condition after "P" still counts: without its feature a
		// provisional element is absent.
		{"P, AUD", confDisallowed},
		{"P, OC & OI", confDisallowed},
		{"P, [OC & OI]", confDisallowed},
		{"P, X", confDisallowed},
		{"P, SomeAttribute", confUnknown},
		{"P, [Rev >= v2 & HA]", confUnknown},
		{"desc", confUnknown},
		{"", confUnknown},
	} {
		if got := evalConformance(c.expr, features); got != c.want {
			t.Errorf("evalConformance(%q) = %d, want %d", c.expr, got, c.want)
		}
	}
}
