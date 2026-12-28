// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/contract"
)

// TestVideoDefaults: a configured key frame interval and frame rate stand in
// the request for a new stream where the caller states none, the module's
// values stand there without them, and nothing else of the request changes.
func TestVideoDefaults(t *testing.T) {
	t.Parallel()
	request := func(cfg Config, hints *videoHints) csdef.VideoStreamAllocateRequest {
		t.Helper()
		defaults, err := cfg.videoDefaults()
		if err != nil {
			t.Fatal(err)
		}
		// The camera takes 120 frames per second.
		sel := computeVideoEnvelope(videoEnvelopeArgs{
			capabilities: videoCapabilitiesOf(vaFixedState()), limits: codecOnly(vaH264), hints: hints, defaults: defaults,
		})
		if sel.plan == nil {
			t.Fatalf("%+v: no window: %+v", cfg, sel.unsatisfiable)
		}
		return videoAllocateRequest(csdef.StreamUsageLiveView, sel.plan.envelope)
	}
	unset := request(Config{}, nil)
	if unset.KeyFrameInterval != 4000 || unset.MaxFrameRate != 30 || unset.MinFrameRate != 30 {
		t.Errorf("without a setting: every %d ms, %d to %d fps; want 4000 ms, 30 fps", unset.KeyFrameInterval, unset.MinFrameRate, unset.MaxFrameRate)
	}
	for _, tc := range []struct {
		name     string
		cfg      Config
		hints    *videoHints
		interval uint16
		rate     uint16
	}{
		{"the module's values stated", Config{KeyFrameInterval: 4 * time.Second, DefaultMaxFrameRate: 30}, nil, 4000, 30},
		{"an interval", Config{KeyFrameInterval: 2500 * time.Millisecond}, nil, 2500, 30},
		{"the longest interval", Config{KeyFrameInterval: 65500 * time.Millisecond}, nil, 65500, 30},
		{"a rate", Config{DefaultMaxFrameRate: 60}, nil, 4000, 60},
		{"a rate above the camera's", Config{DefaultMaxFrameRate: 500}, nil, 4000, 120},
		{"the caller's maximum", Config{DefaultMaxFrameRate: 60}, rangeHints(videoRangeBounds{maxFrameRate: 90}), 4000, 90},
		{"the caller's minimum", Config{DefaultMaxFrameRate: 15}, rangeHints(videoRangeBounds{minFrameRate: 25}), 4000, 25},
	} {
		want := unset
		want.KeyFrameInterval, want.MinFrameRate, want.MaxFrameRate = tc.interval, tc.rate, tc.rate
		if got := request(tc.cfg, tc.hints); got != want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, want)
		}
	}
}

// TestHostsFrameRateHoldsForEveryAsk: a start that states no frame rate asks no
// camera for more than the host's value, in the last window it tries neither, so
// a camera whose lowest rate is above it refuses the start; without a value the
// last window is open to the camera's own maximum, 120 frames per second.
func TestHostsFrameRateHoldsForEveryAsk(t *testing.T) {
	t.Parallel()
	atLeast := func(lowest uint16) func(*recordedInvoke) (any, error) {
		return func(r *recordedInvoke) (any, error) {
			f, ok := r.fields.(csdef.VideoStreamAllocateRequest)
			if ok && f.MaxFrameRate < lowest {
				return nil, statusErr(contract.StatusDynamicConstraintError)
			}
			return csdef.VideoStreamAllocateResponse{VideoStreamId: 7}, nil
		}
	}
	for _, tc := range []struct {
		name    string
		rate    uint16
		lowest  uint16
		hints   *videoHints
		highest uint16
		granted bool
	}{
		{"no value", 0, 100, nil, 120, true},
		{"a value below the camera's lowest rate", 15, 30, nil, 15, false},
		{"the module's value stated", 30, 100, nil, 30, false},
		{"a value the last window fits under", 60, 100, nil, 60, false},
		{"a value the camera takes", 60, 60, nil, 60, true},
		{"the request's own maximum", 15, 100, rangeHints(videoRangeBounds{maxFrameRate: 110}), 110, true},
		{"the request's own minimum", 15, 100, rangeHints(videoRangeBounds{minFrameRate: 40}), 40, false},
	} {
		m, io, _ := managerWith(vaFixedState(), atLeast(tc.lowest))
		defaults, err := (Config{DefaultMaxFrameRate: tc.rate}).videoDefaults()
		if err != nil {
			t.Fatal(err)
		}
		m.defaults = defaults
		_, err = m.resolveVideoStream(context.Background(), videoRequest{t: tTarget, usage: liveView, limits: codecOnly(vaH264), hints: tc.hints, allowEviction: true})
		var refused *IncompatibleError
		if tc.granted != (err == nil) || (err != nil && !errors.As(err, &refused)) {
			t.Errorf("%s: %v, want a stream: %t", tc.name, err, tc.granted)
		}
		var highest uint16
		asks := vaAllocates(io.recorded())
		for _, f := range asks {
			highest = max(highest, f.MaxFrameRate)
		}
		if highest != tc.highest {
			t.Errorf("%s: %d asks up to %d frames per second, want %d:\n%s", tc.name, len(asks), highest, tc.highest, strings.Join(vaSummaries(io.recorded()), "\n"))
		}
	}
}

// TestConfigRefused: an interval the command cannot carry is refused, by name.
func TestConfigRefused(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{-time.Millisecond, time.Microsecond, 4*time.Second + 1, 65501 * time.Millisecond} {
		if _, err := (Config{KeyFrameInterval: d}).videoDefaults(); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: %v, want ErrInvalidArgument", d, err)
		}
	}
}
