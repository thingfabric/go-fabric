// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/script/versioninput"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var loadOnce = sync.OnceValues(func() (*unionSnapshot, error) {
	root, err := moduleRoot()
	if err != nil {
		return nil, err
	}
	in, err := versioninput.Read(root)
	if err != nil {
		return nil, err
	}
	versions, err := loadVersions(in)
	if err != nil {
		return nil, err
	}
	return mergeSnapshots(versions)
})

// testUnion are the versions the committed packages are generated from.
func testUnion(t *testing.T) *unionSnapshot {
	t.Helper()
	u, err := loadOnce()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// testSnapshot is the first of them.
func testSnapshot(t *testing.T) *snapshot {
	t.Helper()
	return testUnion(t).versions[0].snap
}

// TestGolden pins the generator's output for representative clusters: a
// derived cluster with struct lists (RvcRunMode, from ModeBase), one with
// feature-gated enum values and nullable bounded attributes
// (PumpConfigurationAndControl), a derived one whose bounds name siblings
// and whose enum values hang on features
// (CarbonMonoxideConcentrationMeasurement, from ConcentrationMeasurement),
// and a derived one with a struct-list attribute and a fieldless command
// (HepaFilterMonitoring, from ResourceMonitoring). Run with -update after a
// deliberate generator change and read the diff.
func TestGolden(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	for _, name := range []string{"RvcRunMode", "PumpConfigurationAndControl", "CarbonMonoxideConcentrationMeasurement", "HepaFilterMonitoring"} {
		o, err := generate(snap, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for suffix, got := range map[string][]byte{".go.golden": o.Source, "_server.go.golden": o.Server, "_test.go.golden": o.Test} {
			path := filepath.Join("testdata", o.Package+suffix)
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil { //nolint:gosec // a golden file
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%s: %v (run go test ./script/clustergen -update)", path, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s differs from the generator's output; run go test ./script/clustergen -update and read the diff", path)
			}
		}
	}
}

// TestCommittedPackagesAreCurrent fails when a committed generated package
// under cluster/spec/ is not what the generator makes of the snapshots now — a snapshot refreshed, or the generator changed, without
// regenerating (make generate-matter-schema, or go run ./script/clustergen).
func TestCommittedPackagesAreCurrent(t *testing.T) {
	t.Parallel()
	union := testUnion(t)
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Concat(committed, definitionOnly) {
		o, err := generateVersions(union, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for file, want := range o.files() {
			path := filepath.Join(root, outDir, o.Package, file)
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s is stale: run go run ./script/clustergen", path)
			}
		}
	}
}

// TestPreviewListIsCurrent fails when the committed list of the identifiers
// only a preview version has is not the generator's.
func TestPreviewListIsCurrent(t *testing.T) {
	t.Parallel()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	in, err := versioninput.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := previewAPI(in, testUnion(t), slices.Concat(committed, definitionOnly))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, previewList)); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s is stale: run go run ./script/clustergen", previewList)
	}
}

