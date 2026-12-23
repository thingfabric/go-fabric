// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The tests in this file check the COMMITTED inventory.json snapshot: that it
// exists and parses, that its counters agree with the arrays they count, and —
// the one test here that says something about the tree rather than about the
// document — that the number of unreached exported identifiers sits exactly on
// its ratchet.
//
// None of them re-runs the analyzer. A green run says the last committed
// snapshot is well-formed and on its ratchet, not that the current tree still
// produces that snapshot. Regenerate with `make reachability` and read the diff
// to check the tree itself; CI does exactly that, so a stale snapshot fails
// there rather than here.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// reachabilityUnreachedRatchet is the number of exported identifiers the
// committed inventory is allowed to report as reached by no test.
//
// It is an exact ratchet, checked in both directions on purpose. Growth has to
// be justified in the commit that raises it; a DROP has to be locked in by
// lowering it, so ground gained cannot be handed back later under a ceiling
// that was never tightened.
//
// Set to 11 by the first measurement on this module, at the tree where the
// analyzer landed. All eleven were verified by hand: no file in the module
// other than the declaring one so much as spells the name. Six functions
// (cluster/measurement.CelsiusToInt16 — since v0.10.2 thermostatdef.CelsiusToInt16, reached through the TemperatureMeasurement server —, contract.DeviceTypeName,
// endpoint.ComposeNodeLabel, mdns.DeriveUniqueIDFromIdentity,
// schema.DeviceTypeAllowsServerCluster, secure/setup.IsValidSetupPIN), one
// type (cluster/core.SignVidVerificationResponse, named only inside two
// t.Error strings) and four package-level vars — three sentinel errors no code
// path returns (secure/channel.ErrCounterReplayed,
// secure/sigma.ErrResumptionMICInvalid, and schema.DeviceTypeServerClusters,
// read only by the untested DeviceTypeAllowsServerCluster) plus one unused test
// fixture key (secure/attestation.TestPAANoVIDPrivateKey).
//
// The number was NOT tuned to look good and nothing was annotated to bring it
// down: the module carried zero fabric:reachable annotations then, so every one
// of the 11 was a measurement rather than an unrefuted assertion. Writing a
// test that reaches any of them lowers this constant by one. (Annotations came
// later, with the generated cluster definitions and the hand-wired seams; their
// count is held exactly by reachabilityWhitelistRatchet below.)
// Lowered 11 -> 10 when secure/setup gained a fuzz target: IsValidSetupPIN
// had no test caller at all, which is a thing worth knowing about a function
// that classifies a setup passcode.
// Lowered 9 -> 6 with the application cluster servers: their device-type
// tests read contract.DeviceTypeName and schema.DeviceTypeAllowsServerCluster
// (and with it the server-cluster table it consults), which no test had
// reached before.
// Lowered 5 -> 4 when CelsiusToInt16 moved to cluster/spec/thermostat
// (brief BV-1): the TemperatureMeasurement server calls it there, so the
// tests that read a temperature reach it.
// Lowered 3 -> 0 (W6-test-09): the three left were sentinel errors no code
// returned — secure/channel.ErrCounterReplayed, secure/mattercert.ErrExpired
// and secure/sigma.ErrResumptionMICInvalid — whose docs promised behaviour
// the module does not have. They were deleted, not tested: a test naming a
// dead sentinel would have "reached" it and protected nothing.
// Raised 0 -> 24 (R2-P6-test-2805, R2-P6-test-2806, owner decision: counted and
// ratcheted, their fixes in phase 7) when the population gained the exported
// methods of exported types (8 218 of them) and the root set the package
// initializers of the test packages. All 24 are methods no test's call path
// calls: bdx.ServerSession.InitType and .Scope, bridge.Bridge.ControllerRTT and
// .SubscriptionFlushReporter, bridge.OperationalSessionLookup.WithRetransmitIntervalResolver,
// client/exchange.Manager.LocalFixedMrpBackoff,
// cluster/core.OperationalCredentials.RolledBackUpdates,
// cluster/core.ScenesState.ForgetFabric, cluster/jointfabric.Datastore's
// ForceAddNodeKeySetEntry, FriendlyName, SetAnchorVendorID and Status,
// cluster/measurement.HeldBooleanState.Set, controller/client.ICDClient's
// OnAvailableChanged and OnRegistered, icd.ModeState.IsActive,
// icd.PeerTable.NotePeerActive, icd.Registrations.Clear,
// node.ICD.OnModeChangeAsync, node.Node.OTAProviderEndpoint and
// .OnOTAProviderStatusAsync, secure/operational.Entry.PeerMRPIntervals,
// secure/sigma.Initiator.PeerNodeID, transport/tcp.Dialer.OnPanicRecovered.
// Lowered 24 -> 23 (F-db021da0-13): bridge/chunk_timeout_test.go wires
// bridge.OperationalSessionLookup.WithRetransmitIntervalResolver.
// Lowered 22 -> 20 (issue 682): the cleanup wave removed two of the
// unreached methods with the rest of the marked surface,
// bridge.Bridge.SubscriptionFlushReporter and
// cluster/core.AccessControl.NotifyLocalEntryInstalled.
// 18: Datastore.ForceAddNodeKeySetEntry is reached by the ported sync tests.
const reachabilityUnreachedRatchet = 17

