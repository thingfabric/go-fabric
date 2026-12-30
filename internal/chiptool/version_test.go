// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2025 Project CHIP Authors, Apache-2.0.

package chiptool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/surface"
)

// No build tag: the version a run of the harness has, and what of its
// fixtures and expectations goes with it.

// versionArgs are the daemon's flags for v. 1.6 has none: it is the daemon as
// it comes, and its command line the one its fixtures were taken with.
func versionArgs(v surface.Version) []string {
	if v == surface.Matter16 {
		return nil
	}
	return []string{"--matter-version", string(v)}
}

// fixtureDir holds a version's fixtures — the golden file and the PICS slices:
// testdata for 1.6, a directory of its own below it for every other version,
// so that a run at one never touches the other's.
func fixtureDir(v surface.Version) string {
	if v == surface.Matter16 {
		return "testdata"
	}
	return filepath.Join("testdata", string(v))
}

// goldenPath is a version's golden file.
func goldenPath(v surface.Version) string {
	return filepath.Join(fixtureDir(v), chipCasesGoldenFile)
}

// picsDir is a version's directory of a composition's PICS slices; "" is the
// default composition.
func picsDir(v surface.Version, variant string) string {
	name := "pics"
	if variant != "" {
		name += "-" + variant
	}
	return filepath.Join(fixtureDir(v), name)
}

// recordedVersions are the versions with a recorded family run, 1.6 first. A
// version is served before its first run can be made, so one without is no
// fault.
func recordedVersions(tb testing.TB) []surface.Version {
	tb.Helper()
	var out []surface.Version
	for _, v := range surface.Versions() {
		_, err := os.Stat(goldenPath(v.Version))
		switch {
		case err == nil:
			out = append(out, v.Version)
		case v.Version == surface.Matter16 || !errors.Is(err, fs.ErrNotExist):
			tb.Fatal(err)
		}
	}
	return out
}

// readGoldenFor reads a version's golden file as the status page does.
func readGoldenFor(tb testing.TB, v surface.Version) docGolden {
	tb.Helper()
	data, err := os.ReadFile(goldenPath(v))
	if err != nil {
		tb.Fatal(err)
	}
	var g docGolden
	if err := json.Unmarshal(data, &g); err != nil {
		tb.Fatalf("%s: %v", goldenPath(v), err)
	}
	return g
}

// versionRows is what a family's row has at one version besides or instead of
// what families_table_test.go says of it, which is written for 1.6.
type versionRows struct {
	// runs are the exclude rows that do not hold at the version, each with
	// why: the case runs.
	runs map[string]string
	// exclude, knownProblems and failsAs add to the family's own, or replace
	// its row of the same case.
	exclude       map[string]gap
	knownProblems map[string]knownProblems
	failsAs       map[string]recordedFailure
}

// familyRowsAt are the version-dependent rows, by version and family.
var familyRowsAt = map[surface.Version]map[string]versionRows{
	surface.Matter17: {
		// The verdict of a probe: src/python_testing/support_modules/idm_support.py:1653-1667
		// record_accepted_violation, strict from 1.7 on :1078-1089
		// enforces_constraints_strictly, :1112-1115 accepted_paths. The answer to an index out of bounds:
		// src/app/clusters/door-lock-server/CodegenIntegration.cpp:1180-1186 weekDayIndexValid,
		// :1380-1386 yearDayIndexValid, :3545-3550 holidayIndexValid at 043d5633; matter.js
		// packages/node/src/behaviors/door-lock/DoorLockServer.ts:698-708 weekDayIndex,
		// :798-808 yearDayIndex, :891-895 holidayIndex at 2fc8945be; cluster/lock/schedules.go
		// (findLocked).
		"IDM": {
			exclude: map[string]gap{
				"9.1": {classHarness, "at 1.7 the case fails a DUT that accepts a value out of bounds, and it counts every response that states no IM status as an acceptance " +
					"unless its Status field is CONSTRAINT_ERROR (idm_support.py:1653-1667 at 043d5633): the 0x85 in the Status field of DoorLock's " +
					"GetWeekDayScheduleResponse, GetYearDayScheduleResponse and GetHolidayScheduleResponse too. connectedhomeip's own server and matter.js answer the same way; " +
					"connectedhomeip issue 75104, read again at every harness lift. It ends in step 1: step 2, the constraints of writable attributes, is not measured at 1.7", false},
			},
			failsAs: map[string]recordedFailure{
				"9.1": {output: regexp.MustCompile(`Details=Command field constraints not enforced: ` +
					`EP\d+ Door Lock\.GetWeekDaySchedule\.WeekDayIndex, EP\d+ Door Lock\.GetWeekDaySchedule\.UserIndex, ` +
					`EP\d+ Door Lock\.GetYearDaySchedule\.YearDayIndex, EP\d+ Door Lock\.GetYearDaySchedule\.UserIndex, ` +
					`EP\d+ Door Lock\.GetHolidaySchedule\.HolidayIndex, Extras`), steps: 2},
			},
		},
	},
}

