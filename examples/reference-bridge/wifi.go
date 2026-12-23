// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	mattercore "thingfabric.dev/go-fabric/cluster/core"

	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/node"
)

// --wifi (TESTING ONLY): the root serves WiFiNetworkDiagnostics from a
// simulated Wi-Fi link, so the certification harness can run the DGWIFI
// family against a daemon that has no radio. The link's values are fixed
// and plausible; its counters move only when the app pipe steps them
// (WiFiDiagnostics, Action StepCounters) and return to zero on ResetCounts.
// The three events are raised by the app pipe (WiFiDiagnostics, Action
// Disconnection | AssociationFailure | ConnectionStatus) and by CHIP's
// Wi-Fi TestEventTrigger codes
// (src/app/clusters/wifi-network-diagnostics-server/WiFiDiagnosticsTestEventTriggerHandler.h:44-56 at the harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9), with
// the values CHIP's all-clusters app raises
// (all-clusters-common/src/wifi-diagnostics-stub.cpp:37-74).
//
// A real Wi-Fi host reads the values from the kernel instead — nl80211, or
// `iw dev <if> link` and `iw dev <if> station dump` — behind its own
// node.WiFiReporter; NetworkCommissioning stays Ethernet-only either
// way.

// CHIP's Wi-Fi diagnostics test event triggers
// (WiFiDiagnosticsTestEventTriggerHandler.h :44-56); the handler clears the
// endpoint bits first (:69, clearEndpointInEventTrigger).
const (
	triggerWiFiDisconnection      = mattercore.TriggerWiFiDisconnection
	triggerWiFiAssociationFailure = mattercore.TriggerWiFiAssociationFailure
	triggerWiFiConnectionStatus   = mattercore.TriggerWiFiConnectionStatus
)

// What the simulated station reports when a command names no value. The
// station lost its access point: it associated and failed for want of room
// there (IEEE 802.11 status 17), it is not connected, and it was
// disassociated for inactivity (IEEE 802.11 reason 4). A certification case
// takes any value of the type (TC_DGWIFI_2_2.py).
const (
	wifiStubConnStatus         = wifidiagdef.ConnectionStatusNotConnected
	wifiStubAssocStatus uint16 = 17
	wifiStubAssocCause         = wifidiagdef.AssociationFailureCauseAssociationFailed
	wifiStubReasonCode  uint16 = 4
)

// demoWiFiBSSID is a locally administered unicast address (bit 1 of the
// first octet set), so it names no real access point.
var demoWiFiBSSID = []byte{0x02, 0x00, 0x5E, 0x10, 0x20, 0x01}

// demoWiFi is the simulated link: a node.WiFiReporter with fixed
// association values and counters, and the server it feeds once mounted.
type demoWiFi struct {
	mu                       sync.Mutex
	beaconLost, beaconRx     uint32
	multicastRx, multicastTx uint32
	unicastRx, unicastTx     uint32
	overrun                  uint64
	resets                   int
	srv                      *node.WiFiNetworkDiagnosticsServer
}

var _ node.WiFiReporter = (*demoWiFi)(nil)

func newDemoWiFi() *demoWiFi {
	w := &demoWiFi{}
	w.seed()
	return w
}

// seed sets the counters a link that has been up a while shows.
func (w *demoWiFi) seed() {
	w.beaconLost, w.beaconRx = 2, 1200
	w.multicastRx, w.multicastTx = 340, 25
	w.unicastRx, w.unicastTx = 5600, 4100
	w.overrun = 0
}

// nodeConfig is the node's Network.WiFi for the simulated link: PKTCNT and
// ERRCNT, and CurrentMaxRate.
func (w *demoWiFi) nodeConfig() *node.WiFi {
	return &node.WiFi{
		Reporter:   w,
		Features:   wifidiagdef.FeaturePacketCounts | wifidiagdef.FeatureErrorCounts,
		Attributes: []datatype.AttributeID{wifidiagdef.AttrCurrentMaxRate},
	}
}

// attach hands the link the server the node mounted (nil without --wifi).
func (w *demoWiFi) attach(srv *node.WiFiNetworkDiagnosticsServer) {
	w.mu.Lock()
	w.srv = srv
	w.mu.Unlock()
}

func (w *demoWiFi) count32(p *uint32) (uint32, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return *p, nil
}

// BSSID implements node.WiFiReporter.
func (*demoWiFi) BSSID(_ context.Context) ([]byte, error) { return demoWiFiBSSID, nil }

// SecurityType implements node.WiFiReporter: WPA2.
func (*demoWiFi) SecurityType(_ context.Context) (wifidiagdef.SecurityTypeEnum, error) {
	return wifidiagdef.SecurityTypeWpa2, nil
}

// WiFiVersion implements node.WiFiReporter: 802.11ax.
func (*demoWiFi) WiFiVersion(_ context.Context) (wifidiagdef.WiFiVersionEnum, error) {
	return wifidiagdef.WiFiVersionAx, nil
}

// ChannelNumber implements node.WiFiReporter: channel 36 (5 GHz).
func (*demoWiFi) ChannelNumber(_ context.Context) (uint16, error) { return 36, nil }

