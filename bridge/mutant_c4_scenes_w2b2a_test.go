// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"reflect"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestScenesHandFormCarriesTheRequestW2B2a (C4, fields_reader_scenes.go
// readScenesTree and scenesFieldsReader): the hand form the server takes
// for AddScene, the one request still read by hand, carries the request's
// values — TestEveryHandReadRequestIsJudgedInItsGeneratedForm compares
// only the generated form the gate judges, never the hand form. The other
// seven decode through their definition (TestCoreRequestsDecodeByDefinition).
func TestScenesHandFormCarriesTheRequestW2B2a(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cmd    datatype.CommandID
		encode func(enc *tlv.Encoder)
		want   any
	}{
		{
			name: "AddScene", cmd: 0x00,
			encode: func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 0x0102)
				enc.PutUint(tlv.ContextTag(1), 3)
				enc.PutUint(tlv.ContextTag(2), 40)
				enc.PutUTF8(tlv.ContextTag(3), "evening")
				enc.StartArray(tlv.ContextTag(4))
				enc.StartStruct(tlv.AnonymousTag())
				enc.PutUint(tlv.ContextTag(0), 0x0006)
				enc.StartArray(tlv.ContextTag(1))
				enc.StartStruct(tlv.AnonymousTag())
				enc.PutUint(tlv.ContextTag(0), 0x0000)
				enc.PutUint(tlv.ContextTag(1), 1)
				_ = enc.EndContainer()
				_ = enc.EndContainer()
				_ = enc.EndContainer()
				_ = enc.EndContainer()
			},
			want: mattercore.AddSceneRequest{
				GroupID: 0x0102, SceneID: 3, TransitionTime: 40, SceneName: "evening",
				ExtensionFieldSets: []mattercore.ExtensionFieldSet{{
					ClusterID:          0x0006,
					AttributeValueList: []mattercore.AttributeValuePair{{AttributeID: 0, Tag: 1, Unsigned: 1, Fields: 1}},
				}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			tc.encode(enc)
			_ = enc.EndContainer()
			raw, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			dec := tlv.NewDecoder(raw)
			el, err := dec.Next()
			if err != nil {
				t.Fatal(err)
			}
			path := im.ConcreteCommandPath{Endpoint: 1, HasEndpoint: true, Cluster: mattercore.ScenesManagementClusterID, Command: tc.cmd}
			fields, err := commandFieldsReader(path, dec, el)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			hf, ok := fields.(specserver.HandForm)
			if !ok {
				t.Fatalf("decoded to %T, want a specserver.HandForm", fields)
			}
			if !reflect.DeepEqual(hf.Hand, tc.want) {
				t.Fatalf("hand form %#v, want %#v", hf.Hand, tc.want)
			}
		})
	}
}
