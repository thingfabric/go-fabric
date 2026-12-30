// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package chiptool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// No build tag: the compositions the harness starts the reference daemon in,
// and the check of the committed PICS slices against them, which needs no
// harness (TestCommittedSlicesMatchComposition).

// --- the compositions -------------------------------------------------------------

// harnessExtensions are the "Ahead of matter.js" register rows
// (notes/parity/by_design.md) every daemon the harness starts enables, off
// in the daemon by default: BD-chip-ClosureControl-RulesInServer MotionLatching,
// Speed and Calibration on the garage (TC-CLCTRL-3.1, 4.2: CLCTRL.S.F06,
// F01); BD-chip-Valve-RulesInServer Level and TimeSync on the garden tap
// (TC-VALCC-3.2, 3.3: VALCC.S.F01, A0006).
var harnessExtensions = []string{
	"BD-chip-ClosureControl-RulesInServer",
	"BD-chip-Valve-RulesInServer",
}

// compositionArgs are the flags that decide which device the harness's daemon
// is: those every daemon carries, then the variant's
// and the version's. has says whether the binary knows a flag.
//
// Every daemon of the suite carries --wifi and --media, not only the families
// that need them: the PICS slices are generated once from one daemon
// (devicePICS) and TC-IDM-10.4 holds them against every run, so the device has
// to be the same device in every case.
func compositionArgs(has func(flag string) bool, v surface.Version, variant string) []string {
	// --ota-harness applies a downloaded OTA image in place, so TC-SU cases
	// that read the new SoftwareVersion see it.
	args := []string{"--ota-harness"}
	if has("extensions") && len(harnessExtensions) > 0 {
		args = append(args, "--extensions", strings.Join(harnessExtensions, ","))
	}
	// --wifi serves WiFiNetworkDiagnostics on the root from the daemon's
	// simulated Wi-Fi link (examples/reference-bridge/wifi.go), for the
	// DGWIFI family.
	if has("wifi") {
		args = append(args, "--wifi")
	}
	// --media adds the video player and content app the media families run
	// against (examples/reference-bridge/media.go, ADR 0022). --media-messages
	// adds Messages to the player, as chip's tv-app serves it (the MESS
	// family): chip's TC-IDM-10.5 at 043d5633 judges the player's
	// `[Rev >= v2]` term against its declared revision
	// (matter/testing/conformance.py:329-336,
	// device_conformance_tests.py:421-424), so the cluster needs no
	// variant of its own.
	if has("media") {
		args = append(args, "--media")
		if has("media-messages") {
			args = append(args, "--media-messages")
		}
	}
	return slices.Concat(args, daemonVariants[variant], versionArgs(v))
}

// daemonVariants are the compositions a family row may run against besides
// the certified default (family.variant): the daemon flags each adds.
var daemonVariants = map[string][]string{
	variantWiFiSim: {"--wifi-sim"},
	variantTLS:     {"--tls-sim"},
	// The camera's PushAvStreamTransport reaches its TLS endpoints
	// through the root's TLS clusters (node.Config.TLS), as chip's
	// camera-app serves both on its root (camera-app.matter endpoint 0).
	variantCamera:       {"--camera-sim", "--tls-sim"},
	variantJointFabric:  {"--jointfabric-sim"},
	variantFabricSync:   {"--fabric-sync-sim"},
	variantThread:       {"--otbr", otbrURL},
	variantTC:           {"--tc-required"},
	variantTimeSyncFull: {"--timesync-full"},
	// The cadence of the ICDB cases' lit-icd app (TC_ICDB_1_1.py:21-44 at
	// 043d5633: --icdIdleModeDuration 10 --icdActiveModeDurationMs 10000);
	// the ICDM cases start it without, and read only bounds the two
	// values meet (TC_ICDM_2_1.py:149-191, :286-294).
	variantICD:                 {"--icd-lit", "--icd-idle-mode-duration", "10", "--icd-active-mode-duration-ms", "10000"},
	variantThermostatSchedules: {"--thermostat-schedules"},
}

// otbrURL is the virtual OTBR agent's REST API the thread variant's daemon
// reaches (script/otbr-virtual-test.sh --rest-listen-address 127.0.0.1
// --rest-listen-port 8081).
const otbrURL = "http://127.0.0.1:8081"

