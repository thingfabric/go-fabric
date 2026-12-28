// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"testing"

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
