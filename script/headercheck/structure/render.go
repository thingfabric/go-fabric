// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"strconv"
	"strings"
)

// Render writes the function as a Go method called name, statement by
// statement: what a port of it that keeps its steps looks like to the
// measures. The names in the body go through rename. The text need not
// compile; it is what the detection rates are measured with.
func (f Function) Render(name string, rename func(string) string) string {
	var b strings.Builder
	b.WriteString("func (r *receiver) " + name + "() {\n")
	for i, t := range f.body {
		switch {
		case t.kind == text:
			b.WriteString(strconv.Quote(t.s))
		case t.kind != ident:
			b.WriteString(t.s)
		case strings.HasPrefix(t.s, "VerifyOrReturn") || t.s == "ReturnErrorOnFailure" || strings.HasPrefix(t.s, "VerifyOrExit"):
			// The macros of connectedhomeip that hold a branch.
			b.WriteString("if x { return } ; f")
		case ported[t.s] != "":
			b.WriteString(ported[t.s])
		case dropped[t.s]:
		case shapes[t.s] != 0 || at(f.body, i-1).is(".") && t.s[0] <= 'Z':
			b.WriteString(t.s)
		default:
			b.WriteString(strings.TrimPrefix(rename(t.s), "#"))
		}
		b.WriteByte(' ')
		if t.is(";") || t.is("{") || t.is("}") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n}\n")
	return b.String()
}

// ported are the words Go has another one for, dropped those it has none for.
var (
	ported  = map[string]string{"throw": "return", "while": "for", "this": "r", "undefined": "nil", "null": "nil", "nullptr": "nil"}
	dropped = words("await new const let auto async")
)

// Measurable is the number of the functions whose bodies can be compared.
func Measurable(funcs []Function) int {
	n := 0
	for _, f := range funcs {
		if feats, shape := read(f.body, false); len(feats) >= minFeatures || len(shape) >= minShape {
			n++
		}
	}
	return n
}
