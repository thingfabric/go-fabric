// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The two versions of the cluster Probe below. The later one adds an
// attribute, an enum value, a struct field, a command and a feature, gives
// Percent a wider bound and another quality, lets the struct field Tag be
// absent, gives the command Fill a second field, and has no attribute Old.
const (
	mandatory = `"conformance":{"text":"M","ast":{"type":"M"}}`
	optional  = `"conformance":{"text":"O","ast":{"type":"O"}}`

	probeV1 = `{"id":4660,"name":"Probe","revision":1,"features":[{"name":"ONE","bit":0,"effective":{"title":"First"}}],
		"attributes":[
			{"id":0,"name":"Mode","effective":{"type":"ModeEnum","metatype":"enum","primitive":"uint8",` + mandatory + `}},
			{"id":1,"name":"Percent","effective":{"type":"uint8","metatype":"integer","primitive":"uint8",` + mandatory + `,"constraint":{"text":"max 100","max":100}}},
			{"id":2,"name":"Old","effective":{"type":"bool","metatype":"boolean",` + optional + `}},
			{"id":3,"name":"Slots","effective":{"type":"list","metatype":"array","access":{"rw":"RW","readPriv":"V","writePriv":"O"},` + mandatory + `,"entry":{"type":"SlotStruct","metatype":"object","primitive":"struct"}}}
		],
		"commands":[
			{"id":0,"name":"Fill","effective":{"direction":"request","response":"status",` + mandatory + `,"fields":[{"id":0,"name":"Slot","type":"SlotStruct","metatype":"object","primitive":"struct",` + mandatory + `}]}},
			{"id":1,"name":"Stop","effective":{"direction":"request","response":"status",` + mandatory + `,"fields":[{"id":0,"name":"Mode","type":"ModeEnum","metatype":"enum","primitive":"uint8",` + mandatory + `}]}}
		],
		"events":[],
		"datatypes":[
			{"name":"ModeEnum","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"Off"},{"id":1,"name":"On"}]},
			{"name":"SlotStruct","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"Id","type":"uint8","metatype":"integer","primitive":"uint8",` + mandatory + `},{"id":1,"name":"Tag","type":"uint16","metatype":"integer","primitive":"uint16",` + mandatory + `}]},
			{"name":"SameStruct","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"A","type":"bool","metatype":"boolean",` + mandatory + `}]}
		]}`
	probeV2 = `{"id":4660,"name":"Probe","revision":2,"features":[{"name":"ONE","bit":0,"effective":{"title":"First"}},{"name":"TWO","bit":1,"effective":{"title":"Second"}}],
		"attributes":[
			{"id":0,"name":"Mode","effective":{"type":"ModeEnum","metatype":"enum","primitive":"uint8",` + mandatory + `}},
			{"id":1,"name":"Percent","effective":{"type":"uint8","metatype":"integer","primitive":"uint8",` + mandatory + `,"constraint":{"text":"max 200","max":200},"quality":{"nonvolatile":true}}},
			{"id":3,"name":"Slots","effective":{"type":"list","metatype":"array","access":{"rw":"RW","readPriv":"V","writePriv":"O"},` + mandatory + `,"entry":{"type":"SlotStruct","metatype":"object","primitive":"struct"}}},
			{"id":4,"name":"Fresh","effective":{"type":"uint32","metatype":"integer","primitive":"uint32",` + optional + `}}
		],
		"commands":[
			{"id":0,"name":"Fill","effective":{"direction":"request","response":"status",` + mandatory + `,"fields":[{"id":0,"name":"Slot","type":"SlotStruct","metatype":"object","primitive":"struct",` + mandatory + `},{"id":1,"name":"Extra","type":"uint8","metatype":"integer","primitive":"uint8",` + optional + `}]}},
			{"id":1,"name":"Stop","effective":{"direction":"request","response":"status",` + mandatory + `,"fields":[{"id":0,"name":"Mode","type":"ModeEnum","metatype":"enum","primitive":"uint8",` + mandatory + `}]}},
			{"id":2,"name":"Pause","effective":{"direction":"request","response":"status",` + optional + `,"fields":[]}}
		],
		"events":[],
		"datatypes":[
			{"name":"ModeEnum","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"Off"},{"id":1,"name":"On"},{"id":2,"name":"Eco"}]},
			{"name":"SlotStruct","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"Id","type":"uint8","metatype":"integer","primitive":"uint8",` + mandatory + `},{"id":1,"name":"Tag","type":"uint16","metatype":"integer","primitive":"uint16",` + optional + `},{"id":2,"name":"Note","type":"string","metatype":"string","primitive":"string",` + optional + `}]},
			{"name":"SameStruct","type":"struct","metatype":"object","primitive":"struct","fields":[{"id":0,"name":"A","type":"bool","metatype":"boolean",` + mandatory + `}]}
		]}`
	// kept is a cluster both versions state alike, gone one the later has not.
	kept = `{"id":4661,"name":"Kept","revision":3,"attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean",` + mandatory + `}}],"commands":[],"events":[]}`
	gone = `{"id":4662,"name":"Gone","revision":1,"attributes":[{"id":0,"name":"X","effective":{"type":"bool","metatype":"boolean",` + mandatory + `}}],"commands":[],"events":[]}`
)

