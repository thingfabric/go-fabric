// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package media_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/spec"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// transport is a Playback port with every optional command: it records
// the calls and the decoded requests, and moves the state after
// connectedhomeip's example player
// (examples/chef/common/clusters/media-playback/MediaPlaybackManager.cpp:137-320),
// simplified: Rewind and FastForward set one fixed speed, and StartOver,
// Previous, Next and SkipBackward leave the position.
type transport struct {
	calls []string
	reqs  []any
	err   error
}

func ok() (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{Status: mpdef.StatusSuccess, Data: spectest.Ptr("data response")}, nil
}

func (p *transport) step(name string, req any, st *mpdef.State, state mpdef.PlaybackStateEnum, speed float32) (mpdef.PlaybackResponse, error) {
	p.calls = append(p.calls, name)
	p.reqs = append(p.reqs, req)
	if p.err != nil {
		st.CurrentState = mpdef.PlaybackStateBuffering // a failed command must not commit this
		return mpdef.PlaybackResponse{}, p.err
	}
	st.CurrentState, st.PlaybackSpeed = state, speed
	return ok()
}

func (p *transport) Play(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("Play", nil, st, mpdef.PlaybackStatePlaying, 1)
}

func (p *transport) Pause(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("Pause", nil, st, mpdef.PlaybackStatePaused, 0)
}

func (p *transport) Stop(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("Stop", nil, st, mpdef.PlaybackStateNotPlaying, 0)
}

func (p *transport) StartOver(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("StartOver", nil, st, st.CurrentState, st.PlaybackSpeed)
}

func (p *transport) Previous(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("Previous", nil, st, mpdef.PlaybackStatePlaying, 1)
}

func (p *transport) Next(_ context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return p.step("Next", nil, st, mpdef.PlaybackStatePlaying, 1)
}

func (p *transport) Rewind(_ context.Context, st *mpdef.State, req mpdef.RewindRequest) (mpdef.PlaybackResponse, error) {
	return p.step("Rewind", req, st, mpdef.PlaybackStatePlaying, -1)
}

func (p *transport) FastForward(_ context.Context, st *mpdef.State, req mpdef.FastForwardRequest) (mpdef.PlaybackResponse, error) {
	return p.step("FastForward", req, st, mpdef.PlaybackStatePlaying, 2)
}

func (p *transport) SkipForward(_ context.Context, st *mpdef.State, req mpdef.SkipForwardRequest) (mpdef.PlaybackResponse, error) {
	st.SampledPosition = &mpdef.PlaybackPositionStruct{Position: spec.Nullable[uint64]{Value: req.DeltaPositionMilliseconds}}
	return p.step("SkipForward", req, st, st.CurrentState, st.PlaybackSpeed)
}

func (p *transport) SkipBackward(_ context.Context, st *mpdef.State, req mpdef.SkipBackwardRequest) (mpdef.PlaybackResponse, error) {
	return p.step("SkipBackward", req, st, st.CurrentState, st.PlaybackSpeed)
}

func (p *transport) Seek(_ context.Context, st *mpdef.State, req mpdef.SeekRequest) (mpdef.PlaybackResponse, error) {
	if st.Duration != nil && req.Position > *st.Duration {
		p.calls = append(p.calls, "Seek")
		return mpdef.PlaybackResponse{Status: mpdef.StatusSeekOutOfRange}, nil
	}
	st.SampledPosition = &mpdef.PlaybackPositionStruct{Position: spec.Nullable[uint64]{Value: req.Position}}
	return p.step("Seek", req, st, st.CurrentState, st.PlaybackSpeed)
}

func (p *transport) ActivateAudioTrack(_ context.Context, st *mpdef.State, req mpdef.ActivateAudioTrackRequest) error {
	p.calls, p.reqs = append(p.calls, "ActivateAudioTrack"), append(p.reqs, req)
	for _, tr := range *st.AvailableAudioTracks {
		if tr.Id == req.TrackId {
			st.ActiveAudioTrack = &tr
			return nil
		}
	}
	return contract.StatusError{Status: contract.StatusInvalidCommand}
}

