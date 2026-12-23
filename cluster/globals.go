// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster

// SpecificationVersion is the Matter Specification Version advertised
// in BasicInformation.SpecificationVersion (Matter §11.1.5.22). The
// value encodes major / minor / patch / reserved as four bytes:
//
//	0x01 06 01 00 → 1.6.1.0
//
// Tracks matter.js HEAD's `Specification.SPECIFICATION_VERSION`
// (packages/model/src/common/Specification.ts, 0x01060100 at the Matter
// 1.6.1 pin; BasicInformationServer.ts:initialize sets it as the
// specificationVersion default) so the
// bridge rides on the same wire baseline as the reference
// implementation. A commissioner of an earlier release is expected to
// ignore the attributes it does not know, not to reject the
// connection. The error `MTRErrorDomain Code=12 "No known schema for decoding
// attribute value"` of the public Matter.framework
// (src/darwin/Framework/CHIP/MTRError.h:121, MTRBaseDevice.mm:3613 at 043d5633)
// speaks of one attribute the framework does not know, not of this version;
// pinning SpecificationVersion lower does not affect it.
const SpecificationVersion uint32 = 0x01060100