// inVersion is the snapshot of clusters at a Matter revision.
func inVersion(tb testing.TB, line string, clusters ...string) version {
	tb.Helper()
	s, err := parseSnapshot([]byte(fmt.Sprintf(`{"matter":{"revision":"%s.0","sourceCommit":"0123456789"},"clusters":[%s]}`, line, strings.Join(clusters, ","))))
	if err != nil {
		tb.Fatal(err)
	}
	return version{line: line, snap: s}
}

// twoVersions generates cluster name of what the lines 1.6 and 1.7 state.
func twoVersions(tb testing.TB, name string, older, newer []string) (*output, error) {
	tb.Helper()
	u, err := mergeSnapshots([]version{inVersion(tb, "1.6", older...), inVersion(tb, "1.7", newer...)})
	if err != nil {
		return nil, err
	}
	return generateVersions(u, name)
}

func holds(t *testing.T, what, src string, want, not []string) {
	t.Helper()
	flat := strings.Join(strings.Fields(src), " ") // gofmt's alignment aside
	for _, w := range want {
		if !strings.Contains(flat, w) {
			t.Errorf("%s lacks %q", what, w)
		}
	}
	for _, n := range not {
		if strings.Contains(flat, n) {
			t.Errorf("%s has %q", what, n)
		}
	}
	if t.Failed() {
		t.Log(src)
	}
}

// TestTwoVersionsOfACluster: the Go types are the union of the versions, each
// identifier of one alone says so, each version has a definition of its own
// with its values, and only what the versions read otherwise has a decoder a
// version.
func TestTwoVersionsOfACluster(t *testing.T) {
	t.Parallel()
	o, err := twoVersions(t, "Probe", []string{probeV1, kept, gone}, []string{probeV2, kept})
	if err != nil {
		t.Fatal(err)
	}
	holds(t, "the package", string(o.Source), []string{
		"(0x1234, revision 1 in Matter 1.6, 2 in Matter 1.7)",
		// The union, with the version of what is not in both.
		"AttrOld datatype.AttributeID = 0x0002 // bool, O, Matter 1.6 only",
		"AttrFresh datatype.AttributeID = 0x0004 // uint32, O, Matter 1.7",
		"ModeEco ModeEnum = 2 // Matter 1.7",
		"FeatureSecond Feature = 1 << 1 // TWO, O, Matter 1.7",
		"CmdPause datatype.CommandID = 0x02 // request → status, O, Matter 1.7",
		"Id uint8 // 0: uint8, M",
		"Tag *uint16", "Note *string",
		// A descriptor a version where they differ, one where not.
		"var defModeEnum = ", "var defModeEnumV1_7 = ",
		"func ModeEnumDef(p *schema.VersionProfile) *spec.Enum { return byVersion(p, defModeEnum, defModeEnumV1_7) }",
		"byVersion(p, defSameStruct, defSameStruct)",
		// A definition a version, each with its own values.
		"var definition = ", "var definitionV1_7 = ", "Revision: 1,", "Revision: 2,",
		`Constraint: spec.Constraint{Text: "max 100"`, `Constraint: spec.Constraint{Text: "max 200"`,
		"Enum: defModeEnumV1_7}", "Struct: defSlotStructV1_7}",
		"return byVersion(p, definition, definitionV1_7)",
		`case "1.6": at = atV1_6 case "1.7": at = atV1_7`,
		// Decoders: the struct, and the payload and the list that hold it.
		"func decodeSlotStructAtV1_6(", "func decodeFillRequestAtV1_6(",
	}, []string{
		"defSameStructV1_7", "decodeSameStructAt", "decodeStopRequestAt",
		"ModeEnum, M, Matter",
	})
	holds(t, "the typed server", string(o.Server), []string{"Old *bool", "Fresh *uint32"}, nil)
}

