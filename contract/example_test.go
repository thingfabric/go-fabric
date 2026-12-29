// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// counter is a host's own cluster server: a manufacturer-specific cluster
// (vendor 0xFFF1, the CSA test vendor) with one attribute, Count, and one
// command, Increment. The bridge encodes and decodes the TLV; the server
// works in Go values.
type counter struct {
	mu    sync.Mutex
	count uint32
}

const (
	counterCluster datatype.ClusterID   = 0xFFF1_FC00
	attrCount      datatype.AttributeID = 0x0000
	cmdIncrement   datatype.CommandID   = 0x00
)

var _ contract.ClusterServer = (*counter)(nil)

// MatterDescribe states the cluster, its attribute and its command.
func (c *counter) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:               counterCluster,
		Attributes:       []datatype.AttributeID{attrCount},
		AcceptedCommands: []datatype.CommandID{cmdIncrement},
	}
}

// MatterRead answers from memory: Count, and the two global attributes a
// server reads itself.
func (c *counter) MatterRead(_ context.Context, id datatype.AttributeID) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch id {
	case attrCount:
		return c.count, true
	case 0xFFFC: // FeatureMap
		return uint32(0), true
	case 0xFFFD: // ClusterRevision
		return uint16(1), true
	}
	return nil, false
}

// MatterWrite refuses every write: Count is read-only.
func (c *counter) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, errors.New("counter: read-only")
}

// MatterInvoke runs Increment; it answers status only (no response).
func (c *counter) MatterInvoke(_ context.Context, id datatype.CommandID, _ any) (any, error) {
	if id != cmdIncrement {
		return nil, fmt.Errorf("counter: command %d", id)
	}
	c.mu.Lock()
	c.count++
	c.mu.Unlock()
	return nil, nil
}

// Example implements contract.ClusterServer for a cluster of the host's own
// and mounts it on a device with device.HostServer, as a host does for a
// cluster without a generated package. The calls below are the ones the
// bridge's dispatcher makes for a controller's invoke and read; a node's
// own read carries contract.InternalSubject.
func Example() {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	c := &counter{}
	if _, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light-1"), Name: "Desk lamp"},
		device.HostServer(c)); err != nil {
		fmt.Println(err)
		return
	}

	for range 2 {
		if _, err := c.MatterInvoke(ctx, cmdIncrement, nil); err != nil {
			fmt.Println(err)
			return
		}
	}
	v, ok := c.MatterRead(ctx, attrCount)
	fmt.Println("Count:", v, ok)
	_, ok = c.MatterRead(ctx, 0x0001)
	fmt.Println("attribute 1 served:", ok)
	// Output:
	// Count: 2 true
	// attribute 1 served: false
}
