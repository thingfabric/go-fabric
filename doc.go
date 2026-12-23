// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fabric is Matter in pure Go: the device and bridge side and a
// full commissioner/controller, as an embeddable library. It follows
// matter.js as its reference implementation. It has no certification of the
// Connectivity Standards Alliance.
// Subpackages:
//
//   - node/          the facade: one node (root, aggregator, persistence,
//     commissioning, OTA, client stack) from a config — where a host starts
//   - device/        the generated Matter device types a host composes
//   - bridge/        the composition root under node/: topology assembly,
//     IM dispatcher wiring, UDP/TCP listener, mDNS — for hosts that wire it
//   - contract/      the port contracts a host implements to expose a device
//   - cluster/       cluster servers (core/ the system set, spec/ the
//     generated definitions, media/ the media and content clusters, …)
//   - endpoint/      endpoint topology assembler and device-type validation
//   - im/            Interaction Model
//   - client/        the client machinery both roles use: discovery,
//     exchanges, the PASE/CASE initiator, the client interaction, the peer
//     set, Joint Fabric trust verification
//   - controller/    the commissioner/controller role: commissioning flow,
//     attestation (DCL opt-in), CA, the client node model and registry
//   - binding/, groups/  bindings and group messaging (send and receive)
//   - bdx/           Bulk Data Exchange (OTA images, diagnostic logs)
//   - commissioning/ on-network discovery, attestation, fabric join
//   - secure/        PASE, CASE, session keys, AES-CCM, attestation, setup codes
//   - transport/     UDP/IPv6, TCP, MRP, message framing
//   - mdns/          DNS-SD advertisement and re-announce
//   - store/         SQLite persistence: fabrics, NOCs, settings, migrations
//   - tlv/           TLV codec (Matter Core Spec, Appendix A)
//   - schema/, parity/  the embedded matter.js schema and its typed lookups
//   - diagevent/, eligibility/  pairing trace, host allowlist helpers
//   - conformance/   golden-vector regression, load and chip-tool smoke tests
//
// Architecture: rich model, dumb bridge — this module owns the Matter
// wire format only. Per-device cluster projection lives on the host's
// own types, which reach the bridge through the source-surface
// interfaces in [thingfabric.dev/go-fabric/contract]. See
// docs/architecture.md.
package fabric
