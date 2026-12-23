// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"fmt"
	"strings"
	"testing"
)

// TestFunctions: the functions of each language, those kept private, and
// nothing a string, a comment or a control statement looks like.
func TestFunctions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, src, want string }{
		{
			"a.go", "package a\n\nfunc (r *T[K]) Read(a func() int) (map[string]struct{}, error) { if x { f() } }\nfunc keep[K any](k K) interface{ A() } { return nil }\n" +
				"// func no() {}\nvar s = `\nfunc no() {}\n`\nfunc TestX(t *testing.T) {\n\tt.Run(\"one case\", func(t *testing.T) { t.Log() })\n}\n",
			"Read keep- TestX one case*",
		},
		{
			"a.ts", "export function open(a: { b: string } = {}): Promise<{ c: number }> {\n}\nfunction inner<T extends X<Y>>(a: T) {\n  if (a) { b(); }\n}\n" +
				"export class A {\n  constructor(a) { super(a); }\n  async #hidden(x) {\n    x(`a ${b(`}`)} c`);\n  }\n  protected guard(): void {\n  }\n  get size() {\n    return 1;\n  }\n  call(x);\n}\n" +
				"export const arrow = async (x: number): Promise<void> => {\n};\nconst mine = x => {\n};\nit(\"does a thing\", async () => {\n});\nx.replace(/\"/g, '');\n",
			"open inner- hidden- guard- size arrow mine- does a thing*",
		},
		{
			"a.cpp", "#include <x>\nCHIP_ERROR Foo::Bar(int a) const {\n  VerifyOrReturn(a);\n  while (a) { b(); }\n}\nFoo::Foo(int a) : mA(a), mB{ 1 } {}\n" +
				"void Declared(int a);\nTEST_F(Suite, OneCase) {\n}\nstatic bool Free() {\n}\n",
			"Bar Foo OneCase* Free",
		},
		{"a.py", "class A:\n    async def step(self,\n                   x):\n        def _in():\n            pass\n        return 1\n\ndef top():\n    pass\n", "step _in- top"},
		{"a.txt", "function no() {}", ""},
	} {
		funcs := Functions(tc.name, tc.src)
		got := make([]string, 0, len(funcs))
		for _, f := range funcs {
			name := strings.TrimPrefix(f.Name, "#")
			if f.Private {
				name += "-"
			}
			if f.nested && !f.Private {
				name += "*"
			}
			got = append(got, name)
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s has %q, want %q", tc.name, s, tc.want)
		}
	}
}

func named(names string) []Function {
	fields := strings.Fields(names)
	out := make([]Function, 0, len(fields))
	for _, n := range fields {
		name, private := strings.CutSuffix(n, "-")
		out = append(out, Function{Name: name, Private: private})
	}
	return out
}

// TestByNames: the thresholds, each one short of it as well, and the common
// verbs that do not count.
func TestByNames(t *testing.T) {
	t.Parallel()
	seq := func(n int, suffix string) string {
		out := make([]string, 0, n)
		for i := range n {
			out = append(out, fmt.Sprintf("operation%d%s", i, suffix))
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		name, mine, theirs string
		want               bool
	}{
		{"eight names of many", seq(8, ""), seq(30, ""), true},
		{"seven names of many", seq(7, ""), seq(30, ""), false},
		{"five names of ten", seq(5, ""), seq(10, ""), true},
		{"five names of eleven", seq(5, ""), seq(11, ""), false},
		{"four names of four", seq(4, ""), seq(4, ""), false},
		{"five private names of many", seq(5, ""), seq(30, "-"), true},
		{"common verbs", "start stop open close read write create load", "start stop open close read write create load", false},
		{"another spelling", strings.ToUpper(seq(8, "")), strings.ReplaceAll(seq(8, ""), "operation", "#operation"), true},
	} {
		if got := ByNames(named(tc.mine), named(tc.theirs)); got.Parallel() != tc.want {
			t.Errorf("%s: %+v, want parallel: %t", tc.name, got, tc.want)
		}
	}
}

const (
	reference = `
export class Counter {
    advance(step: number) {
        if (step > 4711) { throw new RangeError("the step is too wide"); }
        for (const l of this.listeners) { if (l.wants(step)) { l.advanceBy(step, Mode.Quick); } else { this.skipped(l); } }
        return this.total(4096);
    }
    settle(key: string) {
        switch (key) { case "left": return this.turnLeft(77); case "right": return this.turnRight(78); default: throw new KeyError("no such side"); }
    }
    drain() {
        while (this.pending.any()) { const p = this.pending.first(); if (!p.ready) { continue; } this.deliver(p, Priority.Bulk); if (p.last) { return; } }
    }
}
`
	translated = `package a

func (c *counter) forward(step int) (int, error) {
	if step > 4711 { return 0, errors.New("the step is too wide") }
	for _, l := range c.listeners { if l.wants(step) { if err := l.advanceBy(step, mode.Quick); err != nil { return 0, err } } else { c.skipped(l) } }
	return c.total(4096), nil
}
func (c *counter) finish(key string) error {
	switch key { case "left": return c.turnLeft(77); case "right": return c.turnRight(78); default: panic("no such side") }
}
func (c *counter) empty() {
	for c.pending.any() { p := c.pending.first(); if !p.ready { continue }; c.deliver(p, priority.Bulk); if p.last { return } }
}
`
	own = `package a

func (c *counter) forward(step int) int { return c.sum + step*17 }
func (c *counter) finish(key string) bool { return slices.Contains(c.sides, key) }
func (c *counter) empty() { c.queue = c.queue[:0]; c.wake.Broadcast(); c.epoch = epochOf(time.Minute, 99) }
`
)

// TestByBodies: three bodies translated under other names are found, two are
// not, and own bodies are like none.
func TestByBodies(t *testing.T) {
	t.Parallel()
	sourcesOf := func() []Source {
		return []Source{{Name: "s/Counter.ts", Text: reference}, {Name: "s/Other.ts", Text: "export function other(a) { if (a) { b(1234); c(\"a text\"); d(Mode.Slow); } }\n"}}
	}
	index, functions := NewIndex(sourcesOf())
	if n := len(functions["s/Counter.ts"]); n != 3 {
		t.Fatalf("%d functions of the reference, want 3", n)
	}
	two, _, _ := strings.Cut(translated, "func (c *counter) empty")
	for name, tc := range map[string]struct {
		src  string
		want int
	}{
		"translated": {translated, 3},
		"two of it":  {two, 0},
		"own":        {own, 0},
	} {
		if got := index.ByBodies(Functions("a.go", tc.src)); got["s/Counter.ts"] != tc.want || got["s/Other.ts"] != 0 {
			t.Errorf("%s: %v, want %d", name, got, tc.want)
		}
	}
	// The result of one file does not depend on another one.
	again, _ := NewIndex(sourcesOf())
	if a, b := index.ByBodies(Functions("a.go", translated)), again.ByBodies(Functions("a.go", translated)); a["s/Counter.ts"] != b["s/Counter.ts"] {
		t.Errorf("two runs differ: %v, %v", a, b)
	}
}
