// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/vocabseam"
	"thingfabric.dev/go-fabric/schema"
)

// sceneAttr is a scene-able attribute: how its value travels in an
// AttributeValuePairStruct and the largest value it takes.
type sceneAttr struct {
	id datatype.AttributeID
	// wide: the value travels in ValueUnsigned16, not in ValueUnsigned8.
	wide     bool
	boolean  bool
	nullable bool
	max      uint64
}

// sceneableAttributes are the attributes with the scene quality ("S") the
// cluster has in p's version, read from its definition; none for a cluster
// the version does not have. matter.js reads the quality from its model too
// (effectiveQuality, ScenesManagementServer.ts:836-839 at 2fc8945be).
func sceneableAttributes(p *schema.VersionProfile, cluster datatype.ClusterID) []sceneAttr {
	def := spec.DefinitionsOf(p).Cluster(cluster)
	if def == nil {
		return nil
	}
	var out []sceneAttr
	for i := range def.Attributes {
		if a := &def.Attributes[i]; a.Quality.Scene {
			if sa, ok := sceneAttrOf(a); ok {
				out = append(out, sa)
			}
		}
	}
	return out
}

// takesPart reports whether srv, a server of a cluster with scene-able
// attributes, takes part in the endpoint's scenes: it recalls a scene's
// values itself ([SceneValuesApplier]), as in matter.js the servers that call
// implementScenes do (OnOffServer.ts:62, LevelControlServer.ts:148,
// ColorControlServer.ts:417 at 2fc8945be), or it is a host's own server of
// one of the clusters [recallByCommand] drives. No other cluster is named
// here: one whose definition gives an attribute the quality joins with its
// server's port.
func takesPart(srv contract.ClusterServer, cluster datatype.ClusterID) bool {
	if _, ok := srv.(SceneValuesApplier); ok {
		return true
	}
	switch cluster {
	case onoffdef.ClusterID, lvldef.ClusterID, ccdef.ClusterID:
		return true
	}
	return false
}

// sceneAttrOf is a's place in an AttributeValuePairStruct: a boolean and an 8-bit
// number in ValueUnsigned8, a 16-bit one in ValueUnsigned16, as matter.js
// maps the types (ScenesManagementServer.ts:114-135 at 2fc8945be); ok is false
// for another type, which only a host's own definition can give the quality.
// The largest value is the
// constraint's when it is a number, else the type's, less the one a
// nullable number gives up for its null; a bound named by another attribute
// ("minLevel to maxLevel") bounds nothing here, as in matter.js's schemas
// (packages/types/src/common/ModelBounds.ts:89-108, a bound that is no
// number is none).
func sceneAttrOf(a *spec.Attribute) (out sceneAttr, ok bool) {
	out = sceneAttr{id: a.ID, nullable: a.Quality.Nullable}
	switch {
	case a.Type.Kind == spec.KindBool:
		out.boolean, out.max = true, 1
		return out, true
	case a.Type.Kind == spec.KindInt || a.Type.Bits != 8 && a.Type.Bits != 16:
		return sceneAttr{}, false
	case a.Type.Bits == 16:
		out.wide = true
	}
	out.max = 1<<a.Type.Bits - 1
	if out.nullable {
		out.max--
	}
	if a.Constraint.Max.IsInt() {
		out.max = min(out.max, uint64(a.Constraint.Max.Int)) //nolint:gosec // an unsigned type's bound
	}
	return out, true
}

// valueOf is what the pair p carries for the attribute; false unless p has
// exactly one value, in the field the attribute's values travel in.
func (a sceneAttr) valueOf(p scenesdef.AttributeValuePairStruct) (uint64, bool) {
	present := 0
	for _, has := range []bool{
		p.ValueUnsigned8 != nil, p.ValueSigned8 != nil, p.ValueUnsigned16 != nil, p.ValueSigned16 != nil,
		p.ValueUnsigned32 != nil, p.ValueSigned32 != nil, p.ValueUnsigned64 != nil, p.ValueSigned64 != nil,
	} {
		if has {
			present++
		}
	}
	switch {
	case present != 1:
		return 0, false
	case a.wide && p.ValueUnsigned16 != nil:
		return uint64(*p.ValueUnsigned16), true
	case !a.wide && p.ValueUnsigned8 != nil:
		return uint64(*p.ValueUnsigned8), true
	}
	return 0, false
}

