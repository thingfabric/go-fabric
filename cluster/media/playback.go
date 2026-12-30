// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func playbackValues(st mpdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		mpdef.AttrCurrentState:         st.CurrentState,
		mpdef.AttrStartTime:            nullOr(st.StartTime),
		mpdef.AttrDuration:             nullOr(st.Duration),
		mpdef.AttrSampledPosition:      nullOr(st.SampledPosition),
		mpdef.AttrPlaybackSpeed:        st.PlaybackSpeed,
		mpdef.AttrSeekRangeEnd:         nullOr(st.SeekRangeEnd),
		mpdef.AttrSeekRangeStart:       nullOr(st.SeekRangeStart),
		mpdef.AttrActiveAudioTrack:     nullOr(st.ActiveAudioTrack),
		mpdef.AttrAvailableAudioTracks: nullListOr(st.AvailableAudioTracks),
		mpdef.AttrActiveTextTrack:      nullOr(st.ActiveTextTrack),
		mpdef.AttrAvailableTextTracks:  nullListOr(st.AvailableTextTracks),
		mpdef.AttrAvailableCommands:    commandsOrNone(st.AvailableCommands),
		mpdef.AttrContentInfo:          nullOr(st.ContentInfo),
	}
}

// commandsOrNone is *p, or the empty list when p is nil: a host that states no
// available commands names none, as one that states no ContentInfo has null. The attribute's null is set through
// [specserver.Server]'s Set and stays until the host states another value.
//
// Mirrors connectedhomeip
// src/app/clusters/media-playback-server/media-playback-delegate.h:60-61
// (HandleGetAvailableCommands, HandleGetContentInfo) at 043d5633. That server
// has the two attributes only where its application asks for them, this one
// always (BD-Matter-Preview17-MediaPlaybackContent).
func commandsOrNone(p *[]uint32) []uint32 {
	if p == nil || *p == nil {
		return []uint32{}
	}
	return *p
}

// PlaybackConfig carries the construction parameters of a MediaPlayback
// server.
type PlaybackConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port mpdef.Playback
	// Features is the FeatureMap (AS, VS, TT, AT, AA).
	Features mpdef.Feature
	// Events lists the optional events emitted: EventStateChanged.
	Events []datatype.EventID
	// Initial is the state the server starts with. AvailableCommands and
	// ContentInfo are served from Matter 1.7 on: without a value they are the
	// empty list and null.
	Initial mpdef.State
}

// PlaybackServer is a MediaPlayback (0x0506) server.
type PlaybackServer struct {
	*specserver.Server
	stateful[mpdef.State]
}