// familiesAt is the family table as it holds at v.
func familiesAt(v surface.Version) []family {
	out := slices.Clone(chipFamilies)
	for i := range out {
		rows, ok := familyRowsAt[v][out[i].name]
		if !ok {
			continue
		}
		out[i].exclude = layered(out[i].exclude, rows.exclude)
		for name := range rows.runs {
			delete(out[i].exclude, name)
		}
		out[i].knownProblems = layered(out[i].knownProblems, rows.knownProblems)
		out[i].failsAs = layered(out[i].failsAs, rows.failsAs)
	}
	return out
}

// layered is a copy of base with over's entries over it.
func layered[V any](base, over map[string]V) map[string]V {
	out := make(map[string]V, len(base)+len(over))
	maps.Copy(out, base)
	maps.Copy(out, over)
	return out
}

// familyResult is what a version's family run says of one case: passed, or why
// it is not, in the terms of docs/certifiability.md. The Go-TH leg's result of
// the same id is not part of it: its cases describe 1.6.
func familyResult(g docGolden, fam *family, name string) (passed bool, text string) {
	id := fam.name + "/" + name
	failure, failed := g.Failed[id]
	if !failed && familyRunPassed(g, id) {
		if kp, ok := fam.knownProblems[name]; ok {
			return true, fmt.Sprintf("passed but for a recorded gap, %s: %s", kp.class, kp.reason)
		}
		return true, "passed"
	}
	if gp, ok := fam.gapFor(name); ok {
		text = fmt.Sprintf("%s: %s", gp.class, gp.reason)
		if _, ok := fam.failsAs[name]; ok {
			text += " (runs, and fails as recorded)"
		}
		return false, text
	}
	if failed {
		return false, failedAt(failure) + ", not classified"
	}
	if expr, ok := g.NotApplicable[id]; ok {
		return false, "not applicable: `" + expr + "` is false for the daemon"
	}
	if why, ok := g.HostSkipped[id]; ok {
		return false, "not run: " + why
	}
	return false, "no result recorded"
}

// renderVersionResults is the generated block of a version besides 1.6: the
// families of its last run beside 1.6's, and every case whose result is not
// 1.6's.
func renderVersionResults(tb testing.TB, v surface.Version) string {
	tb.Helper()
	if !slices.Contains(recordedVersions(tb), v) {
		return fmt.Sprintf("No family run is recorded at Matter %s yet.\n", v)
	}
	return renderResults(v, readGoldenFor(tb, v), readGoldenFor(tb, surface.Matter16))
}

