// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestScenesAddSceneCarriesTheRequestW2B2a: AddScene, read by hand
// earlier, decodes through its definition into the generated request
// with every value it carries, as the other seven ScenesManagement
// requests do (TestCoreRequestsDecodeByDefinition).
func TestScenesAddSceneCarriesTheRequestW2B2a(t *testing.T) {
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
			want: scenesdef.AddSceneRequest{
				GroupId: 0x0102, SceneId: 3, TransitionTime: 40, SceneName: "evening",
				ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
					ClusterId:          0x0006,
					AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: 0, ValueUnsigned8: new(uint8(1))}},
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
			path := im.ConcreteCommandPath{Endpoint: 1, Cluster: scenesdef.ClusterID, Command: tc.cmd}
			fields, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(path, dec, el)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !reflect.DeepEqual(fields, tc.want) {
				t.Fatalf("decoded %#v, want %#v", fields, tc.want)
			}
		})
	}
}
