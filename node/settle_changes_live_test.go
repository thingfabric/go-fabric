// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// settlingCover says when a request begins to wait for its change to be told.
type settlingCover struct {
	*cover.WindowCoveringServer
	waits chan struct{}
	once  *sync.Once
}

func (c settlingCover) SettleChanges(ctx context.Context) {
	c.once.Do(func() { close(c.waits) })
	c.WindowCoveringServer.SettleChanges(ctx)
}

// TestAListenerMayReassembleWhileARequestWaits: a host's change of a covering is
// heard by a listener that adds an endpoint to the running node, while a
// controller's command on the same covering waits for its own change to be told.
// Neither waits for the other: the endpoint is added, then the command answered,
// and the cluster's version has advanced once for the host's change and once for
// all the command changed.
func TestAListenerMayReassembleWhileARequestWaits(t *testing.T) {
	t.Parallel()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	held := settlingCover{srv, make(chan struct{}), new(sync.Once)}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("cover", device.WindowCoveringID, held)},
	}})
	ep, ok := p.Device.EndpointOf("cover")
	if !ok {
		t.Fatal("the covering has no endpoint")
	}
	ctx := observeContext(t)
	version := func() datatype.DataVersion {
		t.Helper()
		got, err := fabrictest.Read(ctx, p, client.AttributeAt(ep, wcdef.ClusterID, wcdef.AttrOperationalStatus))
		if err != nil || got.DataVersion == nil {
			t.Fatalf("read the data version: %+v, %v", got, err)
		}
		return *got.DataVersion
	}
	before := version()
	listening := make(chan struct{})
	added := make(chan error, 1)
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if _, ok := c.Value(wcdef.AttrOperationalStatus); !ok {
			return
		}
		close(listening)
		select {
		case <-held.waits:
		case <-ctx.Done():
		}
		added <- p.Device.Node().Aggregator().Add(ctx, fabrictest.Endpoint("lamp", device.OnOffLightID))
	})()
	var host sync.WaitGroup
	host.Go(func() { srv.SetOperationalStatus(ctx, 5) })
	<-listening
	if _, err := fabrictest.Invoke(ctx, p, ep, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 4000}); err != nil {
		t.Errorf("the command: %v", err)
	}
	host.Wait()
	select {
	case err := <-added:
		if err != nil {
			t.Errorf("the listener's Add: %v", err)
		}
	default:
		t.Error("the command was answered before the listener returned")
	}
	if _, ok := p.Device.EndpointOf("lamp"); !ok {
		t.Error("the endpoint the listener added is not served")
	}
	if d := version() - before; d != 2 {
		t.Errorf("the version advanced %d times, want once for the host's change and once for the command's", d)
	}
}
