// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/ServerNodeTest.ts at effbe2151:
// the server node end to end — commissioning, its timeout, decommissioning
// and recommissioning, a second fabric and the removal of the first with its
// fabric-scoped data, persisted values across a restart, and the Aggregator's
// composition.
//
// matter.js drives a MockServerNode through CommissioningHelper
// (packages/node/src/testing/node-helpers.ts:181) on mocked exchanges; the
// port commissions over the wire on fabrictest, a second fabric by a second
// controller after the device opened a window (Device.OpenWindow), and reads
// the device's fabric-scoped state locally — the node's fabrics, its ACL
// store, its event log — as matter.js reads node.state. Most of the file's
// other cases test the matter.js node runtime (lifecycle events, storage
// locks, behavior crashes, endpoint-number presets, the controller's factory
// reset of peers and CA material) and are listed missing in the register
// with their reason.
package node_test

import (
	"context"
	"net"
	"reflect"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
)

// removeFabricFields is OperationalCredentials.RemoveFabric's request.
type removeFabricFields struct{ fabricIndex datatype.FabricIndex }

func (r removeFabricFields) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.fabricIndex))
	_ = enc.EndContainer()
}

// armFailSafeFields is GeneralCommissioning.ArmFailSafe's request.
type armFailSafeFields struct {
	expiry     uint16
	breadcrumb uint64
}

func (a armFailSafeFields) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(a.expiry))
	enc.PutUint(tlv.ContextTag(1), a.breadcrumb)
	_ = enc.EndContainer()
}

const (
	gencommClusterID       datatype.ClusterID = 0x0030
	opCredsClusterID       datatype.ClusterID = 0x003E
	opCredsCmdRemoveFabric datatype.CommandID = 0x0A
)

