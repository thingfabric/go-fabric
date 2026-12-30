// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/wifi-network-diagnostics-server/WiFiNetworkDiagnosticsCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"context"
	"errors"
	"fmt"
	"sync"

	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// WiFiReporter is the host port for WiFiNetworkDiagnostics, read on every
// attribute read — connectedhomeip's DiagnosticDataProvider Wi-Fi getters.
// After an error — [errors.ErrUnsupported] for a value the host does not have,
// any other for a failed read — the attribute reads as null: every attribute of the cluster is nullable
// (quality X, matter.js wi-fi-network-diagnostics.element.ts:28-69), and
// connectedhomeip encodes a failed provider read as null
// (src/app/clusters/wifi-network-diagnostics-server/
// WiFiNetworkDiagnosticsCluster.cpp ReadIfSupported WiFiNetworkDiagnosticsCluster.cpp:41-58, at the harness
// pin 043d5633caf595cf69465d9fe9ae69d58b729ab9).
//
// A Linux host reads these from nl80211 (or `iw dev <if> link` and
// `iw dev <if> station dump`); the module carries no reporter of its own.
// ctx is the read's, with its cancellation — or the ResetCounts command's:
// the host may answer with I/O and give up when the request is gone.
type WiFiReporter interface {
	// BSSID is the access point's BSSID, 6 bytes (constraint "6",
	// element file wi-fi-network-diagnostics.element.ts:28). An empty value reads as null as well, as
	// connectedhomeip's ReadWiFiBssId does (WiFiNetworkDiagnosticsCluster.cpp:62-81).
	BSSID(ctx context.Context) ([]byte, error)
	// SecurityType is the security of the current association.
	SecurityType(ctx context.Context) (wifidiagdef.SecurityTypeEnum, error)
	// WiFiVersion is the 802.11 version in use.
	WiFiVersion(ctx context.Context) (wifidiagdef.WiFiVersionEnum, error)
	// ChannelNumber is the channel the interface is on.
	ChannelNumber(ctx context.Context) (uint16, error)
	// RSSI is the current signal strength in dBm, within -120 to 0
	// (element file wi-fi-network-diagnostics.element.ts:41).
	RSSI(ctx context.Context) (int8, error)
	// BeaconLostCount is the ERRCNT counter of missed beacons.
	BeaconLostCount(ctx context.Context) (uint32, error)
	// BeaconRxCount is the PKTCNT counter of received beacons.
	BeaconRxCount(ctx context.Context) (uint32, error)
	// PacketMulticastRxCount is the PKTCNT counter of multicast frames received.
	PacketMulticastRxCount(ctx context.Context) (uint32, error)
	// PacketMulticastTxCount is the PKTCNT counter of multicast frames sent.
	PacketMulticastTxCount(ctx context.Context) (uint32, error)
	// PacketUnicastRxCount is the PKTCNT counter of unicast frames received.
	PacketUnicastRxCount(ctx context.Context) (uint32, error)
	// PacketUnicastTxCount is the PKTCNT counter of unicast frames sent.
	PacketUnicastTxCount(ctx context.Context) (uint32, error)
	// CurrentMaxRate is how fast the PHY can send now, in bit/s
	// (optional attribute).
	CurrentMaxRate(ctx context.Context) (uint64, error)
	// OverrunCount is the ERRCNT counter of dropped packets.
	OverrunCount(ctx context.Context) (uint64, error)
	// ResetCounts restarts the ERRCNT and PKTCNT counters at 0
	// (connectedhomeip's ResetWiFiNetworkDiagnosticsCounts).
	ResetCounts(ctx context.Context)
}

// WiFiNetworkDiagnosticsConfig carries the construction parameters of a
// WiFiNetworkDiagnostics server.
type WiFiNetworkDiagnosticsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Reporter answers the reads and ResetCounts; required.
	Reporter WiFiReporter
	// Features is the FeatureMap: FeaturePacketCounts (PKTCNT) serves the
	// five packet counters, FeatureErrorCounts (ERRCNT) BeaconLostCount,
	// OverrunCount and the ResetCounts command.
	Features wifidiagdef.Feature
	// Attributes lists the optional attributes served: AttrCurrentMaxRate.
	// A feature-gated attribute is served with its feature and refused
	// without it.
	Attributes []datatype.AttributeID
}

