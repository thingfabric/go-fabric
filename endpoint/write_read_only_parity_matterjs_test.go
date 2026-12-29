// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// storingServer is a cluster server that refuses nothing: it lists the
// attributes it is given, reads every one of them, carries a DataVersion and
// stores whatever is written. A write to a read-only attribute that reaches
// it is a write the gate let through.
type storingServer struct {
	id      uint32
	attrs   []datatype.AttributeID
	version uint32
	written []uint32
}

func (s *storingServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	if !slices.Contains(s.attrs, attr) {
		return nil, false
	}
	return uint8(0), true
}

// MatterDescribe implements [contract.ClusterServer].
func (s *storingServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Attributes: s.attrs,
		Reportable: s.attrs,
	}
}

func (s *storingServer) MatterDataVersion() datatype.DataVersion {
	return datatype.DataVersion(s.version)
}

func (s *storingServer) MatterWrite(_ context.Context, attr datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	s.written = append(s.written, uint32(attr))
	return []datatype.AttributeID{attr}, nil
}

func (s *storingServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

var (
	_ contract.ClusterServer      = (*storingServer)(nil)
	_ contract.ClusterDataVersion = (*storingServer)(nil)
)

// readOnlyRig mounts one storingServer on the root endpoint and a second
// one for the same cluster on a bare endpoint, behind an access-control
// list with one CASE entry of the given privilege (0 for none).
func readOnlyRig(clusterID datatype.ClusterID, attrs []datatype.AttributeID, priv datatype.Privilege) (d *TopologyDispatcher, root, other *storingServer) {
	root = &storingServer{id: uint32(clusterID), attrs: attrs, version: 7}
	other = &storingServer{id: uint32(clusterID), attrs: attrs, version: 7}
	bare := &Endpoint{Version: versiontest.Profile(), ID: 5}
	bare.PublishClusterServers([]contract.ClusterServer{other})
	d = NewTopologyDispatcher(&Topology{
		Version:   versiontest.Profile(),
		Endpoints: []*Endpoint{rootEndpointWith(root), {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, bare},
		VendorID:  0xFFF1, ProductID: 0x8000,
	})
	var entries []contract.ACLEntry
	if priv != 0 {
		entries = append(entries, caseEntry(1, priv, nil))
	}
	d.SetACLLister(fakeACLLister{entries: entries})
	return d, root, other
}

// TestWriteToReadOnlyAttributeParity holds the write path's answer for an
// attribute that is not writable, in the references' order: the View pass,
// the existence statuses, UNSUPPORTED_WRITE, and only then the write
// privilege and the DataVersion. matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts at 2fc8945be:
// AttributeWriteResponse.ts:222 the View pass, AttributeWriteResponse.ts:228-236 existence, AttributeWriteResponse.ts:238-241 `!limits.writable` →
// UnsupportedWrite, AttributeWriteResponse.ts:243-248 the write privilege, AttributeWriteResponse.ts:251-258 timed and the
// accessing fabric, AttributeWriteResponse.ts:261-264 the DataVersion; AttributeWriteResponse.ts:338-340 the wildcard path
// skips the attribute without a status. chip src/app/WriteHandler.cpp at
// 043d5633: WriteHandler.cpp:776 the View pass, WriteHandler.cpp:781-787 existence, WriteHandler.cpp:790 no write privilege
// → UnsupportedWrite, WriteHandler.cpp:793 the write privilege, WriteHandler.cpp:800-801 timed, WriteHandler.cpp:807-811 the
// fabric-scoped list, WriteHandler.cpp:817-825 the DataVersion. So a subject that may view
// the cluster learns UNSUPPORTED_WRITE whatever else is wrong with its
// write, in every cluster.
func TestWriteToReadOnlyAttributeParity(t *testing.T) {
	t.Parallel()
	attributes := []struct {
		name    string
		cluster datatype.ClusterID
		attr    datatype.AttributeID
	}{
		{"OnOff.OnOff", 0x0006, 0x0000},
		{"AirQuality.AirQuality", 0x005B, 0x0000},
		{"HepaFilterMonitoring.Condition", 0x0071, 0x0000},
		{"Chime.InstalledChimeSounds", 0x0556, 0x0000},
		// Inherited: the derived cluster states no access of its own, the
		// base's (BasicInformation, ModeBase) is the effective one.
		{"BridgedDeviceBasicInformation.VendorName", 0x0039, 0x0001},
		{"RvcRunMode.SupportedModes", 0x0054, 0x0000},
		// Global.
		{"AirQuality.ClusterRevision", 0x005B, 0xFFFD},
		{"AirQuality.AttributeList", 0x005B, 0xFFFB},
	}
	subjects := []struct {
		name string
		priv datatype.Privilege
		// concrete is the status of a concrete path.
		concrete contract.Status
	}{
		{"Administer", datatype.PrivilegeAdminister, contract.StatusUnsupportedWrite},
		{"Operate", datatype.PrivilegeOperate, contract.StatusUnsupportedWrite},
		{"View", datatype.PrivilegeView, contract.StatusUnsupportedWrite},
		// Without View the first pass refuses, and nothing is disclosed.
		{"no privilege", 0, contract.StatusUnsupportedAccess},
	}
	for _, a := range attributes {
		if writable, known := versiontest.Profile().AttributeWritable(a.cluster, a.attr); !known || writable {
			t.Errorf("%s: versiontest.Profile().AttributeWritable = (writable %v, known %v), want a read-only attribute", a.name, writable, known)
		}
		for _, s := range subjects {
			for _, stale := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stale=%v", a.name, s.name, stale), func(t *testing.T) {
					t.Parallel()
					d, root, other := readOnlyRig(a.cluster, []datatype.AttributeID{a.attr, 0x7777}, s.priv)
					w := im.AttributeWrite{Path: concreteAttrPath(0, a.cluster, a.attr), Value: im.AttributeValue{Value: uint8(1)}}
					if stale {
						w.DataVersion, w.HasDataVersion = 99, true
					}
					resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), im.WriteRequest{Writes: []im.AttributeWrite{w}}).Response
					if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != s.concrete {
						t.Errorf("concrete write answered %+v, want one %v", resp.Responses, s.concrete)
					}

					// The wildcard-endpoint path skips the attribute on
					// every endpoint, without a status.
					wild := w
					wild.Path.HasEndpoint = false
					resp = im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), im.WriteRequest{Writes: []im.AttributeWrite{wild}}).Response
					if len(resp.Responses) != 0 {
						t.Errorf("wildcard-endpoint write answered %+v, want no status", resp.Responses)
					}
					if len(root.written)+len(other.written) != 0 {
						t.Errorf("the write was stored: root %v, endpoint 5 %v", root.written, other.written)
					}
				})
			}
		}
	}
}