func (p *transport) ActivateTextTrack(_ context.Context, st *mpdef.State, req mpdef.ActivateTextTrackRequest) error {
	p.calls, p.reqs = append(p.calls, "ActivateTextTrack"), append(p.reqs, req)
	st.ActiveTextTrack = &mpdef.TrackStruct{Id: req.TrackId, TrackAttributes: mpdef.TrackAttributesStruct{LanguageCode: "en"}}
	return nil
}

func (p *transport) DeactivateTextTrack(_ context.Context, st *mpdef.State) error {
	p.calls = append(p.calls, "DeactivateTextTrack")
	st.ActiveTextTrack = nil
	return nil
}

// basicTransport implements the mandatory commands only.
type basicTransport struct{ inner transport }

func (b *basicTransport) Play(ctx context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return b.inner.Play(ctx, st)
}

func (b *basicTransport) Pause(ctx context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return b.inner.Pause(ctx, st)
}

func (b *basicTransport) Stop(ctx context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	return b.inner.Stop(ctx, st)
}

const allPlaybackFeatures = mpdef.FeatureAdvancedSeek | mpdef.FeatureVariableSpeed | mpdef.FeatureTextTracks |
	mpdef.FeatureAudioTracks | mpdef.FeatureAudioAdvance

func newPlayer(t *testing.T) (*media.PlaybackServer, *transport) {
	t.Helper()
	port := &transport{}
	duration := uint64(80000)
	srv, err := media.NewPlayback(media.PlaybackConfig{
		Version:  versiontest.Profile(),
		Port:     port,
		Features: allPlaybackFeatures,
		Events:   []datatype.EventID{mpdef.EventStateChanged},
		Initial: mpdef.State{
			CurrentState: mpdef.PlaybackStatePaused, Duration: &duration,
			AvailableAudioTracks: &[]mpdef.TrackStruct{{Id: "a0", TrackAttributes: mpdef.TrackAttributesStruct{LanguageCode: "en"}}},
			AvailableTextTracks:  &[]mpdef.TrackStruct{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, port
}

// TestPlaybackTransportCommands: every command reaches the port with its
// decoded fields, the PlaybackResponse goes out as the port built it, and
// the state the port changed is what the attributes then read.
func TestPlaybackTransportCommands(t *testing.T) {
	t.Parallel()
	srv, port := newPlayer(t)
	got := changes(t, srv)
	for _, c := range []struct {
		cmd   datatype.CommandID
		req   spec.Encodable
		state mpdef.PlaybackStateEnum
		speed float32
	}{
		{mpdef.CmdPlay, mpdef.PlayRequest{}, mpdef.PlaybackStatePlaying, 1},
		{mpdef.CmdPause, mpdef.PauseRequest{}, mpdef.PlaybackStatePaused, 0},
		{mpdef.CmdFastForward, mpdef.FastForwardRequest{AudioAdvanceUnmuted: spectest.Ptr(true)}, mpdef.PlaybackStatePlaying, 2},
		{mpdef.CmdRewind, mpdef.RewindRequest{}, mpdef.PlaybackStatePlaying, -1},
		{mpdef.CmdNext, mpdef.NextRequest{}, mpdef.PlaybackStatePlaying, 1},
		{mpdef.CmdPrevious, mpdef.PreviousRequest{}, mpdef.PlaybackStatePlaying, 1},
		{mpdef.CmdStartOver, mpdef.StartOverRequest{}, mpdef.PlaybackStatePlaying, 1},
		{mpdef.CmdStop, mpdef.StopRequest{}, mpdef.PlaybackStateNotPlaying, 0},
	} {
		resp, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), c.cmd, c.req)
		if err != nil {
			t.Fatalf("0x%02X: %v", c.cmd, err)
		}
		r, _ := ok()
		wantResponse(t, mpdef.Definition(versiontest.Profile()), uint32(mpdef.CmdPlaybackResponse), resp.(mpdef.PlaybackResponse), r)
		if v := read(t, srv, mpdef.AttrCurrentState); v != uint8(c.state) {
			t.Errorf("0x%02X: CurrentState %v, want %d", c.cmd, v, c.state)
		}
		if v := read(t, srv, mpdef.AttrPlaybackSpeed); v != c.speed {
			t.Errorf("0x%02X: PlaybackSpeed %v, want %v", c.cmd, v, c.speed)
		}
	}
	if want := []string{"Play", "Pause", "FastForward", "Rewind", "Next", "Previous", "StartOver", "Stop"}; !slices.Equal(port.calls, want) {
		t.Errorf("calls %v, want %v", port.calls, want)
	}
	if ff, _ := port.reqs[2].(mpdef.FastForwardRequest); ff.AudioAdvanceUnmuted == nil || !*ff.AudioAdvanceUnmuted {
		t.Errorf("FastForward request %+v, want AudioAdvanceUnmuted true", port.reqs[2])
	}
	if !slices.Contains(*got, mpdef.AttrCurrentState) || !slices.Contains(*got, mpdef.AttrPlaybackSpeed) {
		t.Errorf("reported %v, want CurrentState and PlaybackSpeed", *got)
	}
	if st := srv.State(context.Background()); st.CurrentState != mpdef.PlaybackStateNotPlaying {
		t.Errorf("State %+v", st)
	}
}

// TestPlaybackSeekAndSkip: the position commands move SampledPosition; a
// Seek past the end answers the port's SeekOutOfRange in the response.
func TestPlaybackSeekAndSkip(t *testing.T) {
	t.Parallel()
	srv, port := newPlayer(t)
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdSeek, mpdef.SeekRequest{Position: 10000}); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, mpdef.AttrSampledPosition).(mpdef.PlaybackPositionStruct); v.Position.Value != 10000 {
		t.Errorf("SampledPosition %+v", v)
	}
	resp, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdSeek, mpdef.SeekRequest{Position: 100_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if r := resp.(mpdef.PlaybackResponse); r.Status != mpdef.StatusSeekOutOfRange {
		t.Errorf("Seek past the end: %+v", r)
	}
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdSkipForward, mpdef.SkipForwardRequest{DeltaPositionMilliseconds: 500}); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdSkipBackward, mpdef.SkipBackwardRequest{DeltaPositionMilliseconds: 500}); err != nil {
		t.Fatal(err)
	}
	if last := port.reqs[len(port.reqs)-1].(mpdef.SkipBackwardRequest); last.DeltaPositionMilliseconds != 500 {
		t.Errorf("SkipBackward request %+v", last)
	}
	// The nullable AS attributes read null until the port sets them.
	if v := read(t, srv, mpdef.AttrStartTime); v != nil {
		t.Errorf("StartTime %v, want null", v)
	}
	if v := read(t, srv, mpdef.AttrDuration); v != uint64(80000) {
		t.Errorf("Duration %v", v)
	}
}

