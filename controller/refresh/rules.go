// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh

import (
	"time"

	generaldiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	threaddiagdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// settle is the time until the first round of a rule that is in no hurry: a
// controller has connected its nodes by then (matterjs-server
// packages/ws-controller/src/controller/ThreadDetailsPoller.ts:32-34 of
// matterjs-server at 9df552b).
const settle = 6 * time.Minute

// ThreadTables reads the neighbour table, the route table and the network
// interfaces of every Thread node once a day, for a graph of the mesh
// (controller/topology) that does not age. A node on another network is left
// out, and so is a table it does not serve.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/ThreadDetailsPoller.ts:36-42
// at 9df552b (threadDetailPaths).
func ThreadTables() Rule {
	paths := []client.AttributePath{
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrNeighborTable),
		client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrRouteTable),
		client.AttributeAt(0, generaldiagdef.ClusterID, generaldiagdef.AttrNetworkInterfaces),
	}
	return Rule{Name: "thread tables", Interval: 24 * time.Hour, First: settle, Select: func(n *client.Node) (out []client.AttributePath) {
		root := n.Endpoint(0)
		if c := root.Cluster(netcommdef.ClusterID); c == nil || netcommdef.Feature(c.FeatureMap())&netcommdef.FeatureThreadNetworkInterface == 0 {
			return nil
		}
		for _, p := range paths {
			if _, ok := root.Cluster(p.Cluster).Value(p.Attribute); ok {
				out = append(out, p)
			}
		}
		return out
	}}
}

// ChangesOmitted reads, once per every, those attributes of the named clusters
// whose changes the Matter model leaves out of reports (the changes-omitted
// quality): counters of the diagnostics clusters for the most part. It
// selects what a node has, on each of its endpoints. Without a cluster it
// selects nothing: there is no default, as some of these clusters have
// dozens of such attributes.
func ChangesOmitted(every time.Duration, clusters ...datatype.ClusterID) Rule {
	return Rule{Name: "changes omitted", Interval: every, First: settle, Select: func(n *client.Node) (out []client.AttributePath) {
		for _, ep := range n.Endpoints() {
			for _, id := range clusters {
				c := ep.Cluster(id)
				if c == nil {
					continue
				}
				for _, attr := range c.AttributeList() {
					if schema.AttributeChangesOmitted(id, attr) {
						out = append(out, client.AttributeAt(ep.Number(), id, attr))
					}
				}
			}
		}
		return out
	}}
}