// TestWriteToWritableAttributeKeepsItsGates is the other side: a writable
// attribute still answers
// the write privilege and the DataVersion, and an administrator's write is
// stored. HepaFilterMonitoring.LastChangedTime (0x0071:0x0004) is "RW VO".
func TestWriteToWritableAttributeKeepsItsGates(t *testing.T) {
	t.Parallel()
	const cluster, attr = datatype.ClusterID(0x0071), datatype.AttributeID(0x0004)
	if writable, _ := versiontest.Profile().AttributeWritable(cluster, attr); !writable {
		t.Fatalf("versiontest.Profile().AttributeWritable(0x%04X, 0x%04X) is read-only, want writable", cluster, attr)
	}
	cases := []struct {
		name   string
		priv   datatype.Privilege
		stale  bool
		want   contract.Status
		stored bool
	}{
		{"an administrator's write is stored", datatype.PrivilegeAdminister, false, contract.StatusSuccess, true},
		{"an Operate subject's write is stored", datatype.PrivilegeOperate, false, contract.StatusSuccess, true},
		{"a stale DataVersion is a mismatch", datatype.PrivilegeAdminister, true, contract.StatusDataVersionMismatch, false},
		{"a View subject lacks the write privilege", datatype.PrivilegeView, false, contract.StatusUnsupportedAccess, false},
		{"the write privilege is judged before the DataVersion", datatype.PrivilegeView, true, contract.StatusUnsupportedAccess, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, root, _ := readOnlyRig(cluster, []datatype.AttributeID{attr}, tc.priv)
			w := im.AttributeWrite{Path: concreteAttrPath(0, cluster, attr), Value: im.AttributeValue{Value: uint32(1)}}
			if tc.stale {
				w.DataVersion, w.HasDataVersion = 99, true
			}
			resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), im.WriteRequest{Writes: []im.AttributeWrite{w}}).Response
			if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != tc.want {
				t.Errorf("answered %+v, want one %v", resp.Responses, tc.want)
			}
			if stored := len(root.written) == 1; stored != tc.stored {
				t.Errorf("stored = %v (writes %v), want %v", stored, root.written, tc.stored)
			}
		})
	}
}

