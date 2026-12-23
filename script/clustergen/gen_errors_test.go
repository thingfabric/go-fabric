// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// synthetic builds a one-cluster snapshot around the given members.
func synthetic(t *testing.T, cluster string) *snapshot {
	t.Helper()
	s, err := parseSnapshot([]byte(`{"matter":{"revision":"1.6.1","sourceCommit":"0123456789"},"clusters":[` + cluster + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGenerateRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, cluster, want string
	}{
		{"unknown metatype", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"t","metatype":"weird"}}],"commands":[],"events":[]}`, "unsupported metatype"},
		{"list without entry", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"list","metatype":"array"}}],"commands":[],"events":[]}`, "no entry type"},
		{"integer without width", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"t","metatype":"integer","primitive":"huge"}}],"commands":[],"events":[]}`, "no integer width"},
		{"bitmap member without bit", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"FlagsBitmap","type":"map8","metatype":"bitmap","primitive":"uint8","fields":[{"name":"F"}]}]}`, "has no bit"},
		{"colliding datatype", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"Feature","type":"enum8","metatype":"enum","primitive":"uint8","fields":[]}]}`, "collides"},
		{"colliding command", `{"id":1,"name":"A","attributes":[],"commands":[{"id":0,"name":"Definition","effective":{"direction":"response","fields":[]}},{"id":1,"name":"Definition","effective":{"direction":"response","fields":[]}}],"events":[]}`, "collides"},
		{"colliding event", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[{"id":0,"name":"E","effective":{"fields":[]}},{"id":1,"name":"E","effective":{"fields":[]}}]}`, "collides"},
		{"colliding attribute", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean"}},{"id":1,"name":"X","effective":{"type":"bool","metatype":"boolean"}}],"commands":[],"events":[]}`, "collides"},
		{"colliding feature", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"features":[{"name":"F","bit":0,"effective":{"title":"T"}},{"name":"G","bit":1,"effective":{"title":"T"}}]}`, "collides"},
		{"colliding enum value", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"V"},{"id":1,"name":"V"}]}]}`, "collides"},
		{"colliding bitmap member", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"B","type":"map8","metatype":"bitmap","primitive":"uint8","fields":[{"name":"V","constraint":{"value":0}},{"name":"V","constraint":{"value":1}}]}]}`, "collides"},
		{"bad struct field", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"S","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"F","type":"t","metatype":"weird"}]}]}`, "unsupported metatype"},
		{"bad command field", `{"id":1,"name":"A","attributes":[],"commands":[{"id":0,"name":"C","effective":{"direction":"request","fields":[{"id":0,"name":"F","type":"t","metatype":"weird"}]}}],"events":[]}`, "command C"},
		{"bad event field", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[{"id":0,"name":"E","effective":{"fields":[{"id":0,"name":"F","type":"t","metatype":"weird"}]}}]}`, "event E"},
		{"colliding anonymous struct", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"struct","metatype":"object","fields":[]}},{"id":1,"name":"X","effective":{"type":"struct","metatype":"object","fields":[]}}],"commands":[],"events":[]}`, "collides"},
		{"bad anonymous field", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"struct","metatype":"object","fields":[{"id":0,"name":"F","metatype":"weird"}]}}],"commands":[],"events":[]}`, "unsupported metatype"},
		{"bad named struct field", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"S","metatype":"object"}}],"commands":[],"events":[],"datatypes":[{"name":"S","metatype":"object","fields":[{"id":0,"name":"F","metatype":"weird"}]}]}`, "unsupported metatype"},
		// A bound the runtime could not compute is no expression that
		// admits every value (R2-P0-par-B05).
		{"unknown bound node", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint8","metatype":"integer","primitive":"uint8","constraint":{"text":"max sqrt(4)","max":{"type":"sqrt","args":[4]}}}}],"commands":[],"events":[]}`, `unknown bound node type "sqrt"`},
		{"unknown bound node in a struct field", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"S","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"F","type":"uint8","metatype":"integer","primitive":"uint8","constraint":{"text":"min ?","min":{"type":"-","lhs":1}}}]}]}`, `without its operands`},
		// A form the generator does not render is refused, not dropped
		// (wizard-6b §2 gen Q1): a stated default it cannot carry
		// (R2-P6-par-2703), a privilege letter (R2-P6-acl-2704), an event
		// priority (R2-P6-par-2705), a non-reference "in"
		// (R2-P6-par-2706), a named response no payload answers
		// (R2-P6-par-2715), a feature without a bit (R2-P6-par-2714).
		{"struct default", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"struct","metatype":"object","fields":[],"default":{"type":"properties","properties":{"a":1}}}}],"commands":[],"events":[]}`, `default {"type":"properties"`},
		{"none default", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint8","metatype":"integer","primitive":"uint8","default":{"type":"none"}}}],"commands":[],"events":[]}`, `default {"type":"none"}`},
		{"unscaled unit default", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"int16","metatype":"integer","primitive":"int16","default":{"type":"celsius","value":26}}}],"commands":[],"events":[]}`, `default {"type":"celsius"`},
		// An access letter the generator does not know (#40): dropped, the
		// element would read as unstated access or fabric-unaware.
		{"unknown rw", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean","access":{"rw":"Q"}}}],"commands":[],"events":[]}`, `access rw "Q"`},
		{"unknown fabric", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean","access":{"rw":"R","fabric":"Z"}}}],"commands":[],"events":[]}`, `access fabric "Z"`},
		{"unknown default", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint8","metatype":"integer","primitive":"uint8","default":{"type":"x"}}}],"commands":[],"events":[]}`, `default {"type":"x"}`},
		{"unknown default in a struct field", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"S","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"F","type":"uint8","metatype":"integer","primitive":"uint8","default":{"type":"x"}}]}]}`, `default {"type":"x"}`},
		// A string default on a numeric type is refused, naming the
		// element: the extractor writes a bigint as its decimal string
		// (script/extract-from-matter-js.ts jsonable), and rendered as a Go
		// string it would never compare equal to the number the runtime
		// holds (N6b-gen-1, R5).
		{"string default on an integer attribute", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint64","metatype":"integer","primitive":"uint64","default":"18446744073709551615"}}],"commands":[],"events":[]}`, `A: attribute X: default "18446744073709551615" on numeric type "uint64"`},
		{"string default on an enum attribute", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"enum8","metatype":"enum","primitive":"uint8","default":"0"}}],"commands":[],"events":[]}`, `A: attribute X: default "0" on numeric type "enum8"`},
		{"string default in a struct field", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"S","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"F","type":"int64","metatype":"integer","primitive":"int64","default":"-9007199254740993"}]}]}`, `A: struct S: field F: default "-9007199254740993" on numeric type "int64"`},
		{"string default in a command field", `{"id":1,"name":"A","attributes":[],"commands":[{"id":0,"name":"C","effective":{"direction":"request","fields":[{"id":0,"name":"F","type":"single","metatype":"float","primitive":"single","default":"1.5"}]}}],"events":[]}`, `A: command C: field F: default "1.5" on numeric type "single"`},
		// A bigint bound, written as a string the same way, is no number
		// and no expression the runtime computes: already refused.
		{"string bound", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint64","metatype":"integer","primitive":"uint64","constraint":{"text":"max 18446744073709551615","max":"18446744073709551615"}}}],"commands":[],"events":[]}`, `constraint bound "18446744073709551615"`},
		{"unknown privilege", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean","access":{"rw":"R","readPriv":"R"}}}],"commands":[],"events":[]}`, `privilege "R"`},
		{"unknown write privilege", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean","access":{"rw":"RW","readPriv":"V","writePriv":"X"}}}],"commands":[],"events":[]}`, `privilege "X"`},
		{"unknown priority", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[{"id":0,"name":"E","effective":{"priority":"warning","fields":[]}}]}`, `priority "warning"`},
		{"no priority", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[{"id":0,"name":"E","effective":{"fields":[]}}]}`, `priority ""`},
		{"non-reference in", `{"id":1,"name":"A","attributes":[{"id":0,"name":"X","effective":{"type":"uint8","metatype":"integer","primitive":"uint8","constraint":{"text":"in [1, 2]","in":[1,2]}}}],"commands":[],"events":[]}`, `constraint "in [1, 2]": in [1,2]`},
		{"unanswered response", `{"id":1,"name":"A","attributes":[],"commands":[{"id":0,"name":"C","effective":{"direction":"request","response":"CResponse","fields":[]}}],"events":[]}`, `response "CResponse"`},
		{"bad named enum", `{"id":1,"name":"A","attributes":[{"id":0,"name":"Feature","effective":{"type":"Feature","metatype":"enum","primitive":"uint8"}}],"commands":[],"events":[],"datatypes":[]}`, ""},
	}
	for _, tc := range cases {
		_, err := generate(synthetic(t, tc.cluster), "A")
		if tc.want == "" {
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := generate(synthetic(t, `{"id":1,"name":"A","attributes":[],"commands":[],"events":[]}`), "B"); err == nil {
		t.Error("an unknown cluster generated")
	}
}

// TestGenerateShapes covers the shapes the committed clusters do not: an
// anonymous struct, a nullable list entry, signed and bounded integers,
// octet strings, floats, a struct-typed attribute and a status-only
// response.
func TestGenerateShapes(t *testing.T) {
	t.Parallel()
	m := `"conformance":{"text":"M","ast":{"type":"M"}}`
	snap := synthetic(t, `{"id":1,"name":"Shapes","revision":2,"base":"Base",
		"attributes":[
			{"id":0,"name":"Anon","effective":{"type":"list","metatype":"array","entry":{"type":"struct","metatype":"object","fields":[{"id":0,"name":"F","type":"int8","metatype":"integer","primitive":"int8",`+m+`,"constraint":{"text":"-5 to 5","min":-5,"max":5}}]}}},
			{"id":1,"name":"Real","effective":{"type":"double","metatype":"float","primitive":"double","default":1.5}},
			{"id":2,"name":"Rec","effective":{"type":"Pair","metatype":"object","primitive":"struct"}},
			{"id":3,"name":"Untyped","effective":{"conformance":{"text":"X","ast":{"type":"X"}}}},
			{"id":4,"name":"Inline","effective":{"type":"struct","metatype":"object","fields":[{"id":0,"name":"G","type":"bool","metatype":"boolean",`+m+`}]}},
			{"id":5,"name":"Level","effective":{"type":"uint8","metatype":"integer","primitive":"uint8","quality":{"nullable":true}}},
			{"id":6,"name":"Scoped","effective":{"type":"list","metatype":"array","access":{"fabric":"F"},"entry":{"type":"Pair","metatype":"object"}}},
			{"id":65532,"name":"FeatureMap","effective":{"type":"FeatureMap","metatype":"bitmap","primitive":"uint32"}}
		],
		"commands":[
			{"id":0,"name":"Ping","effective":{"direction":"request","response":"status","fields":[{"id":0,"name":"Text","type":"string","metatype":"string","primitive":"string","constraint":{"text":"max 8","max":8}},{"id":1,"name":"Ignored"}]}},
			{"id":1,"name":"Pair","effective":{"direction":"response","fields":[]}},
			{"id":2,"name":"Ask","effective":{"direction":"request","response":"Pair","fields":[]}}
		],
		"events":[{"id":0,"name":"Ev","effective":{"priority":"debug","fields":[{"id":0,"name":"Rec","type":"Pair","metatype":"object","primitive":"struct","quality":{"nullable":true}}]}}],
		"datatypes":[
			{"name":"Pair","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"EncodeTLV","type":"bool","metatype":"boolean",`+m+`}]},
			{"name":"Shape","type":"struct","metatype":"object","primitive":"struct","fields":[
				{"id":0,"name":"Nulls","type":"list","metatype":"array",`+m+`,"entry":{"type":"uint8","metatype":"integer","primitive":"uint8","quality":{"nullable":true}}},
				{"id":1,"name":"Blob","type":"octstr","metatype":"bytes","primitive":"octstr",`+m+`,"constraint":{"text":"4","value":4}},
				{"id":2,"name":"Single","type":"single","metatype":"float","primitive":"single",`+m+`},
				{"id":3,"name":"Double","type":"double","metatype":"float","primitive":"double",`+m+`},
				{"id":4,"name":"Fifty","type":"uint8","metatype":"integer","primitive":"uint8",`+m+`,"constraint":{"text":"min 50","min":50}},
				{"id":5,"name":"Signed","type":"int16","metatype":"integer","primitive":"int16",`+m+`},
				{"id":6,"name":"Bytes","type":"octstr","metatype":"bytes","primitive":"octstr",`+m+`}
			]},
			{"name":"Alias","type":"uint16","metatype":"integer","primitive":"uint16","fields":[]}]}`)
	o, err := generate(snap, "Shapes")
	if err != nil {
		t.Fatal(err)
	}
	src := string(o.Source)
	for _, want := range []string{
		"type AnonEntry struct", "spec.DecodeIntIn[int8](8, -5, 5)", "[]spec.Nullable[uint8]", "spec.DecodeBytesIn(4, 4)",
		"Single float32", "Double float64", "Struct: PairDef", "spec.NumberDefault(1.5)", "PairResponseCommand", "EncodeTLVField",
		"spec.DecodeUintIn[uint8](8, 50, 255)", "spec.DecodeStringIn(0, 8)", "spec.PriorityDebug", `Base: "Base"`,
		"spec.DecodeOptional(spec.DecodeNullable(spec.DecodeStruct[Pair]))", "decodeAttrRec", "spec.DecodeInt[int16](16)",
		"type Inline struct", "spec.DecodeBytes)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("source lacks %q", want)
		}
	}
	if strings.Contains(src, "AttrFeatureMap") {
		t.Error("a global attribute was generated")
	}
	for _, want := range []string{
		"spectest.RoundTripAttribute(t, Definition, AttrRec", "spectest.RoundTripEvent", "[]byte{1, 1, 1, 1}",
		"func TestTypedServer(t *testing.T)", "s.HandleAsk(func(context.Context, AskRequest) (PairResponseCommand, error)",
		"_ = s.RecordEv(t.Context(), EvEvent{})",
	} {
		if !strings.Contains(string(o.Test), want) {
			t.Errorf("test lacks %q", want)
		}
	}
	// The typed server: a nullable attribute a pointer in State and a
	// spec.Nullable in Patch, a list a slice, a struct its type, a fabric-scoped
	// and an untyped attribute left out and named, a command with a
	// response and one answered by status, an event.
	hull := strings.Join(strings.Fields(string(o.Server)), " ") // gofmt's column alignment aside
	for _, want := range []string{
		"Level *uint8 // attribute 0x0005", "Anon []AnonEntry // attribute 0x0000", "Rec Pair // attribute 0x0002",
		"Anon *[]AnonEntry // attribute 0x0000", "Level *spec.Nullable[uint8] // attribute 0x0005", "spec.Assign(&st.Level, v)",
		"type Commands struct { Ping bool Ask bool }", "type Events struct { Ev bool }", "Commands Commands", "Events Events",
		"// - Untyped (0x0003): its type is one the generator maps to any.",
		"// - Scoped (0x0006): fabric-scoped: specserver.New refuses to serve it.",
		"func (s *Server) HandlePing(fn func(ctx context.Context, req PingRequest) (struct{}, error)) error",
		"func (s *Server) HandleAsk(fn func(ctx context.Context, req AskRequest) (PairResponseCommand, error)) error",
		"func (s *Server) RecordEv(ctx context.Context, data EvEvent) error {", "return specserver.EmitEvent(ctx, s.Underlying(), EventEv, data)",
		"type Server struct{ specserver.Wrapper }", "func (*Server) ClusterID() datatype.ClusterID { return ClusterID }",
		"s, err := wrapseam.Of[Server](srv, nil)",
	} {
		if !strings.Contains(hull, want) {
			t.Errorf("server lacks %q", want)
		}
	}
	for _, unwanted := range []string{"HandlePair", "Untyped any", "Scoped []Pair", "func (s *Server) EmitEv(", "Null []datatype.AttributeID", "Commands []datatype.CommandID", "Events []datatype.EventID", "func Wrap(", "func WrapOn("} {
		if strings.Contains(hull, unwanted) {
			t.Errorf("server has %q", unwanted)
		}
	}
}

// TestGenerateHullRejects covers the typed server's own collisions.
func TestGenerateHullRejects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, cluster, want string }{
		{"datatype named Commands", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"Commands","type":"enum8","metatype":"enum","primitive":"uint8","fields":[]}]}`, "collides"},
		{"datatype named State", `{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"datatypes":[{"name":"State","type":"enum8","metatype":"enum","primitive":"uint8","fields":[]}]}`, "collides"},
	} {
		if _, err := generate(synthetic(t, tc.cluster), "A"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestParseSnapshot(t *testing.T) {
	t.Parallel()
	if _, err := parseSnapshot([]byte(`[`)); err == nil {
		t.Error("broken JSON parsed")
	}
	if _, err := parseSnapshot([]byte(`{"clusters":[]}`)); err == nil {
		t.Error("an empty snapshot parsed")
	}
	if _, err := parseSnapshot([]byte(`{"clusters":[{"id":1,"name":"A","attributes":[{"id":0,"name":"X"}]}]}`)); err == nil {
		t.Error("a snapshot without the resolved layer parsed")
	}
	if _, err := loadSnapshot(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("a missing file loaded")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "definition_gen.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := write(filepath.Join(dir, "definition_gen.go"), &output{Package: "p"}); err == nil {
		t.Error("write below a file succeeded")
	}
}

// TestEmitWritesNothingWhenAClusterFails: a run whose second cluster fails
// to generate leaves the output directory untouched — the first cluster's
// package is not written either (R2-P6-err-2709).
func TestEmitWritesNothingWhenAClusterFails(t *testing.T) {
	t.Parallel()
	s, err := parseSnapshot([]byte(`{"matter":{"revision":"1.6.1","sourceCommit":"0123456789"},"clusters":[
		{"id":1,"name":"A","attributes":[],"commands":[],"events":[]},
		{"id":2,"name":"B","attributes":[{"id":0,"name":"X","effective":{"type":"t","metatype":"weird"}}],"commands":[],"events":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := emit(io.Discard, dir, s, []string{"A", "B"}); err == nil || !strings.Contains(err.Error(), "unsupported metatype") {
		t.Fatalf("emit = %v, want B's refusal", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the output directory holds %d entries after a failed run (first %s)", len(entries), entries[0].Name())
	}
}

// TestSnapshotRefusesAFeatureWithoutABit: a feature without a bit would
// decode as bit 0 and render as the Feature constant 1 << 0; the snapshot
// is refused instead (R2-P6-par-2714, as devicegen and the schema
// generator refuse it).
func TestSnapshotRefusesAFeatureWithoutABit(t *testing.T) {
	t.Parallel()
	_, err := parseSnapshot([]byte(`{"clusters":[{"id":1,"name":"A","attributes":[],"commands":[],"events":[],"features":[{"name":"F","effective":{"title":"T"}}]}]}`))
	if err == nil || !strings.Contains(err.Error(), "A.F") {
		t.Errorf("parseSnapshot = %v, want a refusal naming A.F", err)
	}
}

// TestTableMergeRefusesADuplicate: a cluster named in two port or host
// tables is a panic at start, not the later file's entry winning
// silently (R2-P6-err-2716). The init functions merge through these
// helpers, so the committed tables are held by every test run.
func TestTableMergeRefusesADuplicate(t *testing.T) {
	t.Parallel()
	refused := func(name string, f func()) {
		t.Helper()
		defer func() {
			if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "Twice") {
				t.Errorf("%s: recovered %v, want a panic naming Twice", name, r)
			}
		}()
		f()
	}
	refused("ports", func() {
		mergePorts(map[string]portSet{"Twice": {}}, map[string]portSet{"Twice": {}}, "test")
	})
	refused("hosts", func() {
		mergeHosts(map[string]hostDecl{"Twice": {}}, map[string]hostDecl{"Twice": {}}, "test")
	})
	refused("a port set added twice", func() {
		addPorts(map[string]portSet{"Twice": {}}, "Twice", portSet{})
	})
	dst := map[string]portSet{"A": {}}
	mergePorts(dst, map[string]portSet{"B": {}}, "test")
	if _, ok := dst["B"]; !ok || len(dst) != 2 {
		t.Errorf("merge of distinct keys: %v", dst)
	}
}

// TestPortDocsStateTheStatusRule: a kit server answers the status a port's
// error carries — a contract.StatusError or an im.StatusCodeError, through
// the dispatcher's classifyError — and FAILURE only for an error without
// one (docs/guides/ports.md). A generated port doc that says an error
// "answers FAILURE" without naming that rule tells a host a specific
// status cannot be answered; the doc states the rule as the camera ports
// do: "an error answers its status, FAILURE without one"
// (R2-P6-doc-2750). "answers" and "FAILURE" may stand apart ("answers the
// command or write FAILURE", the ThreadNetworkStore doc the first form of
// the check missed); the Oven port states the rule as "an error wrapping
// an IM status answers it".
// answersFailure finds a sentence that says an error answers FAILURE.
var answersFailure = regexp.MustCompile(`answers[^.]*FAILURE`)

func TestPortDocsStateTheStatusRule(t *testing.T) {
	t.Parallel()
	for cluster, ps := range ports {
		for _, p := range ps.ports {
			text := strings.Join(strings.Fields(strings.Join(p.doc, " ")), " ")
			if answersFailure.MatchString(text) && !strings.Contains(text, "its status") && !strings.Contains(text, "wrapping an IM status") {
				t.Errorf("%s %s: the doc says an error answers FAILURE without the status rule:\n%s", cluster, p.name, text)
			}
		}
	}
}

// TestSecretDatatypeRefused: a datatype marked isSecret itself is refused
// — the generated definitions carry the mark on a field or an attribute
// only, and a dropped mark would let the secret into the module's logs.
func TestSecretDatatypeRefused(t *testing.T) {
	t.Parallel()
	for _, snap := range []string{
		`{"clusters":[{"id":6,"name":"X","datatypes":[{"name":"S","type":"struct","isSecret":true}]}]}`,
		`{"clusters":[{"id":6,"name":"X"}],"globalDatatypes":[{"name":"G","type":"octstr","isSecret":true}]}`,
		`{"clusters":[{"id":6,"name":"X"}],"definitions":[{"name":"D","datatypes":[{"name":"S","type":"struct","isSecret":true}]}]}`,
	} {
		if _, err := parseSnapshot([]byte(snap)); err == nil || !strings.Contains(err.Error(), "isSecret") {
			t.Errorf("%s: err = %v, want a refusal of the marked datatype", snap, err)
		}
	}
}
