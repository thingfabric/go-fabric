// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package spec is the model vocabulary of the generated cluster
// definitions: the types a generated definition is made of, their
// conformance (package schema's), the TLV and JSON codecs built from them, the value forms
// and the status a server spells a wire status with. A client, a
// controller and a host's handler need nothing else; what a cluster
// server derives from a definition — the element set of a feature
// selection, the generic server, its parts and the typed adapters — is the
// server runtime in package cluster/specserver (ADR 0033).
//
// The split mirrors matter.js. Its model and its cluster types
// (@matter/model, @matter/types; packages/types/src/clusters/*.ts are
// generated from the model) are one half; its behaviors
// (@matter/node, packages/node/src/behaviors/<name>/*Server.ts) are the
// other, written by hand on top of what the model decides — which
// elements a feature selection makes present (ValidatedElements), how a
// written value is checked (ValueValidator). Here the generated
// definitions live in one package per cluster under cluster/spec/ (written
// by script/clustergen from parity/schema.json, never by hand), and this
// package is the vocabulary they are written in. A definition written by
// hand — a vendor cluster — is a supported input too ([Register]):
//
//   - [Cluster] and its parts: ids, typed enum / bitmap / struct metadata,
//     the conformance of every element as matter.js's AST, access, quality
//     and constraint.
//   - [CheckFeatures] and [Context]: a feature selection judged against the
//     definition's conformances ([schema.Conformance.Applicability]); with
//     the results of matter.js
//     packages/model/src/logic/cluster-variance/IllegalFeatureCombinations.ts.
//   - The TLV codecs generated structs are built from ([Node], the Put* and
//     Decode* helpers, [Nullable]) and the JSON form ([EncodeJSON]).
//   - The definitions of a Matter version ([DefinitionsOf], [Definitions]):
//     what a bridge decodes a request with and a controller reads a peer's
//     values by. A generated package states its cluster once a served version;
//     a vendor's definition ([Register]) belongs to every one.
//   - The value forms (decoded → [Stored] → typed: [DecodeAttribute],
//     [Convert], [Assign]) and the status a server answers with
//     ([StatusError], [Errorf]; the status an error answers, StatusOf, is the runtime's).
//
// A server author writes only what matter.js writes by hand: the host port
// and the cluster's rules. See docs/adr/0013-generated-cluster-definitions.md
// and docs/adr/0033-cluster-spec-split-vocabulary-and-server-runtime.md.
package spec