// --- the committed slices ---------------------------------------------------------

// staleSlices are the variants whose committed slices are known not to match
// their composition, with what is needed to regenerate them. A row whose
// variant matches fails: it is to be removed.
var staleSlices = map[string]string{}

// reServerCode is a slice's code of a server cluster.
var reServerCode = regexp.MustCompile(`^([A-Z0-9]+)\.S$`)

// picsOmitted are the clusters gen_pics.py writes no code of (its `ota` set).
var picsOmitted = []uint32{0x0029, 0x002A}

// TestCommittedSlicesMatchComposition holds, per version with a recorded run
// (fixtureDir), testdata/pics/ and every testdata/pics-<variant>/ to the device
// they were generated from, without the
// harness: the daemon prints the endpoints it assembles with the flags of a
// composition (--dump-surface), and each has to have its slice, each slice its
// endpoint, and the two the same server clusters. A slice of an endpoint the
// variant does not have stops the variant's families (#839).
//
// Of a cluster clusterFamilies names, the attributes, commands and features
// have to be the slice's as well, and each event of the slice one the daemon
// says the cluster emits; which of its events are mandatory, and so in the
// slice, a run decides (devicePICS). Of the other clusters it compares the
// number. The thread variant's border router is
// otbrtest's, whose answers decide no endpoint and no cluster of the daemon
// (examples/reference-bridge/otbr.go newDemoBorderRouter).
func TestCommittedSlicesMatchComposition(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "reference-bridge")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./examples/reference-bridge")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the reference daemon: %v\n%s", err, out)
	}
	for _, v := range recordedVersions(t) {
		t.Run("matter="+string(v), func(t *testing.T) { t.Parallel(); checkCommittedSlices(t, bin, v) })
	}
}

// checkCommittedSlices holds the slices of one version, those of every
// composition [recordedVariants] names.
func checkCommittedSlices(t *testing.T, bin string, v surface.Version) {
	t.Helper()
	defaults := readSliceDir(t, picsDir(v, ""))
	dirs, err := filepath.Glob(filepath.Join(fixtureDir(v), "pics-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if _, ok := daemonVariants[strings.TrimPrefix(filepath.Base(d), "pics-")]; !ok {
			t.Errorf("%s belongs to no daemon variant (daemonVariants)", d)
		}
	}
	for _, variant := range append([]string{""}, recordedVariants(t, v)...) {
		t.Run("variant="+variant, func(t *testing.T) {
			t.Parallel()
			checkVariantSlices(t, bin, v, variant, defaults)
		})
	}
}

// recordedVariants are the compositions a version's slices are held for: every
// one at 1.6. Of a preview whose families have not all run, only those of the
// families its golden file has.
func recordedVariants(t *testing.T, v surface.Version) []string {
	t.Helper()
	if v == surface.Matter16 {
		return slices.Sorted(maps.Keys(daemonVariants))
	}
	ran, has := readGoldenFor(t, v).Families, map[string]bool{}
	fams := familiesAt(v)
	for i := range fams {
		if _, ok := ran[fams[i].name]; ok && fams[i].variant != "" {
			has[fams[i].variant] = true
		}
	}
	return slices.Sorted(maps.Keys(has))
}

// checkVariantSlices holds the slices of one composition; defaults are those
// of the daemon without a variant.
func checkVariantSlices(t *testing.T, bin string, v surface.Version, variant string, defaults map[uint16]map[string]string) {
	t.Helper()
	var own map[uint16]map[string]string
	if variant != "" {
		own = readSliceDir(t, picsDir(v, variant))
	}
	problems := sliceProblems(servedClusters(t, bin, v, variant), defaults, own)
	why, known := staleSlices[variant]
	switch {
	case known && len(problems) == 0:
		t.Errorf("the slices match the composition again: remove the row of staleSlices (%s)", why)
	case known:
		t.Logf("known: %s\n%s", why, strings.Join(problems, "\n"))
	case len(problems) > 0:
		t.Errorf("the committed PICS slices are not this composition's; an update run writes them "+
			"(make chiptool-fixtures-apply):\n%s", strings.Join(problems, "\n"))
	}
}

