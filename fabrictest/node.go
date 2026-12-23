// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller/client"
)

// Discover finds the commissionable devices id selects on the site's
// DNS-SD answers until the first one is found or timeout passes on the
// site's clock — matter.js Peers.discover({ timeout })
// (node/client/Peers.ts:210-212, a ContinuousDiscovery) as far as one
// result goes. With a fake site clock it runs under [Site.Run]; a search
// that finds nothing returns an empty slice.
func (c *Controller) Discover(ctx context.Context, id discovery.Identifier, timeout time.Duration) ([]client.Device, error) {
	c.mu.RLock()
	names := c.stack.Names
	c.mu.RUnlock()
	s := discovery.NewScanner(names)
	defer s.Close()
	found, err := runValue(ctx, c.site, func(ctx context.Context) ([]client.Device, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		t := c.site.clk.AfterFunc(timeout, cancel)
		defer t.Stop()
		var found []client.Device
		_, err := s.FindCommissionable(ctx, id, func(_ context.Context, d client.Device) {
			found = append(found, d)
			cancel()
		})
		return found, err
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return found, err
	}
	return found, nil
}

// commissionDiscoveryTimeout is CommissioningDiscovery's default timeout,
// the spec's minimum commissioning window
// (behavior/system/controller/discovery/CommissioningDiscovery.ts:41-46).
const commissionDiscoveryTimeout = 3 * time.Minute

// CommissionNode commissions d through the controller's client node
// registry — matter.js controller.peers.commission({ passcode,
// discriminator }) (node/client/Peers.ts:217-219 at effbe2151, a
// CommissioningDiscovery) as MockSite.addCommissionedPair runs it, there
// with a timeout of 90 s (mock-site.ts:169-172), here with the discovery's
// default: the device is discovered by its
// long discriminator, the registry's node for it (client.Registry.ForDevice)
// is commissioned (client.Registry.Commission) with d's passcode unless o
// names one, and started. As [Controller.Commission], it returns only once
// d lists the CASE session the commissioning established, the wait bounded
// by ctx. With a fake site clock it runs under [Site.Run] and the wait
// under [Site.Eventually].
func (c *Controller) CommissionNode(ctx context.Context, d *Device, o client.CommissionOptions) (*client.Node, error) {
	found, err := c.Discover(ctx, discovery.ByLongDiscriminator(d.Discriminator()), commissionDiscoveryTimeout)
	if err != nil {
		return nil, fmt.Errorf("fabrictest: discover device %d: %w", d.index, err)
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("fabrictest: device %d was not discovered", d.index)
	}
	reg := c.Registry()
	n, err := reg.ForDevice(ctx, found[0], "")
	if err != nil {
		return nil, err
	}
	if o.Passcode == 0 {
		o.Passcode = d.Passcode()
	}
	if err := c.site.Run(ctx, func(ctx context.Context) error { return reg.Commission(ctx, n, o) }); err != nil {
		return n, fmt.Errorf("fabrictest: commission device %d: %w", d.index, err)
	}
	addr, ok := n.PeerAddress()
	if !ok {
		return n, fmt.Errorf("fabrictest: commission device %d: the node has no peer address", d.index)
	}
	if err := c.awaitDeviceSession(ctx, d, addr.NodeID); err != nil {
		return n, fmt.Errorf("fabrictest: commission device %d: %w", d.index, err)
	}
	return n, nil
}
