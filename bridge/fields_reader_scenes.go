// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// ScenesManagement (0x0062) command payloads (scenes-management.element.ts).
// The server holds SceneId, TransitionTime and SceneName to their
// constraints itself and answers a violation with CONSTRAINT_ERROR in its
// response rather than as the invoke's status (ScenesManagementServer.ts
// schema extension; the SceneName bound as connectedhomeip's
// ScenesManagementCluster.cpp:535-541), so the decoders only check the
// wire types.

// scenesNode is one decoded element of a command payload, with its children
// when it is a container.
type scenesNode struct {
	el       tlv.Element
	children []scenesNode
}

// readScenesTree reads the members of the container whose opener was just
// consumed.
func readScenesTree(dec *tlv.Decoder) ([]scenesNode, error) {
	var out []scenesNode
	for {
		el, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if el.IsEndContainer {
			return out, nil
		}
		n := scenesNode{el: el}
		if el.IsContainer {
			if n.children, err = readScenesTree(dec); err != nil {
				return nil, err
			}
		}
		out = append(out, n)
	}
}

// field returns the member with context tag t.
func field(nodes []scenesNode, t uint64) (scenesNode, bool) {
	for _, n := range nodes {
		if n.el.Tag.Kind == tlv.TagKindContext && uint64(n.el.Tag.Number) == t {
			return n, true
		}
	}
	return scenesNode{}, false
}

// sceneUint is the unsigned field t of nodes. The request passed its
// definition's check (heldByDefinition): a mandatory field is present and
// every field has its type and width (R2-P6-test-0811).
func sceneUint(nodes []scenesNode, t uint64) uint64 {
	n, _ := field(nodes, t)
	return n.el.Uint
}

// scenesFieldsReader decodes the ScenesManagement requests; ok is false for
// a command it does not know.
func scenesFieldsReader(path im.ConcreteCommandPath, dec *tlv.Decoder) (fields any, ok bool, err error) {
	if path.Cluster != mattercore.ScenesManagementClusterID {
		return nil, false, nil
	}
	nodes, err := readScenesTree(dec)
	if err != nil {
		return nil, true, err
	}
	//nolint:gosec // the definition held every width
	ref := mattercore.SceneRef{GroupID: datatype.GroupID(sceneUint(nodes, 0)), SceneID: uint8(sceneUint(nodes, 1))}
	switch path.Command {
	case 0x00: // AddScene
		nameNode, _ := field(nodes, 3)
		setsNode, _ := field(nodes, 4)
		return mattercore.AddSceneRequest{
			GroupID: ref.GroupID, SceneID: ref.SceneID, TransitionTime: uint32(sceneUint(nodes, 2)), //nolint:gosec // the definition held the width
			SceneName: nameNode.el.String, ExtensionFieldSets: decodeExtensionFieldSets(setsNode),
		}, true, nil
	case 0x01, 0x02, 0x04: // ViewScene, RemoveScene, StoreScene
		return ref, true, nil
	case 0x03, 0x06: // RemoveAllScenes, GetSceneMembership
		return mattercore.SceneGroupRequest{GroupID: ref.GroupID}, true, nil
	case 0x05: // RecallScene
		req := mattercore.RecallSceneRequest{GroupID: ref.GroupID, SceneID: ref.SceneID}
		if n, has := field(nodes, 2); has && !n.el.IsNull {
			v := uint32(min(n.el.Uint, 0xFFFFFFFF)) //nolint:gosec // clamped
			req.TransitionTime = &v
		}
		return req, true, nil
	case 0x40: // CopyScene
		//nolint:gosec // the definition held every width
		return mattercore.CopySceneRequest{
			CopyAllScenes: sceneUint(nodes, 0)&1 != 0,
			GroupFrom:     datatype.GroupID(sceneUint(nodes, 1)), SceneFrom: uint8(sceneUint(nodes, 2)),
			GroupTo: datatype.GroupID(sceneUint(nodes, 3)), SceneTo: uint8(sceneUint(nodes, 4)),
		}, true, nil
	}
	return nil, false, nil
}

