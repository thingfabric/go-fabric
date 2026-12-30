// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// Wire parity for the group command payloads against matter.js's own
// encoder. Fixture master: testdata/group-wire-fixtures.json, produced by
// notes/parity/matter/generate-group-fixtures.ts (`wire`) from
// TlvOfModel(command) — the schema matter.js's interaction server decodes
// requests and encodes responses with
// (packages/node/src/node/integration/ProtocolService.ts:addCluster).
//
// Requests run matter.js bytes through commandFieldsReader and compare the
// decoded struct with the fixture; responses run the fixture through
// defaultCommandFieldsWriter and compare bytes.

import (
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

//go:embed testdata/group-wire-fixtures.json
var groupWireFixturesJSON []byte

type groupWireFixture struct {
	Label    string             `json:"label"`
	Cluster  datatype.ClusterID `json:"cluster"`
	Command  string             `json:"command"`
	Fixture  json.RawMessage    `json:"fixture"`
	BytesHex string             `json:"bytesHex"`
}

type keySetFixture struct {
	GroupKeySetID           uint16  `json:"groupKeySetId"`
	GroupKeySecurityPolicy  uint8   `json:"groupKeySecurityPolicy"`
	EpochKey0               *string `json:"epochKey0"`
	EpochStartTime0         *uint64 `json:"epochStartTime0"`
	EpochKey1               *string `json:"epochKey1"`
	EpochStartTime1         *uint64 `json:"epochStartTime1"`
	EpochKey2               *string `json:"epochKey2"`
	EpochStartTime2         *uint64 `json:"epochStartTime2"`
	GroupKeyMulticastPolicy *uint8  `json:"groupKeyMulticastPolicy"`
}

func (f keySetFixture) toStruct(t *testing.T) gkmdef.GroupKeySetStruct {
	t.Helper()
	key := func(s *string) spec.Nullable[[]byte] {
		if s == nil {
			return spec.NullOf[[]byte]()
		}
		b, err := hex.DecodeString(*s)
		if err != nil {
			t.Fatalf("fixture key: %v", err)
		}
		return spec.ValueOf(b)
	}
	start := func(v *uint64) spec.Nullable[uint64] {
		if v == nil {
			return spec.NullOf[uint64]()
		}
		return spec.ValueOf(*v)
	}
	gks := gkmdef.GroupKeySetStruct{
		GroupKeySetId: f.GroupKeySetID, GroupKeySecurityPolicy: gkmdef.GroupKeySecurityPolicyEnum(f.GroupKeySecurityPolicy),
		EpochKey0: key(f.EpochKey0), EpochStartTime0: start(f.EpochStartTime0),
		EpochKey1: key(f.EpochKey1), EpochStartTime1: start(f.EpochStartTime1),
		EpochKey2: key(f.EpochKey2), EpochStartTime2: start(f.EpochStartTime2),
	}
	if f.GroupKeyMulticastPolicy != nil {
		gks.GroupKeyMulticastPolicy = new(gkmdef.GroupKeyMulticastPolicyEnum(*f.GroupKeyMulticastPolicy))
	}
	return gks
}

func loadGroupWireFixtures(t *testing.T) []groupWireFixture {
	t.Helper()
	var out []groupWireFixture
	if err := json.Unmarshal(groupWireFixturesJSON, &out); err != nil {
		t.Fatalf("parse group-wire-fixtures.json: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("group-wire-fixtures.json is empty")
	}
	return out
}

// encodeCommandFields runs v through the production command-fields writer.
func encodeCommandFields(t *testing.T, v any) string {
	t.Helper()
	enc := tlv.NewEncoder()
	defaultCommandFieldsWriter(enc, tlv.AnonymousTag(), v)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return hex.EncodeToString(b)
}

// decodeCommandFields runs matter.js request bytes through the production
// command-fields reader.
func decodeCommandFields(t *testing.T, cluster datatype.ClusterID, command datatype.CommandID, raw string) any {
	t.Helper()
	b, err := hex.DecodeString(raw)
	if err != nil {
		t.Fatalf("fixture bytes: %v", err)
	}
	dec := tlv.NewDecoder(b)
	open, err := dec.Next()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	got, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(im.WildcardCommandPath{Cluster: cluster, Command: command}, dec, open)
	if err != nil {
		t.Fatalf("commandFieldsReader: %v", err)
	}
	served := got
	return served
}

func TestGroupCommandPayloadsMatchMatterJS(t *testing.T) {
	t.Parallel()
	for _, f := range loadGroupWireFixtures(t) {
		t.Run(f.Label, func(t *testing.T) {
			t.Parallel()
			switch f.Command {
			case "KeySetWrite":
				var fx keySetFixture
				if err := json.Unmarshal(f.Fixture, &fx); err != nil {
					t.Fatal(err)
				}
				// The request decodes into the generated type, whose
				// nullable fields keep a null apart from a 0.
				got, ok := decodeCommandFields(t, 0x003F, 0x00, f.BytesHex).(gkmdef.KeySetWriteRequest)
				if !ok {
					t.Fatalf("decoded %T, want the generated KeySetWriteRequest", got)
				}
				if want := fx.toStruct(t); !reflect.DeepEqual(got.GroupKeySet, want) {
					t.Fatalf("decoded %+v, want %+v", got.GroupKeySet, want)
				}
			case "KeySetReadResponse":
				var fx keySetFixture
				if err := json.Unmarshal(f.Fixture, &fx); err != nil {
					t.Fatal(err)
				}
				if got := encodeCommandFields(t, gkmdef.KeySetReadResponse{GroupKeySet: fx.toStruct(t)}); got != f.BytesHex {
					t.Fatalf("encoded %s\n  matter.js %s", got, f.BytesHex)
				}
			case "KeySetReadAllIndicesResponse":
				var fx struct {
					GroupKeySetIDs []uint16 `json:"groupKeySetIds"`
				}
				if err := json.Unmarshal(f.Fixture, &fx); err != nil {
					t.Fatal(err)
				}
				if got := encodeCommandFields(t, gkmdef.KeySetReadAllIndicesResponse{GroupKeySetIds: fx.GroupKeySetIDs}); got != f.BytesHex {
					t.Fatalf("encoded %s\n  matter.js %s", got, f.BytesHex)
				}
			default:
				checkGroupsFixture(t, f)
			}
		})
	}
}

// groupsFixtureFields is the union of the Groups payload fields.
type groupsFixtureFields struct {
	GroupID   datatype.GroupID   `json:"groupId"`
	GroupName string             `json:"groupName"`
	GroupList []datatype.GroupID `json:"groupList"`
	Status    uint8              `json:"status"`
	Capacity  uint8              `json:"capacity"`
}

// checkGroupsFixture covers the Groups (0x0004) payloads: requests decode
// to the fixture's fields, responses encode to matter.js's bytes.
func checkGroupsFixture(t *testing.T, f groupWireFixture) {
	t.Helper()
	var fx groupsFixtureFields
	if err := json.Unmarshal(f.Fixture, &fx); err != nil {
		t.Fatal(err)
	}
	decoded := func(cmd datatype.CommandID) any {
		return decodeCommandFields(t, groupsdef.ClusterID, cmd, f.BytesHex)
	}
	encoded := func(v any) {
		t.Helper()
		if got := encodeCommandFields(t, v); got != f.BytesHex {
			t.Fatalf("encoded %s\n  matter.js %s", got, f.BytesHex)
		}
	}
	status := contract.Status(fx.Status)
	switch f.Command {
	case "AddGroup":
		if got := decoded(0x00); got != (groupsdef.AddGroupRequest{GroupId: fx.GroupID, GroupName: fx.GroupName}) {
			t.Fatalf("decoded %+v", got)
		}
	case "AddGroupIfIdentifying":
		if got := decoded(0x05); got != (groupsdef.AddGroupIfIdentifyingRequest{GroupId: fx.GroupID, GroupName: fx.GroupName}) {
			t.Fatalf("decoded %+v", got)
		}
	case "ViewGroup":
		if got := decoded(0x01); got != (groupsdef.ViewGroupRequest{GroupId: fx.GroupID}) {
			t.Fatalf("decoded %+v", got)
		}
	case "RemoveGroup":
		if got := decoded(0x03); got != (groupsdef.RemoveGroupRequest{GroupId: fx.GroupID}) {
			t.Fatalf("decoded %+v", got)
		}
	case "GetGroupMembership":
		got, ok := decoded(0x02).(groupsdef.GetGroupMembershipRequest)
		if !ok || !slices.Equal(got.GroupList, fx.GroupList) || got.GroupList == nil {
			t.Fatalf("decoded %+v", got)
		}
	case "AddGroupResponse":
		encoded(groupsdef.AddGroupResponse{Status: status, GroupId: fx.GroupID})
	case "ViewGroupResponse":
		encoded(groupsdef.ViewGroupResponse{Status: status, GroupId: fx.GroupID, GroupName: fx.GroupName})
	case "GetGroupMembershipResponse":
		encoded(groupsdef.GetGroupMembershipResponse{Capacity: spec.ValueOf(fx.Capacity), GroupList: fx.GroupList})
	case "RemoveGroupResponse":
		encoded(groupsdef.RemoveGroupResponse{Status: status, GroupId: fx.GroupID})
	default:
		t.Fatalf("fixture %s: no parity check for command %s", f.Label, f.Command)
	}
}
