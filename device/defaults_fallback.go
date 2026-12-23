// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The values of a generated default server that neither the device type,
// the host's Initial nor the definition gives — the attributes a wildcard
// read would otherwise answer UnsupportedAttribute for though the server
// lists them.
//
// matter.js starts the state of a behaviour at SelectDefaultValue for every
// attribute it supports and neither a base class nor a known default gives
// a value of its own
// (packages/node/src/behavior/internal/ClusterDerivation.ts:168-180,
// packages/model/src/logic/SelectDefaultValue.ts:22-34 and
// defaultValueForMetatype :143-185 at effbe2151): the cluster's revision for
// ClusterRevision (:28-31), else null for a nullable struct or bitmap
// without a stated default (:144-152), else the stated default, else null
// for a nullable attribute, 0 for a number, false for a boolean, an empty list,
// and an empty bitmap or struct; an enum, a string and bytes have none.
// Then the default server's initialize fills what the state still leaves
// unset ([initializeDefaults]).

// initializeDefaults are the values matter.js's default servers set in
// initialize when the state leaves them unset, by cluster, for the
// generated server the kit falls back to.
var initializeDefaults = map[datatype.ClusterID]func(features uint32, initial map[datatype.AttributeID]any){
	// FanControlServer.initialize (packages/node/src/behaviors/fan-control/FanControlServer.ts:14-18
	// at effbe2151): FanMode Off.
	fandef.ClusterID: func(_ uint32, initial map[datatype.AttributeID]any) {
		setUnset(initial, fandef.AttrFanMode, fandef.FanModeOff)
	},
	// SmokeCoAlarmBaseServer.initialize (packages/node/src/behaviors/smoke-co-alarm/SmokeCoAlarmServer.ts:19-41
	// at effbe2151): ExpressedState Normal, SmokeState and COState Normal
	// with their features, BatteryAlert Normal, TestInProgress and
	// HardwareFaultAlert false, EndOfServiceAlert Normal.
	smokedef.ClusterID: func(features uint32, initial map[datatype.AttributeID]any) {
		setUnset(initial, smokedef.AttrExpressedState, smokedef.ExpressedStateNormal)
		if features&uint32(smokedef.FeatureSmokeAlarm) != 0 {
			setUnset(initial, smokedef.AttrSmokeState, smokedef.AlarmStateNormal)
		}
		if features&uint32(smokedef.FeatureCoAlarm) != 0 {
			setUnset(initial, smokedef.AttrCoState, smokedef.AlarmStateNormal)
		}
		setUnset(initial, smokedef.AttrBatteryAlert, smokedef.AlarmStateNormal)
		setUnset(initial, smokedef.AttrTestInProgress, false)
		setUnset(initial, smokedef.AttrHardwareFaultAlert, false)
		setUnset(initial, smokedef.AttrEndOfServiceAlert, smokedef.EndOfServiceNormal)
	},
	// OccupancySensingServer.initialize (packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:22-66
	// at effbe2151): with a detector feature and the sensor type or its
	// bitmap unset, the bitmap from the features (PIR, Ultrasonic,
	// PhysicalContact) and the type from the bitmap — PirAndUltrasonic,
	// Pir, else PhysicalContact; Ultrasonic alone leaves the type unset,
	// as there ([sensing.OccupancySensorTypeFor], which the kit's
	// self-held server applies too). The generated server takes it only
	// for a selection that server refuses.
	occdef.ClusterID: func(features uint32, initial map[datatype.AttributeID]any) {
		_, hasType := initial[occdef.AttrOccupancySensorType]
		bmp, hasBmp := initial[occdef.AttrOccupancySensorTypeBitmap]
		if features == 0 || (hasType && hasBmp && bmp != occdef.OccupancySensorTypeBitmap(0)) {
			return
		}
		kind, b, typed, ok := sensing.OccupancySensorTypeFor(occdef.Feature(features))
		if !ok {
			return
		}
		initial[occdef.AttrOccupancySensorTypeBitmap] = b
		if typed {
			initial[occdef.AttrOccupancySensorType] = kind
		}
	},
}

func setUnset(initial map[datatype.AttributeID]any, id datatype.AttributeID, v any) {
	if _, ok := initial[id]; !ok {
		initial[id] = v
	}
}

// fillSelectDefaults gives every attribute srv lists and holds no value
// for its SelectDefaultValue fallback — null when nullable, 0 for a number
// or bitmap, false, an empty list — where the server takes it (a fallback
// its constraint refuses stays out, as matter.js's validation would refuse
// it). An enum, a string, bytes and a struct get none.
func fillSelectDefaults(ctx context.Context, def *spec.Cluster, srv contract.ClusterServer) {
	setter, settable := srv.(specserver.AttributeSetter)
	if !settable {
		return
	}
	for _, id := range srv.MatterDescribe().Attributes {
		if _, held := srv.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), id); held {
			continue
		}
		a := def.Attribute(id)
		if a == nil {
			continue
		}
		v, ok := selectDefault(a)
		if !ok {
			continue
		}
		_ = setter.SetAttributes(ctx, specbase.Values{id: v})
	}
}

// selectDefault is defaultValueForMetatype's fallback for a, in the form a
// generated server stores.
func selectDefault(a *spec.Attribute) (any, bool) {
	if a.Quality.Nullable {
		return nil, true
	}
	switch a.Type.Kind {
	case spec.KindUint, spec.KindBitmap, spec.KindInt, spec.KindFloat32, spec.KindFloat64:
		return typedDefault(a, 0)
	case spec.KindBool:
		return false, true
	case spec.KindList:
		return []any{}, true
	case spec.KindAny, spec.KindString, spec.KindBytes, spec.KindEnum, spec.KindStruct:
	}
	return nil, false
}
