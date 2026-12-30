// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2025 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// chipCasesEnv narrows the families further to a comma-separated list of
// case ids ("FAN/3.1,DGGEN/2.3"); chipRepeatEnv runs the selection that many
// times over one PICS derivation. Both are for chasing one case: a narrowed
// run cannot rewrite the golden file, which holds whole families.
const (
	chipCasesEnv  = "GOFABRIC_CHIP_CASES"
	chipRepeatEnv = "GOFABRIC_CHIP_REPEAT"
)

// caseFilter is chipCasesEnv split, nil when unset.
var caseFilter []string

// TestChipCertificationFamilies runs chipFamilies in the CHIP harness image.
func TestChipCertificationFamilies(t *testing.T) {
	if v := os.Getenv(chipCasesEnv); v != "" {
		caseFilter = strings.Split(v, ",")
		if *updateChipCases {
			t.Fatalf("%s narrows a family to some of its cases; -update-chip-cases rewrites whole families", chipCasesEnv)
		}
	}
	tool := resolveChipTool(t)
	if tool.harness == nil {
		t.Skipf("the certification families run inside the CHIP harness image; this run uses a host chip-tool (%s). "+
			"Unset %s / set %s=image to run them", tool.describe, chipToolBinEnv, chipHarnessEnv)
	}
	h := tool.harness
	bin := requireBridgeBinary(t)
	// wifi, media: the committed PICS slices describe a daemon with the
	// simulated Wi-Fi link and the media pair (startBridgeWith), so one
	// without them cannot run them.
	flags := requireBridgeFlags(t, bin, "db", "listen", "wifi", "media")
	defaultListen = fmt.Sprintf(":%d", matterPort)
	defer func() { defaultListen = ":0" }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Hour)
	defer cancel()
	if !*updateChipCases {
		requireFixtures(t, runVersion(t))
	}
	cases, err := loadChipCases(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	pics := devicePICS(ctx, t, h, bin, flags)
	activePICS = pics
	var only []string
	if v := os.Getenv(chipFamilyEnv); v != "" {
		only = strings.Split(v, ",")
	}
	repeat := 1
	if v := os.Getenv(chipRepeatEnv); v != "" {
		if repeat, err = strconv.Atoi(v); err != nil || repeat < 1 {
			t.Fatalf("%s=%q: want a positive count", chipRepeatEnv, v)
		}
	}
	for range repeat {
		for _, fam := range familiesAt(runVersion(t)) {
			if only != nil && !slices.Contains(only, fam.name) {
				continue
			}
			t.Run(fam.name, func(t *testing.T) {
				p := pics
				if fam.variant != "" {
					p = variantPICS(ctx, t, h, bin, flags, fam.variant)
					defer useVariant(fam.variant, p)()
				}
				runFamily(ctx, t, h, fam, cases[fam.descriptorFamily()], p, bin, flags)
			})
		}
	}
	writeGolden(t, h)
}

// --- daemon variants ----------------------------------------------------------

// descriptorFamily is the family of the image's descriptor the row runs.
func (f family) descriptorFamily() string {
	if f.cases != "" {
		return f.cases
	}
	return f.name
}

// daemonVariant is the variant every daemon of the running family is
// started with ("" the default); the families run one after another.
var daemonVariant string

var (
	variantMu   sync.Mutex
	variantSets = map[string]*picsSet{}
)

// variantPICS is the PICS of a variant's daemon, generated once.
func variantPICS(ctx context.Context, t *testing.T, h *harness, bin string, flags map[string]bool, variant string) *picsSet {
	t.Helper()
	extra, ok := daemonVariants[variant]
	if !ok {
		t.Fatalf("unknown daemon variant %q", variant)
	}
	for _, f := range extra {
		if !strings.HasPrefix(f, "--") {
			continue // a flag's value
		}
		if !flags[strings.TrimPrefix(f, "--")] {
			t.Fatalf("the daemon binary has no %s, which the %s run needs", f, variant)
		}
	}
	variantMu.Lock()
	defer variantMu.Unlock()
	if p, ok := variantSets[variant]; ok {
		return p
	}
	restore := useVariant(variant, activePICS)
	defer restore()
	p := devicePICS(ctx, t, h, bin, flags)
	variantSets[variant] = p
	return p
}

// useVariant makes the variant's daemon and PICS the running ones, and
// returns the restore.
func useVariant(variant string, p *picsSet) (restore func()) {
	prevVariant, prevPICS := daemonVariant, activePICS
	daemonVariant, activePICS = variant, p
	return func() { daemonVariant, activePICS = prevVariant, prevPICS }
}

// --- PICS ----------------------------------------------------------------------

// picsSet is the PICS the families run with: one composed file per endpoint
// of the daemon (ci-pics-values, then testdata/reference-bridge.pics, then
// the endpoint's device-generated slice), the same with PICS_SDK_CI_ONLY=0
// for the TC-IDM-10.4 checker, and the device-type → endpoint map read off
// the daemon.
type picsSet struct {
	byEP     map[uint16]string
	values   map[uint16]map[string]string
	honest   map[uint16]string
	epOf     map[uint32]uint16
	sortedEP []uint16
}

func (p *picsSet) endpoint(t *testing.T, deviceType datatype.DeviceTypeID) uint16 {
	t.Helper()
	if deviceType == 0 {
		return 0
	}
	ep, ok := p.epOf[uint32(deviceType)]
	if !ok {
		t.Fatalf("no endpoint of the reference daemon advertises device type 0x%04X", deviceType)
	}
	return ep
}