// reachabilityWhitelistRatchet holds, per class, the exemptions that take an
// exported identifier out of the measure by a decision rather than by what its
// declaration is (R2-P6-test-2804): an annotation with any reason, or a name
// that begins with mock/fake/stub/dummy. Each one hides an identifier from the
// unreached count, so it is exact in both directions, as the unreached
// ratchet: a commit that adds an annotation raises its class here and says
// why; one that drops an annotation lowers it. Declarations in _test.go files
// and type aliases are not counted: neither is exported API a test could reach.
//
// Set at the tree that introduced it: 1 101 generated annotations (every one
// "generated: referenced from Definition and the generated test", written by
// script/clustergen), 55 written by hand, 20 identifiers of the mock/fake
// pattern (clock/clocktest.Fake and its methods, endpoint/endpointtest.FakeStore
// and its methods, among others). By hand 57 since review II, phase 7
// (decision 269): internal/exchangeseam's NewEstablishingSecureSession and
// ActivateSecureSession, installed at init and called by client/handshake.
// By hand 59 since pin lift b25ed960 unit P1-A: the CASE responder's
// CompleteSecureSessionEstablishment and SendNotifyingTransmission, the
// same kind of seam. By hand 61 since pin lift b25ed960 unit P2-J:
// internal/sessionseam's OpenEstablishing and CompleteEstablishment, installed
// by secure/operational at init and called by node/security.go.
// The mock-fake-stub class 21 since phase 7: clock/clocktest's
// Fake.AdvanceToNext, test support that production code never calls.
// The mock-fake-stub class 15 since wave v0.36.0, C7: endpointtest.FakeStore
// and its five methods are gone; tests use
// endpoint/memstore.Store, which its own tests reach.
// By hand 4 since decision 549 (review II, R2-C2-test-2802): the 57 hand
// annotations a test reaches all the same are dropped; the 4 left are the
// ones no test reaches: the constraint interfaces cluster/spec.Signed,
// Unsigned and StateReader, and store.Eraser, the method set store.Port
// embeds.
// By hand 2 since issue 748: the analyzer reaches a constraint through the
// generic function a test instantiates, so cluster/spec.Signed and Unsigned
// are reached and their annotations dropped; StateReader and store.Eraser
// stay.
// Generated 0 since the clustergen half of R2-C2-test-2802 (decision R3-3):
// script/clustergen writes no annotation; the 52 generated types that only
// it had covered — the empty Feature of a cluster without features and the
// enums and bitmaps no field of their cluster has as its type — are reached
// by the generated TestConstantsMatchTheDefinition. The class stays at 0,
// so a generated annotation that returns is a visible change.
// The mock/fake pattern 15 -> 16: clocktest.Fake.Unread, which TestUnread
// and every fabrictest site call.
var reachabilityWhitelistRatchet = map[string]int{
	whitelistClassGenerated:         0,
	whitelistClassHand:              2,
	string(autoWhitelistMockPrefix): 16,
}

// reachabilityRedundantRatchet is the number of annotated identifiers a test
// reaches all the same (R2-C2-test-2802): an exemption whose reason the
// analyzer does not need — most of them generated by script/clustergen with
// the reason "a package-level initializer, which RTA does not follow", which
// is no longer true since the analyzer seeds the test binaries' initializers
// (R2-P6-test-2805). Exact in both directions: dropping such an annotation
// lowers it, and adding one a test already reaches is refused. Its goal is 0.
//
// Set at the tree that introduced it, measured at 009e8b790 with the
// analyzer of this change: 1 106 (1 049 generated, 57 by hand). 57 since
// the clustergen half of R2-C2-test-2802 (decision R3-3) dropped the
// generated annotation: what is left is the 57 written by hand. 0 since
// decision 549 dropped those 57; at its goal, and exact, so an annotation a
// test already reaches is refused.
const reachabilityRedundantRatchet = 0

