// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package cluster contains Matter cluster server implementations that
// the bridge attaches to assembled endpoints. It is split into:
//
//   - core/ — bridge-system clusters the root endpoint or every bridged
//     endpoint mandates: AccessControl, AccessRestriction,
//     BasicInformation, Binding, BridgedDeviceBasicInformation,
//     Descriptor, DiagnosticLogs, GeneralCommissioning,
//     GeneralDiagnostics, GroupKeyManagement, IcdManagement, Identify,
//     NetworkCommissioning, OperationalCredentials,
//     OtaSoftwareUpdateRequestor, TimeSynchronization.
//
//   - application clusters, grouped by the device surface they serve
//     rather than one subpackage per cluster: closure/, cover/, light/,
//     lock/, measurement/, media/, thermo/, wire/. media/ wraps the
//     generated media and content definitions (ADR 0022) in typed host
//     ports; Messages, fabric-scoped, is core-held. PowerSource lives in
//     measurement/ with the other metering clusters, not in core/ — the
//     core-package variant was a duplicate and was removed (see
//     notes/parity/by_design.md, "Removed" table).
//
//   - transition/ — the attribute transition engine LevelControl and
//     ColorControl run on where the device cannot ramp (matter.js
//     behavior/Transitions.ts).
//
// All cluster implementations target Matter Core Specification 1.6.1
// (the matter.js HEAD pin in parity/schema.json).
// ClusterRevision constants in this package are authoritative; the
// rich-model `MatterClusterServer` projections under
// a host mounts on its own types mirror them.
//
// Each cluster type implements
// [thingfabric.dev/go-fabric/contract.ClusterServer]
// so the bridge dispatches reads / writes / invokes uniformly,
// regardless of whether the cluster is system or application.
package cluster