// pairOf is v, a value of the attribute, as the pair it travels in: a null
// one as the largest value of the field.
func (a sceneAttr) pairOf(v SceneAttributeValue) scenesdef.AttributeValuePairStruct {
	p := scenesdef.AttributeValuePairStruct{AttributeId: a.id}
	if a.wide {
		n := uint16(math.MaxUint16)
		if !v.Null {
			n = uint16(min(v.Unsigned, math.MaxUint16)) //nolint:gosec // bounded
		}
		p.ValueUnsigned16 = &n
		return p
	}
	n := uint8(math.MaxUint8)
	if !v.Null {
		n = uint8(min(v.Unsigned, math.MaxUint8)) //nolint:gosec // bounded
	}
	p.ValueUnsigned8 = &n
	return p
}

// sceneSibling is a sibling server with scene-able attributes, those it
// serves.
type sceneSibling struct {
	srv     contract.ClusterServer
	cluster datatype.ClusterID
	attrs   []sceneAttr
}

// sceneSiblings returns the endpoint's servers that take part in scenes
// ([takesPart]) with the scene-able
// attributes they serve (matter.js implementScenes registers only
// attributes present on the endpoint), in the endpoint's order.
func (s *ScenesManagement) sceneSiblings() []sceneSibling {
	if s.cfg.Siblings == nil {
		return nil
	}
	var out []sceneSibling
	for _, srv := range s.cfg.Siblings() {
		d := srv.MatterDescribe()
		if !takesPart(srv, d.ID) {
			continue
		}
		attrs := slices.DeleteFunc(sceneableAttributes(s.cfg.Version, d.ID), func(a sceneAttr) bool {
			return !slices.Contains(d.Attributes, a.id)
		})
		if len(attrs) > 0 {
			out = append(out, sceneSibling{srv, d.ID, attrs})
		}
	}
	return out
}

