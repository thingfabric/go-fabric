// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package main is the program TestRTAEdgesMatchTheCallGraph analyses twice —
// with x/tools' RTA call graph and with rtaEdges — to hold the two to the same
// called set. Each construct below is one kind of RTA edge: static calls,
// invoke-mode calls through interfaces, dynamic calls of function values
// (closures, method values, method expressions, address-taken functions), and
// generic instantiation. No reflect: the standard library stays out, so the
// load is fast.
package main

type Shape interface {
	Area() int
	Name() string
}

type Named interface{ Name() string }

type Sq struct{ s int }

func (q Sq) Area() int      { return q.s * q.s }
func (q Sq) Name() string   { return "sq" }
func (q Sq) Unrelated() int { return q.s }

type Circ struct{ r int }

func (c *Circ) Area() int    { return 3 * c.r * c.r }
func (c *Circ) Name() string { return "circ" }

// NeverBoxed implements Shape but never becomes an interface value: RTA links
// no invoke site to its methods.
type NeverBoxed struct{}

func (NeverBoxed) Area() int    { return 0 }
func (NeverBoxed) Name() string { return "" }

func apply(f func())               { f() }
func applyInt(f func(int) int) int { return f(2) }

func hookA()      {}
func hookB()      {}
func hookUnused() {} // address-taken only in a function nothing reaches

func double(x int) int { return 2 * x }
func triple(x int) int { return 3 * x }

func unreached() { apply(hookUnused) }

// Holder is boxed into an interface, so RTA counts its exported method
// reachable (reflection could call it) without anything calling it: the walk
// never visits Hook, and hookViaDynamicEdge — address-taken only there — is
// reached solely through the dynamic edge from apply's f(), the edge the
// operand scan cannot stand in for.
type Holder struct{}

func (Holder) Hook() func() { return hookViaDynamicEdge }

func hookViaDynamicEdge() {}

var sink any

func Map[T any](xs []T, f func(T) T) []T {
	out := make([]T, 0, len(xs))
	for _, x := range xs {
		out = append(out, f(x))
	}
	return out
}

func Total[S Shape](xs []S) int {
	n := 0
	for _, x := range xs {
		n += x.Area()
	}
	return n
}

func names(xs []Named) string {
	s := ""
	for _, x := range xs {
		s += x.Name()
	}
	return s
}

var registry = map[string]func(){"a": hookA}

func init() { registry["b"] = hookB }

func main() {
	sink = Holder{}
	for _, f := range registry {
		apply(f)
	}
	defer func() { _ = applyInt(triple) }()
	shapes := []Shape{Sq{2}, &Circ{1}}
	n := 0
	for _, s := range shapes {
		n += s.Area()
	}
	area := Sq{3}.Area // method value
	n += area()
	nameOf := (*Circ).Name // method expression
	_ = nameOf(&Circ{2})
	n += applyInt(double)
	_ = Map([]int{1, 2}, func(x int) int { return x + n })
	_ = Map([]string{"a"}, func(s string) string { return s + "!" })
	_ = Total([]Sq{{1}})
	_ = names([]Named{Sq{}, &Circ{}})
	done := make(chan struct{})
	go func() { close(done) }()
	<-done
}