// WiFiNetworkDiagnostics is a WiFiNetworkDiagnostics (0x0036) server on the
// generated definition (cluster/spec/wifinetworkdiagnostics, ADR 0013).
//
// Mirrors matter.js packages/node/src/behaviors/wi-fi-network-diagnostics/
// WiFiNetworkDiagnosticsServer.ts, `export class
// WiFiNetworkDiagnosticsServer extends WiFiNetworkDiagnosticsBehavior {}`
// (:14): the generated behavior with no logic of its own. What matter.js
// does not model is connectedhomeip's WiFiDiagnosticsServerCluster at the
// harness pin:
//
//   - Every attribute is the host's, read through its reporter on every
//     read (ReadAttribute WiFiNetworkDiagnosticsCluster.cpp:114-176), so a change is not reported to a
//     subscriber; null where the host cannot tell (WiFiNetworkDiagnosticsCluster.cpp:41-58, WiFiNetworkDiagnosticsCluster.cpp:62-81).
//   - The counters are served with their feature: BeaconLostCount and
//     OverrunCount with ERRCNT, the packet counters with PKTCNT
//     (Attributes WiFiNetworkDiagnosticsCluster.cpp:207-220).
//   - ResetCounts is accepted with ERRCNT only (AcceptedCommands WiFiNetworkDiagnosticsCluster.cpp:224-234,
//     conformance "ERRCNT", element file wi-fi-network-diagnostics.element.ts:83); it resets the host's
//     counters and answers SUCCESS whatever the reset did (InvokeCommand
//     WiFiNetworkDiagnosticsCluster.cpp:242-248).
//   - The three events are the host's to raise
//     ([WiFiNetworkDiagnostics.OnDisconnectionDetected],
//     [WiFiNetworkDiagnostics.OnAssociationFailureDetected],
//     [WiFiNetworkDiagnostics.OnConnectionStatusChanged]), as the
//     platform raises them through the cluster's delegate (WiFiNetworkDiagnosticsCluster.cpp:84-112).
type WiFiNetworkDiagnostics struct {
	*specserver.Server

	// mu guards endpoint.
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
}

// wifiDiagEvents are the three events (element file wi-fi-network-diagnostics.element.ts:70-82, all optional),
// every one of which connectedhomeip's cluster can generate (WiFiNetworkDiagnosticsCluster.cpp:84-112).
var wifiDiagEvents = []datatype.EventID{
	wifidiagdef.EventDisconnection,
	wifidiagdef.EventAssociationFailure,
	wifidiagdef.EventConnectionStatus,
}

