// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package secure is the root of the module's security packages and holds no
// code of its own: the Matter Secure Channel and its handshakes live in the
// packages below it.
//
//   - secure/spake2 — SPAKE2+ and the PASE messages (Matter Core §3.10);
//   - secure/sigma — CASE, the Sigma handshake and its resumption (§4.14.2);
//   - secure/operational — the operational session table the CASE handshake
//     feeds;
//   - secure/channel — the session wrapper that encrypts and authenticates
//     the frames of an established session (§4.8), on secure/aesccm;
//   - secure/sessionparams — the SessionParameters both handshakes exchange;
//   - secure/mattercert — the Matter operational certificates (NOC, ICAC,
//     RCAC, §6.5);
//   - secure/attestation — the device attestation chain and Certification
//     Declaration a node presents to a commissioner;
//   - secure/setup — the onboarding payloads (manual pairing code and QR
//     code).
//
// The tests of this directory (package secure_test) are the PASE and CASE
// parity tests across those packages; their file headers name the matter.js
// tests they port.
package secure
