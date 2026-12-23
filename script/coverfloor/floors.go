// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

// packageFloor is one package's minimum statement coverage.
type packageFloor struct {
	// pkg is the full import path, as `go test -cover` prints it.
	pkg string
	// min is the minimum statement coverage, in percent. Zero means the
	// package carries no measurable coverage at all — see why.
	min float64
	// why explains a floor that needs explaining: a zero floor, or a value
	// low enough that a reader would otherwise assume it was a typo. Left
	// empty for the ordinary case, where the number speaks for itself.
	why string
	// unmeasurable states that go reports the package as having no
	// statements or no test files, so there is no percentage to hold: the
	// check fails when such a package starts to measure, and when a package
	// that is not marked reports nothing (review II, R2-P1-misc-05). Only a
	// zero floor may carry it.
	unmeasurable bool
	// spread is the run-to-run spread of the measurement, in points, for a
	// package whose coverage depends on goroutine scheduling: the floor
	// sits below the lowest measurement, and the stale-floor check allows
	// the spread on top of staleFloorSlack so the highest measurement does
	// not read as a trailing floor. Zero for a deterministic measurement.
	// An entry with a spread says in why what varies.
	spread float64
}

// floors is the per-package ratchet. Each entry is the whole percent at or
// below what the package measured when the floor was set or last raised —
// so the gate is green on the day it lands and reacts to a package getting
// worse. A floor more than staleFloorSlack points below the measurement
// fails the check (review 2026-11 W6-test-05 raised the 32 that trailed).
//
// Adding a package to the module means adding it here; the check fails on a
// package it has no entry for, because a silently unguarded package is worse
// than no gate at all. Raising a floor is ordinary maintenance. LOWERING one
// is the interesting edit: it says a package's coverage was allowed to drop,
// and it belongs in the change that caused it, with the reason in the commit
// message.
//
// The floors are NOT a statement about what these packages deserve. A few
// are conspicuously low for a module this heavily tested —
// controller/softwareupdate and contract, each with its reason on the entry
// — and raising them means deciding what to test, which is a change of its
// own and not something to fold into a ratchet.
var floors = []packageFloor{
	{pkg: "thingfabric.dev/go-fabric", min: 0, unmeasurable: true, why: "module doc only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/bdx", min: 89, why: "pin lift effbe2151: 90.2 on macOS, 89.9 on the Linux runner; the difference is timing-dependent error paths of the transfer flows"},
	{pkg: "thingfabric.dev/go-fabric/binding", min: 96},
	{pkg: "thingfabric.dev/go-fabric/bdx/otaimage", min: 86},
	{pkg: "thingfabric.dev/go-fabric/bridge", min: 92},
	{pkg: "thingfabric.dev/go-fabric/bridge/bridgetest", min: 92, why: "fix round of PR 2 (wave v0.36.0): 92.3 once TestAttachRequiredPortsUnenforcedACLResolvesItsSessions drives the helper's session-lookup closures (Get, fabric, subject and PASE resolvers) through Bridge.SessionSuperseded; before, they ran only for a datagram on a live session and the floor stood at 88 (A59). The rest is the Commissioner's error paths"},
	{pkg: "thingfabric.dev/go-fabric/clock", min: 100},
	{pkg: "thingfabric.dev/go-fabric/clock/clocktest", min: 99, why: "phase 32: 99.3 with the wall-step and monotonic cases; what is left is Resolve's first select"},
	{pkg: "thingfabric.dev/go-fabric/cluster", min: 99},
	{pkg: "thingfabric.dev/go-fabric/cluster/alarm", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/alarmbase", min: 97},
	{pkg: "thingfabric.dev/go-fabric/cluster/appliance", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/closure", min: 95}, // pin lift b25ed960 P1-B: the model gate refuses an undefined enum before the servers' own checks
	{pkg: "thingfabric.dev/go-fabric/cluster/core", min: 93},    // review II phase 8 wave 1 (#595): measured 93.2%
	{pkg: "thingfabric.dev/go-fabric/cluster/cover", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/energy", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/fan", min: 98},
	// NativeSource's owed switch-off is paid by whichever of the device's
	// notification and the ramp's deadline timer gets there first
	// (native.go settle/pay); TestNativeSourceOwedOffAfterHostSwitchedOff
	// covers pay's early return whatever the order, so the package measures
	// 86.1 every run (review 2026-11 W6-test-13; the floor was 85 for it).
	{pkg: "thingfabric.dev/go-fabric/cluster/levelcontrol", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/light", min: 94},
	{pkg: "thingfabric.dev/go-fabric/cluster/lock", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/measurement", min: 92},
	{pkg: "thingfabric.dev/go-fabric/cluster/media", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/modebase", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/modeselect", min: 97},
	// Pinned at full coverage. A package that reaches 100 % has no
	// uncovered branch to lose, so anything less is a new untested
	// statement — which is exactly the moment to notice it, while the
	// change that added it is still on screen.
	{pkg: "thingfabric.dev/go-fabric/cluster/onoff", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/opstate", min: 99},
	{pkg: "thingfabric.dev/go-fabric/cluster/pump", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/switch", min: 97},
	{pkg: "thingfabric.dev/go-fabric/cluster/thermo", min: 95},
	{pkg: "thingfabric.dev/go-fabric/cluster/camera", min: 90},
	{pkg: "thingfabric.dev/go-fabric/cluster/tls", min: 88},
	{pkg: "thingfabric.dev/go-fabric/cluster/sensing", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/jointfabric", min: 93}, // 93.4 measured with the node sync queue and the cases of the datastore and the joint commissioning; 88 before
	{
		pkg: "thingfabric.dev/go-fabric/cluster/transition",
		min: 93,
		why: "Go 1.27.2 counts statements per cover block differently: against 1.27.1 the profile has the same blocks and the same covered/uncovered set, only fewer statements per block, so the percentage fell without any test or code change (94.2 % to 93.8 %)",
	},
	{pkg: "thingfabric.dev/go-fabric/cluster/valve", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/wire", min: 100}, // wave v0.36.0: the AdministratorCommissioning server left for cluster/core
	{pkg: "thingfabric.dev/go-fabric/conformance", min: 93},
	{
		pkg: "thingfabric.dev/go-fabric/controller",
		min: 87,
		why: "the composition root: New, Close and the refusals of Pair are tested here; the commissioning Pair hands to Registry.Commission is covered in controller/client. Measures 87.2-87.3 since review II phase 5a (the port-pair retry of R2-P5-tassert-02 and its tests); 84.6 since 2026-11-12 (six concurrent local runs; CI cannot measure more, it never heard the LAN). The earlier spread of 3 (CI 79.8-81.9 against local 80.9-85.2) had one cause left at that date: TestOperationalPortParityMatterJS opened the real DNS-SD socket, and a Thread border router announcing itself on a developer's LAN reached the border-router arm of watchDiscovery, which CI never hears; the test now runs on an offline Names, and the six profiles differ in no block",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/attestation", min: 92},
	{pkg: "thingfabric.dev/go-fabric/controller/ble", min: 90},
	{
		pkg: "thingfabric.dev/go-fabric/controller/camera",
		min: 94,
		why: "phase 37 waves B and C: measured 95.0–95.2; the sweep and give-back paths run on the fabrictest clock and a tick lands on either side of a branch, so one point of margin",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/camera/cameratest", min: 98},
	{
		pkg: "thingfabric.dev/go-fabric/controller/ble/bletest", min: 92, spread: 3.3,
		why: "measures 92.6 or 95.9 (review 2026-11 W6): the virtual central's teardown closes sessions and drops connections on fire-and-forget goroutines (bletest.go drop, UnsubscribeC2, the pipe loop's stop arm), and whether they run before the test binary exits is scheduling, which no clock drives. The floor is the whole percent below the lowest measurement",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/ca", min: 91},
	{pkg: "thingfabric.dev/go-fabric/controller/ca/keyfile", min: 73},
	{pkg: "thingfabric.dev/go-fabric/controller/client", min: 93},
	{pkg: "thingfabric.dev/go-fabric/controller/client/sqlstore", min: 89},
	{pkg: "thingfabric.dev/go-fabric/controller/commissioner", min: 91},
	{pkg: "thingfabric.dev/go-fabric/controller/dcl", min: 92},
	{pkg: "thingfabric.dev/go-fabric/datatype", min: 100}, // wave v0.36.0 (A1): 100.0 when the identifier types arrived
	{pkg: "thingfabric.dev/go-fabric/dcl", min: 90},       // review II run 3 (R3-api-3780): 90.8 when the ledger client moved here from controller/dcl
	{
		pkg: "thingfabric.dev/go-fabric/controller/softwareupdate",
		min: 83,
		why: "wave v0.36.0 C2 (E16, decision C-O6): the update manager moved to controller/internal/updates; what stays is the image store and the values, 83.7 when the manager left",
	},
	{
		pkg: "thingfabric.dev/go-fabric/controller/internal/updates",
		min: 84,
		why: "wave v0.36.0 C2 (E16, decision C-O6): the update manager of controller/softwareupdate, 77.4 when it moved here; go-fabric#733 and its review (the kept updates, NodeChanged's withdrawal, the unreadable store): 80.3. Its history there: brief CM §1: measured 29.4; review 2026-11 W6-test-05: 40.3; phase 29a-2 (the scripted provider, script_parity_matterjs_test.go): 44.2; phase 32 (the image store and BDX liveness ports): 54.9; review II 5b (the blob streamer and the attested-identity line): 57.9; review II 6b dcl (writers per name, header read, the manager's life): 63.1; pin lift b25ed960 P4b-C (the update attempts driven through the provider, provider_attempts_parity_matterjs_test.go): 68.8; P4b-C2 and P4b-REG (the delegation switch, the StartUp table): 71.5; pin lift b25ed960 P5-A and P5-A2 (the queue phases, the OtaTest ports, the stored-image selection): 78.5-78.7 over three runs; issues 705-708 and their review (consent persistence, StoreFrom, CheckPolicy, ModeSet): 81.1; 2026-12-23: 85.6 on macOS, 84 in CI at e982d0e0e. The manager runs against a controller and a device: its end-to-end and OtaTest cases are the controller package's (controller:TestOTA*), which a per-package profile does not count; the package's own tests set the queue's state as matter.js's do",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/clientseam", min: 0, why: "test-only seam: a function variable controller/client installs from its init and the Load helper that asserts its type; it has no tests of its own and is exercised by the tests of controller/camera and controller/internal/updates, which a per-package profile does not count (go-fabric#169), so it measures 0"},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/updateseam", min: 0, unmeasurable: true, why: "declaration-only seam: function variables controller/softwareupdate installs from its init, controller/internal/updates reads at its initialisation (wave v0.36.0 C2)"},
	{pkg: "thingfabric.dev/go-fabric/controller/dcl/snapshot", min: 90},
	{pkg: "thingfabric.dev/go-fabric/controller/topology", min: 95},
	{pkg: "thingfabric.dev/go-fabric/controller/link", min: 93, why: "#834: 93.5 measured; the rest are the applier's transport-error branches (a failed read of the source or a target, a withdrawal or restore whose write fails)"},
	// 94.9-95.3 over six local runs, 94.8 in CI: eleven one-statement
	// blocks of browse.go, loop.go, operational.go and service.go are the
	// cache loop's close and select-order races (a caller's ctx against the
	// loop's done, a change against a restart), which no clock drives, so a
	// fake clock cannot pin them (review 2026-11 W6-test-13). The floor is
	// the whole percent below the lowest measurement.
	{pkg: "thingfabric.dev/go-fabric/client/discovery", min: 96},
	{pkg: "thingfabric.dev/go-fabric/client/jcm", min: 83},
	{pkg: "thingfabric.dev/go-fabric/groups", min: 93},
	// contract is the host-facing interface vocabulary, and much of what is uncovered
	// are the default implementations and kind-registry helpers a host
	// exercises rather than this module's own tests. The floor records
	// where it stands; whether it should be raised is a separate decision
	// about what deserves a test, not a ratchet setting.
	{pkg: "thingfabric.dev/go-fabric/contract", min: 97, why: "the host-facing vocabulary; see the note above this entry. Review II phase 5b wave A2: 97.1 once TestAccessingFabric, TestEligibilityStateString and TestMetricNames cover the request's fabric, the eligibility tokens and the metric names; B7 replaced the accessing fabric by contract.Subject (subject_test.go) and moved the other two to eligibility_test.go and metrics_test.go, 98.9 (81.2 with WithAccessingFabric/AccessingFabric added untested, 87 before)"},
	{
		pkg: "thingfabric.dev/go-fabric/client/exchange",
		min: 91,
		why: "measured 92.9-93.0 across five guard runs on 2026-11-04; review II phase 7 (decision 269, the CASE initiator's establishing session) moved it to 91.9-92.1 across six runs on 2026-11-19, a timing-dependent tenth either side of 92, so the floor sits one point under the measurement",
	},
	{
		pkg: "thingfabric.dev/go-fabric/client/interaction",
		min: 93,
		why: "measured 93.9-94.0 across three local runs and CI on 2026-11-20 (pin lift b25ed960 wave P2b, after P2b-E's subscription closes, whose new lines are covered); the tenth that moves is timing-dependent branches of the invoke batcher (invoke_batcher.go:178, invoke_batcher.go:184, invoke_batcher.go:448) and the abandon path's status send (subscribe.go:320), so the floor sits one point under the measurement, as client/exchange's",
	},
	{pkg: "thingfabric.dev/go-fabric/client/handshake", min: 89},
	{
		pkg: "thingfabric.dev/go-fabric/client/peer",
		min: 91,
		why: "brief CM §2/§3: measured 91.5 (was 93). The TCP initiator's and the network profiles' remaining paths — a TCP dial, a profile's run-time Configure, the cooling of a released slot — run through the controller's TCP and network tests (controller:TestClientNodeTcpParity, client/peer's profile tests on a harness without TCP)",
	},
	{pkg: "thingfabric.dev/go-fabric/thread", min: 97},
	{pkg: "thingfabric.dev/go-fabric/thread/brdiscovery", min: 98},
	{pkg: "thingfabric.dev/go-fabric/thread/otbr", min: 98},
	{pkg: "thingfabric.dev/go-fabric/thread/otbr/otbrtest", min: 97},
	{pkg: "thingfabric.dev/go-fabric/diag", min: 100},
	{pkg: "thingfabric.dev/go-fabric/diagevent", min: 100},
	{pkg: "thingfabric.dev/go-fabric/diagreport", min: 89},
	{pkg: "thingfabric.dev/go-fabric/eligibility", min: 90},
	{pkg: "thingfabric.dev/go-fabric/examples", min: 0, unmeasurable: true, why: "test only, no statements to cover: the small examples' import guard (review 2026-11 W5-ex-02)"},
	{pkg: "thingfabric.dev/go-fabric/device", min: 96, why: "phase 34: measured 96.9 — the generated root accessors of the clusters the second compositions add (ThreadNetworkDiagnostics, TlsCertificateManagement, TlsClientManagement) are reached by the reference daemon, not by this package's tests"},
	{pkg: "thingfabric.dev/go-fabric/endpoint", min: 93},
	// Brief BG: measured 86.9; the uncovered part is the error paths of a
	// host that fails to build or listen, which fail the test through tb.
	{pkg: "thingfabric.dev/go-fabric/fabrictest", min: 88},
	{
		pkg: "thingfabric.dev/go-fabric/endpoint/endpointtest",
		min: 77,
		why: "Review wave C, PR C-B (#71): measured 78.0 once RunStore, the endpoint.Store contract suite, joined the package — its cases run on every store, and the t.Fatalf branch of each check is reached only by a store that breaks the contract. Review II phase 6a wave 3: measured 90.8. Phase 6a post pass: measured 84.8 once TestEveryFabricListsEveryIndex drives EveryFabric (decision 158). Phase 5b wave A2: measured 81.9 once AssertClusterServerContract's own tests drive it; wave W8 (#457): 77.5 (54.1 before, review 2026-11 W6-test-13). Test scaffolding: most of it is exercised through the packages that import it, and go credits that coverage to them; the floor holds what its own tests (the device type conformance helper, the cluster server contract, RunStore over memstore) reach",
	},
	{pkg: "thingfabric.dev/go-fabric/endpoint/memstore", min: 99},
	{pkg: "thingfabric.dev/go-fabric/endpoint/sqlitestore", min: 80},
	{
		pkg: "thingfabric.dev/go-fabric/examples/host-view",
		min: 33,
		why: "wave v0.36.0 B5: measured 33.9 — run's new degraded-start branch (node.ErrStartIncomplete: log and serve on) is not provoked by the unit test, whose node starts complete. review II 6b wave 3: measured 35.2. brief CM §6: measured 34.8 once MarkComplete went (brief BU: 36.2); review 2026-11 W5: 32.7, run's new SetupPayload error path stops the node, and run binds the network, which a unit test does not; brief M9-module: 31.4, run's log loop indexes the devices now that BridgedDevice is too large to copy per iteration — one more statement in run. The tests drive the declared devices over the wire and on a node",
	},
	{
		pkg: "thingfabric.dev/go-fabric/examples/reference-bridge",
		min: 81,
		why: "review II 6b wave 3: measured 81.8 with the block-26 tests. review 2026-11 W6-test-13: measured 75.1. The reference daemon is the DUT of every chip-tool case, which runs the built binary; its own tests (fleet_test.go and the control tests) drive the fleet through mounted endpoints, and this floor holds what they reach. Phase 34 measured 67.7 with the camera simulation (camera.go) and the joint-fabric administrator (jointfabric.go) reached only by the app-camera and app-jointfabric families; camera_sim_test.go and jointfabric_test.go drive both after chip's camera-app and jf-admin-app at 6170af84: measured 78.4",
	},
	{
		pkg: "thingfabric.dev/go-fabric/examples/reference-controller",
		min: 0,
		why: "brief BB item 2: only main, which hands os.Args to cli.Run; the command line and its tests are examples/reference-controller/cli",
	},
	// Brief AT §4: the floor the brief set; measured 74.0 with
	// TestReferenceController and TestReferenceControllerOTA alone (then
	// package main, moved to cli by brief BB item 2).
	{pkg: "thingfabric.dev/go-fabric/examples/reference-controller/cli", min: 83},
	// Brief AW: measured 59.3-60.2; the uncovered part is main and the
	// paired-node path, which needs a device on the network.
	{pkg: "thingfabric.dev/go-fabric/examples/quickstart-controller", min: 38, why: "brief BV-a: the stack moved into controller.New (covered in controller); what remains is main and use, which need a paired node; phase 32: the Updated callback's return nil is one more statement of use (38.9)"},
	{
		pkg: "thingfabric.dev/go-fabric/examples/quickstart-device",
		min: 35,
		why: "review II 6b wave 3: measured 35.5. brief AW: measured 24.4. The test drives newNode, the program's substance; main and run bind :5540 and the mDNS groups, which a unit test does not",
	},
	{pkg: "thingfabric.dev/go-fabric/icd", min: 93},
	{pkg: "thingfabric.dev/go-fabric/icd/checkin", min: 94},
	{pkg: "thingfabric.dev/go-fabric/im", min: 93},
	// Measured 91.7-92.7 across six runs at varying GOMAXPROCS: this
	// package has concurrent paths whose coverage depends on scheduling, so
	// a floor at the median makes the gate flaky rather than strict. Floors
	// go BELOW the observed minimum, not at the typical measurement -- a
	// gate that fails on a good day teaches people to re-run it.
	{pkg: "thingfabric.dev/go-fabric/im/subscription", min: 95},
	{pkg: "thingfabric.dev/go-fabric/internal/attestids", min: 99},
	{pkg: "thingfabric.dev/go-fabric/internal/deepcopy", min: 99},
	{pkg: "thingfabric.dev/go-fabric/internal/der", min: 99},
	{pkg: "thingfabric.dev/go-fabric/internal/diagrecord", min: 89, why: "pairing report B: the capture handler and the report keeper the controller and the node share; measured 87.2 (Environment's interface walk depends on the host); wave E (the ota book, its BDX transfer hooks): 88.3; CloneMDNS and its race test: 92.2"},
	{pkg: "thingfabric.dev/go-fabric/internal/pairsignal", min: 100},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/bridgeseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: function variables another package installs from its init, so the package holds no statement a test could execute",
	},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/chiptool",
		min:          0,
		unmeasurable: true,
		why:          "the CHIP certification harness: its untagged files are the package doc, the family table and the certifiability-document check — the doc declares nothing, the rest are test files — so the package holds no statement; the harness itself runs behind the chiptool build tag",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/clockvar", min: 100},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/coreseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam (M9 module wave): a function variable cluster/core installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/dclseam", min: 0, unmeasurable: true, why: "function variables only: dcl installs them from its init, controller/dcl calls them (review II, R3-api-3780, decision 577)"},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/exchangeseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam (phase 32): a function variable client/exchange installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/fabrictestseam", min: 0, unmeasurable: true, why: "function variables only: fabrictest installs them, the module's tests call them (review 2026-11 W5-ex-12)"},
	{pkg: "thingfabric.dev/go-fabric/internal/facadeseam", min: 0, unmeasurable: true, why: "function variables only: cluster/core and bridge install them, package node calls them (Review II phase 5b, R2-P5-apinode-07)"},
	{pkg: "thingfabric.dev/go-fabric/internal/forward", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/inflight", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/restticker", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/writetx", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/memnet", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/netwatch", min: 92},
	{pkg: "thingfabric.dev/go-fabric/internal/portbind", min: 100, why: "#732: measured on a non-Windows host, where taken_unix.go is the one file; the Windows file is measured by ci.yml test (windows), not by this floor"},
	{pkg: "thingfabric.dev/go-fabric/internal/reportchunk", min: 91, why: "#635: measured 91.2 with the resolver scratch and the Encoded short-cuts tested"},
	{pkg: "thingfabric.dev/go-fabric/internal/serialqueue", min: 97},
	{pkg: "thingfabric.dev/go-fabric/internal/observe", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/ordered", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/outbox", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/changetx", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/moved", min: 100},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/deviceseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: an interface and a function variable device installs from its init, so the package holds no statement a test could execute",
	},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/nodeseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: a function variable node installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/hostcall", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/onoffseam", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/metriclabel", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/tracing", min: 98},
	{pkg: "thingfabric.dev/go-fabric/internal/tracing/tracetest", min: 92},
	{pkg: "thingfabric.dev/go-fabric/internal/thobserve", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/idvalue", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/serverlife", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/sessionturn", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/specbase", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/dclguard", min: 0, unmeasurable: true, why: "a constant, a sentinel error and a config type: no statement a test could execute (dcl and controller/dcl import them)"},
	{pkg: "thingfabric.dev/go-fabric/internal/dclcert", min: 94},
	{pkg: "thingfabric.dev/go-fabric/internal/dclfetch", min: 73, why: "Fetch and FetchVendors against a fake ledger, read back through snapshot.LoadAt (measured 73.7); the ledger-error and file-write failure paths are not driven (review B-4b, finding #175)"},
	{pkg: "thingfabric.dev/go-fabric/internal/failsafetest", min: 96},
	{pkg: "thingfabric.dev/go-fabric/internal/changetest", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/storeimage", min: 88, why: "measured 88.5: the rest reports a temporary directory that cannot be used"},
	{pkg: "thingfabric.dev/go-fabric/internal/paritytest", min: 97},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/sealseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: an interface and function variables store and controller/client/sqlstore install from their init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/sessionseam", min: 0, unmeasurable: true, why: "function variables only: secure/operational installs them, node and the module's test fixtures call them (review II, decisions 159, 160)"},
	{pkg: "thingfabric.dev/go-fabric/internal/storeseam", min: 0, unmeasurable: true, why: "one function variable: store installs it from its init, fabrictest calls it"},
	{pkg: "thingfabric.dev/go-fabric/internal/interactionseam", min: 100, why: "the node's part in a subscription along with the context (WithNode, NodeOf), held by TestNodeOf; the rest are function variables without statements"},
	{pkg: "thingfabric.dev/go-fabric/internal/subscriptionseam", min: 0, unmeasurable: true, why: "declaration-only seam: im/subscription installs the resolver from its init, the module's tests call it (review #69)"},
	{pkg: "thingfabric.dev/go-fabric/internal/controllerseam", min: 0, unmeasurable: true, why: "declaration-only test seam: the OTA script types and the hook package controller installs from its init (wave v0.36.0 C2)"},
	{pkg: "thingfabric.dev/go-fabric/internal/wrapseam", min: 100, why: "the typed-server binding seam (review finding #102): Of and Wrap, every branch held by its own test"},
	{pkg: "thingfabric.dev/go-fabric/internal/vocabseam", min: 0, unmeasurable: true, why: "declaration-only seam: function variables cluster/spec installs from its init, cluster/specserver reads at its initialisation (ADR 0033 decision 6)"},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/surfaceseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: a function variable surface installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/valuejson", min: 93},
	{pkg: "thingfabric.dev/go-fabric/internal/commissionbound", min: 85},
	{pkg: "thingfabric.dev/go-fabric/internal/valueenc", min: 96, why: "#625: the two decoder-error returns of the one-element check are not reached by the tests; raised with P10S-test-7202"},
	{pkg: "thingfabric.dev/go-fabric/internal/caseauth", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/aclrule", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/aclsubject", min: 100},
	{pkg: "thingfabric.dev/go-fabric/logring", min: 99},
	{pkg: "thingfabric.dev/go-fabric/mdns", min: 95},
	{
		pkg: "thingfabric.dev/go-fabric/node",
		min: 88,
		why: "the end-to-end tests commission the node over UDP with bridgetest.Commissioner (PASE, AddNOC, CASE, re-establishment after a restart, RemoveFabric); the enhanced commissioning window, UpdateNOC's fabric hook, CASE resumption and the OTA applier have no test in the package. Measures 86.0–86.1 (2026-11-02, the fabric-scoped broadcast events); 85 leaves the timing-dependent paths a point",
	},
	{pkg: "thingfabric.dev/go-fabric/node/metrics/expvar", min: 100},
	{pkg: "thingfabric.dev/go-fabric/node/tracing/logtrace", min: 100},
	{pkg: "thingfabric.dev/go-fabric/parity", min: 100},
	{pkg: "thingfabric.dev/go-fabric/schema", min: 100},
	{pkg: "thingfabric.dev/go-fabric/script/aheadcheck", min: 93, why: "the parser, the check and run against a fixture git repository built in the test; main (flags, the exit) is exercised by make ahead-check"},
	{pkg: "thingfabric.dev/go-fabric/script/archcheck", min: 0, unmeasurable: true, why: "doc and test only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/script/apidiff", min: 58, why: "ADR 0033 move (#683): 58.9 with the package-move split tested; review II C3: 51.8 with the method-break announcement forms tested (R2-C2-sup-2801); review II 6b wave 3: measured 45.8 with the base, heading and nested-module checks tested; the report parsing and the CHANGELOG match are tested; run, which drives the version control and the apidiff tool, is exercised by make apidiff-check; org move step 4 (v0.25.0): 48.7 with the module-move split and modulePath tested"},
	// BX4's forward generator; main() only writes the files its test compares.
	{
		pkg: "thingfabric.dev/go-fabric/script/citecheck",
		min: 88,
		why: "the collector, resolver, checker, summary and the derived corrections run against testdata and an in-memory tree, and since brief M9-module the git plumbing and run against two temporary repositories (TestCitecheckSecondTree); since review II 6b wave 4 (R2-P6-test-3201) the off-pin counts run end to end against a two-commit repository (TestCitecheckOffPinCounts), measured 88.5; main needs the clones, which make cite-check and its CI job provide",
	},
	// This tool. Its parser and comparison are covered; main() — flag
	// parsing, file opening, printing, the exit codes — is not, because
	// covering it would mean a test that runs the gate over the module the
	// gate is part of.
	{pkg: "thingfabric.dev/go-fabric/script/coverfloor", min: 58},
	{pkg: "thingfabric.dev/go-fabric/script/docscheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/errprefix", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/fabricscopecheck", min: 0, unmeasurable: true, why: "doc and test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/fixtures", min: 84, why: "the merge row by row, and run against a repository and artefacts built in the test; main (flags, the exit) and the errors of the file system are exercised by make chiptool-fixtures-apply"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck", min: 85, why: "the measurement, the record, the lists and the rewriting run against a fixture module and clones built in the test; main (flags, the exit) and the errors of git are exercised by make header-check"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck/fileheader", min: 82, why: "the rules are tested case by case; the check of the whole tree runs in the root package's TestLicenseHeaderOnEveryGoFile, which this package's coverage does not see"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck/structure", min: 81, why: "the readers and both measures are tested on small sources; Render, which writes the plants, runs from the tests of the command"},
	{pkg: "thingfabric.dev/go-fabric/script/slogkeys", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/refusalcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/schemaconst", min: 94, why: "wave C, C-G1: the constant and identifier readers against fixture files; 94.2 measured"},
	{pkg: "thingfabric.dev/go-fabric/script/quiescecheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/assertcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/closecheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/slogcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/loggercheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/statuscheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/testquality", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/requiredchecks", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/sqlitedsn", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/levelgen", min: 59, why: "the dump parser, the writer, the table half of run and measureInternal's deadline are tested (measured 59.7); measureInternal builds and runs the reference daemon, which make generate-levels exercises and TestSpecLevelsDocIsCurrent regenerates in memory"},
	{pkg: "thingfabric.dev/go-fabric/script/levelgen/leveltable", min: 97},
	{pkg: "thingfabric.dev/go-fabric/script/mutate", min: 90, why: "run against a fixture module with a killed and a surviving mutant, the budget, the refusals and the memory watchdog (measured 90.0); main and the write-failure paths are exercised by the mutate workflow"},
	{pkg: "thingfabric.dev/go-fabric/script/profilegen", min: 95},
	{pkg: "thingfabric.dev/go-fabric/script/surfacecheck", min: 54, why: "the summary and the committed snapshot are tested (measured 50.9); run, which builds and runs the reference daemon, is exercised by make surface-check"},
	{
		pkg: "thingfabric.dev/go-fabric/script/dclsnapshot",
		min: 0,
		why: "main only, asking the production ledger; dclfetch.Fetch and dclfetch.FetchVendors, which it calls, are covered against a fake ledger in internal/dclfetch",
	},
	{
		pkg: "thingfabric.dev/go-fabric/script/testparity",
		min: 76,
		why: "review II 6b wave 3: measured 76.4 with the snapshot check. the register guard and the snapshot parsers are covered; writeSnapshot and main, which shell out to git against a matter.js clone, are not, because the guard must run without one",
	},
	{
		pkg: "thingfabric.dev/go-fabric/script/reachability",
		min: 77,
		why: "review II C3: 74.5 with the redundant-annotation and package-name checks unskipped; 6b wave 3: measured 70.4 — the analyzer's tests now run the analysis (initializers seeded, methods in the population, R2-P6-test-2804..2807), no longer only the committed inventory; certification wave U4: measured 77.3, floor 77",
	},
	{pkg: "thingfabric.dev/go-fabric/secure", min: 0, unmeasurable: true, why: "package doc only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/secure/aesccm", min: 96},
	{
		pkg: "thingfabric.dev/go-fabric/secure/attestation",
		min: 83,
		why: "Go 1.27.2 counts statements per cover block differently: against 1.27.1 the profile has the same blocks and the same covered/uncovered set, only fewer statements per block, so the percentage fell without any test or code change (85.7 % to 80.2 %); phase 32: 84.8 with the product-id tests; review II 5b (R2-P5-port-12): 83.2, the fully covered id parser moved to internal/attestids (100 %), no test or uncovered statement changed",
	},
	{
		pkg:    "thingfabric.dev/go-fabric/secure/channel",
		min:    89,
		spread: 1,
		why:    "spread 1 (issue 486): TestConcurrentEncryptAndClose races Encrypt against Close, and whether an Encrypt passes the closed check and then finds its cipher already cleared (Session.Encrypt's ErrSessionInactive after encCipher.Load) depends on scheduling — one statement, so the package measures 87.8 (166) or 88.4 (167); 88.4 read as a trailing floor under a loaded make ci. Issue 682: 89.9 once the deprecated surface left the package; the floor is the whole percent below",
	},
	// These three floors are deliberately set from the module WITHOUT its
	// fuzz targets: secure/setup measured 84.0 without and 91.4 with,
	// secure/mattercert 90.5 and 91.1, tlv 91.9 and 95.1. `go test` replays
	// each fuzz target's seed corpus, so adding one raises its package's
	// coverage without a single new test function — and removing or
	// retargeting one lowers it again, on a tree nobody meant to make worse.
	// Anchoring below the fuzz contribution keeps the floor measuring the
	// package's own tests. Re-measure and raise them once the fuzz corpus
	// has settled; `make cover-check` says by how much.
	{pkg: "thingfabric.dev/go-fabric/secure/mattercert", min: 94, why: "phase 32: 95.2 with the DER codec's refusal cases (der_edges_test.go)"},
	{pkg: "thingfabric.dev/go-fabric/secure/operational", min: 97},
	{pkg: "thingfabric.dev/go-fabric/secure/setup", min: 97},
	{
		pkg: "thingfabric.dev/go-fabric/secure/sigma",
		min: 92,
		why: "raised to 89 in review II phase 5b (wave H round 2): the session members' strict decoding moved the package's coverage up; 86 before, set when Go 1.27.2 counted statements per cover block differently (89.1 % to 86.7 % without a code change); 2026-12-23: 92, measured 93.1",
	},
	{pkg: "thingfabric.dev/go-fabric/secure/spake2", min: 92},
	{pkg: "thingfabric.dev/go-fabric/secure/sessionparams", min: 100},
	// Brief CA: 85.2 with the contract table (store/storetest) on SQLite.
	{pkg: "thingfabric.dev/go-fabric/store", min: 85},
	// Brief CA: measured 99.5; the rest is a next-fabric-index counter a host overwrote
	// out of range and nextFreeFrom's fall-through on a full table, which
	// AddFabric refuses first.
	{pkg: "thingfabric.dev/go-fabric/store/memstore", min: 99},
	{
		pkg: "thingfabric.dev/go-fabric/store/storetest",
		min: 0,
		why: "the contract table, exercised by store's and store/memstore's tests, and go credits that coverage to them (80.8 % of it run against memstore)",
	},
	// Brief S1: measured 98.4 and 91.7.
	{pkg: "thingfabric.dev/go-fabric/surface", min: 98},
	{pkg: "thingfabric.dev/go-fabric/surface/surfacetest", min: 100},
	{pkg: "thingfabric.dev/go-fabric/tlv", min: 94, why: "review II 6b wave 3: measured 94.1"},
	{pkg: "thingfabric.dev/go-fabric/transport", min: 0, unmeasurable: true, why: "the Conn interface only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/transport/btp", min: 96},
	{pkg: "thingfabric.dev/go-fabric/transport/message", min: 100},
	{pkg: "thingfabric.dev/go-fabric/transport/mrp", min: 99},
	{pkg: "thingfabric.dev/go-fabric/transport/route", min: 97},
	// transport/tcp measures 94.7 % or 95.7 % from run to run (five and one
	// of six runs after review II's phase 3; an accept path that depends on
	// timing): 93 holds both under the floor's three-point rule.
	{pkg: "thingfabric.dev/go-fabric/transport/tcp", min: 93},
	{pkg: "thingfabric.dev/go-fabric/transport/udp", min: 93},
	// ADR 0013: the cluster-definition runtime, its test support, the
	// generator, the first server built on it, and the committed generated
	// definitions. Generated code is measured like any other (schema/ is
	// too); each generated package's generated test round-trips every codec
	// and holds the definition against the snapshot, which covers it fully.
	{pkg: "thingfabric.dev/go-fabric/cluster/filter", min: 100},
	// The two unreachable error returns of boolcfg.New (a definition
	// specserver.New refuses, an initial value SetAttributes refuses).
	{pkg: "thingfabric.dev/go-fabric/cluster/boolcfg", min: 98},
	// The unreachable construction errors of the two netinfra servers (a
	// definition specserver.New refuses, a store-held value Set refuses).
	{pkg: "thingfabric.dev/go-fabric/cluster/netinfra", min: 97},
	// The unreachable construction errors of the two threadbr servers (a
	// definition specserver.New refuses) and a value the definition
	// refuses at a refresh.
	{pkg: "thingfabric.dev/go-fabric/cluster/threadbr", min: 97},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec", min: 97},
	// ADR 0033: the server runtime moved out of cluster/spec with its tests;
	// measured 96.9 at the move.
	{pkg: "thingfabric.dev/go-fabric/cluster/specserver", min: 96},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/closurecontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/colorcontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/groupcast", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/watertanklevelmonitoring", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/chime", min: 100},
	// Brief CL §1: every snapshot cluster has a definition.
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/accesscontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/zonemanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/dishwashermode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/doorlock", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/fancontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/laundrywashermode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/onoff", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/levelcontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/modeselect", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/operationalstate", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/rvccleanmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/windowcovering", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/thermostat", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/relativehumiditymeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/illuminancemeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/flowmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/fixedlabel", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/userlabel", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/unitlocalization", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/soilmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/actions", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/booleanstate", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/occupancysensing", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/airquality", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pm10concentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/carbonmonoxideconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/nitrogendioxideconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ozoneconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/formaldehydeconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/pm1concentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/totalvolatileorganiccompoundsconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/radonconcentrationmeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/powersource", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/powertopology", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/switchcluster", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/groups", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/identify", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/descriptor", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/basicinformation", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/timesynchronization", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/binding", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/icdmanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/energyevsemode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/waterheatermode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ovenmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/energyevse", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/energypreference", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/meteridentification", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/servicearea", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/closuredimension", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/commodityprice", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/commoditytariff", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/commoditymetering", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/accountlogin", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/applicationbasic", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/audiooutput", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/channel", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/contentappobserver", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/contentcontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/contentlauncher", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/keypadinput", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/lowpower", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/mediainput", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/mediaplayback", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/messages", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/targetnavigator", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/wakeonlan", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/servicearea", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/specjson", min: 92},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec/spectest", min: 95},
	{pkg: "thingfabric.dev/go-fabric/script/clustergen", min: 95},
	{pkg: "thingfabric.dev/go-fabric/script/devicegen", min: 95},
	// The CHIP data model cross-check (internal/chipdm): measured 97.4 without
	// a connectedhomeip checkout (as cover-check runs in CI: the cross-check
	// skips, the synthetic-fixture unit tests carry it), 98.6 with one.
	{pkg: "thingfabric.dev/go-fabric/internal/chipdm", min: 96},
}
