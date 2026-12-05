// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package datatype holds the Matter identifier types: one named Go type per
// identifier that crosses the Interaction Model, a report or a cluster field —
// [ClusterID], [AttributeID], [CommandID], [EventID], [EndpointNumber],
// [FabricIndex], [NodeID], [DeviceTypeID], [VendorID], [GroupID], [FabricID],
// [EventNumber] and [DataVersion].
//
// It mirrors matter.js packages/types/src/datatype, where each of these is a
// branded number or bigint with its own TLV schema: the Go name is the
// matter.js name with the Go initialism (ClusterId becomes ClusterID;
// EndpointNumber and FabricIndex keep theirs), and the Go width is the width
// of that TLV schema, which connectedhomeip's src/lib/core/DataModelTypes.h
// states alike. A value of the wrong kind — an attribute id where a command id
// belongs — is a compile error rather than a wrong path on the wire.
//
// A conversion does not check: matter.js validates an identifier when code
// constructs one, not when it decodes one, so a decoded value of any width
// converts, and the IsValid and Is… methods ask the questions matter.js asks.
// A special value is a constant here only where matter.js names one; the
// matter.js values outside the wire width (FabricIndex.OMIT_FABRIC and
// CommandId.NONE, both -1) are the absence of a value in Go, not a constant.
//
// The package imports nothing — not even the standard library — so that
// package contract, which the host implements, can name these types without
// gaining a dependency (script/archcheck/layers.json holds both properties).
package datatype
