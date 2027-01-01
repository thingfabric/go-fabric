// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// ErrWiFiNotLeft is wrapped by a [Node.FactoryReset] whose Wi-Fi driver did not
// leave its network ([contract.WiFiDisconnector]): the radio may still be on it
// and hold its credentials. The driver's error, or the limit, is wrapped beside it.
// Everything else of the reset is as the rest of its error says; a further
// FactoryReset asks the driver again.
var ErrWiFiNotLeft = errors.New("node: the Wi-Fi driver did not leave its network")

// wifiLeaveTimeout is how long a factory reset waits for the driver to leave
// its network. The value is this module's own: above the four calls of 2 s each
// that wifi/wpasupplicant may need, two to end a join the stop cancelled and two of
// its own.
const wifiLeaveTimeout = 10 * time.Second

// leaveWiFi has the driver leave the network it joined, when it can
// ([contract.WiFiDisconnector]). An ended ctx does not keep it from that, since
// the credentials are to go with the store that held them. A driver that does not
// return in time is not waited for.
func (n *Node) leaveWiFi(ctx context.Context) error {
	d, ok := n.wifiDriver().(contract.WiFiDisconnector)
	if !ok {
		return nil
	}
	ctx, cancel := clock.WithTimeout(hostcall.Enter(ctx), clock.Or(n.cfg.Clock), wifiLeaveTimeout)
	defer cancel()
	left := make(chan error, 1)
	go func() { left <- d.DisconnectNetwork(ctx) }()
	var err error
	select {
	case err = <-left:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err == nil {
		return nil
	}
	n.logger.WarnContext(ctx, "node.factory_reset.wifi_not_left", slog.Any("err", err))
	return fmt.Errorf("node: factory reset: %w: %w", ErrWiFiNotLeft, err)
}

// wifiConnected re-announces the node's DNS-SD records after a successful
// join of the Wi-Fi NetworkCommissioning server's driver
// (mattercore.WiFiNetworkCommissioningConfig.OnConnected) instead of
// waiting for the responder's interface check. The rejoin at [Node.Start]
// runs it too; that rejoin starts before the start sequence publishes the
// fabrics' operational records (startLocked), so there the trigger usually
// finds nothing published yet and the records go out right after it. A rejoin
// that outlasted Start's context finds them and announces them. Mirrors
// matter.js
// examples/device-onoff-advanced/src/cluster/DummyWifiNetworkCommissioningServer.ts:132-133
// at 2fc8945be ("Announce operational in IP network",
// `this.env.get(DeviceAdvertiser).restartAdvertisement()` after its
// connect).
func (n *Node) wifiConnected(ctx context.Context) {
	n.TriggerReannounce(ctx)
}

// wifiDriver is [Network].WiFi's Driver as the node hands it to the Wi-Fi
// NetworkCommissioning server: the host's own, unwrapped, so the server
// finds every optional port the driver has — the link watch and the
// disconnect a wrapper hid before; nil without one.
func (n *Node) wifiDriver() contract.WiFiDriver {
	if w := n.cfg.Network.WiFi; w != nil && w.Driver != nil {
		return w.Driver
	}
	return nil
}