// decodeExtensionFieldSets is matter.js #decodeExtensionFieldSets: sets for
// clusters the endpoint does not have are skipped, a repeated cluster
// keeps its last set, an attribute that is not scene-able there or a pair
// that does not carry exactly one value of the attribute's type rejects the
// whole command (false → INVALID_COMMAND). A value that decodes to null is
// stored as null here; matter.js rejects the command for it too
// (ScenesManagementServer.ts:622-625 at 2fc8945be).
func (s *ScenesManagement) decodeExtensionFieldSets(sets []scenesdef.ExtensionFieldSetStruct) ([]SceneClusterValues, bool) {
	siblings := s.sceneSiblings()
	var out []SceneClusterValues
	for _, set := range sets {
		at := slices.IndexFunc(siblings, func(b sceneSibling) bool { return b.cluster == set.ClusterId })
		if at < 0 {
			continue
		}
		attrs := siblings[at].attrs
		out = slices.DeleteFunc(out, func(v SceneClusterValues) bool { return v.ClusterID == set.ClusterId })
		values := SceneClusterValues{ClusterID: set.ClusterId}
		for _, pair := range set.AttributeValueList {
			i := slices.IndexFunc(attrs, func(a sceneAttr) bool { return a.id == pair.AttributeId })
			if i < 0 {
				return nil, false
			}
			raw, ok := attrs[i].valueOf(pair)
			if !ok {
				return nil, false
			}
			values.Values = setSceneValue(values.Values, decodeSceneValue(attrs[i], raw))
		}
		if len(values.Values) > 0 {
			out = append(out, values)
		}
	}
	return out, true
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

// decodeSceneValue reads a pair's value: a boolean other than 0/1 is null when
// nullable and FALSE otherwise; a number above the bound is the bound when the
// attribute is not nullable. An out-of-range value of a nullable attribute is
// stored as null, as connectedhomeip does
// (src/app/clusters/scenes-server/CodegenAttributeValuePairValidator.cpp:105-110);
// matter.js's decoder returns null too (ScenesManagementServer.ts:699-704) and
// its caller then refuses the command (ScenesManagementServer.ts:622-625).
// BD-chip-Scenes-OutOfRangeIsNull.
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

// encodeExtensionFieldSets is a scene's values as ViewScene answers them,
// without what is no scene-able attribute any more ([sceneAttr.pairOf]).
func (s *ScenesManagement) encodeExtensionFieldSets(values []SceneClusterValues) []scenesdef.ExtensionFieldSetStruct {
	out := []scenesdef.ExtensionFieldSetStruct{}
	for _, cv := range values {
		set := scenesdef.ExtensionFieldSetStruct{ClusterId: cv.ClusterID}
		attrs := sceneableAttributes(s.cfg.Version, cv.ClusterID)
		for _, v := range cv.Values {
			if i := slices.IndexFunc(attrs, func(a sceneAttr) bool { return a.id == v.AttributeID }); i >= 0 {
				set.AttributeValueList = append(set.AttributeValueList, attrs[i].pairOf(v))
			}
		}
		if len(set.AttributeValueList) > 0 {
			out = append(out, set)
		}
	}
	return out
}

// captureValues is matter.js #collectSceneAttributeValues: the current
// value of every scene-able attribute of the endpoint. A value that is no
// boolean and no number is left out of the scene, and logged.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (s *ScenesManagement) captureValues() []SceneClusterValues {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var out []SceneClusterValues
	for _, sibling := range s.sceneSiblings() {
		cv := SceneClusterValues{ClusterID: sibling.cluster}
		for _, a := range sibling.attrs {
			raw, ok := sibling.srv.MatterRead(ctx, a.id)
			if !ok {
				continue
			}
			n, null, ok := sceneNumber(raw)
			if !ok {
				s.cfg.State.logger().WarnContext(ctx, "scenes: an attribute's value cannot be stored in a scene", "cluster", sibling.cluster, "attribute", a.id, "type", fmt.Sprintf("%T", raw))
				continue
			}
			cv.Values = append(cv.Values, SceneAttributeValue{AttributeID: a.id, Unsigned: n, Null: null})
		}
		if len(cv.Values) > 0 {
			out = append(out, cv)
		}
	}
	return out
}

// sceneNumber is an attribute's value as a scene stores it: a boolean as 0
// or 1, an integer of any width or named type (a generated enum) as itself,
// a negative one as 0, a [spec.Nullable] or a pointer as what it holds. ok
// is false for anything else, a nil pointer included.
func sceneNumber(raw any) (n uint64, null, ok bool) {
	switch x := specbase.Underlying(raw).(type) {
	case nil:
		return 0, true, true
	case bool:
		if x {
			n = 1
		}
		return n, false, true
	case uint64:
		return x, false, true
	case int64:
		return uint64(max(x, 0)), false, true //nolint:gosec // clamped
	}
	v := reflect.ValueOf(raw)
	if v.Kind() == reflect.Pointer && !v.IsNil() {
		return sceneNumber(v.Elem().Interface())
	}
	if held, null, nullable := vocabseam.NullValue(raw); nullable {
		if null {
			held = nil
		}
		return sceneNumber(held)
	}
	return 0, false, false
}

// SceneValuesApplier is the optional capability of a scene-able cluster
// server that recalls a scene's values itself: matter.js's
// ScenesManagementServer.implementScenes(behavior, applyFunc), where each
// cluster registers its own #applySceneValues. values holds the scene's
// non-null values by attribute id (matter.js passes them as a struct and
// each apply function tests `typeof value === "number"`); transitionMs is
// the scene's transition in milliseconds. light.ColorControlServer,
// levelcontrol.Server, onoff.Server and modeselect.Server implement it. A
// server with it takes part in scenes with the attributes its definition, at
// the endpoint's version, gives the scene quality.
//
// The error is the apply's failure — matter.js's applyFunc returns a
// promise that can reject (Mirrors matter.js packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:908-911
// at 2fc8945be). The recall logs it and goes on ([ScenesManagement]'s
// applyValues).
type SceneValuesApplier interface {
	MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error
}