// decodeExtensionFieldSets reads list<ExtensionFieldSetStruct>; the
// definition held its mandatory fields and types (R2-P6-test-0811).
func decodeExtensionFieldSets(n scenesNode) []mattercore.ExtensionFieldSet {
	var out []mattercore.ExtensionFieldSet //nolint:prealloc // nil for an empty list, as before
	for _, s := range n.children {
		cid, _ := field(s.children, 0)
		list, _ := field(s.children, 1)
		set := mattercore.ExtensionFieldSet{ClusterID: datatype.ClusterID(cid.el.Uint)} //nolint:gosec // cluster ids are 32-bit
		for _, p := range list.children {
			pair := mattercore.AttributeValuePair{}
			a, _ := field(p.children, 0)
			pair.AttributeID = datatype.AttributeID(a.el.Uint) //nolint:gosec // attribute ids are 32-bit
			for _, v := range p.children {
				if v.el.Tag.Kind != tlv.TagKindContext || v.el.Tag.Number < 1 || v.el.Tag.Number > 8 {
					continue
				}
				pair.Fields++
				pair.Tag = uint8(v.el.Tag.Number) //nolint:gosec // 1..8
				pair.Unsigned, pair.Signed = v.el.Uint, v.el.Int
				if v.el.Tag.Number%2 == 0 { // signed variants
					pair.Unsigned = uint64(v.el.Int) //nolint:gosec // the raw bits
				}
			}
			set.AttributeValueList = append(set.AttributeValueList, pair)
		}
		out = append(out, set)
	}
	return out
}

// encodeScenesResponse writes the ScenesManagement responses
// (scenes-management.element.ts field order). Returns false for a value
// that is no ScenesManagement response.
func encodeScenesResponse(enc *tlv.Encoder, tag tlv.Tag, v any) bool {
	switch x := v.(type) {
	case mattercore.SceneStatusResponse:
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), uint64(x.Status))
		enc.PutUint(tlv.ContextTag(1), uint64(x.GroupID))
		enc.PutUint(tlv.ContextTag(2), uint64(x.SceneID))
		_ = enc.EndContainer()
	case mattercore.ViewSceneResponse:
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), uint64(x.Status))
		enc.PutUint(tlv.ContextTag(1), uint64(x.GroupID))
		enc.PutUint(tlv.ContextTag(2), uint64(x.SceneID))
		if x.Status == im.StatusSuccess {
			enc.PutUint(tlv.ContextTag(3), uint64(x.TransitionTime))
			enc.PutUTF8(tlv.ContextTag(4), x.SceneName)
			enc.StartArray(tlv.ContextTag(5))
			encodeExtensionFieldSetsTLV(enc, x.ExtensionFieldSets)
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
	case mattercore.RemoveAllScenesResponse:
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), uint64(x.Status))
		enc.PutUint(tlv.ContextTag(1), uint64(x.GroupID))
		_ = enc.EndContainer()
	case mattercore.GetSceneMembershipResponse:
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), uint64(x.Status))
		if x.Capacity == nil {
			enc.PutNull(tlv.ContextTag(1))
		} else {
			enc.PutUint(tlv.ContextTag(1), uint64(*x.Capacity))
		}
		enc.PutUint(tlv.ContextTag(2), uint64(x.GroupID))
		if x.HasList {
			enc.StartArray(tlv.ContextTag(3))
			for _, id := range x.SceneList {
				enc.PutUint(tlv.AnonymousTag(), uint64(id))
			}
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
	case mattercore.CopySceneResponse:
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), uint64(x.Status))
		enc.PutUint(tlv.ContextTag(1), uint64(x.GroupFrom))
		enc.PutUint(tlv.ContextTag(2), uint64(x.SceneFrom))
		_ = enc.EndContainer()
	case []mattercore.SceneInfoStruct:
		enc.StartArray(tag)
		for _, s := range x {
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUint(tlv.ContextTag(0), uint64(s.SceneCount))
			// The dispatcher scopes the fabric-sensitive fields
			// (im.MaskFabricScoped).
			enc.PutUint(tlv.ContextTag(1), uint64(s.CurrentScene))
			enc.PutUint(tlv.ContextTag(2), uint64(s.CurrentGroup))
			enc.PutBool(tlv.ContextTag(3), s.SceneValid)
			enc.PutUint(tlv.ContextTag(4), uint64(s.RemainingCapacity))
			enc.PutUint(tlv.ContextTag(0xFE), uint64(s.FabricIndex))
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
	default:
		return false
	}
	return true
}

func encodeExtensionFieldSetsTLV(enc *tlv.Encoder, sets []mattercore.ExtensionFieldSet) {
	for _, s := range sets {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(0), uint64(s.ClusterID))
		enc.StartArray(tlv.ContextTag(1))
		for _, p := range s.AttributeValueList {
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUint(tlv.ContextTag(0), uint64(p.AttributeID))
			// The signed variants (tags 2, 4, 6, 8) carry the value's raw
			// bits in Unsigned, as the decoder keeps them; they go out as
			// a signed integer (R2-P6-wire-0449).
			if p.Tag >= 2 && p.Tag%2 == 0 {
				enc.PutInt(tlv.ContextTag(p.Tag), int64(p.Unsigned)) //nolint:gosec // the raw bits
			} else {
				enc.PutUint(tlv.ContextTag(p.Tag), p.Unsigned)
			}
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
		_ = enc.EndContainer()
	}
}
