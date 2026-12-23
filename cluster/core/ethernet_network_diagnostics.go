// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"fmt"

	ethdiagdef "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// EthernetReporter is the host port for EthernetNetworkDiagnostics, read
// on every attribute read. Each method answers ok=false when the host
// cannot tell: PHYRate, FullDuplex and CarrierDetect then read as null,
// TimeSinceReset as 0 — what connectedhomeip encodes when its provider
// fails (src/app/clusters/ethernet-network-diagnostics-server/
// EthernetDiagnosticsCluster.cpp ReadAttribute EthernetDiagnosticsCluster.cpp:69-118 for the nullable
// three, EncodeU64Value EthernetDiagnosticsCluster.cpp:38-49 and EthernetDiagnosticsCluster.cpp:119-121 for TimeSinceReset, at the
// harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9).
//
// ctx is the read's, with its cancellation: the host may answer with I/O
// and give up when the request is gone.
type EthernetReporter interface {
	// PHYRate is the interface's current nominal speed.
	PHYRate(ctx context.Context) (rate ethdiagdef.PHYRateEnum, ok bool)
	// FullDuplex is the interface's full-duplex operating status.
	FullDuplex(ctx context.Context) (fullDuplex, ok bool)
	// CarrierDetect is the Carrier Detect control signal.
	CarrierDetect(ctx context.Context) (carrier, ok bool)
	// TimeSinceReset is the time since the interface was reset.
	TimeSinceReset(ctx context.Context) (value uint64, ok bool)
}

// EthernetNetworkDiagnosticsConfig carries the construction parameters of
// an EthernetNetworkDiagnostics server.
type EthernetNetworkDiagnosticsConfig struct {
	// Reporter answers the reads; required.
	Reporter EthernetReporter
	// Attributes lists the optional attributes served: any of
	// AttrPhyRate, AttrFullDuplex, AttrCarrierDetect and
	// AttrTimeSinceReset. The packet and error counters (PKTCNT, ERRCNT)
	// and ResetCounts are not offered.
	Attributes []datatype.AttributeID
}

// NewEthernetNetworkDiagnostics builds an EthernetNetworkDiagnostics
// (0x0037) server on the generated definition (cluster/spec/
// ethernetnetworkdiagnostics, ADR 0013), with no feature.
//
// Mirrors matter.js packages/node/src/behaviors/ethernet-network-diagnostics/
// EthernetNetworkDiagnosticsServer.ts, `export class
// EthernetNetworkDiagnosticsServer extends EthernetNetworkDiagnosticsBehavior {}`
// (:14): the generated behavior with no logic of its own. The values are
// the host's, read through its reporter on every read as connectedhomeip
// reads its provider (EthernetDiagnosticsCluster.cpp ReadAttribute
// :61-146), so a change is not reported to a subscriber.
func NewEthernetNetworkDiagnostics(cfg EthernetNetworkDiagnosticsConfig) (*specserver.Server, error) {
	if cfg.Reporter == nil {
		return nil, fmt.Errorf("core: EthernetNetworkDiagnostics: %w", ErrNilReporter)
	}
	srv, err := specserver.New(ethdiagdef.Definition, specserver.Selection{Attributes: cfg.Attributes}, specserver.Config{
		Source: ethernetSource{cfg.Reporter},
	})
	if err != nil {
		return nil, fmt.Errorf("core: EthernetNetworkDiagnostics: %w", err)
	}
	return srv, nil
}

// ErrNilReporter rejects a diagnostics server built without its host port.
var ErrNilReporter = errors.New("core: a reporter is required")

// ethernetSource answers the served attributes from the host, in the
// stored form the reply encoder writes: a uint8 for the enum, nil for
// null.
type ethernetSource struct{ r EthernetReporter }

// MatterAttribute implements [specserver.Source].
func (s ethernetSource) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case ethdiagdef.AttrPhyRate:
		if v, ok := s.r.PHYRate(ctx); ok {
			return uint8(v), true
		}
		return nil, true
	case ethdiagdef.AttrFullDuplex:
		if v, ok := s.r.FullDuplex(ctx); ok {
			return v, true
		}
		return nil, true
	case ethdiagdef.AttrCarrierDetect:
		if v, ok := s.r.CarrierDetect(ctx); ok {
			return v, true
		}
		return nil, true
	case ethdiagdef.AttrTimeSinceReset:
		v, ok := s.r.TimeSinceReset(ctx)
		if !ok {
			v = 0
		}
		return v, true
	}
	return nil, false
}