// reGeneratedCode is a code the device-generated slices decide: a
// cluster-server element, or a derivable MCORE code.
var reGeneratedCode = regexp.MustCompile(`^[A-Za-z0-9]+\.S(\.[AFC][0-9A-Fa-f]+(\.(Rsp|Tx))?)?$|^MCORE\.(ROLE\.COMMISSIONEE|IDM\.S|BRIDGE|OTA\.Requestor|OTA\.Provider|G\.MULTIENDPOINT)$`)

// reEventCode is a server-side event code. The slices set the events the
// spec makes mandatory to 1 and every other event of a present cluster to 0;
// which optional events the daemon emits cannot be read off the device
// (EventList is not served), so testdata/reference-bridge.pics declares
// them — it may switch an event on, never off.
var reEventCode = regexp.MustCompile(`^[A-Za-z0-9]+\.S\.E[0-9A-Fa-f]+$`)

// devicePICS generates the per-endpoint PICS slices from a commissioned
// daemon with testdata/gen_pics.py (CHIP's own derivation helpers), holds
// what each endpoint has against testdata/pics/ (rewritten under
// -update-chip-cases), and composes the files the cases run with from the
// slices as completed for the run.
func devicePICS(ctx context.Context, t *testing.T, h *harness, bin string, flags map[string]bool) *picsSet {
	t.Helper()
	work := newCaseWork(t, h)
	snap := commissionedSnapshot(ctx, t, h, bin, flags, "py")
	restoreSnapshot(t, snap, work)
	br := startBridgeWith(t, bin, flags, bridgeOptions{dbPath: filepath.Join(work, "dut.db")})
	defer br.stop()

	script, err := os.ReadFile(filepath.Join("testdata", "gen_pics.py"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "gen_pics.py"), script, 0o644); err != nil { //nolint:gosec // read by the container
		t.Fatal(err)
	}
	events, err := deviceTypeEventsJSON(runProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	eventsPath := filepath.Join(work, "device_events.json")
	if err := os.WriteFile(eventsPath, events, 0o644); err != nil { //nolint:gosec // read by the container
		t.Fatal(err)
	}
	out := filepath.Join(work, "pics")
	gctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	log, err := h.execIn(gctx, work, "python3", "gen_pics.py", "--paa-trust-store-path", chipPAATrustStore,
		"--string-arg", "out_dir:"+out, "--string-arg", "device_events:"+eventsPath)
	cancel()
	if _, pass := parsePython(log); err != nil || !pass {
		t.Fatalf("generate the PICS slices: %v\n%s", err, saveCaseLog("PICS/generate", log))
	}

	set := &picsSet{byEP: map[uint16]string{}, values: map[uint16]map[string]string{}, honest: map[uint16]string{}, epOf: map[uint32]uint16{}}
	for _, dt := range endpointDeviceTypes {
		set.epOf[dt] = br.endpointFor(t, datatype.DeviceTypeID(dt))
	}
	for _, dt := range variantDeviceTypes[daemonVariant] {
		set.epOf[dt] = br.endpointFor(t, datatype.DeviceTypeID(dt))
	}
	for key, at := range pseudoEndpoints {
		set.epOf[key] = br.endpointAfter(t, datatype.DeviceTypeID(at[0]), datatype.DeviceTypeID(at[1]))
	}

	overrides, err := readPICS(filepath.Join("testdata", "reference-bridge.pics"))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(overrides, variantPICSCodes[daemonVariant])
	for k, v := range overrides {
		if reGeneratedCode.MatchString(k) {
			t.Errorf("testdata/reference-bridge.pics sets %s, a code the device-generated slices decide; remove the line", k)
		}
		if reEventCode.MatchString(k) && v != "1" {
			t.Errorf("testdata/reference-bridge.pics sets %s=%s; it may only declare an optional event the daemon emits (=1)", k, v)
		}
	}
	base, err := h.exec(ctx, "cat", "/src/app/tests/suites/certification/ci-pics-values")
	if err != nil {
		t.Fatalf("read ci-pics-values: %v", err)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	// A variant's slices are committed only where they differ from the
	// default composition's (testdata/pics-<variant>/), and held to those,
	// else to the default's.
	version := runVersion(t)
	defaultSlices := picsDir(version, "")
	committed := defaultSlices
	if daemonVariant != "" {
		committed = picsDir(version, daemonVariant)
	}
	if *updateChipCases {
		_ = os.RemoveAll(committed)
		if err := os.MkdirAll(committed, 0o755); err != nil { //nolint:gosec // a committed fixture directory
			t.Fatal(err)
		}
	}
	var drift []string
	slicesByEP := map[uint16]map[string]string{}
	for _, e := range entries {
		var ep int
		if _, err := fmt.Sscanf(e.Name(), "ep%d.txt", &ep); err != nil {
			continue
		}
		// The committed slice is what the endpoint has; the case runs with the
		// same completed by a 0 for everything else (testdata/gen_pics.py).
		data, err := os.ReadFile(filepath.Join(out, "reported", e.Name())) //nolint:gosec // the generator's output
		if err != nil {
			t.Fatal(err)
		}
		fixture := filepath.Join(committed, e.Name())
		if daemonVariant != "" {
			if _, err := os.Stat(fixture); err != nil && !*updateChipCases {
				fixture = filepath.Join(defaultSlices, e.Name())
			}
		}
		if *updateChipCases {
			same := false
			if daemonVariant != "" {
				def, err := os.ReadFile(filepath.Join(defaultSlices, e.Name())) //nolint:gosec // a committed fixture
				same = err == nil && bytes.Equal(def, data)
			}
			if !same {
				if err := os.WriteFile(fixture, data, 0o644); err != nil { //nolint:gosec // a committed fixture
					t.Fatal(err)
				}
			}
		} else if want, err := os.ReadFile(fixture); err != nil || !bytes.Equal(want, data) { //nolint:gosec // a committed fixture
			drift = append(drift, e.Name())
		}
		slice, err := readPICS(filepath.Join(out, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		// An optional event the daemon emits is declared in the overrides;
		// it applies on an endpoint whose slice knows the event (the
		// cluster is present there).
		for k, v := range overrides {
			if reEventCode.MatchString(k) {
				server := k[:strings.Index(k, ".S.")+2]
				if slice[server] == "1" {
					slice[k] = v
				}
			}
		}
		slicesByEP[uint16(ep)] = slice
		honest := maps.Clone(slice)
		honest["PICS_SDK_CI_ONLY"] = "0"
		set.honest[uint16(ep)] = writeComposedPICS(t, h, fmt.Sprintf("pics-honest-ep%d.txt", ep), base, overrides, honest)
		set.sortedEP = append(set.sortedEP, uint16(ep))
	}
	slices.Sort(set.sortedEP)
	// A committed slice the device has no endpoint for is drift as well: the
	// loop above goes over the device's endpoints and does not meet it.
	have, err := os.ReadDir(committed)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range have {
		if !slices.ContainsFunc(entries, func(g os.DirEntry) bool { return g.Name() == e.Name() }) {
			drift = append(drift, e.Name()+" (no endpoint of the device)")
		}
	}
	// A case aimed at a bridged endpoint still reaches the node's root
	// clusters on endpoint 0 (ACL, BasicInformation, the commissioning
	// clusters), so its PICS is the union of the two slices: a code is set
	// when either endpoint has the element.
	root := slicesByEP[0]
	for ep, slice := range slicesByEP {
		union := maps.Clone(slice)
		for k, v := range root {
			if v == "1" {
				union[k] = "1"
			}
		}
		set.byEP[ep] = writeComposedPICS(t, h, fmt.Sprintf("pics-ep%d.txt", ep), base, overrides, union)
		vals := lenientPICS(base)
		maps.Copy(vals, overrides)
		maps.Copy(vals, union)
		set.values[ep] = vals
	}
	if len(drift) > 0 {
		t.Fatalf("the device no longer matches its committed PICS slices (%s): the daemon's composition changed. "+
			"Regenerate with -update-chip-cases and read the diff of internal/chiptool/%s/", strings.Join(drift, ", "), filepath.ToSlash(committed))
	}
	return set
}

// writeComposedPICS writes base with each layer applied over it in order.
func writeComposedPICS(t *testing.T, h *harness, name, base string, layers ...map[string]string) string {
	t.Helper()
	merged := map[string]string{}
	for _, l := range layers {
		maps.Copy(merged, l)
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, line := range strings.Split(base, "\n") {
		key, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && !strings.HasPrefix(key, "#") {
			if v, over := merged[key]; over {
				fmt.Fprintf(&b, "%s=%s\n", key, v)
				seen[key] = true
				continue
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("\n# --- go-fabric reference daemon (testdata/reference-bridge.pics + testdata/pics) ---\n")
	keys := slices.Collect(maps.Keys(merged))
	sort.Strings(keys)
	for _, k := range keys {
		if !seen[k] {
			fmt.Fprintf(&b, "%s=%s\n", k, merged[k])
		}
	}
	file := filepath.Join(h.shared, name)
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil { //nolint:gosec // read by the container
		t.Fatal(err)
	}
	return file
}

// --- the family leg ------------------------------------------------------------

// applyPICSEdit applies one family.picsEdits row to a case's descriptor
// PICS expression. An empty old supplies the expression of a case the
// descriptor gives none; it holds only while the descriptor still gives
// none. A row that no longer matches leaves the expression as it is.
func applyPICSEdit(pics string, e edit) (string, error) {
	switch {
	case e.old == "" && pics != "":
		return pics, fmt.Errorf("the descriptor now gives PICS %q; drop the supply row (new %q)", pics, e.new)
	case !strings.Contains(pics, e.old):
		return pics, fmt.Errorf("%q is not in the case's expression %q", e.old, pics)
	}
	return strings.Replace(pics, e.old, e.new, 1), nil
}

// runFamily runs every case of one family against fresh daemons.
func runFamily(ctx context.Context, t *testing.T, h *harness, fam family, cases []chipCase, pics *picsSet, bin string, flags map[string]bool) {
	t.Helper()
	if len(cases) == 0 {
		t.Fatalf("family %s has no cases in this image's descriptor", fam.name)
	}
	names := make([]string, 0, len(cases))
	for i := range cases {
		names = append(names, cases[i].Name)
	}
	goldenMu.Lock()
	familyUpdates[fam.name] = names
	for i := range cases {
		if cases[i].StartUncommissioned {
			uncommissionedUpdates = append(uncommissionedUpdates, fam.name+"/"+cases[i].Name)
		}
	}
	goldenMu.Unlock()
	for pattern := range fam.exclude {
		if !slices.ContainsFunc(names, func(n string) bool { ok, _ := path.Match(pattern, n); return ok }) {
			t.Errorf("exclusion %q matches no case of %s in this image: remove it", pattern, fam.name)
		}
	}
	if slices.ContainsFunc(cases, func(c chipCase) bool { return c.Kind == "py" && needsOta(c.Args) }) {
		prepareOta(ctx, t, h)
	}
	for i := range cases {
		c := cases[i]
		// A second run of a descriptor family records under its own name.
		c.ID = fam.name + "/" + c.Name
		if caseFilter != nil && !slices.Contains(caseFilter, c.ID) {
			continue
		}
		if e, ok := fam.picsEdits[c.Name]; ok {
			pics, err := applyPICSEdit(c.PICS, e)
			if err != nil {
				t.Errorf("PICS edit of %s (%s): %v", c.ID, e.reason, err)
			} else {
				c.PICS = pics
			}
		}
		ok := t.Run(c.Name, func(t *testing.T) {
			if c.Kind == "manual" {
				if _, ok := goCertCases[c.ID]; ok {
					t.Skipf("a manual case of the CHIP harness, run by the Go-TH leg instead (TestGoCertificationCases, %s)", goCertEnv)
				}
				goldenMu.Lock()
				envUpdates[c.ID] = manualReason(c.ID)
				goldenMu.Unlock()
				t.Skipf("skipped, %s: %s (%s)", manualClass(c.ID), manualReason(c.ID), c.Path)
			}
			// A run-pending row (status not ported yet) runs: its run is
			// what it waits for (pendingRunPassed). A recorded failure
			// (failsAs) runs and must fail as recorded (runPythonCase).
			g, excluded := fam.gapFor(c.Name)
			_, failsAs := fam.failsAs[c.Name]
			if excluded && !g.selfSkip && g.class != classNotPortedYet && !failsAs {
				t.Skipf("excluded, %s: %s", g.class, g.reason)
			}
			if failsAs && (c.Kind != "py" || fam.perEndpoint[c.Name]) {
				t.Fatalf("%s has a recorded failure, which the runner holds for a Python case run once only", c.ID)
			}
			if fam.multicast[c.Name] {
				requireIPv6(t, c.ID, "sends Matter group messages (IPv6 multicast)")
			}
			applyEdits(ctx, t, h, c, fam.edits[c.Name], pics.epOf)
			start := time.Now()
			switch {
			case fam.perEndpoint[c.Name]:
				for _, ep := range pics.sortedEP {
					t.Run(fmt.Sprintf("ep%d", ep), func(t *testing.T) {
						runPythonCase(ctx, t, h, fam, c, c.ID+fmt.Sprintf("@ep%d", ep), pics.honest[ep], datatype.EndpointNumber(ep), true, pics.epOf, bin, flags)
					})
				}
			case c.Kind == "py":
				dt := fam.deviceTypeOf(c.Name)
				ep, passEP := pics.endpoint(t, dt), dt != 0
				if desc, ok := descriptorEndpoint(c.Args); ok && dt == 0 {
					// A core case names an endpoint of the CHIP all-clusters
					// app it was written against: 0 is the root node here
					// too; its application endpoint (1) maps to the daemon's
					// first bridged light, which serves the clusters a core
					// case exercises there (OnOff, Groups, Identify,
					// Scenes) — the daemon's endpoint 1 is the aggregator.
					// Without one the case uses its own default.
					ep, passEP = 0, true
					if desc != 0 {
						ep = pics.endpoint(t, dtOnOffLight)
					}
				}
				p := pics.byEP[ep]
				if fam.labPath[c.Name] {
					p = pics.honest[ep]
				}
				runPythonCase(ctx, t, h, fam, c, c.ID, p, datatype.EndpointNumber(ep), passEP, pics.epOf, bin, flags)
			case c.Kind == "yaml":
				dt := fam.deviceTypeOf(c.Name)
				ep := pics.endpoint(t, dt)
				runYamlCase(ctx, t, h, fam, c, pics.byEP[ep], datatype.EndpointNumber(ep), dt != 0 && !fam.ownEndpoints[c.Name], pics.epOf, bin, flags)
			}
			t.Logf("%s: %s", c.ID, time.Since(start).Round(100*time.Millisecond))
		})
		// An update run records what failed: the case then neither keeps an
		// older pass nor passes on a Go-TH port of its id.
		if !ok {
			goldenMu.Lock()
			failUpdates[c.ID] = reachedCounts[c.ID]
			goldenMu.Unlock()
		}
	}
}

// otaPlumbing is what the SU requestor cases are handed: the provider app
// and the staged image, both paths inside the container. missing says why
// a case that needs them cannot have them.
type otaPlumbing struct {
	provider, image string
	missing         string
}

// prepareOta locates chip's OTA provider app and builds the staged image
// (otaImageCommand) once per harness. A tool that is present and fails is
// a broken harness, so the family fails; a tool or provider app the image
// does not carry is the environment's, recorded for the cases that would
// need it (they fail naming it once they apply).
// It runs for a family with such a case whether or not the case applies,
// so the plumbing is exercised even where no case of the run applies.
func prepareOta(ctx context.Context, t *testing.T, h *harness) *otaPlumbing {
	t.Helper()
	otaMu.Lock()
	defer otaMu.Unlock()
	if ota, ok := otaPrepared[h]; ok {
		return ota
	}
	ota := &otaPlumbing{}
	otaPrepared[h] = ota
	out, err := h.exec(ctx, "which", otaProviderApp)
	if err != nil {
		ota.missing = fmt.Sprintf("the harness image carries no %s (`which` says: %s)", otaProviderApp, strings.TrimSpace(out))
		t.Logf("OTA plumbing: %s", ota.missing)
	} else {
		ota.provider = strings.TrimSpace(out)
	}
	payload := filepath.Join(h.shared, "ota-payload.bin")
	// Sized so a download is observable — see otaPayloadSize.
	if err := os.WriteFile(payload, otaPayload(), 0o644); err != nil { //nolint:gosec // read by the container
		t.Fatal(err)
	}
	ota.image = filepath.Join(h.shared, fmt.Sprintf("reference-bridge_v%d.ota", otaSoftwareVersion))
	if _, err := h.exec(ctx, "test", "-f", otaImageTool); err != nil {
		ota.missing = "the harness image carries no " + otaImageTool
		t.Logf("OTA plumbing: %s", ota.missing)
		return ota
	}
	if out, err := h.exec(ctx, otaImageCommand(payload, ota.image)...); err != nil {
		t.Errorf("build the staged OTA image (%s): %v\n%s", strings.Join(otaImageCommand(payload, ota.image), " "), err, out)
		ota.missing = "the staged OTA image could not be built"
		return ota
	}
	t.Logf("OTA plumbing: provider %q, image %s (vendor 0x%04X, product 0x%04X, version %d)", ota.provider, ota.image, otaVendorID, otaProductID, otaSoftwareVersion)
	return ota
}

// saveOtaProviderLogs copies the provider logs an SU case left in the
// container next to the case's own log (bin/chip-harness/logs), so a
// provider that did not start leaves its reason in the CI artifact.
func saveOtaProviderLogs(t *testing.T, h *harness, class, id string) {
	t.Helper()
	list, err := h.exec(context.Background(), "sh", "-c", otaProviderLogsScript(class))
	if err != nil {
		t.Logf("OTA provider logs: listing failed: %v\n%s", err, list)
		return
	}
	for _, path := range strings.Fields(list) {
		body, err := h.exec(context.Background(), "cat", path)
		if err != nil {
			t.Logf("OTA provider log %s: %v", path, err)
			continue
		}
		t.Logf("OTA provider log %s: %s", path, saveCaseLog(otaProviderLogName(id, path), body))
	}
}

var (
	otaMu       sync.Mutex
	otaPrepared = map[*harness]*otaPlumbing{}
)

// applyEdits patches a case file in the container (matter.js
// chip.testFor(...).edit). An edit whose old text is gone but whose new text
// is present was applied by an earlier run in this container.
func applyEdits(ctx context.Context, t *testing.T, h *harness, c chipCase, edits []edit, epOf map[uint32]uint16) {
	t.Helper()
	for _, e := range edits {
		// The replacement may name the daemon's endpoints by device type
		// ({ep:0xNNNN}), as the family arguments do.
		e.new = expandEndpointArgs(t, []string{e.new}, epOf)[0]
		file := c.Path
		if c.Kind == "yaml" {
			file = c.Path
		}
		out, err := h.exec(ctx, "python3", "-c", `
import sys
p, old, new = sys.argv[1:4]
s = open(p).read()
if old in s:
    open(p, "w").write(s.replace(old, new))
elif new not in s:
    sys.exit("edit target not found")
`, file, e.old, e.new)
		if err != nil {
			t.Fatalf("edit %s (%s): %v\n%s", c.ID, e.reason, err, out)
		}
		t.Logf("edited %s: %s", c.ID, e.reason)
	}
}

// dropScriptArgs removes a case's dropped descriptor arguments
// (family.dropArgs) and fails the case when one does not occur: the row
// then no longer describes the case.
func dropScriptArgs(t *testing.T, id string, args []string, drop []droppedArg) []string {
	t.Helper()
	out := slices.Clone(args)
	for _, d := range drop {
		i := 0
		for i < len(out)-1 && (out[i] != d.flag || out[i+1] != d.value) {
			i++
		}
		if i >= len(out)-1 {
			t.Fatalf("%s: the dropped argument %s %s (%s) is not in the case's descriptor arguments %q", id, d.flag, d.value, d.reason, args)
		}
		out = slices.Delete(out, i, i+2)
		t.Logf("%s runs without %s %s: %s", id, d.flag, d.value, d.reason)
	}
	return out
}

func runPythonCase(ctx context.Context, t *testing.T, h *harness, fam family, c chipCase, id, pics string, ep datatype.EndpointNumber, passEP bool, epOf map[uint32]uint16, bin string, flags map[string]bool) {
	t.Helper()
	skipNotApplicable(t, c, id, ep)
	runUnchosen(t, c, id)
	work := newCaseWork(t, h)
	if !fam.uncommissioned[c.Name] && !c.StartUncommissioned {
		restoreSnapshot(t, commissionedSnapshot(ctx, t, h, bin, flags, "py"), work)
	}
	br := startBridgeWith(t, bin, flags, bridgeOptions{
		dbPath:    filepath.Join(work, "dut.db"),
		appPipe:   filepath.Join(work, "app.fifo"),
		enableKey: chipTestEnableKey,
		extraArgs: daemonAppArgs(c.AppArgs, flags),
	})

	python := "python3"
	if c.Python != "" {
		python = c.Python
	}
	args := []string{
		python, c.Path, "--PICS", pics,
		"--paa-trust-store-path", chipPAATrustStore,
		"--app-pipe", filepath.Join(work, "app.fifo"),
		"--restart-flag-file", filepath.Join(work, "restart.flag"),
	}
	for _, a := range scriptArgs(dropScriptArgs(t, id, c.Args, fam.dropArgs[c.Name]), br.info) {
		// PIXIT.ACE.APPENDPOINT names the all-clusters app's application
		// endpoint (1); here that is the first bridged light, or the
		// case's own endpoint when it targets an application cluster.
		if strings.HasPrefix(a, "PIXIT.ACE.APPENDPOINT:") && activePICS != nil {
			app := activePICS.epOf[dtOnOffLight]
			if passEP && ep != 0 {
				app = uint16(ep)
			}
			a = fmt.Sprintf("PIXIT.ACE.APPENDPOINT:%d", app)
		}
		args = append(args, a)
	}
	// A case that starts a TH app of its own names it as CHIP's CI does
	// (${PUSH_AV_SERVER}, ${JF_ADMIN_APP}, …): the image's path.
	args = expandAppPaths(ctx, t, h, id, args)
	// An SU requestor case starts chip's OTA provider app itself and has it
	// serve the staged image (TC_SU_2_2.py:41-43 at 043d5633).
	if needsOta(c.Args) {
		ota := prepareOta(ctx, t, h)
		if ota.missing != "" {
			t.Fatalf("%s needs the OTA provider app and a staged image: %s", id, ota.missing)
		}
		args = otaArgs(args, ota.provider, ota.image)
		// No provider and no provider store from an earlier case may be
		// left when this one starts (see otaCleanupCommand).
		_, _ = h.exec(ctx, otaCleanupCommand()...)
		// TC-SU-2.5 looks for the downloaded image itself.
		if out, err := h.exec(ctx, otaDownloadLinkCommand(work)...); err != nil {
			t.Fatalf("%s: link the daemon's OTA download directory: %v\n%s", id, err, out)
		}
	}
	// A factory-fresh case whose descriptor supplies the onboarding code
	// uses it in its own steps (TC-SC-7.1 opens PASE and does not commission);
	// one without (TC-ACL-2.6) has the runner commission it in its
	// commissioning step.
	// A case the descriptor marks StartUncommissioned commissions in its
	// setup_class and is handed the setup code alone; a runner commissioning
	// first would close the window it opens PASE on (matter.js
	// packages/testing/src/chip/python-test.ts:296-301 at 2fc8945be;
	// chip's runner commissions first only for --commissioning-method,
	// matter/testing/runner.py:467-468 at 043d5633).
	hasSetupCode := slices.Contains(args, "--qr-code") || slices.Contains(args, "--manual-code")
	switch {
	case c.StartUncommissioned && !hasSetupCode:
		args = append(args, "--qr-code", br.info.qrCode)
	case fam.uncommissioned[c.Name] && !fam.labPath[c.Name] && !hasSetupCode:
		args = append(args, "--commissioning-method", "on-network", "--qr-code", br.info.qrCode)
		args = append(args, tcCommissioningArgs("py")...)
	}
	if c.Subpath != "" {
		args = append(args, "--tests", c.Subpath)
	}
	args = append(args, expandEndpointArgs(t, dutArgs(fam.args["*"], br.info), epOf)...)
	args = append(args, expandEndpointArgs(t, dutArgs(fam.args[c.Name], br.info), epOf)...)
	if passEP {
		args = append(args, "--endpoint", strconv.Itoa(int(ep)))
	}
	timeout := fam.caseTimeout(c.Name)
	if needsOta(c.Args) {
		timeout = otaCaseTimeout(c.Args, timeout)
	}
	rctx, rcancel := context.WithTimeout(ctx, timeout)
	defer rcancel()
	current, stopMonitor := monitorRestartFlag(t, br, filepath.Join(work, "restart.flag"))
	var out string
	var err error
	if prompts, ok := casePrompts[c.ID]; ok {
		out, err = runCasePrompts(rctx, &dutOperator{t: t, h: h, work: work, dut: current}, prompts, args)
	} else {
		out, err = h.execIn(rctx, work, args...)
	}
	stopMonitor()
	// A case the runner cut short keeps running in the container: killing
	// `docker exec` does not reach it (runYamlCase's chip-tool server, the
	// same). It, and the provider app an SU case started, would hold the
	// next case's ports and storage.
	if rctx.Err() != nil {
		_, _ = h.exec(context.Background(), "pkill", "-f", c.Path)
	}
	if needsOta(c.Args) {
		_, _ = h.exec(context.Background(), otaCleanupCommand()...)
		saveOtaProviderLogs(t, h, otaCaseClass(fam.name, c.Name), id)
	}
	counts, pass := parsePython(out)
	goldenMu.Lock()
	reachedCounts[id] = counts
	goldenMu.Unlock()
	logFile := saveCaseLog(id, out)
	if g, ok := fam.gapFor(c.Name); ok && g.selfSkip {
		if counts.Tests != 0 || counts.TestsSkipped == 0 {
			t.Fatalf("%s should skip itself (%s: %s) but ran %+v; full output: %s", id, g.class, g.reason, counts, logFile)
		}
		t.Skipf("skipped itself as declared, %s: %s", g.class, g.reason)
	}
	if rf, failsAs := fam.failsAs[c.Name]; failsAs {
		g, _ := fam.gapFor(c.Name)
		if pass {
			t.Fatalf("%s passed, but it is recorded to fail (%s: %s): remove its exclude and failsAs rows, "+
				"and the by_design.md entry's note on the case, now that it passes", id, g.class, g.reason)
		}
		if !rf.output.MatchString(out) || counts.Steps != rf.steps || counts.StepsSkipped != 0 {
			t.Logf("daemon log: %s (whole log: %s)", tail(current().snapshotStderr(), 40), saveCaseLog(id+"-daemon", current().snapshotStderr()))
			t.Fatalf("%s failed, but not as recorded: want %d steps and output matching %q, got %+v (%v)\nfull output: %s\n--- verdict lines ---\n%s",
				id, rf.steps, rf.output, counts, err, logFile, verdictLines(out))
		}
		t.Skipf("failed as recorded after %d steps, %s: %s", counts.Steps, g.class, g.reason)
	}
	if !pass {
		if known, ok := fam.knownProblems[c.Name]; ok && onlyKnownProblems(t, out, known) {
			t.Logf("%s failed only on its recorded gap, %s: %s; every other check of the case passed", id, known.class, known.reason)
			checkCounts(t, h, id, counts)
			return
		}
		t.Logf("daemon log: %s (whole log: %s)", tail(current().snapshotStderr(), 40), saveCaseLog(id+"-daemon", current().snapshotStderr()))
		t.Fatalf("%s failed (%v): %+v\nfull output: %s\n--- verdict lines ---\n%s", id, err, counts, logFile, verdictLines(out))
	}
	if known, ok := fam.knownProblems[c.Name]; ok {
		t.Fatalf("%s passed, but it carries the recorded gap %q, which no longer occurs: "+
			"remove it from the family table (and its record) now that it is fixed", id, known.reason)
	}
	pendingRunPassed(t, fam, c.Name, id)
	checkCounts(t, h, id, counts)
	t.Logf("%s: %d tests (%d skipped), %d steps (%d skipped)", id, counts.Tests, counts.TestsSkipped, counts.Steps, counts.StepsSkipped)
}

func runYamlCase(ctx context.Context, t *testing.T, h *harness, fam family, c chipCase, pics string, ep datatype.EndpointNumber, passEP bool, epOf map[uint32]uint16, bin string, flags map[string]bool) {
	t.Helper()
	skipNotApplicable(t, c, c.ID, ep)
	if fam.uncommissioned[c.Name] || c.StartUncommissioned {
		t.Fatalf("%s: uncommissioned YAML cases are not supported by this runner", c.ID)
	}
	work := newCaseWork(t, h)
	restoreSnapshot(t, commissionedSnapshot(ctx, t, h, bin, flags, "yaml"), work)
	br := startBridgeWith(t, bin, flags, bridgeOptions{
		dbPath:    filepath.Join(work, "dut.db"),
		appPipe:   filepath.Join(work, "app.fifo"),
		enableKey: chipTestEnableKey,
	})
	kvs := filepath.Join(work, "kvs")
	args := []string{
		"python3", "/scripts/tests/chipyaml/chiptool.py", "tests", strings.TrimSuffix(path.Base(c.Path), ".yaml"),
		"--server_path", "/bin/chip-tool",
		"--server_arguments", "interactive server --storage-directory " + kvs,
		"--PICS", pics,
		"--PIXIT.CADMIN.CwDuration", "3",
		"--waitAfterCommissioning", "500",
	}
	if passEP {
		args = append(args, "--endpoint", strconv.Itoa(int(ep)))
	}
	args = append(args, expandEndpointArgs(t, fam.args["*"], epOf)...)
	args = append(args, expandEndpointArgs(t, fam.args[c.Name], epOf)...)
	rctx, cancel := context.WithTimeout(ctx, fam.caseTimeout(c.Name))
	defer cancel()
	// A case cut short leaves its chip-tool interactive server running in
	// the container (killing `docker exec` does not reach it), and the
	// next YAML case's server then fails to bind its WebSocket port.
	defer func() {
		_, _ = h.exec(context.Background(), "pkill", "-f", "chip-tool interactive server")
	}()
	current := attachAccessory(t, h, br)
	out, err := h.execIn(rctx, "/", args...)
	h.accessory.detach()
	logFile := saveCaseLog(c.ID, out)
	m := reYamlSummary.FindStringSubmatch(out)
	if err != nil || m == nil || !regexp.MustCompile(`Test finished.+ 0 errors`).MatchString(out) {
		t.Logf("daemon log: %s (whole log: %s)", tail(current().snapshotStderr(), 40), saveCaseLog(c.ID+"-daemon", current().snapshotStderr()))
		t.Fatalf("%s failed (%v)\nfull output: %s\n--- runner output (tail) ---\n%s", c.ID, err, logFile, tail(out, 80))
	}
	run, _ := strconv.Atoi(m[1])
	skipped, _ := strconv.Atoi(m[2])
	counts := caseCounts{Steps: run, StepsSkipped: skipped}
	pendingRunPassed(t, fam, c.Name, c.ID)
	checkCounts(t, h, c.ID, counts)
	t.Logf("%s: %d steps run, %d skipped", c.ID, run, skipped)
}

// reEndpointArg is a family argument placeholder naming the endpoint of a
// device type: {ep:0x0100} is the daemon's OnOffLight endpoint. A YAML
// case's endpoint config variables (Groups.Endpoint1 in TC-G-2.4) name
// endpoints the test plan leaves to the PIXIT.
var reEndpointArg = regexp.MustCompile(`\{ep:0x([0-9A-Fa-f]{4})\}`)

// expandEndpointArgs resolves {ep:0xNNNN} placeholders against the
// daemon's topology.
func expandEndpointArgs(t *testing.T, args []string, epOf map[uint32]uint16) []string {
	t.Helper()
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = reEndpointArg.ReplaceAllStringFunc(a, func(m string) string {
			v, _ := strconv.ParseUint(reEndpointArg.FindStringSubmatch(m)[1], 16, 32)
			ep, ok := epOf[uint32(v)]
			if !ok {
				t.Fatalf("argument %q names device type 0x%04X, which the family table does not resolve", a, v)
			}
			return strconv.Itoa(int(ep))
		})
	}
	return out
}

// descriptorEndpoint returns the --endpoint the image's descriptor gives a
// case, if any.
func descriptorEndpoint(args []string) (datatype.EndpointNumber, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--endpoint" {
			v, err := strconv.ParseUint(args[i+1], 10, 16)
			return datatype.EndpointNumber(v), err == nil
		}
	}
	return 0, false
}

// lenientPICS reads the KEY=VALUE lines of a PICS text, skipping comments
// and anything else.
func lenientPICS(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// applicable evaluates the case's descriptor PICS expression against the
// PICS of the endpoint it runs on. A case whose expression is false does
// not apply to the DUT; matter.js leaves it out of the run the same way
// (packages/testing/src/test-descriptor.ts filter).
func (p *picsSet) applicable(t *testing.T, c chipCase, ep datatype.EndpointNumber) bool {
	t.Helper()
	if c.PICS == "" {
		return true
	}
	ast, err := parsePICSExpr(c.PICS)
	if err != nil {
		t.Fatalf("%s: %v", c.ID, err)
	}
	return ast.evaluate(p.values[uint16(ep)])
}

// skipNotApplicable skips a case whose descriptor PICS expression is false
// for the DUT — class (b), with the expression as the record — and notes it
// for the golden file and docs/certifiability.md. The per-endpoint PICS
// checker runs regardless: it is what holds the PICS honest.
func skipNotApplicable(t *testing.T, c chipCase, id string, ep datatype.EndpointNumber) {
	t.Helper()
	if activePICS == nil || activePICS.applicable(t, c, ep) || strings.Contains(id, "@") {
		return
	}
	goldenMu.Lock()
	naUpdates[c.ID] = c.PICS
	goldenMu.Unlock()
	t.Skipf("not applicable, %s: PICS %q is false for this DUT", classNotSupported, c.PICS)
}

// activePICS is the run's PICS set, for skipNotApplicable.
var activePICS *picsSet

// requireIPv6 skips a case that needs IPv6 on the host — group messages
// (Matter groups are IPv6 multicast, ff05::fa, ff35:…) — when no up,
// multicast-capable, non-loopback interface has an IPv6 address; why says
// what the case needs it for.
// The skip names the interface and the exact command; the suite never
// changes host network settings itself.
func requireIPv6(t *testing.T, id, why string) {
	t.Helper()
	has, candidates := lanIPv6()
	if has {
		return
	}
	cmd := "an IPv6-capable network interface"
	if len(candidates) > 0 {
		var parts []string
		for _, n := range candidates {
			parts = append(parts, "sudo sysctl -w net.ipv6.conf."+n+".disable_ipv6=0")
		}
		cmd = strings.Join(parts, " && ")
	}
	goldenMu.Lock()
	envUpdates[id] = "not run on the host that took the counts: the case " + why + " and the host's interfaces have no IPv6; enable with `" + cmd + "`"
	goldenMu.Unlock()
	t.Skipf("skipped, %s: the case %s, and no up multicast interface "+
		"of this host has IPv6 (%v). Enable it with: %s", classHarness, why, candidates, cmd)
}

// lanIPv6 reports whether an up, multicast-capable, non-loopback LAN
// interface of this host has an IPv6 address; docker, bridge and veth
// interfaces do not count. candidates names the LAN interfaces without one.
func lanIPv6() (has bool, candidates []string) {
	ifs, err := net.Interfaces()
	if err != nil {
		return false, nil
	}
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(ifi.Name, "docker") || strings.HasPrefix(ifi.Name, "br-") || strings.HasPrefix(ifi.Name, "veth") {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() == nil {
				return true, nil
			}
		}
		candidates = append(candidates, ifi.Name)
	}
	return false, candidates
}

// dutArgs substitutes the daemon's onboarding values into family arguments:
// {passcode}, {discriminator}, {qr}, {manual}.
func dutArgs(in []string, dut pairingInfo) []string {
	out := make([]string, 0, len(in))
	r := strings.NewReplacer("{passcode}", strconv.Itoa(int(dut.passcode)),
		"{discriminator}", strconv.Itoa(int(dut.discriminator)), "{qr}", dut.qrCode, "{manual}", dut.manualCode)
	for _, a := range in {
		out = append(out, r.Replace(a))
	}
	return out
}

// defaultCaseTimeout bounds one case's runner process.
const defaultCaseTimeout = 10 * time.Minute

// caseTimeout is the budget of one case.
func (f family) caseTimeout(name string) time.Duration {
	if d, ok := f.timeout[name]; ok {
		return d
	}
	return defaultCaseTimeout
}

// deviceTypeOf is the device type whose endpoint a case runs against.
func (f family) deviceTypeOf(name string) datatype.DeviceTypeID {
	if dt, ok := f.endpoints[name]; ok {
		return datatype.DeviceTypeID(dt)
	}
	return f.deviceType
}

// matterPort is the IANA Matter port (transport/udp.MatterPort).
const matterPort = 5540

// pendingRunPassed ends a passed case whose row is run pending (status not
// ported yet, runPendingEvidence): its run has come. Under
// -update-chip-cases its counts are recorded, and TestCertifiabilityDocument
// then names the row that leaves the family's exclude; otherwise the run
// fails, naming it.
func pendingRunPassed(t *testing.T, fam family, name, id string) {
	t.Helper()
	g, ok := fam.gapFor(name)
	if !ok || g.class != classNotPortedYet {
		return
	}
	msg := fmt.Sprintf("%s passed: its run is no longer pending — remove its row (%s) from the family's exclude "+
		"in families_table_test.go and its runPendingEvidence entry, and record its counts with -update-chip-cases", id, g.reason)
	if *updateChipCases {
		t.Log(msg)
		return
	}
	t.Fatal(msg)
}

// manualClass is the status page's class for a manual case: that of a
// case matter.js automates (matterJSCasesNotRun), (c) otherwise — as
// renderCertifiability files it.
func manualClass(id string) gapClass {
	if g, ok := matterJSCasesNotRun[id]; ok {
		return g.class
	}
	if g, ok := chipCasesNotRun[id]; ok {
		return g.class
	}
	return classHarness
}

// manualReason is the status page's reason for a manual case: a
// controller-role case's own (controllerRoleCases), that of a case matter.js
// automates and the Go-TH leg does not run yet (matterJSCasesNotRun), that
// of a case only chip has (chipCasesNotRun), the generic one otherwise.
func manualReason(id string) string {
	if g, ok := controllerRoleCases[id]; ok {
		return g.reason
	}
	if g, ok := matterJSCasesNotRun[id]; ok {
		return g.reason
	}
	if g, ok := chipCasesNotRun[id]; ok {
		return g.reason
	}
	return "a manual case: the CHIP test plan has a test-lab operator perform it, there is nothing to automate"
}
