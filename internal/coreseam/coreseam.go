// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package coreseam carries the one-way seams through which the module's
// tests reach what a cluster/core server does without a public knob: the
// SpecificationVersion a BasicInformation server reports — a test stands
// in for a node of an older release with it, as matter.js's IcdClientTest
// sets basicInformation.specificationVersion (IcdClientTest.ts:567-582 at
// effbe2151); a release node always reports the release the module
// implements — and a hook on an ICDManagement server's RegisterClient and
// UnregisterClient commands, which counts or refuses them as matter.js's
// CountingIcdServer and RefusingIcdServer do (IcdClientTest.ts:265-274,
// :298-312 at effbe2151). Unset, a server serves as it always does.
//
// One hook serves production: the bridge installs its live PartsList on
// the root's and the Aggregator's Descriptor through
// [SetPartsListProvider]. The list is the bridge's own (its topology), so
// no public method lets a host replace it (review K6).
//
// Direction of the edge: package cluster/core installs the hooks from its
// init; package node calls the test hooks when
// internal/nodeseam.UseSpecificationVersion marked its config, and package
// bridge calls SetPartsListProvider. A testing-only field on cluster/core's
// public Config would be a production affordance every consumer sees, and
// a public provider setter a second owner of the bridge's PartsList; the
// seam is module-internal, so it cannot become a consumer-visible surface.
package coreseam

// The hooks, in form V: this package must not import cluster/core
// (cluster/core imports it to install them), so each is held as any and
// carries its function type in its comment; a consumer asserts that type
// once, at its own package initialisation, so a mismatch fails the first
// test that links it, not a call. Each is set by cluster/core's init; nil
// until that package is linked.
var (
	// SetSpecificationVersion is func(*core.BasicInformation, uint32): it
	// makes the server report version as its SpecificationVersion. Call
	// it before the server is served. A nil server or a version of 0
	// leaves the server's own.
	SetSpecificationVersion any
	// ObserveICDRegistrations is func(*core.ICDManagement, func(register
	// bool) error): it makes the server call hook at the start of every
	// RegisterClient (register true) and UnregisterClient (register false)
	// command, before the command touches anything; a non-nil error from
	// hook fails the command with the FAILURE status, as matter.js's
	// RefusingIcdServer throws StatusResponse.FailureError. A nil hook
	// removes it. The server must not be nil.
	ObserveICDRegistrations any
	// SetPartsListProvider is func(*core.Descriptor, func()
	// []datatype.EndpointNumber): it installs a closure the Descriptor
	// consults on every PartsList read, in place of its static list; nil
	// reverts to the static list. The server must not be nil.
	SetPartsListProvider any
	// ObserveFailSafe is func(*core.GeneralCommissioning,
	// pairsignal.Sink): the server hands sink every arm, extension and
	// end of its fail-safe, the end with its cause, outside its lock. The
	// node's pairing recorder is its one user; nil removes it.
	ObserveFailSafe any
	// ObserveWiFiConnect is func(*core.WiFiNetworkCommissioning,
	// pairsignal.Sink): the server hands sink each answer of its driver
	// to a ConnectNetwork command, at the driver's return — before the
	// attributes a rollback clears. The node's pairing recorder is its
	// one user; nil removes it.
	ObserveWiFiConnect any
	// ObserveOTAProvider is func(*core.OTAProvider, pairsignal.Sink): the
	// provider hands sink each answer of a QueryImage and an
	// ApplyUpdateRequest with its reason, and each NotifyUpdateApplied,
	// outside its locks. The ota recorders of the node and the controller
	// are its users; nil removes it.
	ObserveOTAProvider any
	// ObserveOTARequestor is func(*core.OTASoftwareUpdateRequestor,
	// pairsignal.Sink): the requestor hands sink its UpdateState
	// transitions, its queries' and applies' ends, its download attempts
	// and its events, outside its lock. The node's ota recorder is its one
	// user; nil removes it.
	ObserveOTARequestor any
)
