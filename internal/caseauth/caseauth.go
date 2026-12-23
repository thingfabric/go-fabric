// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package caseauth tells a request that arrived over a CASE session apart,
// for the cluster servers that answer a command over CASE only (the
// connectedhomeip servers' `authMode == Access::AuthMode::kCase`). One
// rule for every caller, so a copy cannot drift (review II,
// R2-P6-sec-1111: a copy that took "a fabric and not PASE" for CASE let a
// group message through).
package caseauth

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// IsCASE reports whether the request behind ctx arrived over a CASE
// session: its subject ([contract.SubjectOf]) has the CASE auth mode, a
// fabric in 1..254 and a node. A PASE session, a group message, the node
// itself and a request whose subject was never stated are not.
func IsCASE(ctx context.Context) bool {
	s := contract.SubjectOf(ctx)
	return s.AuthMode == datatype.AuthModeCASE && s.Fabric.IsValid() && s.NodeID != 0
}
