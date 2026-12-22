// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	soildef "thingfabric.dev/go-fabric/cluster/spec/soilmeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// --- SoilMeasurement (0x0430) ------------------------------------------

// soilInst serves the definition's two mandatory attributes; the cluster
// has no features, no optional attributes, commands or events.
var soilInst = mustInstance(soildef.Definition, specserver.Selection{})

// SoilMoistureSource is the read surface of a soil moisture sensor: the
// reading in percent ([contract.FloatMeasurementSource], class
// [contract.MeasurementSoilMoisture]) and the measurement limits, which
// the host fixes. The limits are the SoilMoistureMeasurementLimits
// attribute (quality F) as the host states it; connectedhomeip takes them
// at construction and never changes them
// (src/app/clusters/soil-measurement-server/SoilMeasurementCluster.cpp
// :25-31 at the harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9).
type SoilMoistureSource interface {
	contract.FloatMeasurementSource
	MatterSoilMoistureLimits() soildef.MeasurementAccuracyStruct
}

// SoilMeasurementServer projects a [SoilMoistureSource] onto Matter
// SoilMeasurement (0x0430), the one mandatory application cluster of the
// SoilSensor device type (0x0045).
//
// matter.js has no server logic for it:
// packages/node/src/behaviors/soil-measurement/SoilMeasurementServer.ts
// :14 is `export class SoilMeasurementServer extends
// SoilMeasurementBehavior {}`. The rules are connectedhomeip's
// SoilMeasurementCluster.cpp at the harness pin:
//
//   - SoilMoistureMeasurementLimits is the host's struct, fixed at
//     construction and read back as given (:25-28, :38-39).
//   - SoilMoistureMeasuredValue starts null (:30) and stays null until the
//     source has a reading.
//   - A reading outside [MinMeasuredValue, MaxMeasuredValue] is refused
//     with CONSTRAINT_ERROR and the attribute keeps its previous value
//     (SetSoilMoistureMeasuredValue :58-71). The reading here is pulled
//     from the source on every read, so a refused reading is never
//     stored: the read answers the last reading inside the limits that
//     this server instance saw, or null when it saw none.
//
// The last reading lives in the server instance. The materialiser builds
// a new instance on every call; the server opts into the endpoint's kept
// servers ([SoilMeasurementServer.MatterDescribe], the
// contract.ClusterDescription interface), so a materialised endpoint hands out
// the same instance for as long as the endpoint and its source stay, and a
// reading outside the limits reads the previous one there too
// (R2-C2-store-1453, decision 526). A host that constructs the server
// itself keeps it the same way by holding on to it.
//
// Model unit: percent. The reading is rounded to the attribute's whole
// percent (type "percent", uint8).
type SoilMeasurementServer struct {
	// dv is the server's own DataVersion ([contract.ClusterDataVersion]);
	// unexported, so Bump is no method of the server (review #23).
	dv     contract.DataVersionTracker
	src    SoilMoistureSource
	limits soildef.MeasurementAccuracyStruct

	// mu guards last and the read tickets; it is not held while the
	// source is read (measured).
	mu   sync.Mutex
	last *uint8 // the last reading inside the limits; nil until one arrives
	// taken and applied order the reads: a reading is applied only when
	// no later one was, so two reads that overlap leave the newer.
	taken, applied uint64
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*SoilMeasurementServer)(nil)
	_ contract.ClusterDataVersion = (*SoilMeasurementServer)(nil)
)

// SoilMeasurementConfig carries the construction parameters of
// [NewSoilMeasurement].
type SoilMeasurementConfig struct {
	// Source is the reading the server projects, with the limits it
	// states.
	Source SoilMoistureSource
}

// ErrNoSoilSource is [NewSoilMeasurement]'s refusal of a configuration
// without a Source: the limits are the source's.
var ErrNoSoilSource = errors.New("measurement: SoilMeasurement needs a Source")

