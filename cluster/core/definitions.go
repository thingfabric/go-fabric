// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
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
// matter.js AttributeWriteResponse answers them) with the server's own
// sentinel kept as the error it unwraps to. A refusal the definition does
// not judge (no status) is the server's "read-only": UNSUPPORTED_WRITE,
// never FAILURE.
type refusedWrite struct {
	sentinel error
	status   error
}

func (e refusedWrite) Error() string {
	if e.status == nil {
		return e.sentinel.Error()
	}
	return e.sentinel.Error() + ": " + e.status.Error()
}

func (e refusedWrite) Unwrap() error { return e.sentinel }

// MatterStatusCode implements [im.StatusCodeError].
func (e refusedWrite) MatterStatusCode() im.StatusCode {
	if sce, ok := errors.AsType[im.StatusCodeError](e.status); ok {
		return sce.MatterStatusCode()
	}
	return im.StatusUnsupportedWrite
}
