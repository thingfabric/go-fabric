// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The scene-able attributes ("S" quality) of the clusters this module
// serves, with the AttributeValuePair field each one travels in — matter.js
// DataTypeToSceneAttributeDataMap (bool, enum8 and uint8 in ValueUnsigned8,
// uint16 in ValueUnsigned16) — and the bounds matter.js validates a decoded
// value against (#decodeValueFromAttributeValuePair). A bound given as other
// attributes ("minLevel to maxLevel") is the type's.
type sceneAttr struct {
	id       datatype.AttributeID
	tag      uint8 // AttributeValuePair field: 1 ValueUnsigned8, 3 ValueUnsigned16
	boolean  bool
	nullable bool
	max      uint64
}

var sceneableAttributes = map[datatype.ClusterID][]sceneAttr{
	0x0006: { // OnOff
		{id: 0x0000, tag: 1, boolean: true},
	},
	0x0008: { // LevelControl
		{id: 0x0000, tag: 1, nullable: true, max: 254}, // CurrentLevel, nullable uint8
		{id: 0x0004, tag: 3, max: 0xFFFF},              // CurrentFrequency
	},
	0x0300: { // ColorControl
		{id: 0x0001, tag: 1, max: 254},    // CurrentSaturation
		{id: 0x0003, tag: 3, max: 65279},  // CurrentX
		{id: 0x0004, tag: 3, max: 65279},  // CurrentY
		{id: 0x0007, tag: 3, max: 65279},  // ColorTemperatureMireds
		{id: 0x4000, tag: 3, max: 0xFFFF}, // EnhancedCurrentHue
		{id: 0x4001, tag: 1, max: 0xFF},   // EnhancedColorMode
		{id: 0x4002, tag: 1, max: 1},      // ColorLoopActive
		{id: 0x4003, tag: 1, max: 0xFF},   // ColorLoopDirection
		{id: 0x4004, tag: 3, max: 0xFFFF}, // ColorLoopTime
	},
}

// endpointSceneAttributes returns the scene-able attributes the endpoint's
// sibling servers actually carry, per cluster (matter.js implementScenes
// registers only attributes present on the endpoint).
func (s *ScenesManagement) endpointSceneAttributes() map[datatype.ClusterID][]sceneAttr {
	out := map[datatype.ClusterID][]sceneAttr{}
	if s.cfg.Siblings == nil {
		return out
	}
	for _, srv := range s.cfg.Siblings() {
		attrs, ok := sceneableAttributes[srv.MatterDescribe().ID]
		if !ok {
			continue
		}
		listed := listedAttributes(srv)
		for _, a := range attrs {
			if listed[a.id] {
				out[srv.MatterDescribe().ID] = append(out[srv.MatterDescribe().ID], a)
			}
		}
	}
	return out
}

func listedAttributes(srv contract.ClusterServer) map[datatype.AttributeID]bool {
	out := map[datatype.AttributeID]bool{}
	for _, id := range srv.MatterDescribe().Attributes {
		out[id] = true
	}
	return out
}

// decodeExtensionFieldSets is matter.js #decodeExtensionFieldSets: sets for
// clusters the endpoint does not have are skipped, a repeated cluster
// keeps its last set, an attribute that is not scene-able there or a pair
// that does not carry exactly one value of the attribute's type rejects the
// whole command (false → INVALID_COMMAND).
func (s *ScenesManagement) decodeExtensionFieldSets(sets []ExtensionFieldSet) ([]SceneClusterValues, bool) {
	known := s.endpointSceneAttributes()
	var out []SceneClusterValues
	for _, set := range sets {
		attrs, ok := known[set.ClusterID]
		if !ok {
			continue
		}
		out = slicesDeleteCluster(out, set.ClusterID)
		values := SceneClusterValues{ClusterID: set.ClusterID}
		for _, pair := range set.AttributeValueList {
			var def *sceneAttr
			for i := range attrs {
				if attrs[i].id == pair.AttributeID {
					def = &attrs[i]
				}
			}
			if def == nil || pair.Fields != 1 || pair.Tag != def.tag {
				return nil, false
			}
			values.Values = setSceneValue(values.Values, decodeSceneValue(*def, pair.Unsigned))
		}
		if len(values.Values) > 0 {
			out = append(out, values)
		}
	}
	return out, true
}

func slicesDeleteCluster(in []SceneClusterValues, clusterID datatype.ClusterID) []SceneClusterValues {
	out := in[:0]
	for _, v := range in {
		if v.ClusterID != clusterID {
			out = append(out, v)
		}
	}
	return out
}

func setSceneValue(in []SceneAttributeValue, v SceneAttributeValue) []SceneAttributeValue {
	for i := range in {
		if in[i].AttributeID == v.AttributeID {
			in[i] = v
			return in
		}
	}
	return append(in, v)
}

