// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package leveltable

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/versioninput"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const levelA = `{"matter":{"revision":"1.4","tag":"v1","sourceCommit":"0123456789abc","method":"model"},
"deviceTypes":[{"id":256,"revision":3}],
"clusters":[{"id":6,"revision":5,"features":[{"bit":0,"code":"LT"}],"attributes":[0,65533],"requestCommands":[0],"responseCommands":[],"events":[],
"mandatory":{"attributes":[0],"requestCommands":[0],"responseCommands":[],"events":[]}}]}`

const levelB = `{"matter":{"revision":"1.4.2","tag":"v2","sourceCommit":"fedcba","method":"model"},
"deviceTypes":[{"id":256,"revision":3},{"id":560,"revision":1}],
"clusters":[{"id":6,"revision":6,"features":[{"bit":0,"code":"LT"},{"bit":2,"code":"OFFONLY"}],"attributes":[0,1,65533],"requestCommands":[0,1],"responseCommands":[2],"events":[0],
"mandatory":{"attributes":[0,1],"requestCommands":[0,1],"responseCommands":[],"events":[0]}},
{"id":260,"revision":1,"features":[],"attributes":[0],"requestCommands":[],"responseCommands":[],"events":[],"mandatory":{"attributes":[],"requestCommands":[],"responseCommands":[],"events":[]}}]}`

func TestLoadOrdersAndChecks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "1.4.2.json", levelB)
	write(t, dir, "1.4.json", levelA)
	files, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if files[0].Matter.Revision != "1.4" || files[1].Matter.Revision != "1.4.2" {
		t.Fatalf("order %s, %s", files[0].Name, files[1].Name)
	}
	h := Hash(files)
	if len(h) != 64 || h == Hash(files[:1]) {
		t.Errorf("hash %s", h)
	}
	src, err := GoSource(files, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"1.4",   // matter.js v1 (012345678), method model`, "0x0230: 0x02", "features:         map[uint8]LevelSet{0: 0x03, 2: 0x02}", "revisions:        [MaxLevels]uint16{5, 6}",
		// A command id keyed by its direction.
		"requestCommands:  map[datatype.CommandID]LevelSet{0x00: 0x03, 0x01: 0x02}", "responseCommands: map[datatype.CommandID]LevelSet{0x02: 0x02}",
	} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("generated source lacks %q:\n%s", want, src)
		}
	}
	pin := Pin{
		Revision: "1.4.2", DeviceTypes: []uint32{0x100, 0x230}, Clusters: []PinCluster{{ID: 6, Features: []uint8{0, 2}, Attributes: []uint32{0, 1}, RequestCommands: []uint32{1}, ResponseCommands: []uint32{2}, Events: []uint32{0}}},
		DeviceTypeNames: map[uint32]string{0x100: "OnOffLight", 0x230: "Closure"}, ClusterNames: map[uint32]string{6: "OnOff", 0x104: "ClosureControl", 0x39: "BDBI"},
	}
	if err := CheckPin(files, pin); err != nil {
		t.Fatal(err)
	}
	bad := pin
	bad.DeviceTypes = append(bad.DeviceTypes, 0x999)
	bad.Clusters = append(bad.Clusters, PinCluster{ID: 0x777}, PinCluster{ID: 6, Features: []uint8{9}, Attributes: []uint32{0x55}, RequestCommands: []uint32{0x56}, ResponseCommands: []uint32{0x58}, Events: []uint32{0x57}})
	err = CheckPin(files, bad)
	for _, want := range []string{"device type 0x0999", "cluster 0x0777", "feature bit 9 of cluster 0x0006", "attribute 0x0055", "command 0x0056", "event 0x0057"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckPin: %v lacks %q", err, want)
		}
	}
	if err := CheckPin(files, Pin{Revision: "1.6.1"}); err == nil {
		t.Error("a last level that is not the pin's revision")
	}
	doc := Doc(files, pin, map[string][]Internal{"1.4": {{Endpoint: "", Cluster: 6, Kind: "attribute", ID: 1}, {Endpoint: "a", Cluster: 6, Kind: "attribute", ID: 1}, {Endpoint: "b", Cluster: 6, Kind: "cluster", ID: 6}}})
	for _, want := range []string{
		"| `1.4` | `v1` | `012345678` | model | 1 | 1 | 1 | 2 | 1 | 0 |",
		"Device types it does not know (1): Closure `0x0230`.",
		"Clusters it does not know (1): ClosureControl `0x0104`.",
		"| OnOff `0x0006` | attribute `0x0001`; request command `0x0001`; event `0x0000` |",
		"| OnOff `0x0006` | attribute `0x00000001` | (root), `a` |",
		"| OnOff `0x0006` | cluster `0x0006` | `b` |",
		"BDBI `0x0039`",
	} {
		if !bytes.Contains(doc, []byte(want)) {
			t.Errorf("doc lacks %q:\n%s", want, doc)
		}
	}
	page := []byte("head\n" + DocBegin + "\nold\n" + DocEnd + "\ntail\n")
	out, err := Splice(page, doc)
	if err != nil || !bytes.HasPrefix(out, []byte("head\n"+DocBegin)) || !bytes.HasSuffix(out, []byte(DocEnd+"\ntail\n")) {
		t.Fatalf("splice: %v\n%s", err, out)
	}
	if b, ok := Block(out); !ok || !bytes.Equal(b, doc) {
		t.Error("Block does not return the spliced block")
	}
	if _, err := Splice([]byte("no markers"), doc); err == nil {
		t.Error("splice without markers")
	}
	// A doc that ends at the end marker, without a newline, yields the
	// block through the marker instead of slicing past the end.
	if b, ok := Block([]byte(DocBegin + "\nx\n" + DocEnd)); !ok || string(b) != DocBegin+"\nx\n"+DocEnd {
		t.Errorf("Block of a doc ending at the marker = %q, %v", b, ok)
	}
	if _, ok := Block([]byte("no markers")); ok {
		t.Error("block without markers")
	}
}