// TestPlaybackTracks: the track commands are status-only; a StatusError
// from the port is the invoke's status and commits nothing.
func TestPlaybackTracks(t *testing.T) {
	t.Parallel()
	srv, _ := newPlayer(t)
	if resp, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdActivateAudioTrack, mpdef.ActivateAudioTrackRequest{TrackId: "a0"}); err != nil || resp != nil {
		t.Fatalf("ActivateAudioTrack: %v %v", resp, err)
	}
	if v := read(t, srv, mpdef.AttrActiveAudioTrack).(mpdef.TrackStruct); v.Id != "a0" {
		t.Errorf("ActiveAudioTrack %+v", v)
	}
	_, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdActivateAudioTrack, mpdef.ActivateAudioTrackRequest{TrackId: "none"})
	wantStatus(t, err, contract.StatusInvalidCommand)
	if v := read(t, srv, mpdef.AttrActiveAudioTrack).(mpdef.TrackStruct); v.Id != "a0" {
		t.Errorf("a refused command changed ActiveAudioTrack: %+v", v)
	}
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdActivateTextTrack, mpdef.ActivateTextTrackRequest{TrackId: "t1"}); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, mpdef.AttrActiveTextTrack).(mpdef.TrackStruct); v.Id != "t1" {
		t.Errorf("ActiveTextTrack %+v", v)
	}
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdDeactivateTextTrack, mpdef.DeactivateTextTrackRequest{}); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, mpdef.AttrActiveTextTrack); v != nil {
		t.Errorf("ActiveTextTrack %v, want null", v)
	}
	if v := read(t, srv, mpdef.AttrAvailableTextTracks); v == nil {
		t.Error("AvailableTextTracks null, want the empty list")
	}
}