// decodeSceneValue applies matter.js's out-of-range rules: a boolean other
// than 0/1 is null when nullable and FALSE otherwise; a number above the
// bound is null when nullable and the closest valid value (the bound)
// otherwise.
func decodeSceneValue(def sceneAttr, raw uint64) SceneAttributeValue {
	v := SceneAttributeValue{AttributeID: def.id}
	switch {
	case def.boolean:
		switch {
		case raw <= 1:
			v.Unsigned = raw
		case def.nullable:
			v.Null = true
		default:
			v.Unsigned = 0
		}
	case raw > def.max:
		if def.nullable {
			v.Null = true
		} else {
			v.Unsigned = def.max
		}
	default:
		v.Unsigned = raw
	}
	return v
}

// encodeExtensionFieldSets is matter.js #encodeExtensionFieldSets: a null
// boolean travels as 0xFF, a null unsigned number as its type's maximum.
func (s *ScenesManagement) encodeExtensionFieldSets(values []SceneClusterValues) []ExtensionFieldSet {
	out := []ExtensionFieldSet{}
	for _, cv := range values {
		set := ExtensionFieldSet{ClusterID: cv.ClusterID}
		for _, v := range cv.Values {
			def, ok := sceneAttrDef(cv.ClusterID, v.AttributeID)
			if !ok {
				continue
			}
			pair := AttributeValuePair{AttributeID: v.AttributeID, Tag: def.tag, Unsigned: v.Unsigned, Fields: 1}
			if v.Null {
				pair.Unsigned = 0xFF
				if def.tag == 3 {
					pair.Unsigned = 0xFFFF
				}
			}
			set.AttributeValueList = append(set.AttributeValueList, pair)
		}
		if len(set.AttributeValueList) > 0 {
			out = append(out, set)
		}
	}
	return out
}

func sceneAttrDef(clusterID datatype.ClusterID, attrID datatype.AttributeID) (sceneAttr, bool) {
	for _, a := range sceneableAttributes[clusterID] {
		if a.id == attrID {
			return a, true
		}
	}
	return sceneAttr{}, false
}

// captureValues is matter.js #collectSceneAttributeValues: the current
// value of every scene-able attribute of the endpoint.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (s *ScenesManagement) captureValues() []SceneClusterValues {
	if s.cfg.Siblings == nil {
		return nil
	}
	known := s.endpointSceneAttributes()
	var out []SceneClusterValues
	for _, srv := range s.cfg.Siblings() {
		attrs := known[srv.MatterDescribe().ID]
		if len(attrs) == 0 {
			continue
		}
		cv := SceneClusterValues{ClusterID: srv.MatterDescribe().ID}
		for _, a := range attrs {
			raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a.id)
			if !ok {
				continue
			}
			v := SceneAttributeValue{AttributeID: a.id}
			switch x := raw.(type) {
			case nil:
				v.Null = true
			case bool:
				if x {
					v.Unsigned = 1
				}
			default:
				n, isNum := asUint64(raw)
				if !isNum {
					continue
				}
				v.Unsigned = n
			}
			cv.Values = append(cv.Values, v)
		}
		if len(cv.Values) > 0 {
			out = append(out, cv)
		}
	}
	return out
}

func asUint64(v any) (uint64, bool) {
	switch x := v.(type) {
	case uint8:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	case int:
		return uint64(max(x, 0)), true //nolint:gosec // clamped
	case *uint8:
		if x == nil {
			return 0, false
		}
		return uint64(*x), true
	case *uint16:
		if x == nil {
			return 0, false
		}
		return uint64(*x), true
	}
	return 0, false
}

// SceneValuesApplier is the optional capability of a scene-able cluster
// server that recalls a scene's values itself: matter.js's
// ScenesManagementServer.implementScenes(behavior, applyFunc), where each
// cluster registers its own #applySceneValues. values holds the scene's
// non-null values by attribute id (matter.js passes them as a struct and
// each apply function tests `typeof value === "number"`); transitionMs is
// the scene's transition in milliseconds. light.ColorControlServer,
// levelcontrol.Server and onoff.Server implement it.
//
// The error is the apply's failure — matter.js's applyFunc returns a
// promise that can reject (Mirrors matter.js packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:908-911
// at effbe2151). The recall logs it and goes on ([ScenesManagement]'s
// applyValues).
type SceneValuesApplier interface {
	MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error
}

// SceneInvalidator is the optional capability of a scene-able cluster
// server that invalidates the current scene from its own command logic, as
// matter.js's OnOffServer does only when OnOff actually changes
// (OnOffServer.ts:98-101, :120-123 at effbe2151) and its LevelControlServer and
// ColorControlServer only past the ExecuteIfOff gate.
// MatterInvalidatesScenes reports whether it does so now; the endpoint
// then leaves the invalidation after that server's commands to it.
// onoff.Server, levelcontrol.Server and light.ColorControlServer implement
// it.
type SceneInvalidator interface {
	MatterInvalidatesScenes() bool
}