func TestLoadRejects(t *testing.T) {
	for name, c := range map[string]struct{ file, body string }{
		"misnamed":   {"1.5.json", levelA},
		"bad json":   {"1.4.json", "{"},
		"bad level":  {"x.json", strings.Replace(levelA, `"1.4"`, `"x"`, 1)},
		"empty":      {"", ""},
		"unreadable": {"1.4.json/", ""},
	} {
		dir := t.TempDir()
		switch {
		case c.file == "":
		case strings.HasSuffix(c.file, "/"):
			if err := os.Mkdir(filepath.Join(dir, strings.TrimSuffix(c.file, "/")), 0o700); err != nil {
				t.Fatal(err)
			}
		default:
			write(t, dir, c.file, c.body)
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("%s: Load accepted it", name)
		}
	}
	dir := t.TempDir()
	for i := range MaxLevels + 1 {
		l := "1." + string(rune('0'+i))
		write(t, dir, l+".json", strings.Replace(levelA, `"1.4"`, `"`+l+`"`, 1))
	}
	if _, err := Load(dir); err == nil {
		t.Error("more levels than a LevelSet holds")
	}
	if _, err := LoadPin(filepath.Join(dir, "none.json")); err == nil {
		t.Error("LoadPin of a missing file")
	}
	write(t, dir, "bad.json", "{")
	if _, err := LoadPin(filepath.Join(dir, "bad.json")); err == nil {
		t.Error("LoadPin of bad JSON")
	}
	// A level file whose commands state no direction (one merged list) is
	// refused, not read as a cluster without commands.
	legacy := t.TempDir()
	write(t, legacy, "1.4.json", strings.Replace(levelA, `"requestCommands":[0],"responseCommands":[]`, `"commands":[0]`, 1))
	if _, err := Load(legacy); err == nil || !strings.Contains(err.Error(), "without their direction") {
		t.Errorf("Load of a merged-format level: %v", err)
	}
	// A pin command without a direction in either layer is refused.
	write(t, dir, "nodir.json", `{"matter":{"revision":"1.4.2"},"deviceTypes":[],"clusters":[{"id":6,"name":"C","features":[],"commands":[{"id":1,"name":"X"}]}]}`)
	if _, err := LoadPin(filepath.Join(dir, "nodir.json")); err == nil || !strings.Contains(err.Error(), "C.X") {
		t.Errorf("LoadPin of a command without a direction: %v", err)
	}
	// A pin feature without a bit, or with one the 32-bit FeatureMap
	// cannot carry, is refused rather than skipped.
	for name, feature := range map[string]string{"nobit": `{"name":"F"}`, "bit32": `{"name":"F","bit":32}`} {
		write(t, dir, name+".json", `{"matter":{"revision":"1.4.2"},"deviceTypes":[],"clusters":[{"id":6,"name":"C","features":[`+feature+`]}]}`)
		if _, err := LoadPin(filepath.Join(dir, name+".json")); err == nil || !strings.Contains(err.Error(), "C.F") {
			t.Errorf("LoadPin of a feature %s: %v, want a refusal naming C.F", name, err)
		}
	}
}