// NewWiFiNetworkDiagnostics builds a WiFiNetworkDiagnostics server over
// cfg.Reporter.
func NewWiFiNetworkDiagnostics(cfg WiFiNetworkDiagnosticsConfig) (*WiFiNetworkDiagnostics, error) {
	if err := versiondef.Check(cfg.Version, "core.WiFiNetworkDiagnosticsConfig"); err != nil {
		return nil, err
	}
	if cfg.Reporter == nil {
		return nil, fmt.Errorf("core: WiFiNetworkDiagnostics: %w", ErrNilReporter)
	}
	// The handler is registered either way; without ERRCNT the instance
	// does not accept the command and it is never dispatched.
	reporter := cfg.Reporter
	srv, err := specserver.New(wifidiagdef.Definition(cfg.Version), specserver.Selection{
		Features:   uint32(cfg.Features),
		Attributes: cfg.Attributes,
		Events:     wifiDiagEvents,
	}, specserver.Config{
		Source:     wifiSource{cfg.Reporter},
		SourceOnly: true,
		Handlers: map[datatype.CommandID]specserver.CommandHandler{wifidiagdef.CmdResetCounts: func(ctx context.Context, _ any) (any, error) {
			reporter.ResetCounts(ctx)
			return nil, nil
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("core: WiFiNetworkDiagnostics: %w", err)
	}
	return &WiFiNetworkDiagnostics{Server: srv}, nil
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it when it mounts the server (0 until then, the root).
func (w *WiFiNetworkDiagnostics) SetEndpoint(endpoint datatype.EndpointNumber) {
	w.mu.Lock()
	w.endpoint = endpoint
	w.mu.Unlock()
	w.Server.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// OnDisconnectionDetected emits Disconnection (event 0x00, info) with the
// 802.11 reason code — connectedhomeip's OnDisconnectionDetected (WiFiNetworkDiagnosticsCluster.cpp:84-92).
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the event emitter sees it.
func (w *WiFiNetworkDiagnostics) OnDisconnectionDetected(ctx context.Context, reasonCode uint16) error {
	return w.emit(ctx, wifidiagdef.EventDisconnection, wifidiagdef.DisconnectionEvent{ReasonCode: reasonCode})
}

// OnAssociationFailureDetected emits AssociationFailure (event 0x01, info)
// with the cause and the 802.11 status code — connectedhomeip's
// OnAssociationFailureDetected (WiFiNetworkDiagnosticsCluster.cpp:94-102).
// ctx is the host's, entered as [WiFiNetworkDiagnostics.OnDisconnectionDetected]
// enters it.
func (w *WiFiNetworkDiagnostics) OnAssociationFailureDetected(ctx context.Context, cause wifidiagdef.AssociationFailureCauseEnum, status uint16) error {
	return w.emit(ctx, wifidiagdef.EventAssociationFailure, wifidiagdef.AssociationFailureEvent{
		AssociationFailureCause: cause, Status: status,
	})
}

// OnConnectionStatusChanged emits ConnectionStatus (event 0x02, info) —
// connectedhomeip's OnConnectionStatusChanged (WiFiNetworkDiagnosticsCluster.cpp:104-112).
// ctx is the host's, entered as [WiFiNetworkDiagnostics.OnDisconnectionDetected]
// enters it.
func (w *WiFiNetworkDiagnostics) OnConnectionStatusChanged(ctx context.Context, status wifidiagdef.ConnectionStatusEnum) error {
	return w.emit(ctx, wifidiagdef.EventConnectionStatus, wifidiagdef.ConnectionStatusEvent{ConnectionStatus: status})
}

// emit records a detected link event; a server not in the topology
// (specserver.ErrNotMounted) has no event log, and the detection is dropped.
func (w *WiFiNetworkDiagnostics) emit(ctx context.Context, eventID datatype.EventID, data any) error {
	if err := w.EmitEvent(hostcall.Enter(ctx), eventID, data); !errors.Is(err, specserver.ErrNotMounted) {
		return err
	}
	return nil
}

// wifiSource answers the served attributes from the host, in the stored
// form the reply encoder writes: a uint8 for an enum, nil for null.
type wifiSource struct{ r WiFiReporter }

// MatterAttribute implements [specserver.Source]; the server asks only for the
// attributes it serves.
func (s wifiSource) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case wifidiagdef.AttrBssid:
		if v, err := s.r.BSSID(ctx); err == nil && len(v) > 0 {
			return v, true
		}
		return nil, true
	case wifidiagdef.AttrSecurityType:
		v, err := s.r.SecurityType(ctx)
		return nullable(uint8(v), err), true
	case wifidiagdef.AttrWiFiVersion:
		v, err := s.r.WiFiVersion(ctx)
		return nullable(uint8(v), err), true
	case wifidiagdef.AttrChannelNumber:
		return nullable(s.r.ChannelNumber(ctx)), true
	case wifidiagdef.AttrRssi:
		return nullable(s.r.RSSI(ctx)), true
	case wifidiagdef.AttrCurrentMaxRate:
		return nullable(s.r.CurrentMaxRate(ctx)), true
	case wifidiagdef.AttrOverrunCount:
		return nullable(s.r.OverrunCount(ctx)), true
	}
	if read, isCounter := s.counter32(attrID); isCounter {
		return nullable(read(ctx)), true
	}
	return nil, false
}

// counter32 returns the reporter method of a uint32 counter.
func (s wifiSource) counter32(attrID datatype.AttributeID) (func(context.Context) (uint32, error), bool) {
	switch attrID {
	case wifidiagdef.AttrBeaconLostCount:
		return s.r.BeaconLostCount, true
	case wifidiagdef.AttrBeaconRxCount:
		return s.r.BeaconRxCount, true
	case wifidiagdef.AttrPacketMulticastRxCount:
		return s.r.PacketMulticastRxCount, true
	case wifidiagdef.AttrPacketMulticastTxCount:
		return s.r.PacketMulticastTxCount, true
	case wifidiagdef.AttrPacketUnicastRxCount:
		return s.r.PacketUnicastRxCount, true
	case wifidiagdef.AttrPacketUnicastTxCount:
		return s.r.PacketUnicastTxCount, true
	}
	return nil, false
}