func renderResults(v surface.Version, now, before docGolden) string {
	var b, differ strings.Builder
	fmt.Fprintf(&b, "Harness image: `%s`.\n\n", now.Image)
	fmt.Fprintf(&b, "| Family | Cases | Passed at %s | Passed at 1.6 |\n| --- | ---: | ---: | ---: |\n", v)
	var notRun []string
	total := [3]int{}
	fams, then := familiesAt(v), familiesAt(surface.Matter16)
	for i := range fams {
		fam := &fams[i]
		names, ok := now.Families[fam.name]
		if !ok {
			notRun = append(notRun, fam.name)
			continue
		}
		row := [3]int{len(names), 0, 0}
		for _, n := range names {
			passed, text := familyResult(now, fam, n)
			passedBefore, textBefore := familyResult(before, &then[i], n)
			if passed {
				row[1]++
			}
			if passedBefore {
				row[2]++
			}
			if text != textBefore {
				fmt.Fprintf(&differ, "| %s/%s | %s | %s |\n", fam.name, n, mdCell(textBefore), mdCell(text))
			}
		}
		for j := range total {
			total[j] += row[j]
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d |\n", fam.name, row[0], row[1], row[2])
	}
	fmt.Fprintf(&b, "| **all** | **%d** | **%d** | **%d** |\n", total[0], total[1], total[2])
	if len(notRun) > 0 {
		fmt.Fprintf(&b, "\nNot run at %s: %s.\n", v, strings.Join(notRun, ", "))
	}
	if differ.Len() == 0 {
		fmt.Fprintf(&b, "\nEvery case has the result it has at 1.6.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "\n#### Cases whose result is not that of 1.6\n\n| Case | At 1.6 | At %s |\n| --- | --- | --- |\n", v)
	b.WriteString(differ.String())
	return b.String()
}

// TestRenderResults: the block counts each version by its own run, names a
// case that fails at one version alone, and says nothing of one whose result
// is the same.
func TestRenderResults(t *testing.T) {
	t.Parallel()
	pass := json.RawMessage(`{"steps":1,"stepsSkipped":0}`)
	before := docGolden{
		Families: map[string][]string{"DT": {"1.1", "1.2"}, "FLABEL": {"2.1"}},
		Cases:    map[string]json.RawMessage{"DT/1.1": pass, "DT/1.2": pass, "FLABEL/2.1": pass},
	}
	now := docGolden{
		Image:    "image",
		Families: map[string][]string{"DT": {"1.1", "1.2"}},
		Cases:    map[string]json.RawMessage{"DT/1.1": pass},
		Failed:   map[string]caseCounts{"DT/1.2": {Steps: 3}},
		// The Go controller's result counts for neither version.
		GoCert: map[string]docGoCert{"DT/1.2": {Steps: 4, Source: "x"}},
	}
	got := renderResults(surface.Matter17, now, before)
	for _, want := range []string{
		"| DT | 2 | 1 | 2 |\n", "| **all** | **2** | **1** | **2** |\n",
		"| DT/1.2 | passed | failed in step 3, not classified |\n", "Not run at 1.7: ", "FLABEL",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the block lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "| DT/1.1 |") {
		t.Errorf("DT/1.1 has the same result at both versions and is listed:\n%s", got)
	}
	if got := renderResults(surface.Matter17, now, now); !strings.Contains(got, "Every case has the result it has at 1.6.") {
		t.Errorf("a run compared with itself differs:\n%s", got)
	}
}

// TestFamilyRowsAt: every version-dependent row belongs to a version the
// module serves and to a declared family, a row that runs an excluded case
// names one that is excluded, and the table the rows are laid over stays as it
// is.
func TestFamilyRowsAt(t *testing.T) {
	t.Parallel()
	byName := map[string]*family{}
	for i := range chipFamilies {
		byName[chipFamilies[i].name] = &chipFamilies[i]
	}
	for v, families := range familyRowsAt {
		if _, err := v.Profile(); err != nil || v == surface.Matter16 {
			t.Errorf("rows for Matter %s: want a version the module serves besides the table's own (%v)", v, err)
		}
		for name, rows := range families {
			fam, ok := byName[name]
			if !ok {
				t.Errorf("Matter %s: no family %s", v, name)
				continue
			}
			for c, why := range rows.runs {
				if _, ok := fam.exclude[c]; !ok || why == "" {
					t.Errorf("Matter %s: %s/%s runs (%q), but the table does not exclude it", v, name, c, why)
				}
			}
		}
		laid := familiesAt(v)
		for i := range laid {
			fam := &laid[i]
			rows := families[fam.name]
			for c := range rows.runs {
				if _, ok := fam.gapFor(c); ok {
					t.Errorf("Matter %s: %s/%s is excluded still", v, fam.name, c)
				}
				if _, ok := chipFamilies[i].exclude[c]; !ok {
					t.Errorf("Matter %s: laying the rows over took %s/%s out of the table", v, fam.name, c)
				}
			}
		}
	}
}

// TestFixturesOfAVersion: 1.6 keeps the paths it has had, and no other version
// shares one of them.
func TestFixturesOfAVersion(t *testing.T) {
	t.Parallel()
	seen := map[string]surface.Version{}
	for _, v := range surface.Versions() {
		for _, p := range []string{goldenPath(v.Version), picsDir(v.Version, ""), picsDir(v.Version, variantCamera)} {
			if other, ok := seen[p]; ok {
				t.Errorf("%s belongs to %s and to %s", p, other, v.Version)
			}
			seen[p] = v.Version
		}
	}
	for _, p := range []string{"testdata/chip-cases.golden.json", "testdata/pics", "testdata/pics-camera-sim"} {
		if seen[filepath.FromSlash(p)] != surface.Matter16 {
			t.Errorf("%s is not 1.6's", p)
		}
	}
	if args := versionArgs(surface.Matter16); args != nil {
		t.Errorf("a daemon at 1.6 is started with %v", args)
	}
}
