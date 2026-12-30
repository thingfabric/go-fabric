// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package chipdm

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/parity/preview"
	"thingfabric.dev/go-fabric/script/zapextract/zap"
)

// The cross-check of the versions in preview (ADR 0039 decision 7). It
// needs the checkout for the ZAP XML and for the data model the overlay is held
// to. A finding here starts work; the value it prints is never a source.

var updateRejected = flag.Bool("update-preview-rejected", false,
	"rewrite the rejected values of parity/preview/<version>.gaps.json")

var previewOnce struct {
	sync.Once
	input map[string]zap.Input
	chip  map[string]*ChipModel
	skip  string
	err   error
}

// eachPreview runs a test for every version in preview, with the input of
// zap.Extract and the version's data model. It skips and fails as chipModel does.
func eachPreview(t *testing.T, test func(t *testing.T, in zap.Input, chip *Model)) {
	t.Helper()
	pin, root := makeVar(t, "CHIP_TEST_IMAGE_COMMIT"), chipRoot()
	previewOnce.Do(func() {
		previewOnce.input, previewOnce.chip = map[string]zap.Input{}, map[string]*ChipModel{}
		for _, version := range preview.Versions() {
			if _, err := TreeID(root, pin, version); err != nil {
				previewOnce.skip = "no data_model/" + version + " at the pin in " + root + ": " + err.Error()
				return
			}
			if err := zap.Available(root, pin); err != nil {
				previewOnce.skip = "no " + zap.Dir + " at the pin in " + root + ": " + err.Error()
				return
			}
			if previewOnce.input[version], previewOnce.err = zap.Load(root, pin, version); previewOnce.err != nil {
				return
			}
			if previewOnce.chip[version], previewOnce.err = ReadChipModel(root, pin, version); previewOnce.err != nil {
				return
			}
		}
	})
	switch {
	case previewOnce.err != nil && os.Getenv(chipDetails) == "":
		t.Fatalf("a version in preview cannot be read (why: %s=1, locally)", chipDetails)
	case previewOnce.err != nil:
		t.Fatal(previewOnce.err)
	case previewOnce.skip != "" && os.Getenv("GOFABRIC_CHIP_REQUIRED") != "":
		t.Fatalf("GOFABRIC_CHIP_REQUIRED is set, but %s", previewOnce.skip)
	case previewOnce.skip != "":
		t.Skip("connectedhomeip checkout: " + previewOnce.skip)
	}
	for _, version := range preview.Versions() {
		t.Run(version, func(t *testing.T) { test(t, previewOnce.input[version], previewOnce.chip[version].Model) })
	}
}

// chipDetails is the environment variable that shows the other side of a
// difference. CI never sets it: its logs are public, and the data model of a
// version in preview is not (ADR 0015).
const chipDetails = "GOFABRIC_CHIP_DETAILS"

// shown is a difference as a failure prints it: path, property and the module's
// value. Without the module's side the last name of the path is one only the
// other side has, so it is left out too.
func shown(d Difference) string {
	if os.Getenv(chipDetails) != "" {
		return d.String()
	}
	path := d.Path
	if d.Ours == "absent" {
		path = path[:strings.LastIndex(path, ".")+1] + "*"
	}
	return fmt.Sprintf("%s %s: ours %q (the whole difference: %s=1, locally)", path, d.Property, d.Ours, chipDetails)
}

// findings are the differences of a snapshot no acknowledgement explains.
func findings(t *testing.T, snapshot []byte, chip *Model, version string) []Difference {
	t.Helper()
	m, _, err := LoadSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return Reconcile(Compare(m, chip).Differences, Acknowledged).Unexplained
}

