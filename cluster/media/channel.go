// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func channelValues(st channeldef.State) map[datatype.AttributeID]any {
	list := st.ChannelList
	if list == nil {
		list = []channeldef.ChannelInfoStruct{} // the element's default, channel.element.ts:31
	}
	return map[datatype.AttributeID]any{
		channeldef.AttrChannelList:    spec.List[channeldef.ChannelInfoStruct](list),
		channeldef.AttrLineup:         nullOr(st.Lineup),
		channeldef.AttrCurrentChannel: nullOr(st.CurrentChannel),
	}
}

// ChannelsConfig carries the construction parameters of a Channel server.
type ChannelsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port channeldef.Channels
	// Features is the FeatureMap (CL, LI, EG, RP).
	Features channeldef.Feature
	// Attributes lists the optional attributes served: AttrCurrentChannel.
	Attributes []datatype.AttributeID
	// Initial is the state the server starts with.
	Initial channeldef.State
}

// ChannelsServer is a Channel (0x0504) server.
type ChannelsServer struct {
	*specserver.Server
	stateful[channeldef.State]
}

// NewChannels builds a Channel server over cfg.Port.
func NewChannels(cfg ChannelsConfig) (*ChannelsServer, error) {
	if err := versiondef.Check(cfg.Version, "media.ChannelsConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: Channel", ErrNilPort)
	}
	port := cfg.Port
	guide, hasGuide := port.(channeldef.ChannelGuide)
	recorder, hasRecorder := port.(channeldef.ChannelRecorder)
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
	handleState(h, &s.stateful, channeldef.CmdChangeChannel, func(ctx context.Context, st *channeldef.State, req channeldef.ChangeChannelRequest) (any, error) {
		return port.ChangeChannel(ctx, st, req)
	})
	handleState(h, &s.stateful, channeldef.CmdChangeChannelByNumber, statusOnly(port.ChangeChannelByNumber))
	handleState(h, &s.stateful, channeldef.CmdSkipChannel, statusOnly(port.SkipChannel))
	if hasGuide {
		handleState(h, &s.stateful, channeldef.CmdGetProgramGuide, func(ctx context.Context, st *channeldef.State, req channeldef.GetProgramGuideRequest) (any, error) {
			return guide.GetProgramGuide(ctx, st, req)
		})
	}
	if hasRecorder {
		handleState(h, &s.stateful, channeldef.CmdRecordProgram, statusOnly(recorder.RecordProgram))
		handleState(h, &s.stateful, channeldef.CmdCancelRecordProgram, statusOnly(recorder.CancelRecordProgram))
	}
	srv, err := newServer(channeldef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features), Attributes: cfg.Attributes},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: Channel: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, channelValues, channeldef.State.Clone, storeState[channeldef.State]); err != nil {
		return nil, fmt.Errorf("media: Channel: %w", err)
	}
	return s, nil
}
