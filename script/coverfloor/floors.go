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
	// that is not marked reports nothing. Only a zero floor may carry it.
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
// fails the check.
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
	{pkg: "thingfabric.dev/go-fabric/bdx", min: 89, why: "the timing-dependent error paths of the transfer flows make the measurement differ between macOS and the Linux runner (90.2, 89.9)"},
	{pkg: "thingfabric.dev/go-fabric/binding", min: 96},
	{pkg: "thingfabric.dev/go-fabric/bdx/otaimage", min: 86},
	{pkg: "thingfabric.dev/go-fabric/bridge", min: 92},
	{pkg: "thingfabric.dev/go-fabric/bridge/bridgetest", min: 92, why: "what is not covered is the Commissioner's error paths"},
	{pkg: "thingfabric.dev/go-fabric/clock", min: 100},
	{pkg: "thingfabric.dev/go-fabric/clock/clocktest", min: 99, why: "what is left is Resolve's first select"},
	{pkg: "thingfabric.dev/go-fabric/cluster", min: 99},
	{pkg: "thingfabric.dev/go-fabric/cluster/alarm", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/alarmbase", min: 97},
	{pkg: "thingfabric.dev/go-fabric/cluster/appliance", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/closure", min: 95}, // the model gate refuses an undefined enum before the servers' own checks
	{pkg: "thingfabric.dev/go-fabric/cluster/core", min: 93},    // measured 93.2%
	{pkg: "thingfabric.dev/go-fabric/cluster/cover", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/energy", min: 93},
	{pkg: "thingfabric.dev/go-fabric/cluster/fan", min: 98},
	// NativeSource's owed switch-off is paid by whichever of the device's
	// notification and the ramp's deadline timer gets there first
	// (native.go settle/pay); TestNativeSourceOwedOffAfterHostSwitchedOff
	// covers pay's early return whatever the order, so the
	// measurement is the same every run.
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
	{pkg: "thingfabric.dev/go-fabric/cluster/jointfabric", min: 93},
	{
		pkg: "thingfabric.dev/go-fabric/cluster/transition",
		min: 93,
	},
	{pkg: "thingfabric.dev/go-fabric/cluster/valve", min: 98},
	{pkg: "thingfabric.dev/go-fabric/cluster/wire", min: 100},
	{pkg: "thingfabric.dev/go-fabric/conformance", min: 93},
	{
		pkg: "thingfabric.dev/go-fabric/controller",
		min: 87,
		why: "the composition root: New, Close and the refusals of Pair are tested here; the commissioning Pair hands to Registry.Commission is covered in controller/client",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/attestation", min: 92},
	{pkg: "thingfabric.dev/go-fabric/controller/ble", min: 90},
	{
		pkg: "thingfabric.dev/go-fabric/controller/camera",
		min: 94,
		why: "the sweep and give-back paths run on the fabrictest clock and a tick lands on either side of a branch, so one point of margin",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/camera/cameratest", min: 98},
	{
		pkg: "thingfabric.dev/go-fabric/controller/ble/bletest", min: 92, spread: 3.3,
		why: "measures 92.6 or 95.9: the virtual central's teardown closes sessions and drops connections on fire-and-forget goroutines (bletest.go drop, UnsubscribeC2, the pipe loop's stop arm), and whether they run before the test binary exits is scheduling, which no clock drives. The floor is the whole percent below the lowest measurement",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/ca", min: 91},
	{pkg: "thingfabric.dev/go-fabric/controller/ca/keyfile", min: 73},
	{pkg: "thingfabric.dev/go-fabric/controller/client", min: 93},
	{pkg: "thingfabric.dev/go-fabric/controller/client/sqlstore", min: 89},
	{pkg: "thingfabric.dev/go-fabric/controller/commissioner", min: 91},
	{pkg: "thingfabric.dev/go-fabric/controller/dcl", min: 94},
	{pkg: "thingfabric.dev/go-fabric/datatype", min: 100},
	{pkg: "thingfabric.dev/go-fabric/dcl", min: 90}, // 90.8 when the ledger client moved here from controller/dcl
	{
		pkg: "thingfabric.dev/go-fabric/controller/softwareupdate",
		min: 83,
		why: "the image store and the values; the update manager is controller/internal/updates",
	},
	{
		pkg: "thingfabric.dev/go-fabric/controller/internal/updates",
		min: 84,
		why: "the manager runs against a controller and a device: its end-to-end and OtaTest cases are the controller package's (controller:TestOTA*), which a per-package profile does not count; the package's own tests set the queue's state as matter.js's do",
	},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/clientseam", min: 0, why: "test-only seam: a function variable controller/client installs from its init and the Load helper that asserts its type; it has no tests of its own and is exercised by the tests of controller/camera and controller/internal/updates, which a per-package profile does not count (go-fabric#169), so it measures 0"},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/updateseam", min: 0, unmeasurable: true, why: "declaration-only seam: function variables controller/softwareupdate installs from its init, controller/internal/updates reads at its initialisation"},
	{pkg: "thingfabric.dev/go-fabric/controller/dcl/snapshot", min: 90},
	{pkg: "thingfabric.dev/go-fabric/controller/topology", min: 95},
	{pkg: "thingfabric.dev/go-fabric/controller/refresh", min: 97},
	{pkg: "thingfabric.dev/go-fabric/controller/timesync", min: 100},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/nodecycle", min: 93},
	{pkg: "thingfabric.dev/go-fabric/controller/internal/timekeeper", min: 100},
	{pkg: "thingfabric.dev/go-fabric/controller/link", min: 96, why: "what is not covered is the applier's transport-error branches (a failed read of the source or a target, a withdrawal or restore whose write fails)"},
	// 94.9-95.3 over six local runs, 94.8 in CI: eleven one-statement
	// blocks of browse.go, loop.go, operational.go and service.go are the
	// cache loop's close and select-order races (a caller's ctx against the
	// loop's done, a change against a restart), which no clock drives, so a
	// fake clock cannot pin them. The floor is the whole percent below the
	// lowest measurement.
	{pkg: "thingfabric.dev/go-fabric/client/discovery", min: 96},
	{pkg: "thingfabric.dev/go-fabric/client/jcm", min: 83},
	{pkg: "thingfabric.dev/go-fabric/groups", min: 93},
	// contract is the host-facing interface vocabulary, and much of what is uncovered
	// are the default implementations and kind-registry helpers a host
	// exercises rather than this module's own tests. The floor records
	// where it stands; whether it should be raised is a separate decision
	// about what deserves a test, not a ratchet setting.
	{pkg: "thingfabric.dev/go-fabric/contract", min: 97, why: "the host-facing vocabulary; see the note above this entry"},
	{
		pkg: "thingfabric.dev/go-fabric/client/exchange",
		min: 93,
		why: "measures 94.0-94.1 from run to run, a timing-dependent tenth above 94, so the floor sits one point under the measurement",
	},
	{
		pkg: "thingfabric.dev/go-fabric/client/interaction",
		min: 93,
		why: "measures 93.9-94.0 from run to run: timing-dependent branches of the invoke batcher and the abandon path's status send, so the floor sits one point under the measurement",
	},
	{pkg: "thingfabric.dev/go-fabric/client/handshake", min: 89},
	{
		pkg: "thingfabric.dev/go-fabric/client/peer",
		min: 91,
		why: "the TCP initiator's and the network profiles' remaining paths — a TCP dial, a profile's run-time Configure, the cooling of a released slot — run through the controller's TCP and network tests (controller:TestClientNodeTcpParity, client/peer's profile tests on a harness without TCP)",
	},
	{pkg: "thingfabric.dev/go-fabric/thread", min: 97},
	{pkg: "thingfabric.dev/go-fabric/thread/brdiscovery", min: 98},
	{pkg: "thingfabric.dev/go-fabric/thread/netdiag", min: 97},
	{pkg: "thingfabric.dev/go-fabric/thread/otbr", min: 98},
	{pkg: "thingfabric.dev/go-fabric/thread/otbr/otbrtest", min: 97},
	{pkg: "thingfabric.dev/go-fabric/diag", min: 100},
	{pkg: "thingfabric.dev/go-fabric/diagevent", min: 100},
	{pkg: "thingfabric.dev/go-fabric/diagreport", min: 89},
	{pkg: "thingfabric.dev/go-fabric/eligibility", min: 98},
	{pkg: "thingfabric.dev/go-fabric/examples", min: 0, unmeasurable: true, why: "test only, no statements to cover: the small examples' import guard"},
	{pkg: "thingfabric.dev/go-fabric/device", min: 96, why: "the generated root accessors of the clusters the second compositions add (ThreadNetworkDiagnostics, TlsCertificateManagement, TlsClientManagement) are reached by the reference daemon, not by this package's tests"},
	{pkg: "thingfabric.dev/go-fabric/endpoint", min: 93},
	// Measured 86.9; the uncovered part is the error paths of a host that
	// fails to build or listen, which fail the test through tb.
	{pkg: "thingfabric.dev/go-fabric/fabrictest", min: 88},
	{
		pkg: "thingfabric.dev/go-fabric/endpoint/endpointtest",
		min: 77,
		why: "test scaffolding: most of it is exercised through the packages that import it, and go credits that coverage to them; the floor holds what its own tests (the device type conformance helper, the cluster server contract, RunStore over memstore) reach. The t.Fatalf branch of each check is reached only by a store or a server that breaks the contract",
	},
	{pkg: "thingfabric.dev/go-fabric/endpoint/memstore", min: 99},
	{pkg: "thingfabric.dev/go-fabric/endpoint/sqlitestore", min: 80},
	{
		pkg: "thingfabric.dev/go-fabric/examples/host-view",
		min: 33,
		why: "run binds the network, which a unit test does not, and its degraded start (node.ErrStartIncomplete) and SetupPayload error path are not provoked; the tests drive the declared devices over the wire and on a node",
	},
	{
		pkg: "thingfabric.dev/go-fabric/examples/reference-bridge",
		min: 81,
		why: "the reference daemon is the DUT of every chip-tool case, which runs the built binary; its own tests drive the fleet, the camera simulation and the joint-fabric administrator through mounted endpoints, and this floor holds what they reach",
	},
	{
		pkg: "thingfabric.dev/go-fabric/examples/reference-controller",
		min: 0,
		why: "only main, which hands os.Args to cli.Run; the command line and its tests are examples/reference-controller/cli",
	},
	{pkg: "thingfabric.dev/go-fabric/examples/reference-controller/cli", min: 83},
	// Measured 59.3-60.2; the uncovered part is main and the paired-node
	// path, which needs a device on the network.
	{pkg: "thingfabric.dev/go-fabric/examples/quickstart-controller", min: 38, why: "what is not covered is main and use, which need a paired node"},
	{
		pkg: "thingfabric.dev/go-fabric/examples/quickstart-device",
		min: 35,
		why: "the test drives newNode, the program's substance; main and run bind :5540 and the mDNS groups, which a unit test does not",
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
	{pkg: "thingfabric.dev/go-fabric/internal/attestcert", min: 83, why: "the malformed encodings of the DER reader are held by the profile vectors in controller/attestation"},
	{pkg: "thingfabric.dev/go-fabric/internal/deepcopy", min: 99},
	{pkg: "thingfabric.dev/go-fabric/internal/der", min: 99},
	{pkg: "thingfabric.dev/go-fabric/internal/diagrecord", min: 89, why: "the capture handler and the report keeper the controller and the node share; what Environment's interface walk covers depends on the host"},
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
		why:          "declaration-only seam: a function variable cluster/core installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/dclseam", min: 0, unmeasurable: true, why: "function variables only: dcl installs them from its init, controller/dcl calls them"},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/exchangeseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: a function variable client/exchange installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/fabrictestseam", min: 0, unmeasurable: true, why: "function variables only: fabrictest installs them, the module's tests call them"},
	{pkg: "thingfabric.dev/go-fabric/internal/facadeseam", min: 0, unmeasurable: true, why: "function variables only: cluster/core and bridge install them, package node calls them"},
	{pkg: "thingfabric.dev/go-fabric/internal/forward", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/inflight", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/restticker", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/writetx", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/memnet", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/netiface", min: 95},
	{pkg: "thingfabric.dev/go-fabric/internal/netwatch", min: 92},
	{pkg: "thingfabric.dev/go-fabric/internal/portbind", min: 100, why: "measured on a non-Windows host, where taken_unix.go is the one file; the Windows file is measured by ci.yml test (windows), not by this floor"},
	{pkg: "thingfabric.dev/go-fabric/internal/reportchunk", min: 91},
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
	{pkg: "thingfabric.dev/go-fabric/internal/logattrs", min: 100},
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
	{pkg: "thingfabric.dev/go-fabric/internal/revocation", min: 96},
	{pkg: "thingfabric.dev/go-fabric/internal/dclfetch", min: 73, why: "Fetch and FetchVendors against a fake ledger, read back through snapshot.LoadAt; the ledger-error and file-write failure paths are not driven"},
	{pkg: "thingfabric.dev/go-fabric/internal/failsafetest", min: 96},
	{pkg: "thingfabric.dev/go-fabric/internal/changetest", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/storeimage", min: 88, why: "what is not covered reports a temporary directory that cannot be used"},
	{pkg: "thingfabric.dev/go-fabric/internal/paritytest", min: 97},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/sealseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: an interface and function variables store and controller/client/sqlstore install from their init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/sessionseam", min: 0, unmeasurable: true, why: "function variables only: secure/operational installs them, node and the module's test fixtures call them"},
	{pkg: "thingfabric.dev/go-fabric/internal/storeseam", min: 0, unmeasurable: true, why: "one function variable: store installs it from its init, fabrictest calls it"},
	{pkg: "thingfabric.dev/go-fabric/internal/interactionseam", min: 100, why: "the node's part in a subscription along with the context (WithNode, NodeOf), held by TestNodeOf; the rest are function variables without statements"},
	{pkg: "thingfabric.dev/go-fabric/internal/subscriptionseam", min: 0, unmeasurable: true, why: "declaration-only seam: im/subscription installs the resolver from its init, the module's tests call it"},
	{pkg: "thingfabric.dev/go-fabric/internal/controllerseam", min: 0, unmeasurable: true, why: "declaration-only test seam: the OTA script types and the hook package controller installs from its init"},
	{pkg: "thingfabric.dev/go-fabric/internal/wrapseam", min: 100, why: "the typed-server binding seam: Of and Wrap, every branch held by its own test"},
	{pkg: "thingfabric.dev/go-fabric/internal/vocabseam", min: 0, unmeasurable: true, why: "declaration-only seam: function variables cluster/spec installs from its init, cluster/specserver reads at its initialisation (ADR 0033 decision 6)"},
	{
		pkg:          "thingfabric.dev/go-fabric/internal/surfaceseam",
		min:          0,
		unmeasurable: true,
		why:          "declaration-only seam: a function variable surface installs from its init, so the package holds no statement a test could execute",
	},
	{pkg: "thingfabric.dev/go-fabric/internal/valuejson", min: 93},
	{pkg: "thingfabric.dev/go-fabric/internal/commissionbound", min: 85},
	{pkg: "thingfabric.dev/go-fabric/internal/valueenc", min: 96, why: "the two decoder-error returns of the one-element check are not reached by the tests"},
	{pkg: "thingfabric.dev/go-fabric/internal/caseauth", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/aclrule", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/keysetrule", min: 100},
	{pkg: "thingfabric.dev/go-fabric/internal/attestseam", min: 0, unmeasurable: true, why: "function variables only: secure/attestation installs them, fabrictest calls them"},
	{pkg: "thingfabric.dev/go-fabric/internal/aclsubject", min: 100},
	{pkg: "thingfabric.dev/go-fabric/logring", min: 99},
	{pkg: "thingfabric.dev/go-fabric/mdns", min: 95},
	{
		pkg: "thingfabric.dev/go-fabric/node",
		min: 88,
		why: "the end-to-end tests commission the node over UDP with bridgetest.Commissioner (PASE, AddNOC, CASE, re-establishment after a restart, RemoveFabric); the enhanced commissioning window, UpdateNOC's fabric hook, CASE resumption and the OTA applier have no test in the package. The floor leaves the timing-dependent paths a point",
	},
	{pkg: "thingfabric.dev/go-fabric/node/metrics/expvar", min: 100},
	{pkg: "thingfabric.dev/go-fabric/node/tracing/logtrace", min: 100},
	{pkg: "thingfabric.dev/go-fabric/parity", min: 100},
	{pkg: "thingfabric.dev/go-fabric/schema", min: 100},
	{pkg: "thingfabric.dev/go-fabric/script/aheadcheck", min: 93, why: "the parser, the check and run against a fixture git repository built in the test; main (flags, the exit) is exercised by make ahead-check"},
	{pkg: "thingfabric.dev/go-fabric/script/archcheck", min: 0, unmeasurable: true, why: "doc and test only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/script/apidiff", min: 58, why: "the package-move and module-move splits, the announcement forms, the report parsing and the CHANGELOG match are tested; run, which drives the version control and the apidiff tool, is exercised by make apidiff-check"},
	// A forward generator; main() only writes the files its test compares.
	{
		pkg: "thingfabric.dev/go-fabric/script/citecheck",
		min: 88,
		why: "the collector, resolver, checker, summary and the derived corrections run against testdata and an in-memory tree, and the git plumbing and run against two temporary repositories (TestCitecheckSecondTree), and the off-pin counts run end to end against a two-commit repository (TestCitecheckOffPinCounts); main needs the clones, which make cite-check and its CI job provide",
	},
	// This tool. Its parser and comparison are covered; main() — flag
	// parsing, file opening, printing, the exit codes — is not, because
	// covering it would mean a test that runs the gate over the module the
	// gate is part of.
	{pkg: "thingfabric.dev/go-fabric/script/coverfloor", min: 58},
	{pkg: "thingfabric.dev/go-fabric/script/customsnapshot", min: 83, why: "the snapshot is generated from the definitions and compared with the committed one in the test, and run writes both files below a root of the test's; main (flags, the exit) and the errors of the file system are exercised by go generate ./parity. The test that reads a matterjs-server clone runs no statement of its own here: 83.7 with the clone and without it"},
	{pkg: "thingfabric.dev/go-fabric/script/docscheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/errprefix", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/fabricscopecheck", min: 0, unmeasurable: true, why: "doc and test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/fixtures", min: 84, why: "the merge row by row, and run against a repository and artefacts built in the test; main (flags, the exit) and the errors of the file system are exercised by make chiptool-fixtures-apply"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck", min: 85, why: "the measurement, the record, the lists and the rewriting run against a fixture module and clones built in the test; main (flags, the exit) and the errors of git are exercised by make header-check"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck/fileheader", min: 82, why: "the rules are tested case by case; the check of the whole tree runs in the root package's TestLicenseHeaderOnEveryGoFile, which this package's coverage does not see"},
	{pkg: "thingfabric.dev/go-fabric/script/headercheck/structure", min: 87, why: "the readers and both measures are tested on small sources; Render, which writes the plants, runs from the tests of the command"},
	{pkg: "thingfabric.dev/go-fabric/script/slogkeys", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/refusalcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/schemaconst", min: 94, why: "the constant and identifier readers run against fixture files"},
	{pkg: "thingfabric.dev/go-fabric/script/quiescecheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/assertcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/closecheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/slogcheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/loggercheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/statuscheck", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/testquality", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/requiredchecks", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/sqlitedsn", min: 0, unmeasurable: true, why: "test only, no statements to cover: the guard is the test"},
	{pkg: "thingfabric.dev/go-fabric/script/levelgen", min: 59, why: "the dump parser, the writer, the table half of run and measureInternal's deadline are tested; measureInternal builds and runs the reference daemon, which make generate-levels exercises and TestSpecLevelsDocIsCurrent regenerates in memory"},
	{pkg: "thingfabric.dev/go-fabric/script/levelgen/leveltable", min: 97},
	{pkg: "thingfabric.dev/go-fabric/script/mutate", min: 90, why: "run against a fixture module with a killed and a surviving mutant, the budget, the refusals and the memory watchdog; main and the write-failure paths are exercised by the mutate workflow"},
	{pkg: "thingfabric.dev/go-fabric/script/profilegen", min: 95},
	{pkg: "thingfabric.dev/go-fabric/script/surfacecheck", min: 54, why: "the summary and the committed snapshot are tested; run, which builds and runs the reference daemon, is exercised by make surface-check"},
	{
		pkg: "thingfabric.dev/go-fabric/script/dclsnapshot",
		min: 0,
		why: "main only, asking the production ledger; dclfetch.Fetch and dclfetch.FetchVendors, which it calls, are covered against a fake ledger in internal/dclfetch",
	},
	{
		pkg: "thingfabric.dev/go-fabric/script/testparity",
		min: 76,
		why: "the register guard and the snapshot parsers are covered; writeSnapshot and main, which shell out to git against a matter.js clone, are not, because the guard must run without one",
	},
	{
		pkg: "thingfabric.dev/go-fabric/script/reachability",
		min: 77,
		why: "the analyzer's tests run the analysis (initializers seeded, methods in the population), not only the committed inventory",
	},
	{pkg: "thingfabric.dev/go-fabric/secure", min: 0, unmeasurable: true, why: "package doc only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/secure/aesccm", min: 96},
	{
		pkg: "thingfabric.dev/go-fabric/secure/attestation",
		min: 83,
	},
	{
		pkg:    "thingfabric.dev/go-fabric/secure/channel",
		min:    89,
		spread: 1,
		why:    "TestConcurrentEncryptAndClose races Encrypt against Close, and whether an Encrypt passes the closed check and then finds its cipher already cleared (Session.Encrypt's ErrSessionInactive after encCipher.Load) depends on scheduling — one statement, hence the spread",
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
	{pkg: "thingfabric.dev/go-fabric/secure/mattercert", min: 94},
	{pkg: "thingfabric.dev/go-fabric/secure/operational", min: 97},
	{pkg: "thingfabric.dev/go-fabric/secure/setup", min: 97},
	{
		pkg: "thingfabric.dev/go-fabric/secure/sigma",
		min: 92,
	},
	{pkg: "thingfabric.dev/go-fabric/secure/spake2", min: 92},
	{pkg: "thingfabric.dev/go-fabric/secure/sessionparams", min: 100},
	// The contract table (store/storetest) runs on SQLite here.
	{pkg: "thingfabric.dev/go-fabric/store", min: 85},
	// Measured 99.5; the rest is a next-fabric-index counter a host overwrote out of
	// range and nextFreeFrom's fall-through on a full table, which AddFabric refuses
	// first.
	{pkg: "thingfabric.dev/go-fabric/store/memstore", min: 99},
	{
		pkg: "thingfabric.dev/go-fabric/store/storetest",
		min: 0,
		why: "the contract table, exercised by store's and store/memstore's tests, and go credits that coverage to them (80.8 % of it run against memstore)",
	},
	{pkg: "thingfabric.dev/go-fabric/surface", min: 98},
	{pkg: "thingfabric.dev/go-fabric/surface/surfacetest", min: 100},
	{pkg: "thingfabric.dev/go-fabric/tlv", min: 94},
	{pkg: "thingfabric.dev/go-fabric/transport", min: 0, unmeasurable: true, why: "the Conn interface only, no statements to cover"},
	{pkg: "thingfabric.dev/go-fabric/transport/btp", min: 96},
	{pkg: "thingfabric.dev/go-fabric/transport/message", min: 100},
	{pkg: "thingfabric.dev/go-fabric/transport/mrp", min: 99},
	{pkg: "thingfabric.dev/go-fabric/transport/route", min: 97},
	// transport/tcp measures 94.7 % or 95.7 % from run to run (an accept
	// path that depends on timing): 93 holds both under the floor's
	// three-point rule.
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
	// The definitions generated from parity/custom.json and their index.
	{pkg: "thingfabric.dev/go-fabric/cluster/custom", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/aqaraambientsensingconfiguration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/aqaraambientsensingunion", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/aqaralighting", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/aqaraoccupantlocation", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/draftelectricalmeasurement", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/eve", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heiman", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heimansmokeco", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heimansound", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heimansystemsettings", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heimantemperaturehumidity", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/heimanvisualindicator", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/ikeavalvecalibration", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/inovelli", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/neo", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/tcldehumidifier", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/thermostatextension", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/thirdrealitymetering", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/wago", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/windowcoveringextension", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/yeelightbasic", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/yeelightbasicconfig", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/yeelightcubecontrol", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/yeelightenhancedcoloreffectconfigv2", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/yeelightovertheair", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/zimisenoa", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/zimiswitch", min: 0, unmeasurable: true, why: "ids, constants and one definition: attributes of scalar types need no decoder"},
	{pkg: "thingfabric.dev/go-fabric/cluster/custom/unittesting", min: 100},
	{pkg: "thingfabric.dev/go-fabric/cluster/spec", min: 97},
	// The server runtime of the cluster definitions (ADR 0033).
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
	// Every snapshot cluster has a definition.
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
