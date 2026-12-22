// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// nodeHooks are a test's observers of every node of a registry, one field
// per event; observeHooks registers the fields that are set.
type nodeHooks struct {
	EndpointInstalled           func(ep *client.Endpoint)
	ClusterInstalled            func(ep *client.Endpoint, c *client.Cluster)
	ClusterReplaced             func(ep *client.Endpoint, c *client.Cluster)
	ClusterDeleted              func(ep *client.Endpoint, c *client.Cluster)
	Changed                     func()
	ConnectionStateChanged      func(s client.ConnectionState)
	SubscriptionStatusChanged   func(active bool)
	SubscriptionAlive           func()
	Event                       func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e client.EventData, value any)
	Seeded                      func()
	Decommissioned              func()
	Deleted                     func()
	Commissioned                func()
	ConfigurationVersionChanged func(ep *client.Endpoint)
}

// observeHooks registers h on every node of r.
func observeHooks(r *client.Registry, h nodeHooks) {
	sig := func(fn func()) func(context.Context, *client.Node) {
		if fn == nil {
			return nil
		}
		return func(context.Context, *client.Node) { fn() }
	}
	if h.EndpointInstalled != nil {
		r.OnNodeEndpointInstalled(func(_ context.Context, _ *client.Node, ep *client.Endpoint) { h.EndpointInstalled(ep) })
	}
	for _, c := range []struct {
		fn  func(*client.Endpoint, *client.Cluster)
		reg func(func(context.Context, *client.Node, *client.Endpoint, *client.Cluster)) func()
	}{{h.ClusterInstalled, r.OnNodeClusterInstalled}, {h.ClusterReplaced, r.OnNodeClusterReplaced}, {h.ClusterDeleted, r.OnNodeClusterDeleted}} {
		if fn := c.fn; fn != nil {
			c.reg(func(_ context.Context, _ *client.Node, ep *client.Endpoint, cl *client.Cluster) { fn(ep, cl) })
		}
	}
	r.OnNodeChanged(sig(h.Changed))
	if h.ConnectionStateChanged != nil {
		r.OnNodeConnectionStateChanged(func(_ context.Context, _ *client.Node, s client.ConnectionState) { h.ConnectionStateChanged(s) })
	}
	if h.SubscriptionStatusChanged != nil {
		r.OnNodeSubscriptionStatusChanged(func(_ context.Context, _ *client.Node, a bool) { h.SubscriptionStatusChanged(a) })
	}
	r.OnNodeSubscriptionAlive(sig(h.SubscriptionAlive))
	if h.Event != nil {
		r.OnNodeEvent(func(_ context.Context, _ *client.Node, e client.RecordedEvent) {
			h.Event(e.Path.Endpoint, e.Path.Cluster, e.Path.Event, e.EventData, e.Decoded)
		})
	}
	r.OnNodeSeeded(sig(h.Seeded))
	r.OnNodeDecommissioned(sig(h.Decommissioned))
	r.OnNodeDeleted(sig(h.Deleted))
	r.OnNodeCommissioned(sig(h.Commissioned))
	if h.ConfigurationVersionChanged != nil {
		r.OnNodeConfigurationVersionChanged(func(_ context.Context, _ *client.Node, ep *client.Endpoint) { h.ConfigurationVersionChanged(ep) })
	}
}

// pendingHooks are the hooks a scripted registry's configuration edit
// asked for (withHooks), registered once the registry is built.
var pendingHooks sync.Map // *client.RegistryConfig → nodeHooks

// withHooks asks the scripted registry built from c to register h
// (newScriptedRegistry).
func withHooks(c *client.RegistryConfig, h nodeHooks) { pendingHooks.Store(c, h) }

// takeHooks registers on r the hooks asked for c.
func takeHooks(c *client.RegistryConfig, r *client.Registry) {
	if v, ok := pendingHooks.LoadAndDelete(c); ok {
		h, _ := v.(nodeHooks)
		observeHooks(r, h)
	}
}
