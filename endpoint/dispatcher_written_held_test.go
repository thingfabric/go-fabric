// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// heldStub is a hand-written cluster server that accepts every write: what
// the dispatcher refuses never reaches it.
type heldStub struct {
	id     uint32
	attrs  []datatype.AttributeID
	values map[datatype.AttributeID]any
	writes int
}

func (s *heldStub) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	v, ok := s.values[a]
	return v, ok
}

// MatterDescribe implements [contract.ClusterServer].
func (s *heldStub) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Attributes: s.attrs,
		Reportable: s.attrs,
	}
}

func (s *heldStub) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	s.writes++
	return []datatype.AttributeID{attrID}, nil
}

func (s *heldStub) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// TestWrittenValueIsHeldByTheDefinition: a controller's written value is
// held to the cluster's definition before any server runs — an enum
// outside its values, a string over its length, a number outside its
// bounds answer CONSTRAINT_ERROR and the server is not called (the only
// writable lists with a count constraint, Thermostat Presets and
// Schedules, are the server's to judge: script/clustergen/relaxed.go) — as matter.js validates the value entering the behavior's state
// (packages/node/src/behavior/state/managed/Datasource.ts:833-843 at
// 2fc8945be; the enum validator
// packages/node/src/behavior/state/validation/ValueValidator.ts:162-185,
// createEnumValidator). A hand-written server takes the generated write form,
// read by the generated names.
func TestWrittenValueIsHeldByTheDefinition(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		srv    *heldStub
		attrID datatype.AttributeID
		value  any
		want   contract.Status
	}{
		{
			name:   "an enum outside its values (OnOff StartUpOnOff 3)",
			srv:    &heldStub{id: uint32(onoffdef.ClusterID), attrs: []datatype.AttributeID{onoffdef.AttrStartUpOnOff}, values: map[datatype.AttributeID]any{0xFFFC: uint32(onoffdef.FeatureLighting)}},
			attrID: onoffdef.AttrStartUpOnOff, value: uint64(3), want: contract.StatusConstraintError,
		},
		{
			name:   "a string over its length (BasicInformation NodeLabel of 33)",
			srv:    &heldStub{id: uint32(basicdef.ClusterID), attrs: []datatype.AttributeID{basicdef.AttrNodeLabel}},
			attrID: basicdef.AttrNodeLabel, value: strings.Repeat("n", 33), want: contract.StatusConstraintError,
		},
		{
			name:   "a number outside its bounds (OccupancySensing PirUnoccupiedToOccupiedThreshold 0)",
			srv:    &heldStub{id: uint32(occdef.ClusterID), attrs: []datatype.AttributeID{occdef.AttrPirUnoccupiedToOccupiedThreshold}, values: map[datatype.AttributeID]any{0xFFFC: uint32(occdef.FeaturePassiveInfrared)}},
			attrID: occdef.AttrPirUnoccupiedToOccupiedThreshold, value: uint64(0), want: contract.StatusConstraintError,
		},
		{
			// GroupKeySetId "1 to 65535" (group-key-management.element.ts:109),
			// read from the generated form; its FabricIndex 0 is the
			// accessing fabric's to fill and not judged
			// (AttributeWriteResponse.ts:477-484, `tlv.injectField`).
			name:   "the generated form: GroupKeyMap mapping key set 0",
			srv:    &heldStub{id: uint32(gkmdef.ClusterID), attrs: []datatype.AttributeID{gkmdef.AttrGroupKeyMap}},
			attrID: gkmdef.AttrGroupKeyMap, value: []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 0}}, want: contract.StatusConstraintError,
		},
		{
			name:   "the generated form within the model: GroupKeyMap mapping key set 1",
			srv:    &heldStub{id: uint32(gkmdef.ClusterID), attrs: []datatype.AttributeID{gkmdef.AttrGroupKeyMap}},
			attrID: gkmdef.AttrGroupKeyMap, value: []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 1}}, want: contract.StatusSuccess,
		},
		{
			// ProxyView's conformance is "D", which matter.js compiles as
			// optional (conformance-compiler.ts:234-240); TC_ACL_2_4.py step
			// 16 writes it and expects SUCCESS.
			name:   "an ACL entry with the deprecated ProxyView privilege",
			srv:    &heldStub{id: uint32(acldef.ClusterID), attrs: []datatype.AttributeID{acldef.AttrAcl}},
			attrID: acldef.AttrAcl, value: []acldef.AccessControlEntryStruct{{Privilege: 2, AuthMode: 2, Subjects: spec.NullOf[[]uint64](), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct]()}}, want: contract.StatusSuccess,
		},
		{
			name:   "an ACL entry with privilege 6",
			srv:    &heldStub{id: uint32(acldef.ClusterID), attrs: []datatype.AttributeID{acldef.AttrAcl}},
			attrID: acldef.AttrAcl, value: []acldef.AccessControlEntryStruct{{Privilege: 6, AuthMode: 2, Subjects: spec.NullOf[[]uint64](), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct]()}}, want: contract.StatusConstraintError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: heldSource{tc.srv}}
			d := NewTopologyDispatcher(makeTopology(ep))
			res := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, datatype.ClusterID(tc.srv.id), tc.attrID), im.AttributeValue{Value: tc.value})
			if len(res) != 1 || res[0].Status != tc.want {
				t.Fatalf("results %+v, want %v", res, tc.want)
			}
			if wantCalled := tc.want.IsSuccess(); (tc.srv.writes == 1) != wantCalled {
				t.Errorf("the server was called %d times, want called %v", tc.srv.writes, wantCalled)
			}
		})
	}
}

// TestWrittenValueIsHeldOnAGenericServer: a generated server is behind the
// same check.
func TestWrittenValueIsHeldOnAGenericServer(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(occdef.Definition(versiontest.Profile()), specserver.Selection{
		Features: uint32(occdef.FeaturePassiveInfrared), Attributes: []datatype.AttributeID{occdef.AttrHoldTime, occdef.AttrPirOccupiedToUnoccupiedDelay, occdef.AttrPirUnoccupiedToOccupiedDelay, occdef.AttrPirUnoccupiedToOccupiedThreshold},
	}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: genericSource{srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	res := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, occdef.ClusterID, occdef.AttrPirUnoccupiedToOccupiedThreshold), im.AttributeValue{Value: uint64(0)})
	if len(res) != 1 || res[0].Status != contract.StatusConstraintError {
		t.Fatalf("results %+v, want CONSTRAINT_ERROR", res)
	}
}

type heldSource struct{ srv *heldStub }

func (heldSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s heldSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

type genericSource struct{ srv *specserver.Server }

func (genericSource) MatterDeviceType() datatype.DeviceTypeID { return 0x0107 }
func (s genericSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}
