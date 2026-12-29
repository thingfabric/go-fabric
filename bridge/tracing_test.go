// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAttachTracer: attach, detach, nil bridge.
func TestAttachTracer(t *testing.T) {
	t.Parallel()
	var nilBridge *Bridge
	nilBridge.AttachTracer(tracetest.New(t))
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	if b.trace().Enabled() {
		t.Fatal("fresh bridge traces")
	}
	r := tracetest.New(t)
	b.AttachTracer(r)
	if b.trace().Tracer() != r {
		t.Fatal("attached tracer not served")
	}
	b.AttachTracer(nil)
	if b.trace().Enabled() {
		t.Fatal("detach left a tracer")
	}
}