// SceneInvalidator is the optional capability of a scene-able cluster
// server that invalidates the current scene from its own command logic, as
// matter.js's OnOffServer does only when OnOff actually changes
// (OnOffServer.ts:98-101, :120-123 at 2fc8945be) and its LevelControlServer and
// ColorControlServer only past the ExecuteIfOff gate.
// MatterInvalidatesScenes reports whether it does so now; the endpoint
// then leaves the invalidation after that server's commands to it.
// onoff.Server, levelcontrol.Server, light.ColorControlServer and
// modeselect.Server implement it.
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
// (OnOffServer, LevelControlServer and ColorControlServer). A server
// without one is driven through its commands ([recallByCommand]).
// transitionMs is the scene's transition in milliseconds.
//
// A cluster whose apply fails is logged at Warn and the others are still
// applied; the recall stays a success and its scene becomes current.
// Mirrors matter.js packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:918-922 at 2fc8945be
// (Promise.all(...).then(..., error => logger.warn(...))) and :461-462
// (recallScene marks the scene active after the apply), not chip's
// fail-fast SceneApplyEFS.
//
// A scene that switches a device on at a level, at once, is one call of a
// device that ramps by itself ([onoffseam.RecallOn]), so it does not come on
// at another brightness first; refused, it changes neither cluster.
func (s *ScenesManagement) applyValues(ctx context.Context, values []SceneClusterValues, transitionMs uint32) {
	if s.cfg.Siblings == nil {
		return
	}
	servers := map[datatype.ClusterID]contract.ClusterServer{}
	for _, srv := range s.cfg.Siblings() {
		servers[srv.MatterDescribe().ID] = srv
	}
	values = s.sceneableValues(values)
	joined, refused := recallOnAtLevel(ctx, servers, values, transitionMs)
	if refused != nil {
		s.cfg.State.logger().WarnContext(ctx, "scenes: the device refused to switch on at the recalled level", "err", refused)
	}
	for _, cv := range values {
		srv := servers[cv.ClusterID]
		if srv == nil || joined && (cv.ClusterID == lvldef.ClusterID || cv.ClusterID == onoffdef.ClusterID && refused != nil) {
			continue
		}
		applier, ok := srv.(SceneValuesApplier)
		if !ok {
			recallByCommand(ctx, srv, cv.ClusterID, presentValues(cv), transitionMs)
			continue
		}
		if err := applier.MatterApplySceneValues(ctx, presentValues(cv), transitionMs); err != nil {
			s.cfg.State.logger().WarnContext(ctx, "scenes: a cluster refused the recalled scene values", "cluster", cv.ClusterID, "err", err)
		}
	}
}

// sceneableValues is values without what is no scene-able attribute at the
// server's version: a table a node of another version stored may hold more.
func (s *ScenesManagement) sceneableValues(values []SceneClusterValues) []SceneClusterValues {
	out := make([]SceneClusterValues, 0, len(values))
	for _, cv := range values {
		attrs := sceneableAttributes(s.cfg.Version, cv.ClusterID)
		cv.Values = slices.DeleteFunc(slices.Clone(cv.Values), func(v SceneAttributeValue) bool {
			return !slices.ContainsFunc(attrs, func(a sceneAttr) bool { return a.id == v.AttributeID })
		})
		if len(cv.Values) > 0 {
			out = append(out, cv)
		}
	}
	return out
}

