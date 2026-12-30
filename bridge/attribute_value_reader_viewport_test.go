// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

type viewportPorts struct{}

func (viewportPorts) VideoStreamAllocate(context.Context, csdef.VideoStreamStruct) (uint16, error) {
	return 1, nil
}

func (viewportPorts) VideoStreamAllocated(context.Context, csdef.VideoStreamStruct, csdef.StreamAllocationAction) {
}
func (viewportPorts) VideoStreamModify(context.Context, uint16, *bool, *bool) error { return nil }
func (viewportPorts) VideoStreamDeallocate(context.Context, uint16) error           { return nil }

// TestAttributeValueReader_Viewport: a write of CameraAvStreamManagement's
// ViewportStruct decodes through the generated definition, so the server
// takes it (TC-AVSM-2.12 step 18 was answered CONSTRAINT_ERROR while the
// struct decoded to the primitive form).
func TestAttributeValueReader_Viewport(t *testing.T) {
	t.Parallel()
	path := im.ConcreteAttributePath{HasCluster: true, HasAttribute: true, Cluster: csdef.ClusterID, Attribute: csdef.AttrViewport}
	enc := tlv.NewEncoder()
	csdef.ViewportStruct{X1: 1, Y1: 1, X2: 1281, Y2: 721}.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dec := tlv.NewDecoder(b)
	av, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, advanceToContent(t, dec), dec)
	if err != nil {
		t.Fatal(err)
	}
	sensor := csdef.VideoSensorParamsStruct{SensorWidth: 1920, SensorHeight: 1080, MaxFps: 30}
	srv, err := camera.NewAvStream(camera.AvStreamConfig{
		Version:  versiontest.Profile(),
		Features: csdef.FeatureVideo, Video: viewportPorts{},
		Initial: csdef.Patch{
			VideoSensorParams:     new(sensor),
			MinViewportResolution: new(csdef.VideoResolutionStruct{Width: 640, Height: 360}),
			Viewport:              new(csdef.ViewportStruct{X2: 1920, Y2: 1080}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), csdef.AttrViewport, av.Value); err != nil {
		t.Fatalf("the decoded Viewport %T was refused: %v", av.Value, err)
	}
}
