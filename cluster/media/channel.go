// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// ChannelState is the Channel attribute state (channel.element.ts:30-41),
// the cluster's generated State. ChannelList (ChannelList feature, CL)
// defaults to the empty list (:31); Lineup (LineupInfo, LI) and
// CurrentChannel (optional) are nullable and read as null while nil.
type ChannelState = channeldef.State

func channelValues(st ChannelState) map[datatype.AttributeID]any {
	list := st.ChannelList
	if list == nil {
		list = []channeldef.ChannelInfoStruct{} // the element's default, :31
	}
	return map[datatype.AttributeID]any{
		channeldef.AttrChannelList:    spec.List[channeldef.ChannelInfoStruct](list),
		channeldef.AttrLineup:         nullOr(st.Lineup),
		channeldef.AttrCurrentChannel: nullOr(st.CurrentChannel),
	}
}

// Channels is the Channel host port (the generated [channeldef.Channels],
// the declaration's Channels). ChangeChannelByNumber and SkipChannel are
// mandatory (:57-69), status only; ChangeChannel (CL | LI, :43-55) answers
// ChangeChannelResponse. The port tunes and makes the channel current in
// st. A port that also implements [ChannelGuide] takes the ElectronicGuide
// commands, and [ChannelRecorder] RecordProgram's.
type Channels = channeldef.Channels

// ChannelGuide is GetProgramGuide, required with ElectronicGuide (EG,
// :71-98).
type ChannelGuide = channeldef.ChannelGuide

// ChannelRecorder is RecordProgram and CancelRecordProgram, required with
// RecordProgram and ElectronicGuide (RP & EG, :100-126); status only.
type ChannelRecorder = channeldef.ChannelRecorder

// ChannelsConfig carries the construction parameters of a Channel server.
type ChannelsConfig struct {
	// Port carries out the commands; required.
	Port Channels
	// Features is the FeatureMap (CL, LI, EG, RP).
	Features channeldef.Feature
	// Attributes lists the optional attributes served: AttrCurrentChannel.
	Attributes []datatype.AttributeID
	// Initial is the state the server starts with.
	Initial ChannelState
}

// ChannelsServer is a Channel (0x0504) server.
type ChannelsServer struct {
	*specserver.Server
	stateful[ChannelState]
}

// NewChannels builds a Channel server over cfg.Port.
func NewChannels(cfg ChannelsConfig) (*ChannelsServer, error) {
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: Channel", ErrNilPort)
	}
	port := cfg.Port
	guide, hasGuide := port.(ChannelGuide)
	recorder, hasRecorder := port.(ChannelRecorder)
	cmds := []command{
		{channeldef.CmdChangeChannel, true},
		{channeldef.CmdChangeChannelByNumber, true},
		{channeldef.CmdSkipChannel, true},
		{channeldef.CmdGetProgramGuide, hasGuide},
		{channeldef.CmdRecordProgram, hasRecorder},
		{channeldef.CmdCancelRecordProgram, hasRecorder},
	}
	s := &ChannelsServer{}
	h := handlers{}
	handleState(h, &s.stateful, channeldef.CmdChangeChannel, func(ctx context.Context, st *ChannelState, req channeldef.ChangeChannelRequest) (any, error) {
		return port.ChangeChannel(ctx, st, req)
	})
	handleState(h, &s.stateful, channeldef.CmdChangeChannelByNumber, statusOnly(port.ChangeChannelByNumber))
	handleState(h, &s.stateful, channeldef.CmdSkipChannel, statusOnly(port.SkipChannel))
	if hasGuide {
		handleState(h, &s.stateful, channeldef.CmdGetProgramGuide, func(ctx context.Context, st *ChannelState, req channeldef.GetProgramGuideRequest) (any, error) {
			return guide.GetProgramGuide(ctx, st, req)
		})
	}
	if hasRecorder {
		handleState(h, &s.stateful, channeldef.CmdRecordProgram, statusOnly(recorder.RecordProgram))
		handleState(h, &s.stateful, channeldef.CmdCancelRecordProgram, statusOnly(recorder.CancelRecordProgram))
	}
	srv, err := newServer(channeldef.Definition, specserver.Selection{Features: uint32(cfg.Features), Attributes: cfg.Attributes},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: Channel: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, channelValues, ChannelState.Clone, storeState[ChannelState]); err != nil {
		return nil, fmt.Errorf("media: Channel: %w", err)
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *ChannelsServer) SetAttributes(values map[datatype.AttributeID]any) error {
	return s.setAttributes(values)
}