// recallOnAtLevel is [onoffseam.RecallOn] for a recall at once of a scene
// that holds OnOff on and a CurrentLevel; joined is false for any other.
func recallOnAtLevel(ctx context.Context, servers map[datatype.ClusterID]contract.ClusterServer, values []SceneClusterValues, transitionMs uint32) (joined bool, err error) {
	srv := servers[lvldef.ClusterID]
	if transitionMs != 0 || srv == nil || onoffseam.RecallOn == nil {
		return false, nil
	}
	recalled := map[datatype.ClusterID]map[datatype.AttributeID]uint64{}
	for _, cv := range values {
		recalled[cv.ClusterID] = presentValues(cv)
	}
	level, ok := recalled[lvldef.ClusterID][lvldef.AttrCurrentLevel]
	if !ok || level > math.MaxUint8 || recalled[onoffdef.ClusterID][onoffdef.AttrOnOff] != 1 {
		return false, nil
	}
	return onoffseam.RecallOn(ctx, srv, uint8(level))
}

// recallByCommand recalls values, a scene's non-null ones, on a host's own
// server that has no [SceneValuesApplier]: OnOff On or Off,
// LevelControl MoveToLevel, ColorControl MoveToColorTemperature or
// MoveToHueAndSaturation for the stored color mode, with CurrentHue where the
// scene has it, each with ExecuteIfOff.
// A refused command changes nothing. It is this module's own: matter.js
// ignores the values of a cluster without an apply function and logs it
// (ScenesManagementServer.ts:912-915 at 2fc8945be;
// BD-Matter-Scenes-RecallByCommand).
func recallByCommand(ctx context.Context, srv contract.ClusterServer, cluster datatype.ClusterID, values map[datatype.AttributeID]uint64, transitionMs uint32) {
	const executeIfOff = 1
	tenths := uint16(min(transitionMs/100, 0xFFFE)) //nolint:gosec // clamped; the commands take tenths of a second
	switch cluster {
	case onoffdef.ClusterID:
		v, ok := values[onoffdef.AttrOnOff]
		if !ok {
			return
		}
		current, _ := srv.MatterRead(ctx, onoffdef.AttrOnOff)
		if on, isBool := current.(bool); isBool && on == (v == 1) {
			return
		}
		cmd := onoffdef.CmdOff
		if v == 1 {
			cmd = onoffdef.CmdOn
		}
		_, _ = srv.MatterInvoke(ctx, cmd, nil)
	case lvldef.ClusterID:
		if v, ok := values[lvldef.AttrCurrentLevel]; ok {
			_, _ = srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
				Level: uint8(v), TransitionTime: spec.ValueOf(tenths), OptionsMask: executeIfOff, OptionsOverride: executeIfOff, //nolint:gosec // bounded by 254
			})
		}
	case ccdef.ClusterID:
		mode, hasMode := values[ccdef.AttrEnhancedColorMode]
		inMode := func(modes ...ccdef.EnhancedColorModeEnum) bool {
			return !hasMode || slices.Contains(modes, ccdef.EnhancedColorModeEnum(mode)) //nolint:gosec // an enum8
		}
		if ct, ok := values[ccdef.AttrColorTemperatureMireds]; ok && inMode(ccdef.EnhancedColorModeColorTemperatureMireds) {
			_, _ = srv.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{
				ColorTemperatureMireds: uint16(ct), TransitionTime: tenths, OptionsMask: executeIfOff, OptionsOverride: executeIfOff, //nolint:gosec // a uint16's value
			})
			return
		}
		hue, okH := values[ccdef.AttrEnhancedCurrentHue]
		hue >>= 8
		if short, ok := values[ccdef.AttrCurrentHue]; ok && inMode(ccdef.EnhancedColorModeCurrentHueAndCurrentSaturation) {
			hue, okH = short, true
		}
		sat, okS := values[ccdef.AttrCurrentSaturation]
		if okH && okS && inMode(ccdef.EnhancedColorModeCurrentHueAndCurrentSaturation, ccdef.EnhancedColorModeEnhancedCurrentHueAndCurrentSaturation) {
			_, _ = srv.MatterInvoke(ctx, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{
				Hue: uint8(hue), Saturation: uint8(sat), TransitionTime: tenths, //nolint:gosec // bounded
				OptionsMask: executeIfOff, OptionsOverride: executeIfOff,
			})
		}
	}
}
