// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package diagreport is the diagnostic report: one versioned record per
// operation (schema [SchemaID]), the diagnosis read from it, and its two
// renderings — the full report a host keeps locally or hands to an
// assistant, and the public one fit for an issue tracker.
//
// The frame is the same for every [Kind]: a head (id, kind, role, start,
// end, outcome, module), the host's environment, a timeline of steps with
// typed error data, the operation's messages at header level, a log
// capture taken at debug level whatever the host's level, the
// [Diagnosis], the variants and the size cap. Each kind adds its body
// ([Report].Pairing for [KindPairing]) and its [Classifier]. This release
// records one kind, the pairing attempt; the others are planned
// (reachability, composition, command, ota, camera, startup), each added
// without a break.
//
// [Classify] reads the signals a report recorded into a [Diagnosis]: a
// stable [Code], who is [Responsibility] for acting, the guided steps and
// the evidence. The module supplies codes and English default texts; a
// user interface translates by code.
//
// Secrets never enter a report, in either rendering. A recorder redacts
// them at the source — log attributes by key, the operation's known
// secret values (a passcode, network credentials) in every text. For a
// pairing that is the passcode and the onboarding payload that carries
// it, PASE and CASE key material, Wi-Fi credentials, the Thread dataset
// beyond its channel and active timestamp, the IPK, private and session
// keys. [Report.Public] additionally replaces the identifiers that point
// at a home or a person (addresses, network names, instance names, serial
// numbers, node and fabric ids) by hashes stable within one report, so
// references stay readable. A field states what the public variant makes
// of it in its `public` tag; one that states nothing is emptied.
//
// The package has no Matter dependency: the controller's recorder
// (controller.Controller.DiagnosticReport) and, for the device side, the
// node's fill a [Report]; a host reads, renders and serves it.
//
// Ahead of matter.js (BD-Matter-DiagnosticReport): matter.js keeps a
// pairing's step results as a per-step {code, breadcrumb} map only
// (packages/protocol/src/peer/ControllerCommissioningFlow.ts:180-194 at
// 2fc8945be) and turns every error StatusReport received during PASE into
// a NoResponseTimeoutError (ControllerCommissioner.ts:509-515), so "device
// refused PASE" and "device unreachable" are one error there; this
// package records the attempt and classifies from the wire signals.
package diagreport
