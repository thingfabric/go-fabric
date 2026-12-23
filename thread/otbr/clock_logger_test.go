// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// Probe stamps ProbedAt on Config.Clock, and a BorderRouter logs a
// skipped diagnostics field on BorderRouterConfig.Logger: the clock and
// the logger are the option structs' fields, the zero values the system
// clock and slog.Default.
func TestProbeClockAndTranslateLogger(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	s := newStub().on("GET", "/node", 200, otbrtest.NodePascal).on("GET", "/api/diagnostics", 404, "").on("GET", "/diagnostics", 200, "[]")
	c, ok, err := Probe(context.Background(), Config{Host: "br.example", Port: 8081, HTTPClient: &http.Client{Transport: s}, Clock: clocktest.New(at)})
	if err != nil || !ok || !c.ProbedAt.Equal(at) {
		t.Fatalf("Probe = %+v, %v; want ProbedAt %v", c, err, at)
	}

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.on("GET", "/diagnostics", 200, `[{"Mode":{"RxOnWhenIdle":"not a number"}}]`)
	br, err := NewBorderRouter(s.client(t), BorderRouterConfig{Name: "br", Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := br.Diagnostics(t.Context()); err != nil || len(d.Mesh) != 1 || d.Mesh[0].Mode != nil {
		t.Fatalf("diagnostics %+v, %v", d, err)
	}
	if !strings.Contains(logs.String(), "otbr.diagnostics.field_skipped") {
		t.Errorf("the skipped field was not logged on the given logger: %q", logs.String())
	}
}