// NewPlayback builds a MediaPlayback server over cfg.Port.
func NewPlayback(cfg PlaybackConfig) (*PlaybackServer, error) {
	if err := versiondef.Check(cfg.Version, "media.PlaybackConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: MediaPlayback", ErrNilPort)
	}
	p := cfg.Port
	startOver, hasStartOver := p.(mpdef.PlaybackStartOver)
	previous, hasPrevious := p.(mpdef.PlaybackPrevious)
	next, hasNext := p.(mpdef.PlaybackNext)
	speed, hasSpeed := p.(mpdef.PlaybackVariableSpeed)
	skip, hasSkip := p.(mpdef.PlaybackSkip)
	seek, hasSeek := p.(mpdef.PlaybackSeek)
	audio, hasAudio := p.(mpdef.PlaybackAudioTracks)
	text, hasText := p.(mpdef.PlaybackTextTracks)
	cmds := []command{
		{mpdef.CmdPlay, true},
		{mpdef.CmdPause, true},
		{mpdef.CmdStop, true},
		{mpdef.CmdStartOver, hasStartOver},
		{mpdef.CmdPrevious, hasPrevious},
		{mpdef.CmdNext, hasNext},
		{mpdef.CmdRewind, hasSpeed},
		{mpdef.CmdFastForward, hasSpeed},
		{mpdef.CmdSkipForward, hasSkip},
		{mpdef.CmdSkipBackward, hasSkip},
		{mpdef.CmdSeek, hasSeek},
		{mpdef.CmdActivateAudioTrack, hasAudio},
		{mpdef.CmdActivateTextTrack, hasText},
		{mpdef.CmdDeactivateTextTrack, hasText},
	}
	s := &PlaybackServer{}
	h := handlers{}
	type transport = func(ctx context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error)
	// The payload-less transport commands.
	plain := func(cmdID datatype.CommandID, fn transport) {
		handleState(h, &s.stateful, cmdID, func(ctx context.Context, st *mpdef.State, _ struct{}) (any, error) { return fn(ctx, st) })
	}
	plain(mpdef.CmdPlay, p.Play)
	plain(mpdef.CmdPause, p.Pause)
	plain(mpdef.CmdStop, p.Stop)
	if hasStartOver {
		plain(mpdef.CmdStartOver, startOver.StartOver)
	}
	if hasPrevious {
		plain(mpdef.CmdPrevious, previous.Previous)
	}
	if hasNext {
		plain(mpdef.CmdNext, next.Next)
	}
	if hasSpeed {
		handleState(h, &s.stateful, mpdef.CmdRewind, func(ctx context.Context, st *mpdef.State, req mpdef.RewindRequest) (any, error) {
			return speed.Rewind(ctx, st, req)
		})
		handleState(h, &s.stateful, mpdef.CmdFastForward, func(ctx context.Context, st *mpdef.State, req mpdef.FastForwardRequest) (any, error) {
			return speed.FastForward(ctx, st, req)
		})
	}
	if hasSkip {
		handleState(h, &s.stateful, mpdef.CmdSkipForward, func(ctx context.Context, st *mpdef.State, req mpdef.SkipForwardRequest) (any, error) {
			return skip.SkipForward(ctx, st, req)
		})
		handleState(h, &s.stateful, mpdef.CmdSkipBackward, func(ctx context.Context, st *mpdef.State, req mpdef.SkipBackwardRequest) (any, error) {
			return skip.SkipBackward(ctx, st, req)
		})
	}
	if hasSeek {
		handleState(h, &s.stateful, mpdef.CmdSeek, func(ctx context.Context, st *mpdef.State, req mpdef.SeekRequest) (any, error) {
			return seek.Seek(ctx, st, req)
		})
	}
	if hasAudio {
		handleState(h, &s.stateful, mpdef.CmdActivateAudioTrack, statusOnly(audio.ActivateAudioTrack))
	}
	if hasText {
		handleState(h, &s.stateful, mpdef.CmdActivateTextTrack, statusOnly(text.ActivateTextTrack))
		handleState(h, &s.stateful, mpdef.CmdDeactivateTextTrack, func(ctx context.Context, st *mpdef.State, _ mpdef.DeactivateTextTrackRequest) (any, error) {
			return nil, text.DeactivateTextTrack(ctx, st)
		})
	}
	srv, err := newServer(mpdef.Definition(cfg.Version), specserver.Selection{
		Features: uint32(cfg.Features),
		Commands: optionalCommands(cmds),
		Events:   cfg.Events,
	}, specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: MediaPlayback: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, playbackValues, mpdef.State.Clone, storeState[mpdef.State]); err != nil {
		return nil, fmt.Errorf("media: MediaPlayback: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// EmitStateChanged emits StateChanged (event 0x00, info; media-playback.element.ts:83-95), which the
// server emits when cfg.Events lists it.
// ctx is the host's: entered (internal/hostcall.Enter), the event's
// emitter sees it, and the call is not abortable.
func (s *PlaybackServer) EmitStateChanged(ctx context.Context, ev mpdef.StateChangedEvent) error {
	return s.EmitEvent(hostcall.Enter(ctx), mpdef.EventStateChanged, ev)
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *PlaybackServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.Server.SetEndpoint(endpoint)
}
