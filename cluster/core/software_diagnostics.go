// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"fmt"

	swdiagdef "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// HeapReporter is the host port for SoftwareDiagnostics' heap attributes,
// read on every attribute read. A false ok — the host cannot tell —
// reads as 0, as connectedhomeip encodes a provider's
// CHIP_ERROR_UNSUPPORTED_CHIP_FEATURE
// (src/app/clusters/software-diagnostics-server/SoftwareDiagnosticsCluster.cpp
// EncodeValue SoftwareDiagnosticsCluster.cpp:98-109, at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9).
//
// ctx is the read's, with its cancellation: the host may answer with I/O
// and give up when the request is gone.
type HeapReporter interface {
	// CurrentHeapFree is the heap memory, in bytes, free for allocation.
	CurrentHeapFree(ctx context.Context) (bytes uint64, ok bool)
	// CurrentHeapUsed is the heap memory, in bytes, in use.
	CurrentHeapUsed(ctx context.Context) (bytes uint64, ok bool)
}

// WatermarkReporter is the host port for the Watermarks (WTRMRK) feature:
// a server whose host provides it serves CurrentHeapHighWatermark and
// accepts ResetWatermarks, as connectedhomeip sets the feature only when
// its provider supports watermarks (SoftwareDiagnosticsCluster.h:87-93
// at 043d5633, GetFeatureMap).
type WatermarkReporter interface {
	// CurrentHeapHighWatermark is the most heap memory, in bytes, used
	// since boot or the last ResetWatermarks; a false ok reads as 0. ctx
	// is the read's, with its cancellation.
	CurrentHeapHighWatermark(ctx context.Context) (bytes uint64, ok bool)
	// ResetWatermarks restarts the high watermark at the current use
	// (SoftwareDiagnosticsCluster.h ResetWatermarks :95). An error
	// answers FAILURE, or the status it carries.
	ResetWatermarks(ctx context.Context) error
}

// SoftwareDiagnosticsConfig carries the construction parameters of a
// SoftwareDiagnostics server.
type SoftwareDiagnosticsConfig struct {
	// Heap, when set, serves CurrentHeapFree and CurrentHeapUsed.
	Heap HeapReporter
	// Watermarks, when set, turns on the WTRMRK feature.
	Watermarks WatermarkReporter
}

// NewSoftwareDiagnostics builds a SoftwareDiagnostics (0x0034) server on
// the generated definition (cluster/spec/softwarediagnostics, ADR 0013).
//
// Mirrors matter.js packages/node/src/behaviors/software-diagnostics/
// SoftwareDiagnosticsServer.ts, `export class SoftwareDiagnosticsServer
// extends SoftwareDiagnosticsBehavior {}` (:14): the generated behavior
// with no logic of its own. The values are the host's: its reporters
// answer every read (SoftwareDiagnosticsCluster.cpp ReadAttribute
// :54-83). ThreadMetrics and the SoftwareFault event are not served.
func NewSoftwareDiagnostics(cfg SoftwareDiagnosticsConfig) (*specserver.Server, error) {
	var opts specserver.Selection
	if cfg.Heap != nil {
		opts.Attributes = []datatype.AttributeID{swdiagdef.AttrCurrentHeapFree, swdiagdef.AttrCurrentHeapUsed}
	}
	if cfg.Watermarks != nil {
		opts.Features = uint32(swdiagdef.FeatureWatermarks)
	}
	src := softwareDiagnosticsSource{heap: cfg.Heap, marks: cfg.Watermarks}
	sc := specserver.Config{Source: src}
	if cfg.Watermarks != nil {
		sc.Handlers = map[datatype.CommandID]specserver.CommandHandler{swdiagdef.CmdResetWatermarks: func(ctx context.Context, _ any) (any, error) {
			if err := cfg.Watermarks.ResetWatermarks(ctx); err != nil {
				return nil, fmt.Errorf("core: SoftwareDiagnostics: ResetWatermarks: %w", err)
			}
			return nil, nil
		}}
	}
	srv, err := specserver.New(swdiagdef.Definition, opts, sc)
	if err != nil {
		return nil, fmt.Errorf("core: SoftwareDiagnostics: %w", err)
	}
	return srv, nil
}

// softwareDiagnosticsSource answers the heap attributes from the host.
type softwareDiagnosticsSource struct {
	heap  HeapReporter
	marks WatermarkReporter
}

// MatterAttribute implements [specserver.Source]; the server asks only for the
// attributes it serves.
func (s softwareDiagnosticsSource) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	var (
		v  uint64
		ok bool
	)
	switch attrID {
	case swdiagdef.AttrCurrentHeapFree:
		v, ok = s.heap.CurrentHeapFree(ctx)
	case swdiagdef.AttrCurrentHeapUsed:
		v, ok = s.heap.CurrentHeapUsed(ctx)
	case swdiagdef.AttrCurrentHeapHighWatermark:
		v, ok = s.marks.CurrentHeapHighWatermark(ctx)
	default:
		return nil, false
	}
	if !ok {
		v = 0
	}
	return v, true
}