// TestWriteToAnAbsentAttributeStaysUnsupportedAttribute holds the status
// ahead of UNSUPPORTED_WRITE: an attribute the schema marks read-only but
// the server does not list answers UNSUPPORTED_ATTRIBUTE to a View subject
// (AttributeWriteResponse.ts:234-236 at 2fc8945be, before :238-241).
func TestWriteToAnAbsentAttributeStaysUnsupportedAttribute(t *testing.T) {
	t.Parallel()
	d, root, _ := readOnlyRig(0x005B, []datatype.AttributeID{0x7777}, datatype.PrivilegeView)
	w := im.AttributeWrite{Path: concreteAttrPath(0, 0x005B, 0x0000), Value: im.AttributeValue{Value: uint8(1)}, DataVersion: 99, HasDataVersion: true}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), im.WriteRequest{Writes: []im.AttributeWrite{w}}).Response
	if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusUnsupportedAttribute {
		t.Errorf("answered %+v, want one UNSUPPORTED_ATTRIBUTE", resp.Responses)
	}
	if len(root.written) != 0 {
		t.Errorf("the write was stored: %v", root.written)
	}
}

// TestEveryReadOnlyAttributeOfTheSnapshotIsRefused walks the snapshot the
// table is generated from: every attribute whose effective access is not
// writable answers UNSUPPORTED_WRITE to an Operate subject with a stale
// DataVersion and is not stored, on a server that would have stored it.
func TestEveryReadOnlyAttributeOfTheSnapshotIsRefused(t *testing.T) {
	t.Parallel()
	var snap struct {
		Clusters []struct {
			ID         uint32 `json:"id"`
			Name       string `json:"name"`
			Attributes []struct {
				ID        uint32 `json:"id"`
				Name      string `json:"name"`
				Effective struct {
					Access struct {
						RW string `json:"rw"`
					} `json:"access"`
					Quality struct {
						Fixed bool `json:"fixed"`
					} `json:"quality"`
				} `json:"effective"`
			} `json:"attributes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(matterparity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	clusters, refused := 0, 0
	for _, c := range snap.Clusters {
		var readOnly []datatype.AttributeID
		for _, a := range c.Attributes {
			rw := a.Effective.Access.RW
			if rw == "" || rw == "R" || a.Effective.Quality.Fixed {
				readOnly = append(readOnly, datatype.AttributeID(a.ID))
			}
		}
		if len(readOnly) == 0 {
			t.Errorf("%s (0x%04X): no read-only attribute, not even ClusterRevision", c.Name, c.ID)
			continue
		}
		clusters++
		d, root, _ := readOnlyRig(datatype.ClusterID(c.ID), readOnly, datatype.PrivilegeOperate)
		for _, id := range readOnly {
			w := im.AttributeWrite{Path: concreteAttrPath(0, datatype.ClusterID(c.ID), id), Value: im.AttributeValue{Value: uint8(1)}, DataVersion: 99, HasDataVersion: true}
			resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), im.WriteRequest{Writes: []im.AttributeWrite{w}}).Response
			if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusUnsupportedWrite {
				t.Errorf("%s (0x%04X) attribute 0x%04X: answered %+v, want one UNSUPPORTED_WRITE", c.Name, c.ID, id, resp.Responses)
				continue
			}
			refused++
		}
		if len(root.written) != 0 {
			t.Errorf("%s (0x%04X): stored %v", c.Name, c.ID, root.written)
		}
	}
	t.Logf("%d read-only attributes of %d clusters refused", refused, clusters)
}
