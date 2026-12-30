// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import (
	"reflect"
	"strings"
	"testing"
)

// TestWithheldFeatures: a withheld feature is read with its cluster, code and
// bit, an entry of another kind is passed over, and one that does not name all
// three is refused: a generator would leave its element out unseen.
func TestWithheldFeatures(t *testing.T) {
	id := func(v uint32) *uint32 { return &v }
	lists := &Lists{Withheld: []Withheld{
		{Kind: "cluster", Path: "Demo", ID: id(1), Reason: "a cluster"},
		{Kind: "feature", Path: "ContentLauncher.CQ", ID: id(3), Reason: "no port"},
	}}
	got, err := lists.withheldFeatures("9.9")
	if want := []WithheldFeature{{Cluster: "ContentLauncher", Name: "CQ", Bit: 3, Reason: "no port"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
	for name, w := range map[string]Withheld{
		"no bit":          {Kind: "feature", Path: "ContentLauncher.CQ"},
		"a bit above 31":  {Kind: "feature", Path: "ContentLauncher.CQ", ID: id(32)},
		"without cluster": {Kind: "feature", Path: "CQ", ID: id(3)},
	} {
		lists := &Lists{Withheld: []Withheld{w}}
		if got, err := lists.withheldFeatures("9.9"); err == nil || !strings.Contains(err.Error(), w.Path) || !strings.Contains(err.Error(), "Matter 9.9") {
			t.Errorf("%s: %+v, %v, want an error with the path and the version", name, got, err)
		}
	}
}

// TestListsOfTheVersions: every version in preview has readable lists, whose
// withheld features are features of no cluster the snapshot serves them on,
// and a version that is not in preview has none.
func TestListsOfTheVersions(t *testing.T) {
	for _, version := range Versions() {
		withheld, err := WithheldFeatures(version)
		if err != nil {
			t.Fatal(err)
		}
		data, err := Snapshot(version)
		if err != nil {
			t.Fatal(err)
		}
		b, err := DecodeBase(data)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range withheld {
			c := b.Cluster(w.Cluster)
			if c == nil || w.Reason == "" {
				t.Errorf("Matter %s withholds %+v of a cluster it does not have, or without a reason", version, w)
				continue
			}
			for _, f := range c.Features {
				if f.Name == w.Name {
					t.Errorf("Matter %s withholds and serves %s.%s", version, w.Cluster, w.Name)
				}
			}
		}
	}
	if _, err := WithheldFeatures("0.1"); err == nil {
		t.Error("a version that is not in preview withholds features")
	}
}
