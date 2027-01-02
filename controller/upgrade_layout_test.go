// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// databaseLayout is the number of schema steps of each store.
type databaseLayout struct{ store, endpoints, registry int }

// The newest layout a fixture has, and the release that wrote it. Both move
// together, with a fixture of a node and one of a controller.
var (
	fixtureLayout  = databaseLayout{store: 13, endpoints: 1, registry: 4}
	fixtureRelease = "v0.51.0"
)

// pendingLayout is a layout no release has yet, so that no fixture can have
// it: the one this tree writes, and the release that is to bring it, without
// the "v". It is empty while the tree writes fixtureLayout. Once the
// CHANGELOG has a release after that one, the fixture is due.
var pendingLayout struct {
	databaseLayout
	release string
}

// TestUpgradeFixtureOfTheNewestLayout: a change of the schema comes with a
// fixture of the release that has it, in the release after it at the latest.
// testdata/upgrade/README.md says how one is added.
func TestUpgradeFixtureOfTheNewestLayout(t *testing.T) {
	t.Parallel()
	steps := databaseLayout{store: len(store.Migrations()), endpoints: len(sqlitestore.Migrations()), registry: len(sqlstore.Migrations())}
	if steps.store != store.SchemaVersion {
		t.Errorf("store.SchemaVersion is %d, the store has %d steps", store.SchemaVersion, steps.store)
	}
	switch steps {
	case fixtureLayout:
		if pendingLayout.release != "" {
			t.Error("pendingLayout names a release, and a fixture has the layout already: empty it")
		}
	case pendingLayout.databaseLayout:
		changelog, err := os.ReadFile("../CHANGELOG.md")
		if err != nil {
			t.Fatal(err)
		}
		headings := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\]`).FindAllSubmatch(changelog, -1)
		releases := make([]string, 0, len(headings))
		for _, m := range headings {
			releases = append(releases, string(m[1]))
		}
		if slices.Index(releases, pendingLayout.release) > 0 {
			t.Errorf("v%s is released and has the layout %+v: add its fixtures (testdata/upgrade/README.md)", pendingLayout.release, steps)
		}
	default:
		t.Errorf("the stores have the layout %+v, the newest fixture %+v: name the new one in pendingLayout with the release that brings it (testdata/upgrade/README.md)",
			steps, fixtureLayout)
	}
	for _, dir := range []string{upgradeFixtureDir, "../node/testdata/upgrade"} {
		b, err := os.ReadFile(filepath.Join(dir, fixtureRelease+"-clear.json"))
		if err != nil {
			t.Fatal(err)
		}
		var exp struct {
			Counters map[string]int `json:"counters"`
		}
		if err := json.Unmarshal(b, &exp); err != nil {
			t.Fatal(err)
		}
		if got := exp.Counters["store.schema_version"]; got != fixtureLayout.store {
			t.Errorf("%s: the fixture of %s has the schema version %d, not %d", dir, fixtureRelease, got, fixtureLayout.store)
		}
	}
}