// servedClusters runs the daemon's --dump-surface in a composition and
// returns the server clusters of every endpoint.
func servedClusters(t *testing.T, bin string, v surface.Version, variant string) map[uint16][]surface.Cluster {
	t.Helper()
	args := append([]string{"--dump-surface"}, compositionArgs(func(string) bool { return true }, v, variant)...)
	if i := slices.Index(args, otbrURL); i >= 0 {
		agent := otbrtest.New(otbrtest.Options{})
		defer agent.Close()
		args[i] = "http://" + net.JoinHostPort(agent.Host(), strconv.Itoa(agent.Port()))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: this module's own build output
	cmd.Dir = t.TempDir()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("reference-bridge %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var rep surface.Report
	if err := json.Unmarshal(out, &rep); err != nil {
		t.Fatal(err)
	}
	served := map[uint16][]surface.Cluster{}
	for _, ep := range append([]surface.Endpoint{rep.Effective.Root}, rep.Effective.Endpoints...) {
		n := uint16(ep.Number)
		if _, ok := served[n]; ok {
			t.Fatalf("the dump gives the endpoint number %d twice", n)
		}
		served[n] = ep.Clusters
	}
	return served
}

// readSliceDir reads the slices of a directory by endpoint; a missing
// directory has none (a variant whose slices are all the default's).
func readSliceDir(t *testing.T, dir string) map[uint16]map[string]string {
	t.Helper()
	out := map[uint16]map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out
		}
		t.Fatal(err)
	}
	for _, e := range entries {
		num, ok := strings.CutPrefix(strings.TrimSuffix(e.Name(), ".txt"), "ep")
		ep, err := strconv.ParseUint(num, 10, 16)
		if !ok || err != nil || e.Name() != fmt.Sprintf("ep%d.txt", ep) {
			t.Fatalf("%s is no slice (ep<N>.txt)", filepath.Join(dir, e.Name()))
		}
		codes, err := readPICS(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[uint16(ep)] = codes
	}
	return out
}

// readPICS reads a PICS file's codes and their values.
func readPICS(file string) (map[string]string, error) {
	f, err := os.Open(file) //nolint:gosec // a fixed testdata path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s: malformed line %q", file, line)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, sc.Err()
}

// sliceProblems compares a composition's endpoints with the slices it runs
// with: its own (nil for the default composition), else the default's.
func sliceProblems(served map[uint16][]surface.Cluster, defaults, own map[uint16]map[string]string) []string {
	var problems []string
	committed := own
	if own == nil {
		committed = defaults
	}
	for _, ep := range slices.Sorted(maps.Keys(committed)) {
		if _, ok := served[ep]; !ok {
			problems = append(problems, fmt.Sprintf("ep%d.txt: the daemon has no endpoint %d", ep, ep))
		}
	}
	for _, ep := range slices.Sorted(maps.Keys(served)) {
		codes, ok := own[ep]
		if !ok {
			codes, ok = defaults[ep]
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("endpoint %d has no slice", ep))
			continue
		}
		have := map[string]bool{}
		for code, v := range codes {
			if m := reServerCode.FindStringSubmatch(code); m != nil && v == "1" {
				have[m[1]] = true
			}
		}
		n := 0
		var missing []string
		var elements []string
		for i := range served[ep] {
			c := &served[ep][i]
			id := uint32(c.ID)
			if slices.Contains(picsOmitted, id) {
				continue
			}
			n++
			name, ok := clusterFamilies[id]
			switch {
			case !ok:
			case !have[name]:
				missing = append(missing, fmt.Sprintf("0x%04X (%s)", id, name))
			default:
				elements = append(elements, elementProblems(name, c, codes)...)
			}
		}
		if len(elements) > 0 {
			problems = append(problems, fmt.Sprintf("endpoint %d: %s", ep, strings.Join(elements, ", ")))
		}
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("endpoint %d serves %s, its slice does not", ep, strings.Join(missing, ", ")))
		}
		if n != len(have) {
			problems = append(problems, fmt.Sprintf("endpoint %d serves %d clusters with PICS, its slice has %d", ep, n, len(have)))
		}
	}
	return problems
}

