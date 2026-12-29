// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"reflect"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// sceneableOnOff is an OnOff server whose OnOff attribute a scene stores.
type sceneableOnOff struct{ on bool }

func (s *sceneableOnOff) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	if a == 0 {
		return s.on, true
	}
	return nil, false
}

func (s *sceneableOnOff) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *sceneableOnOff) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006)
	d.Attributes = []datatype.AttributeID{0}
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func (s *sceneableOnOff) MatterInvoke(_ context.Context, cmd datatype.CommandID, _ any) (any, error) {
	s.on = cmd == 0x01
	return nil, nil
}

// TestParityMatterJS_AddSceneDuplicateValueTag pins how an AddScene whose
// AttributeValuePairStruct carries the same value tag twice is answered:
// the pair decodes through AddScene's definition with its last value, one
// value, and the scene is added with it.
//
// Mirrors matter.js: its struct decoder overwrites a field it decodes twice
// (packages/types/src/tlv/TlvObject.ts:229-233 at 2fc8945be; a repeat
// throws only for a tagged list, :230-232, :393), and its server counts the
// members of the decoded pair, two for the attribute id and one value
// (packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:644-655).
// connectedhomeip accepts it alike: its generated decoder assigns the
// member again (zzz_generated/app-common/clusters/ScenesManagement/Structs.ipp:48-66
// at 043d5633; src/app/data-model/StructDecodeIterator.cpp:24-56 checks no
// repeat) and its validator counts the populated members
// (src/app/clusters/scenes-server/CodegenAttributeValuePairValidator.cpp:52-72,
// :136). Counting both occurrences would refuse the scene with
// INVALID_COMMAND.
func TestParityMatterJS_AddSceneDuplicateValueTag(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 0)  // GroupId
	enc.PutUint(tlv.ContextTag(1), 4)  // SceneId
	enc.PutUint(tlv.ContextTag(2), 0)  // TransitionTime
	enc.PutUTF8(tlv.ContextTag(3), "") // SceneName
	enc.StartArray(tlv.ContextTag(4))  // ExtensionFieldSetStructs
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 0x0006) // ClusterId: OnOff
	enc.StartArray(tlv.ContextTag(1))      // AttributeValueList
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 0) // AttributeId: OnOff
	enc.PutUint(tlv.ContextTag(1), 0) // ValueUnsigned8 …
	enc.PutUint(tlv.ContextTag(1), 1) // … sent again: the last value counts
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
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
	path := im.ConcreteCommandPath{Endpoint: 1, Cluster: scenesdef.ClusterID, Command: scenesdef.CmdAddScene}
	fields, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(path, dec, el)
	if err != nil {
		t.Fatalf("AddScene with a value tag sent twice: %v, want it decoded", err)
	}
	want := scenesdef.AddSceneRequest{SceneId: 4, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
		ClusterId:          0x0006,
		AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: 0, ValueUnsigned8: new(uint8(1))}},
	}}}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("decoded %#v, want %#v (the last value, once)", fields, want)
	}

	onoff := &sceneableOnOff{}
	srv, err := mattercore.NewScenesManagement(mattercore.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       mustNew(mattercore.NewScenesState(mattercore.ScenesStateConfig{Version: versiontest.Profile()})),
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{onoff} },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	resp, err := srv.MatterInvoke(ctx, scenesdef.CmdAddScene, fields)
	if err != nil {
		t.Fatal(err)
	}
	if st := resp.(scenesdef.AddSceneResponse).Status; st != contract.StatusSuccess {
		t.Fatalf("AddScene: %v, want SUCCESS", st)
	}
	view, err := srv.MatterInvoke(ctx, scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{SceneId: 4})
	if err != nil {
		t.Fatal(err)
	}
	v := view.(scenesdef.ViewSceneResponse)
	if v.Status != contract.StatusSuccess || len(*v.ExtensionFieldSetStructs) != 1 || len((*v.ExtensionFieldSetStructs)[0].AttributeValueList) != 1 ||
		*(*v.ExtensionFieldSetStructs)[0].AttributeValueList[0].ValueUnsigned8 != 1 {
		t.Fatalf("ViewScene %+v, want OnOff stored as 1", v)
	}
}
