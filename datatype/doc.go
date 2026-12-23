// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package datatype holds the Matter identifier types: one named Go type per
// identifier that crosses the Interaction Model, a report or a cluster field —
// [ClusterID], [AttributeID], [CommandID], [EventID], [EndpointNumber],
// [FabricIndex], [NodeID], [DeviceTypeID], [VendorID], [GroupID], [FabricID],
// [EventNumber] and [DataVersion] — and one per transport identifier of the
// message and protocol headers: [SessionID], [ExchangeID] and [MessageCounter].
// Beside them stand the two access enums every layer names: [Privilege], the
// level an access control entry grants and an element requires, and
// [AuthMode], how a subject was authenticated. Each has one type in the
// module (#33), here because the schema tables in the foundation layer, the
// store and the contract all name it and only this package lies below all
// three.
//
// The identifier types mirror matter.js packages/types/src/datatype, where
// each of them is a branded number or bigint with its own TLV schema: the Go
// name is the matter.js name with the Go initialism (ClusterId becomes
// ClusterID; EndpointNumber and FabricIndex keep theirs), and the Go width is
// the width of that TLV schema, which connectedhomeip's
// src/lib/core/DataModelTypes.h and its includes NodeId.h, GroupId.h and
// CHIPVendorIdentifiers.hpp state alike. With a value of the wrong kind —
// an attribute id where a command id belongs — the code does not compile,
// where a plain number would give a wrong path on the wire.
//
// [Privilege] and [AuthMode] are not among them: matter.js has no type for
// either in that directory. Its privilege is the enum AccessLevel
// (packages/model/src/aspects/Access.ts:14-26 at effbe2151), its auth mode the
// cluster's AccessControlEntryAuthModeEnum
// (packages/model/src/standard/elements/access-control.element.ts:159-164).
// The two Go types take those numbers and this module's names, and what
// follows about conversions and special values does not speak of them: each
// type's own comment states what it mirrors and what is the module's own
// ([AuthModeInternal], [AuthMode.IsEntry]).
//
// A conversion of an identifier does not check: matter.js validates an
// identifier when code constructs one, not when it decodes one, so a decoded
// value of any width converts, and the identifiers' IsValid and Is… methods
// ask the questions matter.js asks. A special value of an identifier is a
// constant here only where matter.js names one; the matter.js values outside
// the wire width (FabricIndex.OMIT_FABRIC and CommandId.NONE, both -1) are
// the absence of a value in Go, not a constant.
//
// The transport identifiers go beyond matter.js, which brands none of them:
// sessionId, messageId, exchangeId and ackedMessageId are plain numbers in
// matter.js packages/protocol/src/codec/MessageCodec.ts:39, :44, :58 and :63,
// as are a session's id and peerSessionId (Session.ts:269-270), an exchange's
// id (MessageExchange.ts:294) and a message counter (MessageCounter.ts:46).
// Go brands them because its signatures carry several side by side, where a
// swapped argument would compile; the width is the one matter.js puts on the
// wire, and the one constant is the one it names.
//
// The package imports nothing — not even the standard library — so that
// package contract, which the host implements, can name these types without
// gaining a dependency (script/archcheck/layers.json holds both properties).
package datatype
