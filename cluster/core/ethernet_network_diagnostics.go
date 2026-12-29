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
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// EthernetReporter is the host port for EthernetNetworkDiagnostics, read
// on every attribute read. An error that is [errors.ErrUnsupported] says the
// host does not have the value, any other that reading it failed: PHYRate,
// FullDuplex and CarrierDetect read as null after either; TimeSinceReset, which
// has no null, reads as 0 after the first and answers FAILURE after the second.
// So do the attributes of connectedhomeip's cluster
// (src/app/clusters/ethernet-network-diagnostics-server/
// EthernetDiagnosticsCluster.cpp:69-118 for the nullable three,
// EthernetDiagnosticsCluster.cpp:119-121 with EncodeU64Value
// EthernetDiagnosticsCluster.cpp:38-49 for TimeSinceReset, at 043d5633).
//
// ctx is the read's, with its cancellation: the host may answer with I/O
// and give up when the request is gone.
type EthernetReporter interface {
	// PHYRate is the interface's current nominal speed.
	PHYRate(ctx context.Context) (ethdiagdef.PHYRateEnum, error)
	// FullDuplex is the interface's full-duplex operating status.
	FullDuplex(ctx context.Context) (bool, error)
	// CarrierDetect is the Carrier Detect control signal.
	CarrierDetect(ctx context.Context) (bool, error)
	// TimeSinceReset is the time since the interface was reset.
	TimeSinceReset(ctx context.Context) (uint64, error)
}

// EthernetNetworkDiagnosticsConfig carries the construction parameters of
// an EthernetNetworkDiagnostics server.
type EthernetNetworkDiagnosticsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	if err := versiondef.Check(cfg.Version, "core.EthernetNetworkDiagnosticsConfig"); err != nil {
		return nil, err
	}
	if cfg.Reporter == nil {
		return nil, fmt.Errorf("core: EthernetNetworkDiagnostics: %w", ErrNilReporter)
	}
	srv, err := specserver.New(ethdiagdef.Definition(cfg.Version), specserver.Selection{Attributes: cfg.Attributes}, specserver.Config{
		Source:     ethernetSource{cfg.Reporter},
		SourceOnly: true,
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
		v, err := s.r.PHYRate(ctx)
		return nullable(uint8(v), err), true
	case ethdiagdef.AttrFullDuplex:
		return nullable(s.r.FullDuplex(ctx)), true
	case ethdiagdef.AttrCarrierDetect:
		return nullable(s.r.CarrierDetect(ctx)), true
	case ethdiagdef.AttrTimeSinceReset:
		return hostCount(s.r.TimeSinceReset(ctx))
	}
	return nil, false
}

// nullable is a host's reading of a nullable attribute in the stored form: nil
// when the host has none to give, whatever the reason.
func nullable[T any](v T, err error) any {
	if err != nil {
		return nil
	}
	return v
}

// hostCount is a host's reading of a uint64 attribute without a null: 0 when the
// host does not have it ([errors.ErrUnsupported]), no value, which fails the
// read, after any other error.
func hostCount(v uint64, err error) (any, bool) {
	if errors.Is(err, errors.ErrUnsupported) {
		return uint64(0), true
	}
	return v, err == nil
}