const (
	whitelistClassGenerated = "annotation: generated"
	whitelistClassHand      = "annotation: by hand"
)

// whitelistClass is the ratchet class of one whitelist reason, "" for a class
// the ratchet does not hold.
func whitelistClass(reason string) string {
	switch {
	case reason == string(autoWhitelistMockPrefix):
		return reason
	case strings.HasPrefix(reason, "auto-whitelist:"):
		return ""
	case strings.HasPrefix(reason, "generated:"):
		return whitelistClassGenerated
	default:
		return whitelistClassHand
	}
}

// TestReachabilityWhitelistOnItsRatchet holds the exemptions per class
// exactly (R2-P6-test-2804): an annotation with any reason took an identifier
// out of the unreached count unseen, since only that count was ratcheted.
func TestReachabilityWhitelistOnItsRatchet(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	got := make(map[string][]string)
	for _, e := range inv.Whitelisted {
		if c := whitelistClass(e.Reason); c != "" {
			got[c] = append(got[c], e.Package+"."+e.Identifier)
		}
	}
	for class, want := range reachabilityWhitelistRatchet {
		n := len(got[class])
		if n != want {
			t.Errorf("whitelist class %q: %d entries, ratchet %d — a change here hides or exposes "+
				"identifiers; set reachabilityWhitelistRatchet to %d in the commit that moved it and say why",
				class, n, want, n)
		}
	}
	for class := range got {
		if _, ok := reachabilityWhitelistRatchet[class]; !ok {
			t.Errorf("whitelist class %q has no ratchet", class)
		}
	}
}

// TestReachabilityRedundantAnnotationsOnTheirRatchet holds the annotations a
// test reaches all the same exactly (R2-C2-test-2802): each one states a
// reason the measure does not need, and a false one — the generated
// initializer reason on an identifier no test reaches — hides an unreached
// export; the list is where the generator's and the hand annotations are
// dropped from.
func TestReachabilityRedundantAnnotationsOnTheirRatchet(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)
	if inv.RedundantAnnotations == nil {
		t.Fatal("inventory.json carries no redundant_annotations: it predates the analyzer; run `make reachability`")
	}
	if n := len(*inv.RedundantAnnotations); n != reachabilityRedundantRatchet {
		t.Errorf("%d redundant annotations, ratchet %d — set reachabilityRedundantRatchet to %d "+
			"in the commit that moved it and say why; an annotation a test reaches is dropped, not added",
			n, reachabilityRedundantRatchet, n)
	}
}

// inventoryWhitelistEntry mirrors one whitelist row of inventory.json.
type inventoryWhitelistEntry struct {
	Package    string `json:"package"`
	Identifier string `json:"identifier"`
	Reason     string `json:"reason"`
	File       string `json:"file"`
	Line       int    `json:"line"`
}

