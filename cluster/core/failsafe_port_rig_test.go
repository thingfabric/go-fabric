// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// armedFailSafe is a test rig's fail-safe port
// ([core.OpcredsConfig.FailSafe]): a window that is armed, for fabric — 0
// for one armed over PASE, the accessing fabric of a request without a
// fabric. A server without a port answers FailsafeRequired (review II,
// W2-sec-06), so a rig that drives CSRRequest, AddTrustedRootCertificate,
// AddNOC or UpdateNOC names the window it runs in.
//
// The port stays armed for fabric: AddNOC's re-stamp does not move it, so
// a rig's later commands keep their accessing fabric.
func armedFailSafe(fabric datatype.FabricIndex) *core.FailSafeControl {
	return core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return fabric, true })
}
