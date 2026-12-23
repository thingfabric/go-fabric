// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/dcl"
)

// DCLConfig configures the controller's ledger services — matter.js
// DclBehavior's state (packages/node/src/behavior/system/dcl/DclBehavior.ts:159-198
// at effbe2151): the production ledger's URL and the offline switch, which
// keeps every service off the network.
type DCLConfig struct {
	// ProductionURL is the production ledger; "" is dcl.ProductionURL
	// (DclConfig.production).
	ProductionURL string
	// Offline keeps the services off the network (dcl.offline,
	// DclBehavior.ts:186-197 at effbe2151).
	Offline bool
	// VendorStore keeps the vendors the ledger answered across runs; nil
	// keeps them in memory (a dcl.SettingStore over the host's settings,
	// say).
	VendorStore DCLStore
	// VendorUpdateInterval is the vendor refresh's period; 0 is
	// dcl.DefaultVendorUpdateInterval, negative disables it.
	VendorUpdateInterval time.Duration
}

// VendorInfo is the controller's vendor information service, built on the
// first call — matter.js DclBehavior.vendorInfoService (DclBehavior.ts:101-115),
// which creates DclVendorInfoService with the production configuration and
// the node's offline switch: seeded from the DCL snapshot embedded in the
// module (controller/dcl/snapshot), refreshed from the ledger unless
// offline. The first call waits for the first refresh, within its ctx; a
// call meanwhile waits for that one, within its own; a failed refresh is
// logged and leaves the seeded and static vendors. Close closes it
// without waiting for a first refresh in flight; once Close has begun it
// builds none and returns [ErrClosed], and one
// that finishes after is closed.
func (c *Controller) VendorInfo(ctx context.Context) (*VendorInfoService, error) {
	for {
		c.vendorMu.Lock()
		if _, ok := c.open(); !ok {
			c.vendorMu.Unlock()
			return nil, ErrClosed
		}
		if c.vendorInfo != nil {
			svc := c.vendorInfo
			c.vendorMu.Unlock()
			return svc, nil
		}
		building := c.vendorBuilding
		if building == nil {
			break // this call builds; vendorMu stays held until it marked it
		}
		c.vendorMu.Unlock()
		select {
		case <-building:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	building := make(chan struct{})
	c.vendorBuilding = building
	c.vendorMu.Unlock()
	svc, err := c.buildVendorInfo(ctx)
	c.vendorMu.Lock()
	defer c.vendorMu.Unlock()
	c.vendorBuilding = nil
	close(building)
	if err != nil {
		return nil, err
	}
	// Close sets closed before it takes vendorMu to close the service:
	// one built while Close began is closed here, not kept.
	if _, ok := c.open(); !ok {
		svc.Close()
		return nil, ErrClosed
	}
	c.vendorInfo = svc
	return svc, nil
}

// buildVendorInfo builds the service and waits for its first refresh,
// without vendorMu.
func (c *Controller) buildVendorInfo(ctx context.Context) (*VendorInfoService, error) {
	opts := dcl.VendorInfoOptions{
		Client: &dcl.Client{BaseURL: c.dcl.ProductionURL, Logger: c.log}, Store: c.dcl.VendorStore,
		UpdateInterval: c.dcl.VendorUpdateInterval, Offline: c.dcl.Offline, Clock: c.clock, Logger: c.log,
	}
	if s, err := snapshot.Embedded(); s != nil {
		opts.Seed = s.VendorSeed()
	} else if err != nil {
		return nil, fmt.Errorf("controller: DCL snapshot: %w", err)
	}
	return dcl.NewVendorInfoService(ctx, opts)
}

func (c *Controller) closeVendorInfo() {
	c.vendorMu.Lock()
	svc := c.vendorInfo
	c.vendorInfo = nil
	c.vendorMu.Unlock()
	if svc != nil {
		svc.Close()
	}
}