// inventoryUnreachableEntry mirrors one unreachable row of inventory.json.
type inventoryUnreachableEntry struct {
	Package    string `json:"package"`
	Identifier string `json:"identifier"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Kind       string `json:"kind"`
}

// inventorySummary mirrors the summary object of inventory.json.
type inventorySummary struct {
	TotalExported int `json:"total_exported"`
	Reachable     int `json:"reachable"`
	Whitelisted   int `json:"whitelisted"`
	Unreachable   int `json:"unreachable"`
}

// inventoryPackageSummary mirrors one by_package row of inventory.json.
type inventoryPackageSummary struct {
	Package          string `json:"package"`
	UnreachableFuncs int    `json:"unreachable_funcs"`
	UnreachableTypes int    `json:"unreachable_types"`
	UnreachableOther int    `json:"unreachable_other"`
}

// reachabilityInventory is the committed inventory document.
type reachabilityInventory struct {
	Generated   string                      `json:"generated"`
	RootSet     string                      `json:"root_set"`
	EntryPoints int                         `json:"entry_points"`
	EntryPkgs   []string                    `json:"entry_packages"`
	Summary     inventorySummary            `json:"summary"`
	ByPackage   []inventoryPackageSummary   `json:"by_package"`
	Unreachable []inventoryUnreachableEntry `json:"unreachable"`
	Whitelisted []inventoryWhitelistEntry   `json:"whitelisted"`
	// RedundantAnnotations is nil for a snapshot older than the field.
	RedundantAnnotations *[]inventoryWhitelistEntry `json:"redundant_annotations"`
}

// moduleRootFromTestFile resolves the module root relative to this file.
func moduleRootFromTestFile(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// script/reachability/inventory_test.go -> ../../ is the module root.
	abs, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}
	return abs
}

// loadReachabilityInventory reads and parses the committed inventory.
func loadReachabilityInventory(t *testing.T) reachabilityInventory {
	t.Helper()
	path := filepath.Join(moduleRootFromTestFile(t), "script", "reachability", "inventory.json")

	data, err := os.ReadFile(path) //nolint:gosec // G304: fixed path under the module root
	if err != nil {
		t.Fatalf("inventory.json unreadable (%s): %v\nRun `make reachability` to produce it.", path, err)
	}
	var inv reachabilityInventory
	if err := json.Unmarshal(data, &inv); err != nil {
		t.Fatalf("inventory.json is not valid JSON: %v", err)
	}
	return inv
}

// TestReachabilityInventoryExists is the floor the rest of the file stands on:
// every other test loads the same document, so a missing or truncated inventory
// fails here rather than passing everything else vacuously.
func TestReachabilityInventoryExists(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	if inv.RootSet == "" {
		t.Error("root_set is empty — the inventory must say what it was measured against")
	}
	// The root set of a library module is its tests. Zero entry points would
	// mean RTA started from nothing and reported the whole exported surface as
	// unreached, which is a broken run wearing the shape of a finding.
	if inv.EntryPoints == 0 {
		t.Error("entry_points is 0 — the root set was empty, so the numbers below mean nothing")
	}
	if len(inv.EntryPkgs) == 0 {
		t.Error("entry_packages is empty")
	}
	t.Logf("entry_points=%d tested_packages=%d total_exported=%d unreached=%d whitelisted=%d",
		inv.EntryPoints, len(inv.EntryPkgs),
		inv.Summary.TotalExported, inv.Summary.Unreachable, inv.Summary.Whitelisted)
}

// TestReachabilityInventoryRowsAreWellFormed checks that every row carries the
// fields its readers use.
//
// This is a shape check on a generated artefact, not a statement about the
// tree: the analyzer writes these fields unconditionally, so no production edit
// can break it. What it catches is corruption of the committed file — a bad
// merge resolution, a truncated write.
func TestReachabilityInventoryRowsAreWellFormed(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	validKinds := map[string]bool{"func": true, "method": true, "type": true, "var": true, "unknown": true}
	for i, e := range inv.Unreachable {
		switch {
		case e.Package == "":
			t.Errorf("unreachable[%d]: package is empty (identifier=%q)", i, e.Identifier)
		case e.Identifier == "":
			t.Errorf("unreachable[%d]: identifier is empty (package=%q)", i, e.Package)
		case e.File == "":
			t.Errorf("unreachable[%d]: file is empty (%s.%s)", i, e.Package, e.Identifier)
		case e.Line <= 0:
			t.Errorf("unreachable[%d]: line must be > 0 (%s.%s)", i, e.Package, e.Identifier)
		case !validKinds[e.Kind]:
			t.Errorf("unreachable[%d]: invalid kind %q (%s.%s)", i, e.Kind, e.Package, e.Identifier)
		}
	}
	for i, e := range inv.Whitelisted {
		if e.Reason == "" {
			t.Errorf("whitelisted[%d]: reason is empty (%s.%s) — an exemption without a reason is not one",
				i, e.Package, e.Identifier)
		}
		if e.Identifier == "" || e.File == "" || e.Line <= 0 {
			t.Errorf("whitelisted[%d]: incomplete row (%s.%s file=%s line=%d)",
				i, e.Package, e.Identifier, e.File, e.Line)
		}
	}
}

// TestReachabilityInventoryByPackageMatchesRows re-implements the per-package
// aggregation rather than re-reading it, so a change to the analyzer's grouping
// does reach this test.
func TestReachabilityInventoryByPackageMatchesRows(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	if inv.Summary.Unreachable != len(inv.Unreachable) {
		t.Errorf("summary.unreachable=%d does not match len(unreachable)=%d",
			inv.Summary.Unreachable, len(inv.Unreachable))
	}
	if inv.Summary.Whitelisted != len(inv.Whitelisted) {
		t.Errorf("summary.whitelisted=%d does not match len(whitelisted)=%d",
			inv.Summary.Whitelisted, len(inv.Whitelisted))
	}
	if len(inv.ByPackage) == 0 && len(inv.Unreachable) > 0 {
		t.Fatal("by_package is empty although unreachable has rows")
	}

	type counts struct{ funcs, types, other int }
	want := make(map[string]counts)
	for _, item := range inv.Unreachable {
		c := want[item.Package]
		switch item.Kind {
		case "func", "method":
			c.funcs++
		case "type":
			c.types++
		default:
			c.other++
		}
		want[item.Package] = c
	}
	for _, ps := range inv.ByPackage {
		exp, ok := want[ps.Package]
		if !ok {
			t.Errorf("by_package lists %q, which has no unreachable rows", ps.Package)
			continue
		}
		if ps.UnreachableFuncs != exp.funcs || ps.UnreachableTypes != exp.types || ps.UnreachableOther != exp.other {
			t.Errorf("by_package[%s] = funcs:%d types:%d other:%d, counted funcs:%d types:%d other:%d",
				ps.Package, ps.UnreachableFuncs, ps.UnreachableTypes, ps.UnreachableOther,
				exp.funcs, exp.types, exp.other)
		}
	}
}

// TestReachabilityInventoryExcludesTestDeclarations checks that nothing declared
// in a _test.go file reaches the unreached list — the analyzer auto-whitelists
// those, since a test helper is not part of the module's exported API.
func TestReachabilityInventoryExcludesTestDeclarations(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	for i, e := range inv.Unreachable {
		if strings.HasSuffix(e.File, "_test.go") {
			t.Errorf("unreachable[%d]: %s.%s is declared in %s — a _test.go declaration should have been auto-whitelisted",
				i, e.Package, e.Identifier, e.File)
		}
		if strings.HasPrefix(e.File, "script/") {
			t.Errorf("unreachable[%d]: %s.%s is build tooling (%s) — script/ is outside the analyzed population",
				i, e.Package, e.Identifier, e.File)
		}
	}
}

// TestReachabilityUnreachedCountIsOnItsRatchet is the one test in this file
// that says something about the tree rather than about the document's shape.
//
// It reads the committed snapshot, so it can only notice a change once somebody
// regenerates — `make reachability` and reading the diff remains the honest way
// to check the tree, and CI regenerates on every run so a stale snapshot fails
// there. What this removes is the step where the change is invisible even after
// regeneration.
//
// It fails in BOTH directions. Above the ratchet, an export lost its last test.
// Below it, an export gained one and the ratchet has to be tightened in the same
// commit, or the next regression slips back in under a ceiling nobody moved.
func TestReachabilityUnreachedCountIsOnItsRatchet(t *testing.T) {
	t.Parallel()
	inv := loadReachabilityInventory(t)

	got := inv.Summary.Unreachable
	switch {
	case got > reachabilityUnreachedRatchet:
		names := make([]string, 0, len(inv.Unreachable))
		for _, e := range inv.Unreachable {
			names = append(names, e.Package+"."+e.Identifier)
		}
		t.Errorf("the committed inventory reports %d exported identifiers reached by no test, "+
			"%d more than the ratchet of %d.\n\n"+
			"Either write a test that reaches them, or delete them, or — if a host consumer "+
			"genuinely calls something no test here can — annotate it with\n"+
			"  // fabric:reachable:reason=\"...\"\n"+
			"on the line DIRECTLY ABOVE the declaration (anywhere else is silently ignored), "+
			"and raise reachabilityUnreachedRatchet in the same commit saying why.\n\n"+
			"Current list: %s",
			got, got-reachabilityUnreachedRatchet, reachabilityUnreachedRatchet, strings.Join(names, ", "))
	case got < reachabilityUnreachedRatchet:
		t.Errorf("the committed inventory is down to %d unreached identifiers, below the ratchet of %d. "+
			"Lower reachabilityUnreachedRatchet to %d in this commit so the ground gained cannot be "+
			"given back unnoticed.", got, reachabilityUnreachedRatchet, got)
	}
}
