// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"regexp"
	"testing"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
)

// TestStartRequestTracks holds review C #37: a track is one value — the
// zero value defers, DemandVideo/DemandAudio demand within bounds,
// DeclineVideo/DeclineAudio decline — so a declined and bounded track
// cannot be stated, and each reaches the start's arguments as stated.
func TestStartRequestTracks(t *testing.T) {
	t.Parallel()
	var zero VideoTrack
	if zero.Declined() {
		t.Fatal("the zero VideoTrack declines")
	}
	if _, ok := zero.Bounds(); ok {
		t.Fatal("the zero VideoTrack demands")
	}
	if !DeclineVideo().Declined() || !DeclineAudio().Declined() {
		t.Fatal("a declined track is not declined")
	}
	if _, ok := DeclineVideo().Bounds(); ok {
		t.Fatal("a declined video track carries bounds")
	}
	rate := uint16(15)
	b, ok := DemandVideo(VideoBounds{MaxFrameRate: &rate}).Bounds()
	if !ok || b.MaxFrameRate != &rate || DemandVideo(VideoBounds{}).Declined() {
		t.Fatalf("a demanded video track: %+v, %v", b, ok)
	}
	if _, ok := DemandAudio(AudioBounds{}).Bounds(); !ok {
		t.Fatal("a demanded audio track carries no bounds")
	}

	for _, c := range []struct {
		video VideoTrack
		audio AudioTrack
		state [2]trackState
	}{
		{VideoTrack{}, AudioTrack{}, [2]trackState{trackDeferred, trackDeferred}},
		{DeclineVideo(), DemandAudio(AudioBounds{}), [2]trackState{trackDeclined, trackDemanded}},
		{DemandVideo(VideoBounds{}), DeclineAudio(), [2]trackState{trackDemanded, trackDeclined}},
	} {
		a := cmdErrStarted(t, func(r *StartRequest) { r.Video, r.Audio = c.video, c.audio })
		if a.videoState != c.state[0] || a.audioState != c.state[1] || (a.video != nil) != (c.state[0] == trackDemanded) || (a.audio != nil) != (c.state[1] == trackDemanded) {
			t.Fatalf("tracks %v: video %v %+v, audio %v %+v", c.state, a.videoState, a.video, a.audioState, a.audio)
		}
	}

	a := cmdErrStarted(t, func(r *StartRequest) { r.ICETransportPolicy = ICETransportPolicyRelay })
	if a.icePolicy == nil || *a.icePolicy != "relay" {
		t.Fatalf("ICETransportPolicyRelay reached the offer as %v", a.icePolicy)
	}
	if a := cmdErrStarted(t, nil); a.icePolicy != nil {
		t.Fatalf("the zero policy reached the offer as %q", *a.icePolicy)
	}
	a = cmdErrStarted(t, func(r *StartRequest) {
		r.Video = DemandVideo(VideoBounds{Codecs: []csdef.VideoCodecEnum{csdef.VideoCodecAv1, csdef.VideoCodecH264}})
	})
	if len(a.videoCodecs) != 2 || a.videoCodecs[0] != "AV1" || a.videoCodecs[1] != "H264" {
		t.Fatalf("typed video codecs reached the policy as %v", a.videoCodecs)
	}
}

// snakeKey is a lower-case word joined by an underscore: a WebSocket
// argument's key, which the Go API's refusals do not name (review C #37).
var snakeKey = regexp.MustCompile(`\b[a-z]+_[a-z_]+\b`)

// TestStartRequestRefusalsNameGoFields: every refusal of a start names the
// StartRequest field it refuses, not a host's wire key.
func TestStartRequestRefusalsNameGoFields(t *testing.T) {
	t.Parallel()
	zero16, zero8 := uint16(0), uint8(0)
	long := make([]byte, 200)
	for i := range long {
		long[i] = 'k'
	}
	tooMany := make([]wpdef.ICEServerStruct, iceServerLimits.maxServers+1)
	for i := range tooMany {
		tooMany[i] = wpdef.ICEServerStruct{Urls: []string{"stun:a.example"}}
	}
	for name, set := range map[string]func(r *StartRequest){
		"usage":       func(r *StartRequest) { r.Usage = csdef.StreamUsageInternal },
		"talkback":    func(r *StartRequest) { r.Offer, r.Talkback = nil, true },
		"key":         func(r *StartRequest) { r.Key = string(long) },
		"policy":      func(r *StartRequest) { r.ICETransportPolicy = ICETransportPolicy(long) },
		"ice servers": func(r *StartRequest) { r.ICEServers = tooMany },
		"ice server":  func(r *StartRequest) { r.ICEServers = []wpdef.ICEServerStruct{{}} },
		"frame rate":  func(r *StartRequest) { r.Video = DemandVideo(VideoBounds{MinFrameRate: &zero16}) },
		"resolution":  func(r *StartRequest) { r.Video = DemandVideo(VideoBounds{MaxResolution: cmdErrRes(0, 480)}) },
		"channels":    func(r *StartRequest) { r.Audio = DemandAudio(AudioBounds{ChannelCount: &zero8}) },
	} {
		_, err := cmdErrStart(t, set)
		cmdErrRefused(t, err, name)
		if k := snakeKey.FindString(err.Error()); k != "" {
			t.Errorf("%s: the refusal %q names the wire key %q", name, err, k)
		}
	}
}

// TestOwner holds review C #161: an owner is named by OwnerOf, and the
// zero Owner is no owner, not the name "".
func TestOwner(t *testing.T) {
	t.Parallel()
	o := OwnerOf("conn-1")
	if o.Name() != "conn-1" || o.IsZero() || o.String() != "conn-1" || o != OwnerOf("conn-1") || o == OwnerOf("conn-2") {
		t.Fatalf("OwnerOf(conn-1) = %+v", o)
	}
	var none Owner
	if !none.IsZero() || none.Name() != "" || none.String() != "(no owner)" || OwnerOf("") != none {
		t.Fatalf("the zero Owner = %+v", none)
	}
}

// TestStartNamesEachCodecOnce: a start that finds no codec in common names the
// camera's codecs, each once, however many trade-off points have it.
func TestStartNamesEachCodecOnce(t *testing.T) {
	t.Parallel()
	m, _, _ := managerWith(&cameraState{
		features: csdef.FeatureVideo,
		rateDistortionPoints: []rateDistortionPoint{
			{codec: csdef.VideoCodecH264, resolution: resolution{640, 360}},
			{codec: csdef.VideoCodecH264, resolution: resolution{1920, 1080}},
		},
	}, func(*recordedInvoke) (any, error) { return nil, nil })
	_, err := m.startStream(t.Context(), startArgs{t: tTarget, connectionID: "c", usage: liveView, videoCodecs: []string{"AV1"}})
	var e *IncompatibleError
	if !errors.As(err, &e) || len(e.Device) != 1 || e.Device[0] != "H264" {
		t.Fatalf("%v (%+v), want the camera's one codec named once", err, e)
	}
}
