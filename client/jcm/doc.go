// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Package jcm is the trust verification of Joint Commissioning (JCM), as far
// as both of its roles need it. A commissioner runs one before it commissions
// a Joint Fabric administrator, an administrator runs one when a commissioner
// announces itself. The package holds the information each collects of the
// other ([Info]), the stages and their results, the run of a role's stages
// ([Run]), and the Vendor ID Verification of the other's administrator fabric
// ([VerifyVendorID]). Its behaviour is that of connectedhomeip's src/credentials/jcm
// (TrustVerification.{h,cpp}, VendorIdVerificationClient.{h,cpp}) at 043d5633.
// matter.js has no Joint Fabric logic at effbe2151
// (JointFabricAdministratorServer.ts:14 is the empty subclass).
//
// Each role brings its stages as a list of [Step]: controller/commissioner the
// JCM step of the commissioning flow (connectedhomeip's src/controller/jcm),
// cluster/jointfabric the administrator's
// (joint-fabric-administrator-server/JCMCommissionee.cpp there).
//
// A stage that waits on the network blocks under a context its owner ends.
// connectedhomeip returns from such a stage and finishes it in a callback,
// which a liveness token guards (VendorIdVerificationClient.h:79-90 at
// 043d5633); here nothing of a stage of this package runs on after it. The one
// answer that may come later is the host's consent, a stage of
// controller/commissioner, which drops it.
package jcm