// TestVersionsThatAgree: a cluster two versions state alike has one
// definition, and one a version has not is nil in it.
func TestVersionsThatAgree(t *testing.T) {
	t.Parallel()
	o, err := twoVersions(t, "Kept", []string{kept, gone}, []string{kept})
	if err != nil {
		t.Fatal(err)
	}
	holds(t, "Kept", string(o.Source), []string{"return byVersion(p, definition, definition)"}, []string{"definitionV1_7", "// Matter 1."})
	if o, err = twoVersions(t, "Gone", []string{kept, gone}, []string{kept}); err != nil {
		t.Fatal(err)
	}
	holds(t, "Gone", string(o.Source), []string{"return byVersion(p, definition, nil)"}, []string{"definitionV1_7"})
	if o, err = twoVersions(t, "Gone", []string{kept}, []string{kept, gone}); err != nil {
		t.Fatal(err)
	}
	holds(t, "Gone, which came", string(o.Source), []string{"return byVersion(p, nil, definition)"}, []string{"definitionV1_7"})
}

// TestVersionsCollide: what one Go identifier cannot be in two versions fails
// the generation, naming the cluster, the element and the versions.
func TestVersionsCollide(t *testing.T) {
	t.Parallel()
	attribute := func(id int, name, effective string) string {
		return fmt.Sprintf(`{"id":4660,"name":"P","attributes":[{"id":%d,"name":%q,"effective":{%s}}],"commands":[],"events":[]}`, id, name, effective)
	}
	datatype := func(d string) string {
		return `{"id":4660,"name":"P","attributes":[],"commands":[],"events":[],"datatypes":[` + d + `]}`
	}
	const (
		u8  = `"type":"uint8","metatype":"integer","primitive":"uint8"`
		u16 = `"type":"uint16","metatype":"integer","primitive":"uint16"`
	)
	structOf := func(field string) string {
		return datatype(`{"name":"S","type":"struct","metatype":"object","primitive":"struct","fields":[` + field + `]}`)
	}
	numbered := func(id int) string {
		return fmt.Sprintf(`{"id":%d,"name":"P","attributes":[],"commands":[],"events":[]}`, id)
	}
	enumOf := func(primitive string, value int) string {
		return datatype(fmt.Sprintf(`{"name":"KindEnum","type":"enum8","metatype":"enum","primitive":%q,"fields":[{"id":%d,"name":"A"}]}`, primitive, value))
	}
	for name, tc := range map[string]struct {
		older, newer string
		want         []string
	}{
		"one name on two ids": {
			attribute(1, "X", u8), attribute(2, "X", u8), []string{"P", "attribute X", "0x01 in Matter 1.6", "0x02 in Matter 1.7"},
		},
		"one id under two names": {
			attribute(1, "X", u8), attribute(1, "Y", u8), []string{"P", "attribute 0x01", "X in Matter 1.6", "Y in Matter 1.7"},
		},
		"an attribute of another type": {
			attribute(1, "X", u8), attribute(1, "X", u16), []string{"P", "attribute X", "Matter 1.6", "Matter 1.7"},
		},
		"a struct field of another type": {
			structOf(`{"id":0,"name":"F",` + u8 + `}`), structOf(`{"id":0,"name":"F",` + u16 + `}`), []string{"P", "S field F", "uint8", "uint16"},
		},
		"an attribute that became nullable": {
			attribute(1, "X", u8), attribute(1, "X", u8+`,"quality":{"nullable":true}`), []string{"P", "attribute X", "Matter 1.6", "Matter 1.7"},
		},
		"a struct field on another id": {
			structOf(`{"id":0,"name":"F",` + u8 + `}`), structOf(`{"id":1,"name":"F",` + u8 + `}`), []string{"P", "S", "field F", "Matter 1.6", "Matter 1.7"},
		},
		"a constant of another value": {
			enumOf("uint8", 1), enumOf("uint8", 2), []string{"P.KindEnum", "constant A", "value 1 in Matter 1.6", "value 2 in Matter 1.7"},
		},
		"a datatype of another Go type": {
			enumOf("uint8", 1), enumOf("uint16", 1), []string{"P.KindEnum", "Go type differs", "Matter 1.6", "Matter 1.7"},
		},
		"another cluster id": {
			numbered(1), numbered(2),
			[]string{"cluster P", "0x0001", "0x0002", "Matter 1.6", "Matter 1.7"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := twoVersions(t, "P", []string{tc.older}, []string{tc.newer})
			if err == nil {
				t.Fatal("generated")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q does not name %q", err, w)
				}
			}
		})
	}
}

