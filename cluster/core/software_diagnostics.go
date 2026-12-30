// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"fmt"

	swdiagdef "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// HeapReporter is the host port for SoftwareDiagnostics' heap attributes,
// read on every attribute read. An error that is [errors.ErrUnsupported] — the
// host does not have the value — reads as 0, any other fails the read, as
// connectedhomeip encodes a provider's CHIP_ERROR_UNSUPPORTED_CHIP_FEATURE and
// returns every other error
// (src/app/clusters/software-diagnostics-server/SoftwareDiagnosticsCluster.cpp:98-109
// at 043d5633).
//
// ctx is the read's, with its cancellation: the host may answer with I/O
// and give up when the request is gone.
type HeapReporter interface {
	// CurrentHeapFree is the heap memory, in bytes, free for allocation.
	CurrentHeapFree(ctx context.Context) (bytes uint64, err error)
	// CurrentHeapUsed is the heap memory, in bytes, in use.
	CurrentHeapUsed(ctx context.Context) (bytes uint64, err error)
}

// WatermarkReporter is the host port for the Watermarks (WTRMRK) feature:
// a server whose host provides it serves CurrentHeapHighWatermark and
// accepts ResetWatermarks, as connectedhomeip sets the feature only when
// its provider supports watermarks (SoftwareDiagnosticsCluster.h:87-93
// at 043d5633, GetFeatureMap).
type WatermarkReporter interface {
	// CurrentHeapHighWatermark is the most heap memory, in bytes, used
	// since boot or the last ResetWatermarks; its errors are
	// [HeapReporter]'s. ctx is the read's, with its cancellation.
	CurrentHeapHighWatermark(ctx context.Context) (bytes uint64, err error)
	// ResetWatermarks restarts the high watermark at the current use
	// (SoftwareDiagnosticsCluster.h ResetWatermarks :95). An error
	// answers FAILURE, or the status it carries.
	ResetWatermarks(ctx context.Context) error
}

// SoftwareDiagnosticsConfig carries the construction parameters of a
// SoftwareDiagnostics server.
type SoftwareDiagnosticsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	if err := versiondef.Check(cfg.Version, "core.SoftwareDiagnosticsConfig"); err != nil {
		return nil, err
	}
	var opts specserver.Selection
	if cfg.Heap != nil {
		opts.Attributes = []datatype.AttributeID{swdiagdef.AttrCurrentHeapFree, swdiagdef.AttrCurrentHeapUsed}
	}
	if cfg.Watermarks != nil {
		opts.Features = uint32(swdiagdef.FeatureWatermarks)
	}
	src := softwareDiagnosticsSource{heap: cfg.Heap, marks: cfg.Watermarks}
	sc := specserver.Config{Source: src, SourceOnly: true}
	if cfg.Watermarks != nil {
		sc.Handlers = map[datatype.CommandID]specserver.CommandHandler{swdiagdef.CmdResetWatermarks: func(ctx context.Context, _ any) (any, error) {
			if err := cfg.Watermarks.ResetWatermarks(ctx); err != nil {
				return nil, fmt.Errorf("core: SoftwareDiagnostics: ResetWatermarks: %w", err)
			}
			return nil, nil
		}}
	}
	srv, err := specserver.New(swdiagdef.Definition(cfg.Version), opts, sc)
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
	switch attrID {
	case swdiagdef.AttrCurrentHeapFree:
		return hostCount(s.heap.CurrentHeapFree(ctx))
	case swdiagdef.AttrCurrentHeapUsed:
		return hostCount(s.heap.CurrentHeapUsed(ctx))
	case swdiagdef.AttrCurrentHeapHighWatermark:
		return hostCount(s.marks.CurrentHeapHighWatermark(ctx))
	}
	return nil, false
}
