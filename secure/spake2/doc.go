// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package spake2 implements SPAKE2+ over P-256 per Matter Core
// Specification §3.10 (which itself profiles RFC 9383). SPAKE2+ is
// Matter's Password-Authenticated Key Exchange (PAKE) primitive used
// to establish a Passcode-Authenticated Session (PASE) during
// commissioning.
//
// The implementation supports both roles:
//
//   - Verifier — the role go-fabric plays as the bridged Matter
//     device being commissioned. The verifier holds (w0, L = w1·G)
//     and never sees the passcode.
//   - Prover — the role a Matter commissioner plays. The prover
//     holds the passcode and derives (w0, w1) on every session.
//
// Both roles are exposed so the package is testable end-to-end
// without an external Matter controller.
//
// Cryptographic primitives:
//
//   - P-256 (NIST secp256r1) for points and scalars.
//   - PBKDF2-HMAC-SHA256 for passcode → (w0, w1).
//   - HKDF-SHA256 for the SPAKE2+ key schedule.
//   - HMAC-SHA256 for confirmation tags.
//
// M and N (Core §3.10) are constants in uncompressed form; the point
// arithmetic is filippo.io/nistec's.
//
// Notes on this implementation:
//
//   - Constant-time comparisons for confirmation tags use
//     [crypto/subtle].
package spake2
