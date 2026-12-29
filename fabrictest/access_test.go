// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

func TestPairGrant(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	if err := site.UncommissionedPair(fabrictest.PairOptions{}).Grant(ctx, datatype.PrivilegeView); !errors.Is(err, fabrictest.ErrNotCommissioned) {
		t.Fatalf("Grant on an uncommissioned pair: %v", err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{})
	if err := p.Grant(ctx, 0); err == nil {
		t.Fatal("Grant of privilege 0")
	}
	label := rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel)
	if err := p.Grant(ctx, datatype.PrivilegeView); err != nil {
		t.Fatal(err)
	}
	if _, err := fabrictest.Read(ctx, p, label); err != nil {
		t.Fatalf("View read: %v", err)
	}
	var se *interaction.StatusError
	if err := fabrictest.Write(ctx, p, label, stringValue("x")); !errors.As(err, &se) || se.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("View write of NodeLabel (Manage): %v", err)
	}
	if err := p.Grant(ctx, datatype.PrivilegeAdminister); err != nil {
		t.Fatal(err)
	}
	if err := fabrictest.Write(ctx, p, label, stringValue("x")); err != nil {
		t.Fatalf("Administer write: %v", err)
	}
}

func TestExchange(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	enc := tlv.NewEncoder()
	im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel)}}.MarshalTLV(enc, versiontest.IM())
	payload, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fabrictestseam.PairOf(site.UncommissionedPair(fabrictest.PairOptions{})).Exchange(ctx, im.OpcodeReadRequest, payload); !errors.Is(err, fabrictest.ErrNotCommissioned) {
		t.Fatalf("Exchange on an uncommissioned pair: %v", err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{})
	msg, err := fabrictestseam.PairOf(p).Exchange(ctx, im.OpcodeReadRequest, payload)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Opcode != im.OpcodeReportData || len(msg.Payload) == 0 {
		t.Fatalf("answer opcode 0x%02x, %d bytes", msg.Opcode, len(msg.Payload))
	}
	// A message the device cannot decode is answered with a StatusResponse.
	msg, err = fabrictestseam.PairOf(p).Exchange(ctx, im.OpcodeReadRequest, []byte{0xAB})
	if err != nil || msg.Opcode != im.OpcodeStatusResponse {
		t.Fatalf("answer to garbage: %+v, %v", msg, err)
	}
}

func TestControllerPASE(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	p, err := u.Controller.PASE(ctx, u.Device)
	if err != nil {
		t.Fatal(err)
	}
	if p.Commissioned() || fabrictestseam.PairOf(p).PASESession() == nil || fabrictestseam.PairOf(p).Interaction() == nil {
		t.Fatalf("PASE pair %+v", p)
	}
	if d, err := fabrictest.Read(ctx, p, rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil || d.Value.El.String == "" {
		t.Fatalf("read over PASE: %+v, %v", d, err)
	}
	if ix, err := fabrictestseam.PairOf(p).Connect(ctx); err != nil || ix != fabrictestseam.PairOf(p).Interaction() {
		t.Fatalf("Connect over PASE: %v", err)
	}
}