// newerFields runs in the package Probe of two versions: a node at Matter 1.6
// that gets a field only 1.7 has does not know it, at any depth, in a request
// and in a write.
const newerFields = `package probe

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

func read(t *testing.T, write func(enc *tlv.Encoder)) spec.Node {
	t.Helper()
	enc := tlv.NewEncoder()
	write(enc)
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// newerSlot is a SlotStruct of 1.7 with its Note.
func newerSlot(enc *tlv.Encoder, tag tlv.Tag) {
	note := "of 1.7"
	SlotStruct{Id: 1, Tag: new(uint16), Note: &note}.EncodeTLV(enc, tag)
}

func TestNewerFieldsAreIgnored(t *testing.T) {
	def := spec.DefinitionsOf(versiontest.Of("1.6")).Cluster(ClusterID)
	if def == nil || def.Revision != 1 {
		t.Fatalf("the definition of 1.6 is %v", def)
	}
	el, err := specserver.NewElements(def, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}

	request := read(t, func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		newerSlot(enc, tlv.ContextTag(0))
		enc.PutUint32(tlv.ContextTag(1), 7)
		_ = enc.EndContainer()
	})
	fields, err := def.Command(CmdFill, spec.Request).DecodeRequest(request)
	if err != nil {
		t.Fatalf("the request is not decoded: %v", err)
	}
	got, ok := fields.(FillRequest)
	if !ok || got.Slot.Id != 1 || got.Extra != nil || got.Slot.Note != nil {
		t.Errorf("the request reads %#v, want the fields of 1.6", fields)
	}
	if err := el.CheckRequest(CmdFill, fields, nil); err != nil {
		t.Errorf("the request is refused: %v", err)
	}

	slots := read(t, func(enc *tlv.Encoder) {
		enc.StartArray(tlv.AnonymousTag())
		newerSlot(enc, tlv.AnonymousTag())
		_ = enc.EndContainer()
	})
	value, err := def.Attribute(AttrSlots).Decode(slots)
	if err != nil {
		t.Fatalf("the written value is not decoded: %v", err)
	}
	if list, ok := value.(spec.List[SlotStruct]); !ok || len(list) != 1 || list[0].Id != 1 || list[0].Note != nil {
		t.Errorf("the written value reads %#v, want the fields of 1.6", value)
	}
	if _, err := el.ValidateWrite(AttrSlots, value, nil); err != nil {
		t.Errorf("the write is refused: %v", err)
	}
	if err := specserver.CheckWrite(def, 0, AttrSlots, value, nil); err != nil {
		t.Errorf("the write is refused: %v", err)
	}

	// The newer reading of the same bytes has the fields, and would be refused.
	newer, err := spec.DecodeStruct[FillRequest](request)
	if err != nil || newer.Extra == nil || newer.Slot.Note == nil {
		t.Fatalf("1.7 reads %#v, %v", newer, err)
	}
	if el.CheckRequest(CmdFill, newer, nil) == nil {
		t.Error("a request with the fields filled in passes at 1.6")
	}
}
`

