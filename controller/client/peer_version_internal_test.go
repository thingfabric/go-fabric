// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// versionReport reports the SpecificationVersion of a root alone.
func versionReport(v *schema.VersionProfile) *report {
	b := &report{}
	return b.attr(0, basicinformation.ClusterID, basicinformation.AttrSpecificationVersion, uintNode(uint64(v.SpecificationVersion())), 2)
}

// TestOneVersionPerPeer: the node, its image and its interactions have one
// version, the higher of what the peer's BasicInformation and its sessions
// state. It moves with either, and the endpoints on record are described anew
// with the clusters: device type, name, classification and composition. The
// firmware put back takes the version down again, whatever a former session
// stated.
func TestOneVersionPerPeer(t *testing.T) {
	t.Parallel()
	older, newer := versiontest.Profile(), versiontest.Preview()
	for name, stated := range map[string]uint32{"a peer whose session states no version": 0, "one whose session states the newer": newer.SpecificationVersion()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			p, err := h.set.AddKnownPeer(peer.Descriptor{Address: h.fabric.AddressOf(0x77)})
			if err != nil {
				t.Fatal(err)
			}
			ia := interaction.ForPeer(p, interaction.Config{})
			n, err := NewNode(context.Background(), NodeConfig{ID: "n", Store: &MemoryStore{}, Peer: p, Interaction: ia})
			if err != nil {
				t.Fatal(err)
			}
			check := func(when string, want *schema.VersionProfile) {
				t.Helper()
				if n.Version() != want || p.Version() != want || ia.PeerVersion() != want {
					t.Errorf("%s: the node at %s, the peer at %s, its interaction at %s, want %s", when, n.Version().Line(), p.Version().Line(), ia.PeerVersion().Line(), want.Line())
				}
				ep := n.Endpoint(1)
				if ep == nil {
					t.Fatal("no endpoint 1")
				}
				wantName, wantClass, wantComposition := "Unknown#0fff", schema.DeviceClassSimple, schema.CompositionTree
				if def, ok := want.DeviceTypeDefinitionOf(versiontest.PreviewDeviceType); ok {
					wantName, wantClass, wantComposition = versiontest.PreviewDeviceTypeName, def.Classification, def.Composition
				}
				n.mu.RLock()
				composition := n.s.composition[ep]
				n.mu.RUnlock()
				rev, ok := ep.DeviceRevision()
				if ep.Name() != wantName || ep.Classification() != wantClass || composition != wantComposition || ep.DeviceType() != versiontest.PreviewDeviceType || !ok || rev != 1 {
					t.Errorf("%s: endpoint 1 is %q (0x%04X at %d), %v, %v; want %q, %v, %v", when, ep.Name(), ep.DeviceType(), rev, ep.Classification(), composition, wantName, wantClass, wantComposition)
				}
				if root := n.Endpoint(0); root.DeviceType() != rootNodeDeviceType || root.Name() != "RootNode" || root.Classification() != schema.DeviceClassNode {
					t.Errorf("%s: the root is %q (0x%04X), %v", when, root.Name(), root.DeviceType(), root.Classification())
				}
			}
			b := &report{}
			b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID), uint32(basicinformation.ClusterID)}, 1)
			b.cluster(0, basicinformation.ClusterID, 0, map[datatype.AttributeID]spec.Node{basicinformation.AttrSpecificationVersion: uintNode(uint64(older.SpecificationVersion()))})
			b.endpoint(1, []uint64{uint64(versiontest.PreviewDeviceType)}, []uint32{uint32(descriptor.ClusterID)})
			n.apply(wildcard, &b.r, true)
			check("at the older", older)

			if stated != 0 {
				// What a session's parameters state ahead of the attribute.
				if _, err := h.set.AddKnownPeer(peer.Descriptor{Address: p.Address(), ReportedSessionParameters: &sessionparams.Parameters{SpecificationVersion: stated}}); err != nil {
					t.Fatal(err)
				}
				n.describe()
				check("a session at the newer", newer)
			}
			up := versionReport(newer)
			n.apply(wildcard, &up.r, true)
			check("BasicInformation at the newer", newer)
			if up.r.Version != newer {
				t.Errorf("the report that states the newer version is described in %v", up.r.Version)
			}

			down := versionReport(older)
			n.apply(wildcard, &down.r, true)
			check("the older firmware put back", older)
			if down.r.Version != older {
				t.Errorf("the report that states the older version is described in %v", down.r.Version)
			}
			n.describe()
			check("after another session", older)
		})
	}
}
