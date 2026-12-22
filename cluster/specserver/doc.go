// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package specserver is the server runtime of the generated cluster
// definitions: what a cluster server derives from one definition of
// package cluster/spec plus the host's declared features and optional
// elements, the generic server built on it, its parts and the typed
// adapters the generated servers wrap (ADR 0033).
//
// It mirrors matter.js's @matter/node side of the model: the element set
// of a feature selection (ValidatedElements,
// packages/node/src/behavior/cluster/ValidatedElements.ts), the checks a
// written value passes (ValueValidator,
// packages/node/src/behavior/state/validation/ValueValidator.ts) and the
// cluster behavior a server inherits (ClusterBehavior). The vocabulary
// those are written in — the definition, its conformance, the codecs, the
// value forms and the status — stays in cluster/spec, which every client
// and host imports without this package.
//
//   - [NewElements] / [Elements]: AttributeList, AcceptedCommandList,
//     GeneratedCommandList, EventList, FeatureMap and ClusterRevision for a
//     feature [Selection], the read / write / invoke privileges and event
//     priorities.
//   - [Elements.ValidateWrite]: the write checks matter.js's
//     AttributeWriteResponse and ValueValidator apply, with their status
//     codes; [Elements.CheckRequest] holds a request to its definition
//     before any handler, a generated or a hand-written one alike.
//   - [New] / [Server]: the generic server over a definition, configured by
//     [Config]; [SelfHeld] for a server that holds its own state; [Wrapper]
//     and the typed adapters ([StateOf], [SetPatch], [OnChanged],
//     [OnWrite], [Handle], [MarkChanged]) the generated per-cluster servers
//     are built from.
//   - [ClusterDeclaration]: the form a generated Declare hands the device
//     layer.
//
// The error variables of this package read "specserver: …"; match them
// with errors.Is, never by their text.
package specserver