// TestTwoVersionsAreWritten: the packages of two versions compile with the
// tests written for them, what a node at the older one gets of the newer is
// ignored ([newerFields]), a second run writes nothing, and a run that fails
// on one cluster leaves every file as it was.
func TestTwoVersionsAreWritten(t *testing.T) {
	t.Parallel()
	u, err := mergeSnapshots([]version{inVersion(t, "1.6", probeV1, kept, gone), inVersion(t, "1.7", probeV2, kept)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	names := []string{"Gone", "Kept", "Probe"}
	if err := emit(io.Discard, dir, u, names); err != nil {
		t.Fatal(err)
	}
	var again bytes.Buffer
	if err := emit(&again, dir, u, names); err != nil || again.Len() != 0 {
		t.Errorf("a second run: %v, wrote %q", err, again.String())
	}
	before := filesBelow(t, dir)
	if err := emit(io.Discard, dir, u, []string{"Probe", "Missing"}); err == nil {
		t.Error("an unknown cluster generated")
	}
	moved, err := mergeSnapshots([]version{inVersion(t, "1.6", strings.ReplaceAll(kept, `"revision":3`, `"revision":4`), `{"id":9,"name":"Bad","attributes":[{"id":0,"name":"X","effective":{"type":"t","metatype":"weird"}}],"commands":[],"events":[]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := emit(io.Discard, dir, moved, []string{"Kept", "Bad"}); err == nil {
		t.Error("a cluster of an unknown type generated")
	}
	if after := filesBelow(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Error("a run that failed changed a file")
	}

	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	const virtual = "script/clustergen/testdata/twoversions"
	replace := map[string]string{}
	for name := range before {
		replace[filepath.Join(root, virtual, name)] = filepath.Join(dir, name)
	}
	scratch := t.TempDir()
	fields := filepath.Join(scratch, "newer_fields.go")
	if err := os.WriteFile(fields, []byte(newerFields), 0o600); err != nil {
		t.Fatal(err)
	}
	replace[filepath.Join(root, virtual, "probe", "newer_fields_test.go")] = fields
	overlay, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(file, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	gotool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	args := make([]string, 0, 16)
	args = append(args, "test", "-c", "-vet=off", "-overlay", file, "-o", scratch+string(filepath.Separator))
	for _, p := range []string{"gone", "kept", "probe"} {
		args = append(args, "./"+virtual+"/"+p)
	}
	cmd := exec.CommandContext(t.Context(), gotool, args...) //nolint:gosec // the go tool of this toolchain, fixed arguments
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the packages do not compile: %v\n%s", err, out)
	}
	run := exec.CommandContext(t.Context(), filepath.Join(scratch, "probe.test"), "-test.run", "TestNewerFieldsAreIgnored", "-test.v") //nolint:gosec // the test binary just built
	if out, err := run.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("--- PASS: TestNewerFieldsAreIgnored")) {
		t.Errorf("a node at 1.6 and the fields of 1.7: %v\n%s", err, out)
	}
}

func filesBelow(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path) //nolint:gosec // a file of the test's directory
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		files[name] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
