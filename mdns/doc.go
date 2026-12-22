// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package mdns advertises the Matter bridge over mDNS / DNS-SD per
// Matter Core Spec §4.3.
//
// Two service types are emitted:
//
//   - `_matter._tcp` — operational service. The bridge advertises
//     this once any commissioner has paired and at least one fabric
//     is active. Service instance name is
//     `<compressed-fabric-id>-<node-id>` in 16+16 upper-case hex.
//   - `_matterc._udp` — commissionable service. Active only when the
//     bridge has an open commissioning window. Service instance name is
//     an 8-byte random identifier as 16 upper-case hex digits.
//
// TXT records carry the discovery metadata the commissioner uses to
// pre-screen candidates (discriminator, vendor / product, pairing
// hint, etc.) without speaking to the device.
//
// go-fabric ships a minimal pure-Go implementation:
//
//   - [Service] is the typed record bundle.
//   - [BuildOperationalService] / [BuildCommissionableService] map
//     the bridge state to a [Service].
//   - [Advertiser] is the runtime surface; [NewResponder] returns the
//     module's own mDNS responder, which announces each service's full
//     record set (the service-type enumeration, service and subtype PTRs,
//     SRV, TXT, A/AAAA — every record 120 s, as matter.js) and answers
//     for it on UDP/5353, modelled on matter.js's MdnsServer. [NewNoop]
//     is a stub for tests.
//
// The package ports parts of matter.js
// packages/protocol/src/mdns/InterfaceResponder.ts and MdnsServer.ts.
//
// The implementation does *not* aim to be a general-purpose mDNS
// stack. It services the Matter discovery requirements only.
package mdns
