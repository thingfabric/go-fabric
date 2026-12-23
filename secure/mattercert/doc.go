// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package mattercert decodes and verifies Matter Operational
// Certificates (NOC, ICAC, RCAC) per Matter Core Specification §6.5.
//
// Matter operational certificates are TLV-encoded — *not* ASN.1
// X.509 — though they carry the same conceptual fields (serial,
// issuer, validity, subject, public key, signature). The TLV layout
// follows §6.5 with context-tagged fields under a top-level
// structure.
//
// Its consumers are:
//
//   - The [Verifier] type implements
//     [thingfabric.dev/go-fabric/secure/sigma.PeerVerifier]
//     so the CASE handshake can validate peer NOCs against the local
//     fabric root.
//
//   - The operational-credentials server (cluster/core) and the
//     commissioner (controller/commissioner) decode RCAC, ICAC, and NOC
//     and check them. The device attestation chain (DAC → PAI → PAA) is
//     not a Matter TLV certificate; controller/attestation checks it.
//
// The package depends on [thingfabric.dev/go-fabric/tlv] for the wire
// codec and on [crypto/ecdsa] + [crypto/sha256] for signature
// verification. No CGo, no external X.509 library.
package mattercert