// elementProblems compares a cluster's codes in a slice with what the daemon
// serves of it.
func elementProblems(name string, c *surface.Cluster, codes map[string]string) []string {
	const global = 0xF000 // the global elements have no code
	served := map[string]bool{}
	for _, id := range c.Attributes {
		if id < global {
			served[fmt.Sprintf("%s.S.A%04x", name, uint32(id))] = true
		}
	}
	for _, id := range c.Accepted {
		served[fmt.Sprintf("%s.S.C%02x.Rsp", name, uint32(id))] = true
	}
	for _, id := range c.Generated {
		served[fmt.Sprintf("%s.S.C%02x.Tx", name, uint32(id))] = true
	}
	for bit := range 32 {
		if c.FeatureMap&(1<<bit) != 0 {
			served[fmt.Sprintf("%s.S.F%02x", name, bit)] = true
		}
	}
	emits := map[string]bool{}
	for _, id := range c.Events {
		emits[fmt.Sprintf("%s.S.E%02x", name, uint32(id))] = true
	}
	var out []string
	for code, v := range codes {
		if strings.HasPrefix(code, name+".S.") && v == "1" && !served[code] && !emits[code] {
			out = append(out, "the slice has "+code+", the daemon does not")
		}
	}
	for code := range served {
		if codes[code] != "1" {
			out = append(out, "the daemon has "+code+", the slice does not")
		}
	}
	slices.Sort(out)
	return out
}

