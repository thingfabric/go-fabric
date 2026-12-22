// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// mustInstance binds a generated definition (cluster/spec/<name>, ADR
// 0013) to the fixed selection a server of this package serves. The
// selections are constants of the package, so an error is a programming
// error its tests catch at init.
func mustInstance(def *spec.Cluster, opts specserver.Selection) *specserver.Elements {
	inst, err := specserver.NewElements(def, opts)
	if err != nil {
		panic(fmt.Sprintf("core: %v", err))
	}
	return inst
}

// refusedWrite is a write the definition refuses (status: UNSUPPORTED_WRITE
// for a served read-only attribute, UNSUPPORTED_ATTRIBUTE otherwise, as
// matter.js answers them,
// packages/protocol/src/action/server/AttributeWriteResponse.ts:234-241 at
// effbe2151) with the server's own
// sentinel wrapped. A refusal the definition does not judge (no status) is
// the server's "read-only": UNSUPPORTED_WRITE, never FAILURE.
func refusedWrite(sentinel, status error) error {
	code := contract.StatusUnsupportedWrite
	if sce, ok := errors.AsType[im.StatusCodeError](status); ok {
		code = sce.MatterStatusCode()
	}
	if status == nil {
		return spec.Errorf(code, "%w", sentinel)
	}
	return spec.Errorf(code, "%w: %w", sentinel, status)
}
