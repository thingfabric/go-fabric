// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/datatype"
)

// transportOnly is a MediaPlayback port with the three mandatory commands
// and none of the optional ones.
type transportOnly struct{}

func (transportOnly) Play(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

func (transportOnly) Pause(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

func (transportOnly) Stop(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

// TestAnOptionalCommandThePortLacksIsUnsupported: a declared Playback
// without the optional commands leaves them out of AcceptedCommandList,
// and Next answers UNSUPPORTED_COMMAND — matter.js's answer for a command
// the served cluster does not list (Status.UnsupportedCommand,
// CommandInvokeResponse.ts:269-271).
func TestAnOptionalCommandThePortLacksIsUnsupported(t *testing.T) {
	t.Parallel()
	playing := mpdef.PlaybackStatePlaying
	d, err := NewCastingVideoPlayer(context.Background(), testOptions("player"), req("CastingVideoPlayer", mpdef.Declare{Playback: transportOnly{}, Initial: mpdef.Patch{CurrentState: &playing}})...)
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Server(mpdef.ClusterID)
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{mpdef.CmdPlay, mpdef.CmdPause, mpdef.CmdStop}) {
		t.Errorf("AcceptedCommandList %v, want the three mandatory commands", got)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), mpdef.CmdNext, mpdef.NextRequest{})
	var status interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &status) || status.MatterStatusCode() != contract.StatusUnsupportedCommand {
		t.Errorf("Next: %v, want UNSUPPORTED_COMMAND", err)
	}
}