// TestPlaybackPortError: a plain error is FAILURE, and the state the port
// changed before failing is not committed.
func TestPlaybackPortError(t *testing.T) {
	t.Parallel()
	srv, port := newPlayer(t)
	port.err = errPort
	_, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdPlay, mpdef.PlayRequest{})
	wantStatus(t, err, contract.StatusFailure)
	if !errors.Is(err, errPort) {
		t.Errorf("error %v does not wrap the port's", err)
	}
	if v := read(t, srv, mpdef.AttrCurrentState); v != uint8(mpdef.PlaybackStatePaused) {
		t.Errorf("CurrentState %v after a failed Play", v)
	}
	port.err = contract.StatusError{Status: contract.StatusBusy}
	_, err = invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdPause, mpdef.PauseRequest{})
	wantStatus(t, err, contract.StatusBusy)
}

// TestPlaybackOptionalCommands: a port without the optional commands
// leaves them out of AcceptedCommandList and they answer
// UNSUPPORTED_COMMAND; a feature whose commands the port lacks refuses
// construction.
func TestPlaybackOptionalCommands(t *testing.T) {
	t.Parallel()
	srv, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: &basicTransport{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{mpdef.CmdPlay, mpdef.CmdPause, mpdef.CmdStop}) {
		t.Errorf("AcceptedCommandList %v", got)
	}
	_, err = invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdNext, mpdef.NextRequest{})
	wantStatus(t, err, contract.StatusUnsupportedCommand)
	spectest.CheckServer(t, srv, mpdef.Definition(versiontest.Profile()), 0)

	for _, f := range []mpdef.Feature{mpdef.FeatureAdvancedSeek, mpdef.FeatureVariableSpeed, mpdef.FeatureTextTracks, mpdef.FeatureAudioTracks} {
		_, err := media.NewPlayback(media.PlaybackConfig{
			Version: versiontest.Profile(),
			Port:    &basicTransport{}, Features: f,
			Initial: mpdef.State{AvailableAudioTracks: &[]mpdef.TrackStruct{}, AvailableTextTracks: &[]mpdef.TrackStruct{}},
		})
		if !errors.Is(err, media.ErrNotImplemented) {
			t.Errorf("feature 0x%X without its commands: %v, want ErrNotImplemented", f, err)
		}
	}
	if _, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile()}); !errors.Is(err, media.ErrNilPort) {
		t.Errorf("no port: %v", err)
	}
}

// TestPlaybackSetAttributesAndEvent: a device-side change is checked and
// reported; StateChanged goes to the stamped endpoint at info priority.
func TestPlaybackSetAttributesAndEvent(t *testing.T) {
	t.Parallel()
	srv, _ := newPlayer(t)
	got := changes(t, srv)
	if err := srv.SetAttributes(context.Background(), mpdef.Patch{CurrentState: new(mpdef.PlaybackStateBuffering)}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*got, []datatype.AttributeID{mpdef.AttrCurrentState}) {
		t.Errorf("reported %v", *got)
	}
	// 9 is no PlaybackStateEnum value.
	if err := srv.SetAttributes(context.Background(), mpdef.Patch{CurrentState: new(mpdef.PlaybackStateEnum(9))}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("SetAttributes out of range: %v", err)
	}
	if v := read(t, srv, mpdef.AttrCurrentState); v != uint8(mpdef.PlaybackStateBuffering) {
		t.Errorf("CurrentState %v after a refused SetAttributes", v)
	}
	ev := &emitted{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(7)
	if err := srv.EmitStateChanged(context.Background(), mpdef.StateChangedEvent{CurrentState: mpdef.PlaybackStatePlaying}); err != nil {
		t.Fatal(err)
	}
	if len(ev.events) != 1 || ev.events[0].endpoint != 7 || ev.events[0].event != mpdef.EventStateChanged {
		t.Errorf("events %+v", ev.events)
	}
}
