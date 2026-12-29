// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// The composite device types pass the node's strict device-type
// validation with their components as parts — matter.js counts a simple
// component on an endpoint below the composite
// (DeviceTypeConformance.ts:602-619 at 2fc8945be) — and fail it without
// them (FloodlightCamera, StandardDeviceTypeCorpusTest.ts:328-332, and
// VideoDoorbell, StandardDeviceTypeCorpusTest.ts:355-359).
func TestCompositeDeviceTypesValidate(t *testing.T) {
	opts := func(key string) device.Options {
		return device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	camera := func(key string) *device.Camera {
		c, err := device.NewCamera(context.Background(), opts(key), cameraRequired())
		must(err)
		return c
	}
	doorbell, err := device.NewDoorbell(context.Background(), opts("doorbell"))
	must(err)
	vd, err := device.NewVideoDoorbell(context.Background(), opts("video-doorbell"), camera("vd-camera"), doorbell)
	must(err)
	light, err := device.NewOnOffLight(context.Background(), opts("flood-light"))
	must(err)
	fc, err := device.NewFloodlightCamera(context.Background(), opts("floodlight"), light, camera("fc-camera"))
	must(err)

	// The node's own root and the Camera's generated default servers carry
	// violations of their own; the composites' are what is judged here.
	compositeViolations := func(lg *bqLog) []bqRecord {
		var out []bqRecord
		for _, r := range violationsLogged(lg) {
			if dt := r.attrs["device_type"]; dt == "VideoDoorbell" || dt == "FloodlightCamera" {
				out = append(out, r)
			}
		}
		return out
	}
	site, lg := loggingSite(t)
	if d := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{vd, fc}}); d.Node() == nil {
		t.Fatal("the node did not start")
	}
	if got := compositeViolations(lg); len(got) != 0 {
		t.Errorf("composites logged %v", got)
	}

	// The bare composite, without its components, carries the violations
	// matter.js pins for it.
	bare, err := device.New(context.Background(), device.VideoDoorbellType(versiontest.Profile()), opts("bare"))
	must(err)
	site2, lg2 := loggingSite(t)
	_ = site2.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{bare}})
	got := compositeViolations(lg2)
	if len(got) != 2 || got[0].attrs["kind"] != "instanceCount" {
		t.Errorf("a bare VideoDoorbell logged %v, want its two instanceCount violations", got)
	}
}
