// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func texts(list []Member) string {
	out := make([]string, len(list))
	for i := range list {
		out[i] = list[i].Text
	}
	return strings.Join(out, " ")
}

// TestMembers: what each language declares, calls and holds as a value.
func TestMembers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, src, names, calls, values string }{
		{
			"a.go", "package a\n\ntype T struct {\n\tAlpha int\n\tBeta []string\n}\n\nfunc (t *T) Gamma(x int) int {\n\treturn delta(x, 42)\n}\n\nvar set = FlagOne | FlagTwo\n",
			"Alpha Beta Gamma set FlagOne FlagTwo", "delta", "42",
		},
		{"a.go", "package a\n\ntype I interface {\n\tAlpha() error\n\tBeta(x int) (int, error)\n}\n", "Alpha Beta", "", ""},
		{"a.ts", "enum Kind {\n    Alpha = 1,\n    Beta = 2,\n}\nfunction gamma(a: number): number { return delta(0x10); }\n", "Alpha Beta gamma", "delta", "1 2 0x10"},
		{"a.cpp", "enum class K : uint8_t\n{\n    kAlpha = 1,\n    kBeta  = 2,\n};\nvoid T::Gamma(int x)\n{\n    Delta(x);\n}\n", "kAlpha kBeta Gamma", "Delta", "1 2"},
		{"a.py", "def alpha(self):\n    beta(\"some text\")\n    gamma = 3\n", "alpha gamma", "beta", "some text 3"},
		{"a.go", "package a\n\nvar s = map[string]int{\"alphaOne\": 1}\n", "alphaOne alphaOne", "", "alphaOne 1"},
		{"a.txt", "alpha = 1", "", "", ""},
	} {
		m := Members(tc.name, tc.src)
		if got := [...]string{texts(m[Declared]), texts(m[Calls]), texts(m[Values])}; got != [...]string{tc.names, tc.calls, tc.values} {
			t.Errorf("%s: %q\nhas %q", tc.name, tc.src, got)
		}
	}
	// A key is one value, in whatever form it is written.
	bytes := Members("a.go", "package a\n\nvar k = []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c}\n")[Values]
	hex := Members("a.ts", "const k = \"0102030405060708090a0b0c\";\n")[Values]
	if len(bytes) != 1 || len(hex) != 1 || bytes[0].Key != hex[0].Key {
		t.Errorf("the same bytes are %v and %v", bytes, hex)
	}
	// Names in a document a string holds.
	in := Members("a.go", "package a\n\nconst doc = `{\n \"alpha\": 1,\n \"beta\": 2, \"gamma\": {\"delta\": \"some longer text of its own\"}\n}\n`\n")
	if got := texts(in[Declared]); got != "doc alpha beta gamma delta" || in[Declared][2].Line != 5 {
		t.Errorf("a document in a string has the names %q, %v", got, in[Declared])
	}
}

// TestNameWords: two spellings of a name are one.
func TestNameWords(t *testing.T) {
	t.Parallel()
	for _, same := range [][]string{
		{"kWalrusTide", "WALRUS_TIDE", "walrus-tide", "GetWalrusTide", "HandleWalrusTideRequest", "m_walrusTide", "AttrWalrusTide"},
		{"NFCReader", "nfcReader", "NFC_READER"},
		{"Provisioned", "provisioning"},
	} {
		for _, name := range same {
			if a, b := nameWords(name), nameWords(same[0]); !slices.Equal(a, b) {
				t.Errorf("%s is %v, %s is %v", name, a, same[0], b)
			}
		}
	}
	if w := nameWords("x"); w != nil {
		t.Errorf("one letter is %v", w)
	}
	for in, want := range map[string]string{"alphaBeta": "alphaBeta", "Alpha(ctx context.Context) error": "Alpha", "alpha": "", "some text": "", "1x": ""} {
		if got := nameInText(in); got != want {
			t.Errorf("the name in %q is %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"0x10": "16", "1_000": "1000", "10u": "10", "1.50": "1.5", "x": ""} {
		if got := numberValue(in); got != want {
			t.Errorf("%s is %q, want %q", in, got, want)
		}
	}
}

// TestOrders: a step is the model's in its direction and within its reach.
func TestOrders(t *testing.T) {
	t.Parallel()
	o := NewOrders(map[string]any{"attributes": []any{
		map[string]any{"name": "Alpha"}, map[string]any{"name": "B", "title": "BetaOne"}, "Gamma", "Delta", "Epsilon", "Zeta",
	}})
	m := func(s string) *Member { return &Member{Text: s} }
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"alpha", "beta-one", true}, {"beta-one", "alpha", false}, {"alpha", "epsilon", true}, {"alpha", "zeta", false}, {"alpha", "other", false}} {
		if got := o.steps(m(tc.a), m(tc.b)); got != tc.want {
			t.Errorf("%s before %s: %v", tc.a, tc.b, got)
		}
	}
	for _, tc := range []struct {
		other, project int
		want           bool
	}{{0, 0, false}, {1, 0, true}, {2, 0, false}, {0, 1, true}, {2, 1, true}, {1, 2, true}, {0, 2, true}} {
		if got := independent(tc.other, tc.project); got != tc.want {
			t.Errorf("independent(%d, %d) = %v", tc.other, tc.project, got)
		}
	}
	for k, want := range map[Kind]string{Declared: "names", Calls: "calls", Values: "values"} {
		if k.String() != want {
			t.Errorf("%d is %s", k, k)
		}
	}
}