// presentValues returns a scene's non-null values by attribute id.
func presentValues(cv SceneClusterValues) map[datatype.AttributeID]uint64 {
	out := make(map[datatype.AttributeID]uint64, len(cv.Values))
	for _, v := range cv.Values {
		if !v.Null {
			out[v.AttributeID] = v.Unsigned
		}
	}
	return out
}

// applyValues recalls a scene through the servers' own apply functions
// ([SceneValuesApplier]), as matter.js's per-cluster #applySceneValues do
// (OnOffServer, LevelControlServer and ColorControlServer). A scene-able
// server without one — a host's own — is driven through its commands,
// where matter.js logs a warning and ignores the values
// (ScenesManagementServer.ts:912-916 at effbe2151):
// OnOff On/Off, LevelControl MoveToLevel with ExecuteIfOff (matter.js's own
// server: LevelControlServer.ts:880, moveToLevelLogic with
// executeIfOff), ColorControl MoveToColorTemperature or
// MoveToHueAndSaturation for the stored color mode. transitionMs is the
// scene's transition in milliseconds; the commands take tenths of a second.
//
// A cluster whose apply fails is logged at Warn and the others are still
// applied; the recall stays a success and its scene becomes current.
// Mirrors matter.js packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:918-922 at effbe2151
// (Promise.all(...).then(..., error => logger.warn(...))) and :461-462
// (recallScene marks the scene active after the apply), not chip's
// fail-fast SceneApplyEFS.
func (s *ScenesManagement) applyValues(ctx context.Context, values []SceneClusterValues, transitionMs uint32) {
	if s.cfg.Siblings == nil {
		return
	}
	servers := map[datatype.ClusterID]contract.ClusterServer{}
	for _, srv := range s.cfg.Siblings() {
		servers[srv.MatterDescribe().ID] = srv
	}
	tenths := uint16(min(transitionMs/100, 0xFFFE)) //nolint:gosec // clamped
	get := func(cv SceneClusterValues, id datatype.AttributeID) (SceneAttributeValue, bool) {
		for _, v := range cv.Values {
			if v.AttributeID == id {
				return v, true
			}
		}
		return SceneAttributeValue{}, false
	}
	for _, cv := range values {
		srv := servers[cv.ClusterID]
		if srv == nil {
			continue
		}
		if applier, ok := srv.(SceneValuesApplier); ok {
			if err := applier.MatterApplySceneValues(ctx, presentValues(cv), transitionMs); err != nil {
				s.cfg.State.logger().WarnContext(ctx, "scenes: a cluster refused the recalled scene values", "cluster", cv.ClusterID, "err", err)
			}
			continue
		}
		switch cv.ClusterID {
		case 0x0006:
			if v, ok := get(cv, 0x0000); ok && !v.Null {
				current, _ := srv.MatterRead(ctx, 0x0000)
				if b, isBool := current.(bool); isBool && b == (v.Unsigned == 1) {
					continue
				}
				cmd := datatype.CommandID(0x00) // Off
				if v.Unsigned == 1 {
					cmd = 0x01 // On
				}
				_, _ = srv.MatterInvoke(ctx, cmd, nil)
			}
		case 0x0008:
			if v, ok := get(cv, 0x0000); ok && !v.Null {
				_, _ = srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
					Level: uint8(v.Unsigned), TransitionTime: spec.ValueOf(tenths), OptionsMask: 1, OptionsOverride: 1, //nolint:gosec // bounded by 254
				})
			}
		case 0x0300:
			mode, hasMode := get(cv, 0x4001)
			if ct, ok := get(cv, 0x0007); ok && !ct.Null && (!hasMode || mode.Unsigned == 2) {
				_, _ = srv.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{
					ColorTemperatureMireds: uint16(ct.Unsigned), TransitionTime: tenths, OptionsMask: 1, OptionsOverride: 1, //nolint:gosec // bounded by 65279
				})
				continue
			}
			hue, okH := get(cv, 0x4000)
			sat, okS := get(cv, 0x0001)
			if okH && okS && !hue.Null && !sat.Null && (!hasMode || mode.Unsigned == 0 || mode.Unsigned == 3) {
				_, _ = srv.MatterInvoke(ctx, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{
					Hue: uint8(hue.Unsigned >> 8), Saturation: uint8(sat.Unsigned), TransitionTime: tenths, //nolint:gosec // bounded
					OptionsMask: 1, OptionsOverride: 1,
				})
			}
		}
	}
}
