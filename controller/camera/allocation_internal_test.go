// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/contract"
)

// TestStreamRoomOrder: room is made with the stream that is missed least —
// ours before another controller's, a snapshot stream before a video stream,
// video the request could not share before video it could — and another
// controller's video it could share stays. A stream the camera refuses to free
// is not tried again.
func TestStreamRoomOrder(t *testing.T) {
	t.Parallel()
	small, large := resolution{640, 360}, resolution{1920, 1080}
	video := func(id uint16, size resolution) allocatedVideoStream {
		return allocatedVideoStream{videoStreamID: id, streamUsage: liveView, videoCodec: csdef.VideoCodecH264, minResolution: size, maxResolution: size, minFrameRate: 1, maxFrameRate: 30, minBitRate: 1, maxBitRate: 1000}
	}
	snapshot := func(id uint16) allocatedSnapshotStream {
		return allocatedSnapshotStream{snapshotStreamID: id, hardwareEncoder: true}
	}
	var asked []streamRef
	refused := streamRef{StreamVideo, 2}
	m, _, _ := managerWith(&cameraState{}, func(i *recordedInvoke) (any, error) {
		switch r := i.fields.(type) {
		case csdef.VideoStreamDeallocateRequest:
			asked = append(asked, streamRef{StreamVideo, r.VideoStreamId})
		case csdef.SnapshotStreamDeallocateRequest:
			asked = append(asked, streamRef{StreamSnapshot, r.SnapshotStreamId})
		}
		if asked[len(asked)-1] == refused {
			return nil, &interaction.StatusError{Status: contract.StatusInvalidInState}
		}
		return nil, nil
	})
	bounds := videoCallerBounds{videoRangeBounds: videoRangeBounds{maxResolution: small}, limits: selectedVideoCodecLimits{codec: csdef.VideoCodecH264}}
	r := &streamRoom{
		m: m, t: tTarget, scope: &allocationScope{}, bounds: &bounds,
		video:     []allocatedVideoStream{video(1, small), video(2, large), video(3, small), video(4, large), video(5, large)},
		snapshots: []allocatedSnapshotStream{snapshot(1), snapshot(2)},
	}
	for _, s := range []allocatedStream{r.video[0], r.video[1], r.video[3], r.snapshots[1]} {
		m.leases.allocated(tTarget, s)
	}
	for r.make(t.Context()) { //nolint:revive // every victim there is
	}
	want := []streamRef{{StreamSnapshot, 2}, refused, {StreamVideo, 4}, {StreamVideo, 1}, {StreamSnapshot, 1}, {StreamVideo, 5}}
	if len(asked) != len(want) {
		t.Fatalf("freed %v, want %v", asked, want)
	}
	for i := range want {
		if asked[i] != want[i] {
			t.Fatalf("freed %v, want %v", asked, want)
		}
	}
	if got := r.evicted(); len(got) != 3 || got[0] != 4 || got[1] != 1 || got[2] != 5 {
		t.Errorf("evicted %v, want the video streams 4, 1 and 5", got)
	}
}

// TestRefusedAllocation: which refusals leave another allocation to try.
func TestRefusedAllocation(t *testing.T) {
	t.Parallel()
	lost, own := errors.New("lost"), stackError("own")
	outside := func() *IncompatibleError { return &IncompatibleError{Reason: ReasonBounds} }
	status := func(s contract.Status) error { return &interaction.StatusError{Status: s} }
	for _, c := range []struct {
		err  error
		want ladderReaction
		ends bool
	}{
		{status(contract.StatusDynamicConstraintError), reactUnservable, false},
		{status(contract.StatusResourceExhausted), reactCapacity, false},
		{status(contract.StatusConstraintError), reactIncompatible, true},
		{status(contract.StatusInvalidInState), reactRethrow, true},
		{lost, reactRethrow, true},
		{own, reactRethrow, true},
	} {
		got, final := refusedAllocation(c.err, outside)
		if got != c.want || (final != nil) != c.ends {
			t.Errorf("%v: %v, %v; want %v, ends %v", c.err, got, final, c.want, c.ends)
		}
		var e *IncompatibleError
		if c.want == reactIncompatible && (!errors.As(final, &e) || e.DeviceStatus == nil || *e.DeviceStatus != contract.StatusConstraintError) {
			t.Errorf("%v ends with %+v, want the bounds with the status", c.err, final)
		}
	}
}
