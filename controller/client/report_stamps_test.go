// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"testing"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/im"
)

// TestReadReturnsWhatTheImageLeavesOut: a subscription report arrives between
// a read's request and its answer. The image keeps the report's value, the
// caller gets the answer as the device sent it.
func TestReadReturnsWhatTheImageLeavesOut(t *testing.T) {
	t.Parallel()
	sr := newScriptedNode(t, client.NodeConfig{ID: "n", Store: &client.MemoryStore{}})
	n := sr.node
	client.ApplyBridge(n, 1)
	type result struct {
		rep *client.Report
		err error
	}
	read := make(chan result, 1)
	go func() {
		rep, err := n.Read(context.Background(), client.ReadRequest{Attributes: []im.ConcreteAttributePath{attrPath(2, onoff.ClusterID, 0)}})
		read <- result{rep, err}
	}()
	m := sr.next(t)
	client.ApplyReported(n, 2, onoff.ClusterID, tlvNode(uintNode(2)), 20)
	sr.reply(t, m, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, []im.AttributeReport{value(2, onoff.ClusterID, 0, 19, tlvNode(uintNode(1)))}))
	r := <-read
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.rep.Attributes) != 1 || r.rep.Attributes[0].Value.El.Uint != 1 {
		t.Errorf("the caller got %+v, want the device's answer 1", r.rep.Attributes)
	}
	if v, _ := n.Endpoint(2).Cluster(onoff.ClusterID).Value(0); v.El.Uint != 2 {
		t.Errorf("the image holds %d, want the report's 2", v.El.Uint)
	}
}

// TestReadHeldForASleepingNodeCountsFromItsRequest: a report that comes while
// a read waits for the node to wake is older than the read's answer, which
// therefore reaches the image.
func TestReadHeldForASleepingNodeCountsFromItsRequest(t *testing.T) {
	p := registeredLITPair(t)
	path := client.AttributeAt(0, basicinfo.ClusterID, 0)
	read := p.readAsync(parityCtx(t), client.ReadRequest{Attributes: []client.AttributePath{path}})
	p.settle(t)
	select {
	case err := <-read:
		t.Fatalf("the read was not held: %v", err)
	default:
	}
	const reported = 9999
	client.ApplyReported(p.node, 0, basicinfo.ClusterID, tlvNode(uintNode(reported)), 1)
	p.wakeDevice(t)
	var err error
	p.eventually(t, "the held read", func() bool {
		select {
		case err = <-read:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.node.Endpoint(0).Cluster(basicinfo.ClusterID).Value(0); v.El.Uint == reported {
		t.Error("the image kept the report from before the request")
	}
}