// NewSoilMeasurement constructs a SoilMeasurementServer backed by
// cfg.Source, with the limits it states; [ErrNoSoilSource] without one.
func NewSoilMeasurement(cfg SoilMeasurementConfig) (*SoilMeasurementServer, error) {
	if cfg.Source == nil {
		return nil, ErrNoSoilSource
	}
	return &SoilMeasurementServer{src: cfg.Source, limits: cfg.Source.MatterSoilMoistureLimits()}, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *SoilMeasurementServer) MatterDataVersion() datatype.DataVersion { return s.dv.Current() }

// MatterRead resolves an attribute by ID (SoilMeasurementCluster.cpp
// ReadAttribute :33-49).
func (s *SoilMeasurementServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case soildef.AttrSoilMoistureMeasurementLimits:
		return s.limits, true
	case soildef.AttrSoilMoistureMeasuredValue:
		if v := s.measured(ctx); v != nil {
			return *v, true
		}
		return nil, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return soilInst.ReadGlobal(attrID)
	}
	return nil, false
}

// measured is the value SoilMoistureMeasuredValue reads: the source's
// reading when it lies inside the limits, else the last one that did; nil
// for null. The source is read under ctx.
func (s *SoilMeasurementServer) measured(ctx context.Context) *uint8 {
	// The source is host code: it is read with mu released (ADR 0026 P6).
	s.mu.Lock()
	s.taken++
	ticket := s.taken
	s.mu.Unlock()
	v, ok := s.src.MatterFloatValue(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ticket < s.applied {
		return s.last // a later read was applied first
	}
	s.applied = ticket
	if !ok {
		// No reading — null, as the attribute starts (:30) and as a
		// null set stores it (:61, :68).
		s.last = nil
		return nil
	}
	if pct, inside := s.withinLimits(v); inside {
		s.last = &pct
	}
	return s.last
}

// withinLimits rounds v to a whole percent and reports whether it lies in
// [MinMeasuredValue, MaxMeasuredValue] (SetSoilMoistureMeasuredValue
// :63-65); NaN and values outside the uint8 range never do.
func (s *SoilMeasurementServer) withinLimits(v float64) (uint8, bool) {
	r := math.Round(v)
	if math.IsNaN(r) || r < 0 || r > math.MaxUint8 {
		return 0, false
	}
	pct := uint8(r)
	return pct, int64(pct) >= s.limits.MinMeasuredValue && int64(pct) <= s.limits.MaxMeasuredValue
}

// MatterWrite refuses the write as the definition answers it (see
// refuseWrite) — both attributes are access "R V".
func (*SoilMeasurementServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return nil, refuseWrite(soilInst, attrID, value)
}

// MatterInvoke returns errNoCommands — SoilMeasurement has no commands.
func (*SoilMeasurementServer) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, fmt.Errorf("%w (cmd 0x%02X)", errNoCommands, cmdID)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns the SoilMeasurement cluster ID (0x0430).
//
// The description's Reportable returns the attribute that moves with the reading.
//
// The description's KeepInstance marks the server as one the endpoint keeps across
// materialisations (contract.ClusterDescription): its last reading inside the
// limits is state of its own (R2-C2-store-1453).
func (s *SoilMeasurementServer) MatterDescribe() contract.ClusterDescription {
	d := soilInst.MatterDescribe()
	d.ID = soildef.ClusterID
	d.Reportable = []datatype.AttributeID{soildef.AttrSoilMoistureMeasuredValue}
	d.KeepInstance = true
	return d
}

// soilServer is the materialiser of [contract.MeasurementSoilMoisture]: a
// src without the limits is not a soil sensor this server can describe,
// and mounts nothing.
func soilServer(src any, _ contract.MeasurementContext) []contract.ClusterServer {
	s, ok := src.(SoilMoistureSource)
	if !ok {
		return nil
	}
	srv, err := NewSoilMeasurement(SoilMeasurementConfig{Source: s})
	if err != nil {
		return nil
	}
	return []contract.ClusterServer{srv}
}
