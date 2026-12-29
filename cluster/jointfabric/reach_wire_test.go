// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jointfabric_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/jointfabric"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// selfAnchored is the device kit's TrustAnchors port on jcm.SelfAnchored:
// the site's fabrics are self-minted, so the vendor id is anchored at the
// commissioner's own root, an explicit opt-in. The verification's ctx
// carries that root to it.
type selfAnchored struct{}

func (selfAnchored) LookupTrustAnchor(ctx context.Context, vendorID datatype.VendorID, subjectKeyID []byte) ([]byte, error) {
	return jcm.SelfAnchored(ctx, vendorID, subjectKeyID)
}

// The node's CommissionerReach: an administrator of the kit whose
// declaration names no reach announces itself to another one, whose node
// reads the announcer back over its own client stack — the
// AdministratorFabricIndex, Fabrics, TrustedRootCertificates and NOCs —
// and has it sign the Vendor ID Verification, as connectedhomeip's
// JCMCommissionee does over the invoking session
// (ReadAdminFabricIndexAttribute to ReadAdminNOCsAttribute,
// JCMCommissionee.cpp:46-69 at 043d5633;
// PerformVendorIdVerification, JCMCommissionee.cpp:304-329 at 043d5633).
// Without the announcer's grant the reads fail and the announcement
// answers FAILURE.
func TestAnnounceThroughTheNodesCommissionerReach(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	kit := func(key string) (*device.JointFabricAdministrator, *jointfabric.Administrator) {
		jfa, err := device.NewJointFabricAdministrator(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key},
			dsdef.Declare{Sync: nopSync{}}, jfadef.Declare{AdministratorPort: newKeyPort(t), TrustAnchors: selfAnchored{}})
		if err != nil {
			t.Fatal(err)
		}
		admin, _ := jfa.Server(jfadef.ClusterID).(*jointfabric.Administrator)
		return jfa, admin
	}
	withClient := func(cfg *node.Config) { cfg.Client = &node.ClientConfig{} }
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clock.System{}})
	announcerKit, announcerAdmin := kit("announcer")
	targetKit, targetAdmin := kit("target")
	announcer := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{announcerKit}, Configure: withClient})
	target := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{targetKit}, Configure: withClient})

	// Fabric B: the announcer is its administrator (the administrator and
	// anchor CATs on its NOC, an ICAC), the target an ordinary member.
	b := site.AddController(fabrictest.ControllerOptions{FabricID: 0x0B, VendorID: 0xFFF2, IntermediateCA: true})
	pairA, err := b.Commission(ctx, announcer, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) { o.CATs = []uint32{adminCAT, anchorCAT} }})
	if err != nil {
		t.Fatalf("commission the announcer: %v", err)
	}
	pairT, err := b.Commission(ctx, target, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatalf("commission the target: %v", err)
	}
	if err := site.Eventually(ctx, "the announcer's administrator fabric", func() bool {
		idx, _ := announcerAdmin.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), jfadef.AttrAdministratorFabricIndex)
		i, ok := idx.(datatype.FabricIndex)
		return ok && i != 0
	}); err != nil {
		t.Fatal(err)
	}
	grant := func(d *fabrictest.Device, subjects ...uint64) {
		t.Helper()
		if err := d.Node().Store().ReplaceACL(ctx, 1, []store.ACLEntry{{
			FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE,
			Subjects: append([]uint64{uint64(b.Fabric().RootNodeID)}, subjects...),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	announcerEP, ok := announcer.EndpointOf("announcer")
	if !ok {
		t.Fatal("no announcer endpoint")
	}
	targetEP, ok := target.EndpointOf("target")
	if !ok {
		t.Fatal("no target endpoint")
	}
	announce := func() contract.Status {
		t.Helper()
		var status contract.Status
		err := site.Run(ctx, func(ctx context.Context) error {
			p, err := announcer.Node().Peers().For(exchange.PeerAddress{FabricIndex: 1, NodeID: pairT.Address.NodeID})
			if err != nil {
				return err
			}
			if _, err := p.Connect(ctx, peer.ConnectOptions{}); err != nil {
				return err
			}
			res, err := interaction.ForPeer(p, interaction.Config{}).Invoke(ctx,
				targetEP, jfadef.AnnounceJointFabricAdministratorRequest{EndpointId: announcerEP}, interaction.InvokeOptions{})
			status = res.Status
			if err != nil && status == contract.StatusSuccess {
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return status
	}

	// The target may be invoked by the announcer; the announcer does not
	// yet let the target read it.
	grant(target, uint64(pairA.Address.NodeID))
	if got := announce(); got != contract.StatusFailure {
		t.Fatalf("announcement without the announcer's grant answered %v, want Failure", got)
	}
	grant(announcer, uint64(pairT.Address.NodeID))
	if got := announce(); got != contract.StatusSuccess {
		t.Fatalf("announcement answered %v, want Success", got)
	}
	if got := targetAdmin.VIDVerifiedFabric(); got != 1 {
		t.Errorf("VID verified for fabric %d, want 1", got)
	}
}