// fabricIndexOf is the device's index of the pair's fabric.
func fabricIndexOf(t *testing.T, p *fabrictest.Pair) datatype.FabricIndex {
	t.Helper()
	fabrics, err := p.Device.Node().FabricInfos(parityCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fabrics {
		if f.NodeID == p.Address.NodeID && f.FabricID == p.Controller.Fabric().FabricID {
			return f.FabricIndex
		}
	}
	t.Fatalf("the device holds no fabric of controller %d", p.Controller.Index())
	return 0
}

// secondFabric commissions p's device onto a second controller's fabric.
func secondFabric(t *testing.T, site *fabrictest.Site, p *fabrictest.Pair) *fabrictest.Pair {
	t.Helper()
	ctx := parityCtx(t)
	if err := p.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	p2, err := site.AddController(fabrictest.ControllerOptions{FabricID: 2, NodeID: 0x2222}).Commission(ctx, p.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return p2
}

// eventsOfFabric counts the device's events whose payload carries the
// fabric index, matter.js's occurrencesPerFabric.
func eventsOfFabric(n *node.Node, fabricIndex datatype.FabricIndex, skip func(cluster datatype.ClusterID, event datatype.EventID) bool) int {
	count := 0
	for _, rec := range n.Bridge().EventLog().Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0) {
		if skip != nil && skip(rec.Cluster, rec.EventID) {
			continue
		}
		v := reflect.ValueOf(rec.Payload)
		for v.Kind() == reflect.Pointer && !v.IsNil() {
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			continue
		}
		if f := v.FieldByName("FabricIndex"); f.IsValid() && f.CanUint() && f.Uint() == uint64(fabricIndex) {
			count++
		}
	}
	return count
}

func TestServerNodeParity(t *testing.T) {
	t.Parallel()

	t.Run("commissions", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		p := site.CommissionedPair(fabrictest.PairOptions{})
		if err := p.Device.Stop(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("times out commissioning", func(t *testing.T) {
		t.Parallel()
		// CommissioningHelper.almostCommission: AddNOC, no
		// CommissioningComplete — the flow stopped at its transition.
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		ctx := parityCtx(t)
		if err := site.Run(ctx, func(ctx context.Context) error {
			_, err := u.Controller.Commissioner().Commission(ctx, commissioner.Options{
				Fabric: u.Controller.Fabric(), Passcode: u.Device.Passcode(), Addresses: []*net.UDPAddr{u.Device.Addr()},
				OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged},
				FinalizeCommissioning: func(context.Context, exchange.PeerAddress, *discovery.Device, *sessionparams.Parameters) error {
					return nil
				},
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		fabrics := func() int {
			f, err := u.Device.Node().FabricInfos(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return len(f)
		}
		if n := fabrics(); n != 1 {
			t.Fatalf("%d commissioned fabrics after AddNOC, want 1", n)
		}
		// The fail-safe the commissioner armed: the device's own
		// FailSafeExpiryLengthSeconds (900 s), where matter.js's helper arms
		// FAILSAFE_LENGTH_S (60 s).
		if err := site.Step(ctx, 16*time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := site.Eventually(ctx, "the fabric rolled back", func() bool { return fabrics() == 0 }); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("decommissions and recommissions", func(t *testing.T) {
		t.Parallel()
		// The site's debug log is kept for a failure: the second
		// commissioning failed on CI (#721, "expected message missing after
		// 11.229s") with nothing logged; the kept log of a reproduction
		// showed its PBKDFParamRequest meeting the reopened window before
		// the node attached its PASE acceptor ("PASE handler not wired"),
		// which the bridge now waits for (Bridge.awaitPaseAcceptorOfOpening).
		site := loggedSite(t)
		p := site.CommissionedPair(fabrictest.PairOptions{})
		ctx := parityCtx(t)
		idx := fabricIndexOf(t, p)
		if _, err := fabrictest.Invoke(ctx, p, cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Cluster, Command: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Command, Fields: removeFabricFields{idx}}); err != nil {
			t.Logf("RemoveFabric answered %v (the session goes with the fabric)", err)
		}
		if err := site.Eventually(ctx, "the node decommissioned", func() bool {
			f, err := p.Device.Node().FabricInfos(ctx)
			return err == nil && len(f) == 0
		}); err != nil {
			t.Fatal(err)
		}
		// The node opens its own window again once the last fabric left
		// (node.reopenIfDecommissioned), so a controller commissions it
		// anew.
		window := p.Device.Node().Bridge().CommissioningWindow()
		if err := site.Eventually(ctx, "the node's window open again", func() bool { return window.IsOpen(ctx) }); err != nil {
			t.Fatal(err)
		}
		again, err := p.Controller.Commission(ctx, p.Device, fabrictest.CommissionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fabrictest.Read(ctx, again, attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("commissions twice", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		p := site.CommissionedPair(fabrictest.PairOptions{})
		p2 := secondFabric(t, site, p)
		ctx := parityCtx(t)
		f, err := p.Device.Node().FabricInfos(ctx)
		if err != nil || len(f) != 2 {
			t.Fatalf("fabrics %+v, %v, want 2", f, err)
		}
		if fabricIndexOf(t, p2) != 2 {
			t.Fatalf("the second fabric has index %d, want 2", fabricIndexOf(t, p2))
		}
		// CommissionedFabrics (0x0003) and Fabrics (0x0001), read
		// unfiltered.
		r, err := fabrictest.ReadWith(ctx, p2, interactionRead(true, attrPath(0, opCredsClusterID, 0x0003), attrPath(0, opCredsClusterID, 0x0001), attrPath(0, opCredsClusterID, 0x0000)))
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := r.Value(0, opCredsClusterID, 0x0003); v.El.Uint != 2 {
			t.Fatalf("CommissionedFabrics %v, want 2", v.El.Uint)
		}
		if n, _ := listLen(r, 0, opCredsClusterID, 0x0001); n != 2 {
			t.Fatalf("%d Fabrics, want 2", n)
		}
		if n, _ := listLen(r, 0, opCredsClusterID, 0x0000); n != 2 {
			t.Fatalf("%d NOCs, want 2", n)
		}
	})

	t.Run("commissions twice and removes first including fabric scoped data", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		p := site.CommissionedPair(fabrictest.PairOptions{})
		p2 := secondFabric(t, site, p)
		ctx := parityCtx(t)
		n := p.Device.Node()
		aclOf := func(idx uint8) int {
			acl, err := n.Store().ListACL(ctx, datatype.FabricIndex(idx))
			if err != nil {
				t.Fatal(err)
			}
			return len(acl)
		}
		first, second := fabricIndexOf(t, p), fabricIndexOf(t, p2)
		if aclOf(uint8(first)) != 1 || aclOf(uint8(second)) != 1 {
			t.Fatalf("ACL entries %d, %d, want 1 each", aclOf(uint8(first)), aclOf(uint8(second)))
		}
		leave := func(cluster datatype.ClusterID, event datatype.EventID) bool {
			return cluster == basicinfo.ClusterID && event == basicinfo.EventLeave
		}
		if a, b := eventsOfFabric(n, first, leave), eventsOfFabric(n, second, leave); a != 1 || b != 1 {
			t.Fatalf("fabric-scoped events %d, %d, want 1 each", a, b)
		}
		if _, err := fabrictest.Invoke(ctx, p, cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Cluster, Command: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Command, Fields: removeFabricFields{first}}); err != nil {
			t.Logf("RemoveFabric answered %v", err)
		}
		if err := site.Eventually(ctx, "the first fabric removed", func() bool {
			f, err := n.FabricInfos(ctx)
			return err == nil && len(f) == 1 && f[0].FabricIndex == second
		}); err != nil {
			t.Fatal(err)
		}
		if aclOf(uint8(first)) != 0 || aclOf(uint8(second)) != 1 {
			t.Fatalf("ACL entries %d, %d after the removal, want 0 and 1", aclOf(uint8(first)), aclOf(uint8(second)))
		}
		if a, b := eventsOfFabric(n, first, leave), eventsOfFabric(n, second, leave); a != 0 || b != 1 {
			t.Fatalf("fabric-scoped events %d, %d after the removal, want 0 and 1", a, b)
		}
	})

	t.Run("removes a fabric while another session holds the fail-safe", func(t *testing.T) {
		t.Parallel()
		t.Run("stays commissioned when another fabric remains", func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			p := site.CommissionedPair(fabrictest.PairOptions{})
			p2 := secondFabric(t, site, p)
			ctx := parityCtx(t)
			// The second fabric's session arms the fail-safe
			// (FAILSAFE_LENGTH_S, node-helpers.ts:104).
			if _, err := fabrictest.Invoke(ctx, p2, cmdPath(0, gencommClusterID, 0x00).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, gencommClusterID, 0x00).Cluster, Command: cmdPath(0, gencommClusterID, 0x00).Command, Fields: armFailSafeFields{60, 1}}); err != nil {
				t.Fatal(err)
			}
			first := fabricIndexOf(t, p)
			if _, err := fabrictest.Invoke(ctx, p, cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Cluster, Command: cmdPath(0, opCredsClusterID, opCredsCmdRemoveFabric).Command, Fields: removeFabricFields{first}}); err != nil {
				t.Logf("RemoveFabric answered %v", err)
			}
			if err := site.Eventually(ctx, "the first fabric removed", func() bool {
				f, err := p.Device.Node().FabricInfos(ctx)
				return err == nil && len(f) == 1
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := fabrictest.Read(ctx, p2, attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil {
				t.Fatalf("the remaining fabric reads: %v", err)
			}
		})
	})

	t.Run("restores persisted attribute values after restart", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		p := site.CommissionedPair(fabrictest.PairOptions{})
		ctx := parityCtx(t)
		label := attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)
		if err := fabrictest.Write(ctx, p, label, strVal("persisted label")); err != nil {
			t.Fatal(err)
		}
		if err := p.Device.Restart(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := fabrictestseam.PairOf(p).Connect(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := fabrictest.Read(ctx, p, label)
		if err != nil || got.Value.El.String != "persisted label" {
			t.Fatalf("NodeLabel after the restart %+v, %v", got, err)
		}
	})

	t.Run("properly deploys aggregator", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		light := newLight(t, site, "light:1")
		p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
		ctx := parityCtx(t)
		lightEP, _ := p.Device.EndpointOf("light:1")
		parts := func(ep datatype.EndpointNumber) []uint64 {
			d, err := fabrictest.Read(ctx, p, attrPath(ep, descriptor.ClusterID, descriptor.AttrPartsList))
			if err != nil {
				t.Fatal(err)
			}
			out := make([]uint64, 0, len(d.Value.Children))
			for _, c := range d.Value.Children {
				out = append(out, c.El.Uint)
			}
			return out
		}
		const aggregator = 1
		if got := parts(0); !slices.Equal(got, []uint64{aggregator, uint64(lightEP)}) {
			t.Fatalf("root PartsList %v, want [1 %d]", got, lightEP)
		}
		if got := parts(aggregator); !slices.Equal(got, []uint64{uint64(lightEP)}) {
			t.Fatalf("Aggregator PartsList %v, want [%d]", got, lightEP)
		}
		d, err := fabrictest.Read(ctx, p, attrPath(lightEP, descriptor.ClusterID, descriptor.AttrServerList))
		if err != nil {
			t.Fatal(err)
		}
		servers := make([]uint64, 0, len(d.Value.Children))
		for _, c := range d.Value.Children {
			servers = append(servers, c.El.Uint)
		}
		// matter.js: [3, 4, 6, 98, 29]; the bridged light adds
		// BridgedDeviceBasicInformation (57).
		for _, want := range []uint64{3, 4, 6, 98, 29, 57} {
			if !slices.Contains(servers, want) {
				t.Fatalf("light ServerList %v lacks %d", servers, want)
			}
		}
		if len(servers) != 6 {
			t.Fatalf("light ServerList %v, want the six", servers)
		}
	})
}

// interactionRead is a read request of paths, unfiltered when all.
func interactionRead(all bool, paths ...im.ConcreteAttributePath) interaction.ReadRequest {
	return interaction.ReadRequest{Attributes: paths, NoFabricFilter: all}
}