// TestEverySnapshotClusterIsCommitted fails when a snapshot cluster is in
// neither committed nor definitionOnly, or in both: every cluster has a
// committed definition (ADR 0013), and a
// definition-only cluster has no generated server.
func TestEverySnapshotClusterIsCommitted(t *testing.T) {
	t.Parallel()
	union := testUnion(t)
	listed := map[string]int{}
	for _, n := range slices.Concat(committed, definitionOnly) {
		listed[n]++
	}
	for _, n := range sortedClusterNames(union.merged) {
		switch listed[n] {
		case 0:
			t.Errorf("%s is in neither committed nor definitionOnly (script/clustergen/clusters.go)", n)
		case 1:
		default:
			t.Errorf("%s is listed %d times", n, listed[n])
		}
		delete(listed, n)
	}
	for n := range listed {
		t.Errorf("%s is listed but not a snapshot cluster", n)
	}
	for _, n := range definitionOnly {
		o, err := generateVersions(union, n)
		if err != nil {
			t.Fatal(err)
		}
		if !o.DefinitionOnly || o.serverFile() != "state_gen.go" || bytes.Contains(o.Server, []byte("type Declare")) || bytes.Contains(o.Server, []byte("type Server")) {
			t.Errorf("%s: a definition-only package with a server", n)
		}
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var out bytes.Buffer
	if err := run([]string{"-out", dir}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "rvcrunmode") {
		t.Errorf("output %q", out.String())
	}
	out.Reset()
	if err := run([]string{"-out", dir}, &out); err != nil || out.Len() != 0 {
		t.Errorf("a second run rewrote files: %q %v", out.String(), err)
	}
	if err := run([]string{"-nope"}, &out); err == nil {
		t.Error("an unknown flag was accepted")
	}
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-out", blocker}, &out); err == nil {
		t.Error("an output directory below a file was accepted")
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"percent": "Percent", "epoch-s": "EpochS", "3Phase": "V3Phase", "": "X", "a b": "AB", "ModeTag": "ModeTag",
	} {
		if got := exportName(in); got != want {
			t.Errorf("exportName(%q) = %q, want %q", in, got, want)
		}
	}
	if packageName("Switch") != "switchcluster" || packageName("RvcRunMode") != "rvcrunmode" {
		t.Error("packageName")
	}
	for in, want := range map[string]string{"OperationModeEnum": "OperationMode", "PumpStatusBitmap": "PumpStatus", "Enum": "Enum", "ModeTag": "ModeTag"} {
		if got := valuePrefix(in); got != want {
			t.Errorf("valuePrefix(%q) = %q", in, got)
		}
	}
	if lowerFirst("") != "" || lowerFirst("Abc") != "abc" {
		t.Error("lowerFirst")
	}
	if short("85cf66472b") != "85cf664" || short("abc") != "abc" {
		t.Error("short")
	}
	if primitiveBits("enum8") != 8 || primitiveBits("map32") != 32 || primitiveBits("single") != 0 {
		t.Error("primitiveBits")
	}
	if goInt(24, false) != "uint32" || goInt(40, true) != "int64" || goInt(8, true) != "int8" || goInt(16, false) != "uint16" {
		t.Error("goInt")
	}
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestLiterals(t *testing.T) {
	t.Parallel()
	if !isMandatory(&conformance{AST: raw(`{"type":"M"}`)}) || isMandatory(nil) ||
		!isMandatory(&conformance{AST: raw(`{"type":"otherwise","param":[{"type":"optionalIf","param":{"type":"name","param":"X"}},{"type":"M"}]}`)}) ||
		isMandatory(&conformance{AST: raw(`{"type":"otherwise","param":[{"type":"P"},{"type":"M"}]}`)}) ||
		isMandatory(&conformance{AST: raw(`{"type":"name","param":"F"}`)}) {
		t.Error("isMandatory")
	}
	if b, w, ok := bitsOf(&constraint{Min: raw("2"), Max: raw("4")}); !ok || b != 2 || w != 3 {
		t.Error("bitsOf range")
	}
	if _, _, ok := bitsOf(&constraint{Text: "desc"}); ok {
		t.Error("bitsOf without bits")
	}
	if _, _, ok := bitsOf(nil); ok {
		t.Error("bitsOf nil")
	}
	if _, ok := intOf(raw("1.5")); ok {
		t.Error("intOf fraction")
	}
	for in, want := range map[string]string{
		"null": "spec.NullDefault{}", "true": "spec.BoolDefault(true)", "3": "spec.NumberDefault(3)", `"x"`: `spec.StringDefault("x")`, "": "",
	} {
		if got := defaultLiteral(raw(in), "uint8", "integer"); got != want {
			t.Errorf("defaultLiteral(%s) = %q, want %q", in, got, want)
		}
	}
	// A stated default the generator does not render fails the generation
	// rather than reading as none.
	for _, c := range []struct{ in, typ string }{
		{`{"type":"x"}`, "uint8"},
		{`[`, "uint8"},
		{`{"type":"celsius","value":26}`, "int16"},
		{`{"type":"percent","value":5}`, "uint8"},
		{`{"type":"properties","properties":{"a":1}}`, "struct"},
		{`{"type":"none"}`, "uint8"},
		{`{"type":"reference"}`, "uint8"},
	} {
		func() {
			defer func() {
				if _, ok := recover().(renderError); !ok {
					t.Errorf("defaultLiteral(%s, %s) did not fail", c.in, c.typ)
				}
			}()
			defaultLiteral(raw(c.in), c.typ, "integer")
		}()
	}
	// A unit stated with the default is restated in the type's encoding
	// units (EncodedValue.ts at 2fc8945be).
	for _, c := range []struct{ in, typ, want string }{
		{`{"type":"celsius","value":26}`, "temperature", "spec.NumberDefault(2600)"},
		{`{"type":"celsius","value":25.5}`, "UnsignedTemperature", "spec.NumberDefault(255)"},
		{`{"type":"percent","value":0.07}`, "percent100ths", "spec.NumberDefault(7)"},
		{`{"type":"percent","value":50}`, "percent", "spec.NumberDefault(50)"},
		// A field value the runtime does not resolve keeps a marker.
		{`{"type":"bytes","value":"00"}`, "octstr", "spec.UnresolvedDefault{Kind: spec.KindBytes}"},
		{`{"type":"reference","name":"AbsMinHeatSetpointLimit"}`, "temperature", `spec.ReferenceDefault{Name: "AbsMinHeatSetpointLimit"}`},
		{`[]`, "list", "spec.EmptyListDefault{}"},
		{`[1]`, "list", "spec.UnresolvedDefault{Kind: spec.KindList}"},
	} {
		if got := defaultLiteral(raw(c.in), c.typ, "integer"); got != c.want {
			t.Errorf("defaultLiteral(%s, %s) = %q, want %q", c.in, c.typ, got, c.want)
		}
	}
	if got := boundLiteral(raw(`{"type":"-","lhs":{"type":"reference","name":"x"},"rhs":1}`), "", ""); got != `&spec.Bound{Expr: &spec.BoundExpr{Op: spec.BoundSub, Args: []spec.BoundExpr{{Op: spec.BoundRef, Ref: "x"}, {Op: spec.BoundNumber, Num: 1}}}}` {
		t.Errorf("boundLiteral expression %q", got)
	}
	// A bound the runtime could not compute fails the generation: as an
	// opaque expression it would admit every value.
	for _, in := range []string{
		`{"type":"bogus"}`, `{"type":"sqrt","args":[4]}`, `{"type":"-","lhs":1}`, `{"type":"*","rhs":2}`,
		`{"type":"+","lhs":{"type":"bogus"},"rhs":1}`, `{"type":"maxOf","args":[]}`, `{"type":"minOf","args":[1,{"type":"bogus"}]}`,
		`{"type":"reference"}`, `{"type":".","lhs":{"type":"reference","name":"a"},"rhs":1}`,
		`{"type":"+","lhs":{"type":"celsius","value":1},"rhs":1}`, `{"type":"fahrenheit","value":70}`, `{"type":"celsius"}`,
		`"text"`, `true`, `[1]`, `{`, `null`,
	} {
		func() {
			defer func() {
				if _, ok := recover().(renderError); !ok {
					t.Errorf("boundLiteral(%s) did not fail", in)
				}
			}()
			boundLiteral(raw(in), "uint8", "integer")
		}()
	}
	// Every shape the generator accepts is rendered.
	for in, want := range map[string]string{
		`12.5`:                           `{Op: spec.BoundNumber, Num: 12.5}}`,
		`{"type":"^","lhs":-2,"rhs":62}`: `{Op: spec.BoundPow, Args: []spec.BoundExpr{{Op: spec.BoundNumber, Num: -2}, {Op: spec.BoundNumber, Num: 62}}}}`,
		`{"type":"/","lhs":{"type":"reference","name":"a"},"rhs":2}`:                               `{Op: spec.BoundDiv, Args: []spec.BoundExpr{{Op: spec.BoundRef, Ref: "a"}, {Op: spec.BoundNumber, Num: 2}}}}`,
		`{"type":"*","lhs":-1,"rhs":{"type":"+","lhs":1,"rhs":2}}`:                                 `{Op: spec.BoundAdd, Args: []spec.BoundExpr{{Op: spec.BoundNumber, Num: 1}, {Op: spec.BoundNumber, Num: 2}}}}}}`,
		`{"type":"maxOf","args":[{"type":"reference","name":"a"},10]}`:                             `{Op: spec.BoundMax, Args: []spec.BoundExpr{{Op: spec.BoundRef, Ref: "a"}, {Op: spec.BoundNumber, Num: 10}}}}`,
		`{"type":"minOf","args":[1]}`:                                                              `{Op: spec.BoundMin, Args: []spec.BoundExpr{{Op: spec.BoundNumber, Num: 1}}}}`,
		`{"type":".","lhs":{"type":"reference","name":"a"},"rhs":{"type":"reference","name":"b"}}`: `&spec.Bound{Ref: "a.b"}`,
	} {
		if got := boundLiteral(raw(in), "uint8", "integer"); !strings.HasSuffix(got, want) {
			t.Errorf("boundLiteral(%s) = %s, want %s", in, got, want)
		}
	}
	if got := boundLiteral(raw(`{"type":"reference","name":"x"}`), "", ""); got != `&spec.Bound{Ref: "x"}` {
		t.Errorf("boundLiteral reference %q", got)
	}
	// A unit bound is restated in the carrying type's encoding units
	// (EncodedConstraint.ts:252-258 at 2fc8945be): "0 to 12.7°C" of a
	// SignedTemperature is 127, "0.01%" of a percent100ths 1; a type
	// that scales no unit leaves a bound without a number.
	for _, c := range []struct{ in, typ, meta, want string }{
		{`{"type":"celsius","value":12.7}`, "SignedTemperature", "integer", "&spec.Bound{Int: 127}"},
		{`{"type":"percent","value":0.01}`, "percent100ths", "integer", "&spec.Bound{Int: 1}"},
		{`{"type":"percent","value":100}`, "percent100ths", "integer", "&spec.Bound{Int: 10000}"},
		{`{"type":"celsius","value":12.7}`, "uint8", "integer", `&spec.Bound{Expr: &spec.BoundExpr{Op: spec.BoundUnresolved}}`},
	} {
		if got := boundLiteral(raw(c.in), c.typ, c.meta); got != c.want {
			t.Errorf("boundLiteral(%s, %s) = %s, want %s", c.in, c.typ, got, c.want)
		}
	}
	c := &constraint{
		Text: "0, 2 to 5", Desc: true, In: raw(`{"type":"reference","name":"list"}`), Entry: &constraint{Text: "max 3", Max: raw("3")},
		Parts: []*constraint{{Text: "0", Value: raw("0")}, {Text: "2 to 5", Min: raw("2"), Max: raw("5")}},
	}
	lit := constraintLiteral(c, "", "")
	for _, want := range []string{"Desc: true", `In: "list"`, "Entry: &spec.Constraint", "Parts: []spec.Constraint{{"} {
		if !strings.Contains(lit, want) {
			t.Errorf("constraintLiteral %q lacks %q", lit, want)
		}
	}
	if constraintLiteral(nil, "", "") != "" || accessLiteral(nil) != "" || accessLiteral(&access{}) != "" || accessText(nil) != "" {
		t.Error("empty literals")
	}
	if got := accessText(&access{RW: "RW", Fabric: "F", ReadPriv: "V", WritePriv: "M", Timed: true}); got != "RW F VM T" {
		t.Errorf("accessText %q", got)
	}
	if got := accessLiteral(&access{Fabric: "S", Timed: true}); got != "spec.Access{Fabric: spec.FabricSensitive, Timed: true}" {
		t.Errorf("accessLiteral %q", got)
	}
	if confLiteral(nil) != "schema.Conformance{}" || confText(nil) != "O" || confComment(nil, "") != "" || confField(nil) != "" {
		t.Error("empty conformance")
	}
	// An unknown node fails the generation, not a silent "desc".
	func() {
		defer func() {
			if _, ok := recover().(renderError); !ok {
				t.Error("confLiteral of an unknown node did not fail")
			}
		}()
		confLiteral(&conformance{Text: "?", AST: raw(`{"type":"bogus"}`)})
	}()
	for _, ast := range []string{
		`[`, `{"type":"name","param":1}`, `{"type":"revision","param":"x"}`, `{"type":"choice","param":1}`,
		`{"type":"choice","param":{"name":"a","num":1,"expr":{"type":"bogus"}}}`, `{"type":"otherwise","param":1}`,
		`{"type":"otherwise","param":[{"type":"bogus"}]}`, `{"type":"!","param":{"type":"bogus"}}`, `{"type":"&","param":1}`,
		`{"type":"&","param":{"lhs":{"type":"bogus"},"rhs":{"type":"M"}}}`, `{"type":"&","param":{"lhs":{"type":"M"},"rhs":{"type":"bogus"}}}`,
	} {
		if _, err := astLiteral(raw(ast)); err == nil {
			t.Errorf("astLiteral(%s) accepted", ast)
		}
	}
	if got, err := astLiteral(raw(`{"type":"value","param":7}`)); err != nil || !strings.Contains(got, `Value: "7"`) {
		t.Errorf("value node %q %v", got, err)
	}
	if typeText(&value{}) != "untyped" || describe(&value{Type: "bool", Access: &access{RW: "R"}}, "O") != "bool, O, R" {
		t.Error("typeText / describe")
	}
	if priorityLiteral("debug") != "spec.PriorityDebug" || priorityLiteral("critical") != "spec.PriorityCritical" || priorityLiteral("info") != "spec.PriorityInfo" {
		t.Error("priorityLiteral")
	}
	if lo, hi, ok := lengthBounds(&constraint{Value: raw("16")}); !ok || lo != 16 || hi != 16 {
		t.Error("lengthBounds value")
	}
	if lo, hi, ok := numericBounds(&constraint{Value: raw("8")}, "uint8"); !ok || lo != 8 || hi != 8 {
		t.Error("numericBounds value")
	}
	if lo, hi, ok := numericBounds(nil, "percent"); !ok || lo != 0 || hi != 100 {
		t.Error("numericBounds percent")
	}
	if featureTitle(&feature{Name: "N"}) != "N" {
		t.Error("featureTitle")
	}
}

// TestEveryHostIsGenerated: each hosts entry names a snapshot cluster
// with a generated server, whose server_gen.go declares the Host
// interface and the typed server's Host accessor.
func TestEveryHostIsGenerated(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		o, err := generate(snap, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		src := string(o.Server)
		if !strings.Contains(src, "type Host interface {") || !strings.Contains(src, "func (s *Server) Host() Host {") {
			t.Errorf("%s: server_gen.go has no Host", name)
		}
	}
}

// TestDefinitionOnlyHostRefused: a definition-only cluster has no server
// to carry a Host. Not parallel: it adds a hosts entry for its run.
//
//nolint:paralleltest // it changes the hosts table for its run
func TestDefinitionOnlyHostRefused(t *testing.T) {
	snap := testSnapshot(t)
	name := definitionOnly[0]
	hosts[name] = hostDecl{}
	defer delete(hosts, name)
	if _, err := generate(snap, name); err == nil || !strings.Contains(err.Error(), "has a Host") {
		t.Errorf("%s: %v, want the Host refused", name, err)
	}
}

// TestDefinitionEnumsAreDeclared: every package whose definition
// references an enum or bitmap of a snapshot definition
// (WebRtcTransportDefinitions.WebRTCEndReasonEnum) declares its type, its
// named values and its descriptor, so a server names a value by its
// generated constant rather than a hand-written one.
func TestDefinitionEnumsAreDeclared(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	refs := 0
	for _, name := range sortedClusterNames(snap) {
		o, err := generate(snap, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, def := range snap.Definitions {
			for _, d := range def.Datatypes {
				if d.Metatype != "enum" && d.Metatype != "bitmap" {
					continue
				}
				if !bytes.Contains(o.Source, []byte(def.Name+"."+d.Name)) {
					continue
				}
				refs++
				goName := exportName(d.Name)
				for _, want := range []string{"type " + goName + " ", "func " + goName + "Def("} {
					if !bytes.Contains(o.Source, []byte(want)) {
						t.Errorf("%s references %s.%s but does not declare %q", name, def.Name, d.Name, want)
					}
				}
			}
		}
	}
	if refs == 0 {
		t.Error("no package references an enum or bitmap of a definition: the check reached nothing")
	}
}

// TestConformanceLogicTakesConditionsOnly: "&", "|", "^" and "!" take a
// name, a comparison or another such expression; an operand that states a
// demand of its own fails the generation on either side.
func TestConformanceLogicTakesConditionsOnly(t *testing.T) {
	t.Parallel()
	const name = `{"type":"name","param":"A"}`
	expressions := func(operand string) []string {
		out := append(make([]string, 0, 7), `{"type":"!","param":`+operand+`}`)
		for _, op := range []string{"&", "|", "^"} {
			out = append(out,
				`{"type":"`+op+`","param":{"lhs":`+operand+`,"rhs":`+name+`}}`,
				`{"type":"`+op+`","param":{"lhs":`+name+`,"rhs":`+operand+`}}`)
		}
		return out
	}
	for _, operand := range []string{
		`{"type":"M"}`, `{"type":"O"}`, `{"type":"X"}`, `{"type":"P"}`, `{"type":"D"}`, `{"type":"desc"}`, `{"type":"empty"}`,
		`{"type":"optionalIf","param":` + name + `}`,
		`{"type":"otherwise","param":[` + name + `,` + name + `]}`,
		`{"type":"choice","param":{"name":"a","num":1,"expr":` + name + `}}`,
	} {
		for _, e := range expressions(operand) {
			if lit, err := astLiteral([]byte(e)); err == nil || !strings.Contains(err.Error(), "is no condition") {
				t.Errorf("%s: %q, %v, want a refusal", e, lit, err)
			}
		}
	}
	for _, operand := range []string{
		name, `{"type":"value","param":1}`, `{"type":"revision","param":2}`, `{"type":"!","param":` + name + `}`,
		`{"type":"==","param":{"lhs":` + name + `,"rhs":` + name + `}}`, `{"type":".","param":{"lhs":` + name + `,"rhs":` + name + `}}`,
	} {
		for _, e := range expressions(operand) {
			if _, err := astLiteral([]byte(e)); err != nil {
				t.Errorf("%s: %v", e, err)
			}
		}
	}
	if _, err := astLiteral([]byte(`{"type":"optionalIf","param":` + name + `}`)); err != nil {
		t.Error(err)
	}
}