// merge merges an extraction with the committed fills.
func merge(t *testing.T, o *preview.Overlay) []byte {
	t.Helper()
	data, err := preview.Encode(o)
	if err != nil {
		t.Fatal(err)
	}
	fills, err := os.ReadFile(filepath.Join(repoRoot, "parity", "preview", o.Version+".fills.json"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := preview.Merge(parity.SchemaJSON(), data, fills)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestShownDifference: a failure for a version in preview does not print the
// other side, nor a name only that side has.
func TestShownDifference(t *testing.T) {
	t.Setenv(chipDetails, "")
	for _, d := range []Difference{
		{Path: "OnOff.OnTime", Property: "conformance", Chip: "secret", Ours: "o"},
		{Path: "OnOff.Secret", Property: "attribute", Chip: "present", Ours: "absent"},
	} {
		if got := strings.ToLower(shown(d)); strings.Contains(got, "secret") || !strings.Contains(got, strings.ToLower(chipDetails)) {
			t.Errorf("shown as %s", got)
		}
	}
	t.Setenv(chipDetails, "1")
	if got := shown(Difference{Path: "OnOff.OnTime", Chip: "secret"}); !strings.Contains(got, "secret") {
		t.Errorf("shown with %s as %s", chipDetails, got)
	}
}

// TestAddsAbove: a change below an element the overlay adds is fresh, one
// beside it or below a changed one is not.
func TestAddsAbove(t *testing.T) {
	added := zap.Change{Path: "Player.Launcher", Aspect: "presence", Base: "absent"}
	for _, tc := range []struct {
		parent zap.Change
		path   string
		want   bool
	}{
		{added, "Player.Launcher.AP", true},
		{added, "Player.Launcher", false},
		{added, "Player.LauncherOther", false},
		{zap.Change{Path: "Player.Launcher", Aspect: "conformance", Base: "O"}, "Player.Launcher.AP", false},
	} {
		if got := addsAbove(tc.parent, zap.Change{Path: tc.path}); got != tc.want {
			t.Errorf("%s below %+v: %t", tc.path, tc.parent, got)
		}
	}
}

// TestChipDataModelPreviewPins holds the Makefile's list of versions to the
// overlays, and the overlays to the pinned commit.
func TestChipDataModelPreviewPins(t *testing.T) {
	versions := preview.Versions()
	if got := strings.Fields(makeVar(t, "CHIP_PREVIEW_VERSIONS")); !slices.Equal(got, versions) {
		t.Errorf("the Makefile's CHIP_PREVIEW_VERSIONS are %v, the versions in preview %v", got, versions)
	}
	pin := makeVar(t, "CHIP_TEST_IMAGE_COMMIT")
	for _, version := range versions {
		o, err := preview.LoadOverlay(version)
		if err != nil {
			t.Fatal(err)
		}
		if o.Source.Commit != pin {
			t.Errorf("the overlay of %s is read at %s, the pin is %s: make generate-preview-overlay", version, o.Source.Commit, pin)
		}
	}
}

// TestChipDataModelPreview holds a version in preview to the data model of its
// directory: every difference is acknowledged, a gap or withheld, and every
// gap and withheld element explains one. An acknowledgement of the snapshot's own
// comparison applies too; that one holds it to its use.
func TestChipDataModelPreview(t *testing.T) {
	eachPreview(t, func(t *testing.T, in zap.Input, chip *Model) {
		t.Helper()
		snapshot, err := preview.Snapshot(in.Version)
		if err != nil {
			t.Fatal(err)
		}
		usedGap, usedWithheld := map[int]bool{}, map[int]bool{}
		for _, d := range findings(t, snapshot, chip, in.Version) {
			if i := slices.IndexFunc(in.Lists.Gaps, func(g preview.Gap) bool { return gapExplains(g, d) }); i >= 0 {
				usedGap[i] = true
				continue
			}
			if i := slices.IndexFunc(in.Lists.Withheld, func(w preview.Withheld) bool { return withheldExplains(w, d) }); i >= 0 {
				usedWithheld[i] = true
				continue
			}
			t.Errorf("unexplained difference at %s: %s — a fill with a source, or a gap or a withheld element with a reason "+
				"(parity/preview/%s.*.json)", in.Version, shown(d), in.Version)
		}
		for i, g := range in.Lists.Gaps {
			if g.Reason == "" {
				t.Errorf("the gap %s %s has no reason", g.Path, g.Property)
			}
			if !usedGap[i] {
				t.Errorf("the gap %s %s is not needed — remove it", g.Path, g.Property)
			}
		}
		for i, w := range in.Lists.Withheld {
			if w.Reason == "" {
				t.Errorf("%s %s is withheld without a reason", w.Kind, w.Path)
			}
			if !usedWithheld[i] {
				t.Errorf("%s %s is withheld without need — remove it", w.Kind, w.Path)
			}
		}
	})
}

// gapExplains matches a gap: the path as an acknowledgement's, the property and
// the module's value. The other side's value is not on record.
func gapExplains(g preview.Gap, d Difference) bool {
	a := Acknowledgement{Path: g.Path, Property: g.Property, Chip: d.Chip, Ours: g.Ours}
	return a.matches(d)
}

// withheldExplains matches a withheld revision, the absence of a withheld
// element, and that of an optional requirement of a withheld cluster.
func withheldExplains(w preview.Withheld, d Difference) bool {
	if w.Kind == "revision" {
		return d.Property == w.Kind && canonicalName(d.Path) == canonicalName(w.Path)
	}
	if d.Chip != "present" || d.Ours != "absent" {
		return false
	}
	if canonicalName(d.Path) == canonicalName(w.Path) && d.Property == w.Kind {
		return true
	}
	return d.Property == "requirement" && slices.ContainsFunc(w.OptionalFor, func(dt string) bool {
		return canonicalName(d.Path) == canonicalName(dt+"."+w.Path+" (server)") || canonicalName(d.Path) == canonicalName(dt+"."+w.Path+" (client)")
	})
}

// TestChipDataModelPreviewReproducible: the committed overlay is what the
// extractor makes of the checkout and the lists, and every entry of the
// extractor's type tables is needed by an element.
func TestChipDataModelPreviewReproducible(t *testing.T) {
	eachPreview(t, func(t *testing.T, in zap.Input, _ *Model) {
		t.Helper()
		res, err := zap.Extract(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := preview.Encode(res.Overlay)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(repoRoot, "parity", "preview", in.Version+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("parity/preview/%s.json is out of date: make generate-preview-overlay", in.Version)
		}
		for _, name := range res.UnusedTypes {
			t.Errorf("the extractor maps the type %s, which no element has", name)
		}
	})
}

// verdict judges a change the XML proposes by the findings before and after
// it: it stands when it resolves a finding and leaves none. An element of a new
// cluster, or of one the overlay adds, has no finding before: it stands when it
// causes none.
func verdict(ch zap.Change, before, after []Difference, fresh bool) bool {
	about := func(d Difference) bool { return concerns(ch, d) }
	return !slices.ContainsFunc(after, about) && (fresh || slices.ContainsFunc(before, about))
}

// addsAbove reports whether parent adds the element ch's is a part of: the
// feature of a requirement the device type did not have.
func addsAbove(parent, ch zap.Change) bool {
	return parent.Aspect == "presence" && parent.Base == "absent" && strings.HasPrefix(ch.Path, parent.Path+".")
}

// concerns reports whether a difference is about the aspect a change changes.
func concerns(ch zap.Change, d Difference) bool {
	if canonicalName(d.Path) != canonicalName(ch.Path) {
		return false
	}
	switch aspect, _, _ := strings.Cut(ch.Aspect, "."); {
	case ch.Aspect == "presence" && ch.Zap == "absent":
		return true // whatever differed goes with the element
	case ch.Aspect == "presence", ch.Aspect == "condition":
		return d.Chip == "present" && d.Ours == "absent" || d.Chip == "absent" && d.Ours == "present"
	case aspect == "access":
		return strings.HasPrefix(d.Property, "access")
	default:
		return d.Property == aspect
	}
}

// survey extracts without the committed rejections and judges every change,
// until what stands resolves a finding each: a rejected type or element takes
// changes below it along.
func survey(t *testing.T, in zap.Input, chip *Model) []preview.Rejected {
	t.Helper()
	before := findings(t, in.Base, chip, in.Version)
	in.Lists = &preview.Lists{Withheld: in.Lists.Withheld}
	in.Survey = true
	for {
		res, err := zap.Extract(in)
		if err != nil {
			t.Fatal(err)
		}
		in.Lists.Rejected = res.Rejected
		after := findings(t, merge(t, res.Overlay), chip, in.Version)
		known := len(in.Lists.Rejected)
		for _, ch := range res.Changes {
			cluster, _, _ := strings.Cut(ch.Path, ".")
			fresh := slices.ContainsFunc(res.Overlay.Clusters, func(c *preview.ClusterChange) bool { return c.New && c.Name == cluster }) ||
				slices.ContainsFunc(res.Changes, func(parent zap.Change) bool { return addsAbove(parent, ch) })
			if !verdict(ch, before, after, fresh) {
				in.Lists.Rejected = append(in.Lists.Rejected, preview.Rejected{Path: ch.Path, Aspect: ch.Aspect, Zap: ch.Zap})
			}
		}
		if len(in.Lists.Rejected) == known {
			break
		}
	}
	slices.SortFunc(in.Lists.Rejected, func(a, b preview.Rejected) int {
		return strings.Compare(a.Path+"\x00"+a.Aspect, b.Path+"\x00"+b.Aspect)
	})
	return in.Lists.Rejected
}

// TestChipDataModelPreviewRejected holds the list of the values that are not
// taken over to the verdict, in both directions, and the overlay to the clusters
// it is needed for.
func TestChipDataModelPreviewRejected(t *testing.T) {
	eachPreview(t, func(t *testing.T, in zap.Input, chip *Model) {
		t.Helper()
		want := survey(t, in, chip)
		if *updateRejected {
			lists := *in.Lists
			lists.Rejected = want
			data, err := preview.Encode(&lists)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(repoRoot, "parity", "preview", in.Version+".gaps.json")
			if err := os.WriteFile(file, data, 0o644); err != nil { //nolint:gosec // a committed file
				t.Fatal(err)
			}
			return
		}
		text := func(r preview.Rejected) string {
			return fmt.Sprintf("%s %s (zap %q)", r.Path, r.Aspect, r.Zap)
		}
		for _, r := range want {
			if !slices.Contains(in.Lists.Rejected, r) {
				t.Errorf("not on the list of the values not taken over: %s", text(r))
			}
		}
		for _, r := range in.Lists.Rejected {
			if !slices.Contains(want, r) {
				t.Errorf("on the list of the values not taken over without need: %s", text(r))
			}
		}
		if t.Failed() {
			t.Log("review, then: go test ./internal/chipdm/ -run TestChipDataModelPreviewRejected -args -update-preview-rejected")
		}

		overlay, err := preview.LoadOverlay(in.Version)
		if err != nil {
			t.Fatal(err)
		}
		before := findings(t, in.Base, chip, in.Version)
		for _, c := range overlay.Clusters {
			if !slices.ContainsFunc(before, func(d Difference) bool {
				name, _, _ := strings.Cut(d.Path, ".")
				return canonicalName(name) == canonicalName(c.Name)
			}) {
				t.Errorf("the overlay changes %s, without need", c.Name)
			}
		}
	})
}

// TestChipDataModelPreviewNegativeControl: with the revisions the list keeps out,
// the check has findings it has not without them.
func TestChipDataModelPreviewNegativeControl(t *testing.T) {
	eachPreview(t, func(t *testing.T, in zap.Input, chip *Model) {
		t.Helper()
		lists := *in.Lists
		lists.Rejected = slices.DeleteFunc(slices.Clone(lists.Rejected), func(r preview.Rejected) bool { return r.Aspect == "revision" })
		if len(lists.Rejected) == len(in.Lists.Rejected) {
			t.Fatal("no revision to put in")
		}
		before := len(findings(t, merge(t, extract(t, in)), chip, in.Version))
		in.Lists = &lists
		if after := len(findings(t, merge(t, extract(t, in)), chip, in.Version)); after <= before {
			t.Error("a revision that is not taken over causes no finding")
		}
	})
}

func extract(t *testing.T, in zap.Input) *preview.Overlay {
	t.Helper()
	res, err := zap.Extract(in)
	if err != nil {
		t.Fatal(err)
	}
	return res.Overlay
}

// TestChipDataModelPreviewText: no text of a description or summary of the XML
// is in a committed file, whatever its key.
func TestChipDataModelPreviewText(t *testing.T) {
	prose := regexp.MustCompile(`(?s)<description[^>]*>(.*?)</description>|\b(?:summary|description)="([^"]*)"`)
	eachPreview(t, func(t *testing.T, in zap.Input, _ *Model) {
		t.Helper()
		var committed strings.Builder
		for _, part := range []string{"", ".fills", ".gaps", ".stamps"} {
			data, err := os.ReadFile(filepath.Join(repoRoot, "parity", "preview", in.Version+part+".json"))
			if err != nil {
				t.Fatal(err)
			}
			committed.WriteString(strings.ToLower(string(data)))
		}
		n := 0
		for _, f := range in.Tree.Files {
			data, err := zap.Show(chipRoot(), in.Tree.Commit, zap.Dir+"/"+f.Name)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range prose.FindAllStringSubmatch(string(data), -1) {
				words := strings.Fields(strings.ToLower(m[1] + m[2]))
				if len(words) < 4 {
					continue
				}
				n++
				if strings.Contains(committed.String(), strings.Join(words, " ")) {
					t.Errorf("a description of %s is in parity/preview/%s.*.json", f.Name, in.Version)
				}
			}
		}
		if n == 0 {
			t.Fatal("no description to look for")
		}
	})
}

// TestChipDataModelPreviewSources resolves every source of a preview at the
// pin: the file is there, has the line and carries the Apache-2.0 notice.
func TestChipDataModelPreviewSources(t *testing.T) {
	eachPreview(t, func(t *testing.T, in zap.Input, _ *Model) {
		t.Helper()
		overlay, err := preview.LoadOverlay(in.Version)
		if err != nil {
			t.Fatal(err)
		}
		fills, err := preview.LoadFills(in.Version)
		if err != nil {
			t.Fatal(err)
		}
		root, places := chipRoot(), map[string]bool{}
		for _, f := range fills {
			places[f.Source] = true
		}
		for _, s := range overlay.AllSources() {
			kind, rest, _ := strings.Cut(s, ":")
			rest = strings.TrimSuffix(rest, " absent")
			switch kind {
			case "zap":
				places[zap.Dir+"/"+rest] = true
			case "file":
				places[rest] = true
			}
		}
		if len(places) == 0 {
			t.Fatal("no source to resolve")
		}
		for place := range places {
			if err := zap.CheckSource(root, in.Tree.Commit, place); err != nil {
				t.Error(err)
			}
		}
	})
}
