// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"errors"
	"testing"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/controller/camera"
)

// TestConfiguredVideoDefaultsReachTheCamera: the stream a camera allocated has
// the configured key frame interval and frame rate, and a value the command
// cannot carry is refused before the service claims its controller.
func TestConfiguredVideoDefaultsReachTheCamera(t *testing.T) {
	t.Parallel()
	s := newCamSite(t, true, camera.Config{KeyFrameInterval: 2 * time.Second, DefaultMaxFrameRate: 20})
	offer := acceptanceOffer
	// The camera's running stream ends at 1280x720; a larger one is new.
	size := csdef.VideoResolutionStruct{Width: 1920, Height: 1080}
	sess, err := s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView, Offer: &offer, Video: camera.DemandVideo(camera.VideoBounds{MinResolution: &size, MaxResolution: &size})})
	if err != nil {
		t.Fatal(err)
	}
	var video []camera.VideoEnvelope
	for _, l := range sess.Streams {
		if l.Video != nil {
			video = append(video, *l.Video)
		}
	}
	if len(video) != 1 || video[0].KeyFrameInterval != 2000 || video[0].MaxFrameRate != 20 {
		t.Errorf("the video streams are %+v, want one with a key frame every 2000 ms and 20 fps", video)
	}
	s.run(s.svc.Close)
	if _, err := camera.New(context.Background(), s.c, camera.Config{KeyFrameInterval: -time.Second}); !errors.Is(err, camera.ErrInvalidArgument) {
		t.Errorf("a negative interval: %v, want ErrInvalidArgument", err)
	}
	svc, err := camera.New(context.Background(), s.c, camera.Config{})
	if err != nil {
		t.Fatalf("after the refusal: %v", err)
	}
	s.run(svc.Close)
}