// TestFind: the lists of a file in a source file, their weight and the steps
// that are a protocol's.
func TestFind(t *testing.T) {
	t.Parallel()
	names := []string{"WalrusTide", "CopperGate", "VelvetStorm", "AmberQuill", "NickelFrost", "BasaltRiver"}
	goFile := "package a\n\nvar x = T{\n\t" + strings.Join(names, ": 0,\n\t") + ": 0,\n}\n\nfunc f() {\n\t" + strings.Join(names, "(1)\n\t") + "(1)\n}\n\nvar y = []int{4711, 815, 23571, 99123, 5150}\n"
	other := "enum E {\n  k" + strings.Join(names, ",\n  k") + ",\n};\nvoid g()\n{\n    " + strings.Join(names, "(x);\n    ") + "(x);\n}\nint y[] = { 4711, 815, 23571, 99123, 5150 };\n"
	mine, source := Members("a.go", goFile), Members("x.cpp", other)
	weights := NewWeights()
	weights.Add(&mine)
	weights.Add(&source)
	for i := range 100 {
		m := Members("f.cpp", fmt.Sprintf("enum E {\n  kFiller%d,\n  kAlso%d,\n};\n", i, i))
		weights.Add(&m)
	}
	f := NewFinder([]string{"a.go"}, [][Kinds][]Member{mine}, weights)
	nobody := func(string) bool { return false }
	per := map[Kind]List{}
	for _, l := range f.Find("x.cpp", &source, 15, 5, nobody) {
		if l.Mine != "a.go" || l.Source != "x.cpp" {
			t.Errorf("a list of %s and %s", l.Mine, l.Source)
		}
		if l.Bits > per[l.Kind].Bits {
			per[l.Kind] = l
		}
	}
	for k, want := range map[Kind]int{Declared: 6, Calls: 6, Values: 5} {
		if l := per[k]; Distinct(l.Pairs) != want || Sorted(l.Pairs) {
			t.Errorf("%d %s, want %d: %+v", Distinct(l.Pairs), k, want, l.Pairs)
		}
	}
	if got := f.Find("x.cpp", &source, 15, 5, func(string) bool { return true }); len(got) > 0 {
		t.Errorf("%d lists of a file left out", len(got))
	}
	// Five steps are the source's own; none is when the model has the names in
	// this order, or the file of another project, or many files.
	list := per[Declared]
	weigh := func(project []int, model any) (int, float64) {
		l := list
		l.Pairs = slices.Clone(list.Pairs)
		s := NewSteps([]List{l}, project)
		for i := range project {
			s.Add(i, s.Seen(&source))
		}
		own := s.Weigh(&l, 1, NewOrders(model))
		return own, l.Bits
	}
	model := make([]any, len(names))
	for i, n := range names {
		model[i] = map[string]any{"name": n}
	}
	for _, tc := range []struct {
		name    string
		project []int
		model   any
		own     int
	}{
		{"alone", []int{1}, nil, 5},
		{"the model", []int{1}, map[string]any{"list": model}, 0},
		{"another project", []int{1, 0}, nil, 0},
		{"an idiom", slices.Repeat([]int{1}, idiomFiles), nil, 0},
	} {
		own, bits := weigh(tc.project, tc.model)
		if own != tc.own || (own == 0) != (bits < list.Bits/2) {
			t.Errorf("%s: %d steps of its own, %.1f of %.1f bits", tc.name, own, bits, list.Bits)
		}
	}
}

// TestSortedDoesNotReadTheSeparators: a list that takes its members from names
// of two spellings is in the order of the alphabet all the same.
func TestSortedDoesNotReadTheSeparators(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		names string
		want  bool
	}{
		{"endpoint-no epoch_s epoch-us fabric-id fabric-idx group_id", true},
		{"Endpoint_no epochS epoch-us fabricId", true},
		{"epoch-us epoch_s fabric-id", false},
		{"uint16 uint24 uint32 uint64 int8", false},
	} {
		names := strings.Fields(c.names)
		pairs := make([]Pair, len(names))
		for i, n := range names {
			pairs[i].Mine.Text = n
		}
		if got := Sorted(pairs); got != c.want {
			t.Errorf("Sorted(%s) = %v, want %v", c.names, got, c.want)
		}
	}
}
