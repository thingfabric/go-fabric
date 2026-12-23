// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package otbr reaches an OpenThread Border Router (ot-br-posix) over its
// REST API and adapts it to the Thread Border Router port of the cluster
// servers (cluster/threadbr BorderRouter, ADR 0027 decision 4). The module
// joins no Thread mesh: the border router is a host on the LAN, by default
// at port 8081, and Matter over Thread reaches this module as UDP over the
// border router's IPv6 routes.
//
// [Client] has the behaviour of matter.js
// packages/thread-br-client/src/otbr-rest/OtbrRestClient.ts at effbe2151:
// the read-only endpoints under /node and /diagnostics, the key-casing
// detection of OtbrRestCapability.ts (pascal on older builds, camel after
// 2024), the parse helpers of parseHexBytes.ts and the error classification
// of OtbrRestError.ts; [Probe] is OtbrRestProbe.ts, and
// [Client.Diagnostics] reads the subset of translation.ts the diagnostics
// server needs. A key reads alike in both casings, so no answer is
// rewritten first. Standard library only (net/http).
//
// The REST link is plaintext HTTP — ot-br-posix serves no TLS, and
// matter.js builds http:// URLs the same way — so the operational dataset
// a dataset write carries, network key and PSKc included, crosses it in
// clear: the border router belongs on the host's own trusted LAN segment.
// The default client follows no redirect, so the dataset is never sent
// where an answer points; a host's own [Config.HTTPClient] is used as
// given.
//
// The client's mutating operations — the Thread interface's state, the
// active and pending datasets — are unexported: the one way to them is
// [BorderRouter], whose activation the Thread Border Router Management
// server runs under the node's fail-safe. matter.js's factoryReset,
// setCommissionerState, the joiner operations and the collection API's
// actions are not wrapped at all: they can break up the user's Thread network
// (thread-br-client's README has a warning), and nothing the servers serve
// needs them. MeshCoP (CoAP over DTLS with EC-JPAKE) stays out (ADR
// 0027 decision 5).
//
// The package sits in the support layer (script/archcheck): it imports the
// cluster servers' port, which no server imports back.
package otbr