func TestLevelOrder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"1.4", "1.4.1", -1}, {"1.4.2", "1.5.1", -1}, {"1.6.1", "1.6.0", 1}, {"1.4", "1.4", 0}, {"a", "b", -1}} {
		if got := CompareLevels(c.a, c.b); got != c.want {
			t.Errorf("CompareLevels(%s, %s) = %d", c.a, c.b, got)
		}
	}
	if _, err := ParseLevel("1..4"); err == nil {
		t.Error("an empty part")
	}
	if short("abc") != "abc" {
		t.Error("short")
	}
}

func TestLoadPinOfTheSnapshot(t *testing.T) {
	pin, err := LoadPin(filepath.Join("..", "..", "..", "parity", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pin.Revision == "" || len(pin.Clusters) == 0 || pin.ClusterNames[6] != "OnOff" {
		t.Fatalf("pin %s, %d clusters", pin.Revision, len(pin.Clusters))
	}
}

// TestListOrNone: an empty name list renders as "none", any other joined.
func TestListOrNone(t *testing.T) {
	t.Parallel()
	if got := listOrNone(nil); got != "none" {
		t.Errorf("listOrNone(nil) = %q", got)
	}
	if got := listOrNone([]string{"a", "b"}); got != "a, b" {
		t.Errorf("listOrNone = %q", got)
	}
}

// TestAPreviewHasTablesOfItsOwn: the level of a version in preview is read
// from its snapshot, its bit follows those of the level files, and the tables
// of those files are the ones without it.
func TestAPreviewHasTablesOfItsOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, "1.4.json", levelA)
	files, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	const next = `{"matter":{"revision":"1.5.0"},"globalAttributeOrder":[65533,65532],"deviceTypes":[{"id":257,"name":"D"}],
"clusters":[{"id":7,"name":"C","revision":2,"features":[{"name":"F","bit":3}],"attributes":[{"id":4,"name":"A"}],
"commands":[{"id":1,"name":"X","direction":"request"},{"id":2,"name":"Y","direction":"response"}],"events":[{"id":5,"name":"E"}]}]}`
	f, err := FromSnapshot("preview", []byte(next))
	if err != nil {
		t.Fatal(err)
	}
	alone, err := GoSource(files, nil)
	if err != nil {
		t.Fatal(err)
	}
	src, err := GoSource(files, []File{f})
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	i, j := strings.Index(text, "// levels are"), strings.Index(text, "// previewLevels are")
	if i < 0 || j < 0 || !strings.Contains(string(alone), text[i:j]) {
		t.Error("the tables of the level files differ beside a version in preview")
	}
	for _, want := range []string{
		`"1.5.0", // preview`, "0x0101: 0x02", "revisions:        [MaxLevels]uint16{0, 2}", "map[uint8]LevelSet{3: 0x02}",
		"map[datatype.AttributeID]LevelSet{0x0004: 0x02, 0xFFFC: 0x02, 0xFFFD: 0x02}",
		"requestCommands:  map[datatype.CommandID]LevelSet{0x01: 0x02}", "responseCommands: map[datatype.CommandID]LevelSet{0x02: 0x02}",
		"events:           map[datatype.EventID]LevelSet{0x05: 0x02}",
	} {
		if j < 0 || !strings.Contains(text[j:], want) {
			t.Errorf("the tables of the preview lack %q", want)
		}
	}
	for name, bad := range map[string]string{
		"not JSON":              "{",
		"no global order":       `{"matter":{"revision":"1.5.0"}}`,
		"a mistyped order":      `{"matter":{"revision":"1.5.0"},"globalAttributeOrder":{}}`,
		"an undirected command": strings.Replace(next, `,"direction":"request"`, "", 1),
	} {
		if _, err := FromSnapshot("preview", []byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	old := f
	old.Matter.Revision = "1.4"
	if _, err := GoSource(files, []File{old}); err == nil {
		t.Error("a preview at a level the files have")
	}
	if _, err := GoSource(files, make([]File, MaxLevels)); err == nil {
		t.Error("more levels than a set holds")
	}
	if _, err := Previews(dir); err == nil {
		t.Error("previews of a directory without snapshots")
	}
}

// TestPreviewsOfTheModule: the module's own previews are the versions its
// inputs mark as overlays, each at its level.
func TestPreviewsOfTheModule(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..")
	in, err := versioninput.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, i := range in {
		if i.Overlay {
			want = append(want, i.Level)
		}
	}
	files, err := Previews(root)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(files))
	for i := range files {
		got = append(got, files[i].Matter.Revision)
	}
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("previews at %v, want %v", got, want)
	}
}