// committedSlices are the slice files of every version.
func committedSlices(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, v := range recordedVersions(t) {
		files, err := filepath.Glob(filepath.Join(fixtureDir(v), "pics*", "ep*.txt"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no committed slices at Matter %s (%v)", v, err)
		}
		out = append(out, files...)
	}
	return out
}

// TestSlicesHoldOnlyWhatTheDeviceHas: a committed slice has no code at 0. The
// list of all codes is CHIP's data model's and is made inside the harness image
// for a run (testdata/gen_pics.py).
func TestSlicesHoldOnlyWhatTheDeviceHas(t *testing.T) {
	t.Parallel()
	files := committedSlices(t)
	for _, f := range files {
		codes, err := readPICS(f)
		if err != nil {
			t.Fatal(err)
		}
		if len(codes) == 0 {
			t.Errorf("%s is empty", f)
		}
		for code, v := range codes {
			if v != "1" {
				t.Errorf("%s states %s=%s; what an endpoint has not is left out", f, code, v)
			}
		}
	}
}

// maxForeignCodes is how many PICS codes of elements the device does not have a
// tracked file may name. The findings and the case results name single ones,
// each for a reason; docs/certifiability.md has the most, about forty.
const maxForeignCodes = 60

var rePICSServerCode = regexp.MustCompile(`\b[A-Z][A-Z0-9]*\.S(?:\.(?:A[0-9a-fA-F]{4}|C[0-9a-fA-F]{2}\.(?:Rsp|Tx)|[EF][0-9a-fA-F]{2}))?\b`)

// foreignCodes are the server-side PICS codes text names that are not in has.
func foreignCodes(text []byte, has map[string]bool) []string {
	seen := map[string]bool{}
	for _, code := range rePICSServerCode.FindAll(text, -1) {
		if !has[string(code)] {
			seen[string(code)] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// TestNoFileListsCodesTheDeviceLacks: no tracked file, whatever its place and
// form, holds a list of PICS codes of elements that no composition of the
// reference daemon has. Such a list is CHIP's data model's
// (docs/adr/0015-chip-data-model-read-at-run-time.md).
func TestNoFileListsCodesTheDeviceLacks(t *testing.T) {
	t.Parallel()
	has := map[string]bool{}
	for _, f := range committedSlices(t) {
		codes, err := readPICS(f)
		if err != nil {
			t.Fatal(err)
		}
		for code, v := range codes {
			has[code] = has[code] || v == "1"
		}
	}
	root := filepath.Join("..", "..")
	out, err := exec.CommandContext(t.Context(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	read := 0
	for name := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		data, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // a tracked file
		if err != nil {
			continue // deleted in the working tree, or a link to a directory
		}
		read++
		if foreign := foreignCodes(data, has); len(foreign) > maxForeignCodes {
			t.Errorf("%s names %d PICS codes of elements the device does not have (at most %d): %s, ...",
				name, len(foreign), maxForeignCodes, strings.Join(foreign[:5], ", "))
		}
	}
	if read < 1000 {
		t.Errorf("read %d tracked files, which is not this repository", read)
	}
}

// TestForeignCodes is the scan's control: the codes it knows, in any form.
func TestForeignCodes(t *testing.T) {
	t.Parallel()
	has := map[string]bool{"OO.S": true, "OO.S.A0000": true}
	got := foreignCodes([]byte("OO.S=1 OO.S.A0000 LVL.S=0\n\"LVL.S.C00.Rsp\", LVL.S.F01|LVL.S.E0a LVL.S LVL.C.A0000"), has)
	if want := []string{"LVL.S", "LVL.S.C00.Rsp", "LVL.S.E0a", "LVL.S.F01"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestSliceProblems is the check's negative control: each way a committed
// slice and the composition part, and the composition that has none.
func TestSliceProblems(t *testing.T) {
	t.Parallel()
	onOff := map[string]string{"OO.S": "1", "OO.S.A0000": "1", "OO.S.C02.Rsp": "1", "OO.S.F00": "1", "OO.S.E01": "1", "MCORE.IDM.S": "1"}
	level := map[string]string{"LVL.S": "1"}
	root := map[string]string{"ACL.S": "1"}
	bare := func(ids ...datatype.ClusterID) (out []surface.Cluster) {
		for _, id := range ids {
			out = append(out, surface.Cluster{ID: id})
		}
		return out
	}
	light := surface.Cluster{ID: 0x0006, FeatureMap: 1, Attributes: []datatype.AttributeID{0, 0xFFFD}, Accepted: []datatype.CommandID{2}, Events: []datatype.EventID{0, 1}}
	other := surface.Cluster{ID: 0x0006, FeatureMap: 2, Attributes: []datatype.AttributeID{0x4000}, Generated: []datatype.CommandID{2}}
	served := map[uint16][]surface.Cluster{0: bare(0x001F, 0x002A), 1: {light}}
	defaults := map[uint16]map[string]string{0: root, 1: onOff}
	for name, tc := range map[string]struct {
		served        map[uint16][]surface.Cluster
		defaults, own map[uint16]map[string]string
		want          []string
	}{
		"the default composition":           {served, defaults, nil, nil},
		"a variant that differs in nothing": {served, defaults, map[uint16]map[string]string{}, nil},
		"a planted slice of a variant":      {served, defaults, map[uint16]map[string]string{99: onOff}, []string{"ep99.txt: the daemon has no endpoint 99"}},
		"a planted slice of the default": {
			served,
			map[uint16]map[string]string{0: root, 1: onOff, 2: onOff},
			nil,
			[]string{"ep2.txt: the daemon has no endpoint 2"},
		},
		"an endpoint without a slice": {map[uint16][]surface.Cluster{0: bare(0x001F), 1: {light}, 2: bare(0x0008)}, defaults, map[uint16]map[string]string{}, []string{"endpoint 2 has no slice"}},
		"another device's slice":      {served, defaults, map[uint16]map[string]string{1: level}, []string{"endpoint 1 serves 0x0006 (OO), its slice does not"}},
		"a cluster without a name":    {map[uint16][]surface.Cluster{0: bare(0x001F), 1: {light, {ID: 0xFFF1}}}, defaults, nil, []string{"endpoint 1 serves 2 clusters with PICS, its slice has 1"}},
		"other elements": {map[uint16][]surface.Cluster{0: bare(0x001F), 1: {other}}, defaults, nil, []string{"endpoint 1: " +
			"the daemon has OO.S.A4000, the slice does not, the daemon has OO.S.C02.Tx, the slice does not, the daemon has OO.S.F01, the slice does not, " +
			"the slice has OO.S.A0000, the daemon does not, the slice has OO.S.C02.Rsp, the daemon does not, the slice has OO.S.E01, the daemon does not, the slice has OO.S.F00, the daemon does not"}},
	} {
		if got := sliceProblems(tc.served, tc.defaults, tc.own); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
