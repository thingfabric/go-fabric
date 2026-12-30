// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package paritytest is the shared support of the cluster packages'
// *_parity_matterjs_test.go files: the cluster entries of
// parity/schema.json, the matter.js HEAD pin, and one evaluator for the
// matter.js conformance expressions those tests check a server's
// attribute, command and event lists against.
//
// It is imported by tests only. Keeping one copy means a conformance form
// the evaluator learns for one cluster is learnt for all of them.
package paritytest

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	matterparity "thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/parity/preview"
	"thingfabric.dev/go-fabric/schema"
)

// Element is an attribute, command or event of a cluster entry in the
// snapshot. A field the extractor did not emit stays zero: a derived
// cluster (one with a "type" base in matter.js) carries only what it
// overrides.
type Element struct {
	ID          uint32 `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Conformance string `json:"conformance"`
	Access      string `json:"access"`
	Constraint  string `json:"constraint"`
	Quality     string `json:"quality"`
	Priority    string `json:"priority"`
	Direction   string `json:"direction"`
	Response    string `json:"response"`
	Default     any    `json:"default"`
	// Effective is the element as matter.js's operational model resolves
	// it, inherited parts included (the snapshot's resolved layer).
	Effective *Effective `json:"effective"`
}

// Effective is the resolved description of an element or a feature: the
// parts of the snapshot's "effective" object the parity checks compare.
type Effective struct {
	Type        string          `json:"type"`
	Metatype    string          `json:"metatype"`
	Primitive   string          `json:"primitive"`
	Conformance *Text           `json:"conformance"`
	Constraint  *Text           `json:"constraint"`
	Access      *Access         `json:"access"`
	Quality     map[string]bool `json:"quality"`
	Direction   string          `json:"direction"`
	Response    string          `json:"response"`
	Priority    string          `json:"priority"`
	Title       string          `json:"title"`
}

// Text is a resolved aspect's printed form.
type Text struct {
	Text string `json:"text"`
}

// Access is a resolved access aspect.
type Access struct {
	RW        string `json:"rw"`
	ReadPriv  string `json:"readPriv"`
	WritePriv string `json:"writePriv"`
	Fabric    string `json:"fabric"`
	Timed     bool   `json:"timed"`
}

// Feature is a FeatureMap bit of a cluster entry.
type Feature struct {
	Name        string     `json:"name"`
	Conformance string     `json:"conformance"`
	Bit         uint32     `json:"bit"`
	Effective   *Effective `json:"effective"`
}

// Cluster is one cluster entry of the snapshot. The element lists hold
// pointers, so a range over them does not copy each element.
type Cluster struct {
	ID         uint32     `json:"id"`
	Name       string     `json:"name"`
	Revision   uint16     `json:"revision"`
	Attributes []*Element `json:"attributes"`
	Commands   []*Element `json:"commands"`
	Events     []*Element `json:"events"`
	Features   []Feature  `json:"features"`
	// Base names the cluster this one derives from, empty for none.
	Base string `json:"base"`
}

// Attribute returns the attribute named name, or fails tb.
func (c *Cluster) Attribute(tb testing.TB, name string) *Element {
	tb.Helper()
	return find(tb, c, "attribute", c.Attributes, name)
}

// Command returns the command named name, or fails tb.
func (c *Cluster) Command(tb testing.TB, name string) *Element {
	tb.Helper()
	return find(tb, c, "command", c.Commands, name)
}

// Event returns the event named name, or fails tb.
func (c *Cluster) Event(tb testing.TB, name string) *Element {
	tb.Helper()
	return find(tb, c, "event", c.Events, name)
}

func find(tb testing.TB, c *Cluster, kind string, list []*Element, name string) *Element {
	tb.Helper()
	for _, e := range list {
		if e.Name == name {
			return e
		}
	}
	tb.Fatalf("matter.js %s (0x%04X) has no %s %s", c.Name, c.ID, kind, name)
	return &Element{}
}

// ClusterSnapshot returns the snapshot entry of cluster id, or fails tb.
func ClusterSnapshot(tb testing.TB, id datatype.ClusterID) *Cluster {
	tb.Helper()
	return clusterOf(tb, clusterIndex(), "the matter.js schema snapshot", id)
}

// ClusterSnapshotAt returns the entry of cluster id in the snapshot the
// definitions of p's version are generated from, or fails tb.
func ClusterSnapshotAt(tb testing.TB, p *schema.VersionProfile, id datatype.ClusterID) *Cluster {
	tb.Helper()
	return clusterSnapshotAt(tb, versiondef.Line(p, "a snapshot"), id)
}

func clusterSnapshotAt(tb testing.TB, line string, id datatype.ClusterID) *Cluster {
	tb.Helper()
	if line == snapshotLine() {
		return ClusterSnapshot(tb, id)
	}
	return clusterOf(tb, indexAt(tb, line), "the snapshot of Matter "+line, id)
}

// SnapshotAt is the snapshot the definitions of p's version are generated
// from, in the form of parity/schema.json: that one, or the one a version in
// preview has with its overlay merged in. It fails tb without one.
func SnapshotAt(tb testing.TB, p *schema.VersionProfile) []byte {
	tb.Helper()
	line := versiondef.Line(p, "a snapshot")
	if line == snapshotLine() {
		return matterparity.SchemaJSON()
	}
	raw, err := previews(line)
	if err != nil {
		tb.Fatalf("the module has no snapshot of Matter %s: %v", line, err)
	}
	return bytes.Clone(raw)
}

func indexAt(tb testing.TB, line string) map[datatype.ClusterID]json.RawMessage {
	tb.Helper()
	index, err := previewIndex(line)
	if err != nil {
		tb.Fatalf("the module has no snapshot of Matter %s: %v", line, err)
	}
	return index
}

// previews are the merged snapshots of the versions in preview, by line, and
// previewIndex their cluster entries; each is made once.
var (
	previews     = byLine(preview.Snapshot)
	previewIndex = byLine(func(line string) (map[datatype.ClusterID]json.RawMessage, error) {
		raw, err := previews(line)
		return indexOf(raw, "clusters"), err
	})
)

func byLine[T any](read func(line string) (T, error)) func(line string) (T, error) {
	var of sync.Map
	return func(line string) (T, error) {
		once, _ := of.LoadOrStore(line, sync.OnceValues(func() (T, error) { return read(line) }))
		return once.(func() (T, error))() //nolint:errcheck // the map holds nothing else
	}
}

// snapshotLine is the line the embedded snapshot states.
var snapshotLine = sync.OnceValue(func() string {
	var s struct {
		Matter struct {
			Revision string `json:"revision"`
		} `json:"matter"`
	}
	_ = json.Unmarshal(matterparity.SchemaJSON(), &s)
	major, rest, _ := strings.Cut(s.Matter.Revision, ".")
	minor, _, _ := strings.Cut(rest, ".")
	return major + "." + minor
})

// CustomClusterSnapshot returns the entry of cluster id in the snapshot of
// clusters outside the Matter model at path, a host's
// (docs/reference/custom-clusters.md), or fails tb.
func CustomClusterSnapshot(tb testing.TB, path string, id datatype.ClusterID) *Cluster {
	tb.Helper()
	return clusterOf(tb, indexOf(readFile(tb, path), "clusters"), path, id)
}

// CustomExtensionSnapshot returns the entry of what is added to the standard
// cluster id in the same snapshot, or fails tb. It has no revision and no
// features.
func CustomExtensionSnapshot(tb testing.TB, path string, id datatype.ClusterID) *Cluster {
	tb.Helper()
	return clusterOf(tb, indexOf(readFile(tb, path), "extensions"), path+" (extensions)", id)
}

func readFile(tb testing.TB, path string) []byte {
	tb.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the snapshot the test names
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func clusterOf(tb testing.TB, index map[datatype.ClusterID]json.RawMessage, what string, id datatype.ClusterID) *Cluster {
	tb.Helper()
	// Each call decodes its own copy, so a test that changes what it was
	// handed cannot change what the next one reads.
	c := &Cluster{}
	raw, ok := index[id]
	if !ok || json.Unmarshal(raw, c) != nil {
		tb.Fatalf("%s has no cluster 0x%04X", what, id)
	}
	return c
}

// clusterIndex splits the snapshot into its cluster entries once: the
// resolved layer makes the whole snapshot several megabytes, too much to
// decode again for every check. A snapshot that does not parse yields an
// empty index, and every lookup fails (package parity's own test names
// the parse error).
var clusterIndex = sync.OnceValue(func() map[datatype.ClusterID]json.RawMessage {
	return indexOf(matterparity.SchemaJSON(), "clusters")
})

// indexOf are the entries of a snapshot's list, by id.
func indexOf(snapshot []byte, list string) map[datatype.ClusterID]json.RawMessage {
	var s map[string]json.RawMessage
	var entries []json.RawMessage
	_ = json.Unmarshal(snapshot, &s)
	_ = json.Unmarshal(s[list], &entries)
	index := make(map[datatype.ClusterID]json.RawMessage, len(entries))
	for _, raw := range entries {
		var head struct {
			ID datatype.ClusterID `json:"id"`
		}
		_ = json.Unmarshal(raw, &head)
		index[head.ID] = raw
	}
	return index
}

// Conformance decides whether a matter.js conformance expression makes an
// element mandatory (required) or permitted (allowed), given which names
// hold — feature names, and for a command's conformance the names of the
// other commands the server supports.
//
// It models the forms the clusters checked here use, as matter.js reads them
// (packages/model/src/aspects/Conformance.ts:913-1062 at 2fc8945be):
// comma-separated terms are alternatives tried in order ("Resume, O",
// "PRSCONST, [AUTO]"); a term in brackets is optional when it holds; "M" is
// mandatory, "O" optional; "X" and "D" (disallowed, deprecated) never hold; a
// name holds when names says so; "A | B" holds when either side does; a choice
// suffix ("O.a+") is dropped. "Rev >= vN" holds as optional at the shipped
// revision, a rule of this package: matter.js answers it as conditional
// (:995-997).
//
// A form it does not model — negation ("!OFFONLY"), conjunction
// ("MS & !AS"), a group in parentheses or a comparison other than the
// revision's — fails the test (tb.Fatalf) rather than answering "not
// allowed": a caller computing the mandatory set would otherwise drop a
// mandatory element silently.
func Conformance(tb testing.TB, expr string, names map[string]bool) (required, allowed bool) {
	tb.Helper()
	// Every term is checked before any is evaluated: an unmodelled form
	// behind a term that holds still fails. A revision term is modelled in
	// the "Rev >= vN" form only, which holds at the snapshot's revision; in
	// a conjunction or as another comparison it is unmodelled.
	for term := range strings.SplitSeq(expr, ",") {
		inner, _ := conformanceTerm(term)
		if strings.HasPrefix(inner, "Rev") {
			if !revAtLeast.MatchString(inner) {
				tb.Fatalf("paritytest.Conformance: %q uses a revision form it does not model (term %q); extend it before relying on the answer", expr, inner)
			}
			continue
		}
		if strings.ContainsAny(inner, "!&()<>=") {
			tb.Fatalf("paritytest.Conformance: %q uses a form it does not model (term %q); extend it before relying on the answer", expr, inner)
		}
	}
	for term := range strings.SplitSeq(expr, ",") {
		inner, optional := conformanceTerm(term)
		switch {
		case inner == "M":
			return !optional, true
		case inner == "O":
			return false, true
		case strings.HasPrefix(inner, "Rev"):
			return false, true
		case holds(inner, names):
			return !optional, true
		}
	}
	return false, false
}

// revAtLeast is the one revision comparison Conformance models.
var revAtLeast = regexp.MustCompile(`^Rev >= v\d+$`)

// choiceSuffix is a conformance term's choice suffix: ".a", ".b+", ".a2".
var choiceSuffix = regexp.MustCompile(`\.[a-z]\d*\+?$`)

// conformanceTerm is one comma-separated term without its choice suffix
// and its optional brackets, and whether it was bracketed. The suffix is
// cut before the bracket test, so "[ICTL].b+" is the optional ICTL.
func conformanceTerm(term string) (inner string, optional bool) {
	term = strings.TrimSpace(choiceSuffix.ReplaceAllString(strings.TrimSpace(term), ""))
	if strings.HasPrefix(term, "[") && strings.HasSuffix(term, "]") {
		return strings.TrimSpace(term[1 : len(term)-1]), true
	}
	return term, false
}

// holds evaluates a name or a disjunction of names.
func holds(term string, names map[string]bool) bool {
	for alt := range strings.SplitSeq(term, "|") {
		if names[strings.TrimSpace(alt)] {
			return true
		}
	}
	return false
}

// Uint32s is ids as the snapshot's plain uint32 ids, for comparing a
// server's typed id list with the snapshot's elements.
func Uint32s[T ~uint32](ids []T) []uint32 {
	out := make([]uint32, len(ids))
	for i, id := range ids {
		out[i] = uint32(id)
	}
	return out
}