// RSSI implements node.WiFiReporter.
func (*demoWiFi) RSSI(_ context.Context) (int8, error) { return -52, nil }

// CurrentMaxRate implements node.WiFiReporter: 2x2 HE80, in bit/s.
func (*demoWiFi) CurrentMaxRate(_ context.Context) (uint64, error) { return 1_201_000_000, nil }

// BeaconLostCount implements node.WiFiReporter.
func (w *demoWiFi) BeaconLostCount(_ context.Context) (uint32, error) {
	return w.count32(&w.beaconLost)
}

// BeaconRxCount implements node.WiFiReporter.
func (w *demoWiFi) BeaconRxCount(_ context.Context) (uint32, error) { return w.count32(&w.beaconRx) }

// PacketMulticastRxCount implements node.WiFiReporter.
func (w *demoWiFi) PacketMulticastRxCount(_ context.Context) (uint32, error) {
	return w.count32(&w.multicastRx)
}

// PacketMulticastTxCount implements node.WiFiReporter.
func (w *demoWiFi) PacketMulticastTxCount(_ context.Context) (uint32, error) {
	return w.count32(&w.multicastTx)
}

// PacketUnicastRxCount implements node.WiFiReporter.
func (w *demoWiFi) PacketUnicastRxCount(_ context.Context) (uint32, error) {
	return w.count32(&w.unicastRx)
}

// PacketUnicastTxCount implements node.WiFiReporter.
func (w *demoWiFi) PacketUnicastTxCount(_ context.Context) (uint32, error) {
	return w.count32(&w.unicastTx)
}

// OverrunCount implements node.WiFiReporter.
func (w *demoWiFi) OverrunCount(_ context.Context) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.overrun, nil
}

// ResetCounts implements node.WiFiReporter: every counter to zero.
func (w *demoWiFi) ResetCounts(_ context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.beaconLost, w.beaconRx = 0, 0
	w.multicastRx, w.multicastTx = 0, 0
	w.unicastRx, w.unicastTx = 0, 0
	w.overrun = 0
	w.resets++
}

// step moves every counter as some traffic would.
func (w *demoWiFi) step() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.beaconLost++
	w.beaconRx += 10
	w.multicastRx += 3
	w.multicastTx++
	w.unicastRx += 40
	w.unicastTx += 30
	w.overrun++
}

// errNoWiFi: a Wi-Fi command for a daemon started without --wifi.
var errNoWiFi = errors.New("WiFiNetworkDiagnostics is not mounted (start the daemon with --wifi)")

func (w *demoWiFi) server() (*node.WiFiNetworkDiagnosticsServer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.srv == nil {
		return nil, errNoWiFi
	}
	return w.srv, nil
}

// pipeCommand applies the app pipe's WiFiDiagnostics command: Action
// Disconnection (ReasonCode), AssociationFailure (AssociationFailureCause,
// Status), ConnectionStatus (ConnectionStatus) — each defaulting to the
// daemon's own value — or StepCounters.
func (w *demoWiFi) pipeCommand(ctx context.Context, cmd pipeCommand) error {
	srv, err := w.server()
	if err != nil {
		return err
	}
	switch cmd.Action {
	case "Disconnection":
		reason := wifiStubReasonCode
		if cmd.ReasonCode != nil {
			reason = *cmd.ReasonCode
		}
		return srv.OnDisconnectionDetected(ctx, reason)
	case "AssociationFailure":
		cause, status := wifiStubAssocCause, wifiStubAssocStatus
		if cmd.AssociationFailureCause != nil {
			cause = wifidiagdef.AssociationFailureCauseEnum(*cmd.AssociationFailureCause)
		}
		if cmd.Status != nil {
			status = *cmd.Status
		}
		return srv.OnAssociationFailureDetected(ctx, cause, status)
	case "ConnectionStatus":
		status := wifiStubConnStatus
		if cmd.ConnectionStatus != nil {
			status = wifidiagdef.ConnectionStatusEnum(*cmd.ConnectionStatus)
		}
		return srv.OnConnectionStatusChanged(ctx, status)
	case "StepCounters":
		w.step()
		return nil
	}
	return fmt.Errorf("WiFiDiagnostics action %q: %w", cmd.Action, errUnknownPipeCommand)
}

// testEventTrigger raises the event of one of CHIP's Wi-Fi triggers with
// the daemon's own values; false for any other trigger, or without
// --wifi, as CHIP's handler declines a trigger it does not know
// (WiFiDiagnosticsTestEventTriggerHandler.h :67-75).
func (w *demoWiFi) testEventTrigger(ctx context.Context, trigger uint64) (bool, error) {
	var action string
	switch trigger & smokeTriggerMask {
	case triggerWiFiDisconnection:
		action = "Disconnection"
	case triggerWiFiAssociationFailure:
		action = "AssociationFailure"
	case triggerWiFiConnectionStatus:
		action = "ConnectionStatus"
	default:
		return false, nil
	}
	if _, err := w.server(); err != nil {
		return false, nil //nolint:nilerr // without --wifi the trigger is not this handler's
	}
	return true, w.pipeCommand(ctx, pipeCommand{Action: action})
}
