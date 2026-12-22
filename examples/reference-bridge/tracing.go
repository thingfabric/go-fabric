// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"log/slog"

	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/node/tracing/logtrace"
)

// applyTracing wires the node's tracing port to the daemon's logger when
// --trace-log is set (node.Config.Tracer): every span the node ends is a
// "span" record at debug level, every span event a "span event" record;
// off without the flag.
func applyTracing(cfg *node.Config, enabled bool, logger *slog.Logger) {
	if !enabled {
		return
	}
	cfg.Tracer = logtrace.New(logger, logtrace.Options{Level: slog.LevelDebug})
}
