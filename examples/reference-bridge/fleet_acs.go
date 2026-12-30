// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	acsdef "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// demoAmbient is the AmbientContextSensing of the hall motion sensor
// (fleet_sensors.go occupancySensor): the module's server
// (sensing.NewAmbientContext) with human activity, object counting,
// object identification and sound identification. No device type at the
// pin lists the cluster as a server (device/defaults_sensing.go), so the
// occupancy sensor mounts it as its declaration's HostServer.
//
// What the sensor senses arrives through the app pipe, after
// connectedhomeip's all-devices ambient-context-sensor
// (examples/all-devices-app/posix/named_pipe/translators/
// AmbientContextTranslator.cpp at 043d5633; TC-ACS-2.1, 3.1-3.3):
// SetAmbientContextSupport replaces AmbientContextTypeSupported,
// AddAmbientContextDetect adds one detection, SetObjectCount sets the
// object count. SetSensorFusionSupported is refused: the matter.js model
// has no SensorFusion feature (cluster/sensing's package doc).
type demoAmbient struct {
	srv *sensing.AmbientContext
}

// ambientKey is the hall motion sensor's StableKey (fleet.go endpoints):
// the endpoint the ACS commands name.
const ambientKey = device.StringKey("demo:occupancy:1")

// errWrongAmbientEndpoint: an ACS command named an endpoint that is not
// the ambient context sensor's.
var errWrongAmbientEndpoint = errors.New("not the ambient context sensor's endpoint")

// The sensor's hold times, as the all-devices sensor fixes them
// (LoggingAmbientContextSensor.cpp:36 at 043d5633): 1 s to 300 s,
// 10 s by default and at the start.
var (
	ambientHoldMin, ambientHoldMax, ambientHoldDefault = uint16(1), uint16(300), uint16(10)
)

// ambientSupported is AmbientContextTypeSupported at the start: an
// object, a sound and an activity, the list TC-ACS-3.1 and 3.2 set
// (TC_ACS_3_1.py:151-155 at 043d5633) before the app pipe replaces it.
func ambientSupported() []acsdef.Semtag {
	tag := func(ns acsdef.Namespace, t uint8) acsdef.Semtag {
		return acsdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: ns, Tag: t}
	}
	return []acsdef.Semtag{
		tag(acsdef.NamespaceIdentifiedObject, 3),
		tag(acsdef.NamespaceIdentifiedSound, 4),
		tag(acsdef.NamespaceIdentifiedHumanActivity, 3),
	}
}

func newDemoAmbient(v surface.Version) (*demoAmbient, error) {
	srv, err := sensing.NewAmbientContext(sensing.AmbientContextConfig{
		Version: matterProfile(v),
		Features: acsdef.FeatureHumanActivity | acsdef.FeatureObjectCounting |
			acsdef.FeatureObjectIdentification | acsdef.FeatureSoundIdentification,
		ServeObjectCount: true,
		HoldTimeLimits: &acsdef.HoldTimeLimitsStruct{
			HoldTimeMin: &ambientHoldMin, HoldTimeMax: &ambientHoldMax, HoldTimeDefault: &ambientHoldDefault,
		},
		HoldTime:                    &ambientHoldDefault,
		AmbientContextTypeSupported: ambientSupported(),
	})
	if err != nil {
		return nil, fmt.Errorf("ambient context sensing: %w", err)
	}
	return &demoAmbient{srv: srv}, nil
}

// declaration mounts the server on the sensor's endpoint.
func (a *demoAmbient) declaration() device.Declaration {
	return acsdef.Declare{HostServer: a.srv}
}

// ambientTag is one entry of an ACS command's AmbientContextType list:
// a semantic tag by its namespace (TypeId) and tag (TagId)
// (AmbientContextTranslator.cpp EncodeSemanticTagList :26-46).
type ambientTag struct {
	TypeID uint8 `json:"TypeId"`
	TagID  uint8 `json:"TagId"`
}

// semtags are the tags of an ACS command's list.
func semtags(list []ambientTag) []acsdef.Semtag {
	out := make([]acsdef.Semtag, 0, len(list))
	for _, t := range list {
		// No manufacturer code: the command carries none, chip's is null.
		out = append(out, acsdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: acsdef.Namespace(t.TypeID), Tag: t.TagID})
	}
	return out
}

// applyAmbient applies an ACS app-pipe command to the sensor at the
// endpoint it names.
func (f *fleet) applyAmbient(ctx context.Context, cmd pipeCommand) error {
	if f.ambient == nil {
		return fmt.Errorf("%s: the ambient context sensor is not built", cmd.Name)
	}
	if f.endpointOf != nil {
		if id, ok := f.endpointOf(ambientKey); !ok || id != cmd.EndpointID {
			return fmt.Errorf("%s: endpoint %d: %w", cmd.Name, cmd.EndpointID, errWrongAmbientEndpoint)
		}
	}
	srv := f.ambient.srv
	switch cmd.Name {
	case "SetAmbientContextSupport":
		if cmd.AmbientContextType == nil {
			return errors.New("SetAmbientContextSupport needs AmbientContextType")
		}
		list := semtags(*cmd.AmbientContextType)
		return srv.SetAttributes(ctx, acsdef.Patch{AmbientContextTypeSupported: &list})
	case "AddAmbientContextDetect":
		if cmd.AmbientContextType == nil {
			return errors.New("AddAmbientContextDetect needs AmbientContextType")
		}
		sensed := semtags(*cmd.AmbientContextType)
		slog.Info("ambient.detect", slog.Int("tags", len(sensed)))
		return srv.AddDetection(ctx, acsdef.AmbientContextTypeStruct{AmbientContextSensed: &sensed})
	case "SetObjectCount":
		if cmd.ObjectCount == nil {
			return errors.New("SetObjectCount needs ObjectCount")
		}
		return srv.SetObjectCount(ctx, *cmd.ObjectCount)
	case "SetSensorFusionSupported":
		return errors.New("SetSensorFusionSupported: the matter.js model has no SensorFusion feature, so the sensor serves none")
	}
	return fmt.Errorf("%q: %w", cmd.Name, errUnknownPipeCommand)
}
