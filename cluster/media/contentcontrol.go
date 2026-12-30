// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/contentcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func contentControlValues(st ccdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		ccdef.AttrEnabled:                         st.Enabled,
		ccdef.AttrOnDemandRatings:                 listOr(st.OnDemandRatings),
		ccdef.AttrOnDemandRatingThreshold:         st.OnDemandRatingThreshold,
		ccdef.AttrScheduledContentRatings:         listOr(st.ScheduledContentRatings),
		ccdef.AttrScheduledContentRatingThreshold: st.ScheduledContentRatingThreshold,
		ccdef.AttrScreenDailyTime:                 st.ScreenDailyTime,
		ccdef.AttrRemainingScreenTime:             st.RemainingScreenTime,
		ccdef.AttrBlockUnrated:                    st.BlockUnrated,
		ccdef.AttrBlockChannelList:                listOr(st.BlockChannelList),
		ccdef.AttrBlockApplicationList:            listOr(st.BlockApplicationList),
		ccdef.AttrBlockContentTimeWindow:          listOr(st.BlockContentTimeWindow),
	}
}

// ContentControlConfig carries the construction parameters of a
// ContentControl server.
type ContentControlConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port ccdef.ContentControl
	// Features is the FeatureMap (ST, PM, BU, OCR, SCR, BC, BA, BTW).
	Features ccdef.Feature
	// Initial is the state the server starts with.
	Initial ccdef.State
}

// ContentControlServer is a ContentControl (0x050F) server. Its events
// (RemainingScreenTimeExpired with ST, EnteringBlockContentTimeWindow with
// BTW; content-control.element.ts:75-76) are the host's to raise.
type ContentControlServer struct {
	*specserver.Server
	stateful[ccdef.State]
}

// NewContentControl builds a ContentControl server over cfg.Port.
func NewContentControl(cfg ContentControlConfig) (*ContentControlServer, error) {
	if err := versiondef.Check(cfg.Version, "media.ContentControlConfig"); err != nil {
		return nil, err
	}
	//nolint:funlen // one registration per command of eight features
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: ContentControl", ErrNilPort)
	}
	port := cfg.Port
	pin, hasPIN := port.(ccdef.ContentControlPIN)
	screen, hasScreen := port.(ccdef.ContentControlScreenTime)
	unrated, hasUnrated := port.(ccdef.ContentControlUnrated)
	onDemand, hasOnDemand := port.(ccdef.ContentControlOnDemandRating)
	scheduled, hasScheduled := port.(ccdef.ContentControlScheduledRating)
	channels, hasChannels := port.(ccdef.ContentControlChannels)
	apps, hasApps := port.(ccdef.ContentControlApps)
	windows, hasWindows := port.(ccdef.ContentControlTimeWindows)
	cmds := []command{
		{ccdef.CmdEnable, true},
		{ccdef.CmdDisable, true},
		{ccdef.CmdUpdatePin, hasPIN},
		{ccdef.CmdResetPin, hasPIN},
		{ccdef.CmdAddBonusTime, hasScreen},
		{ccdef.CmdSetScreenDailyTime, hasScreen},
		{ccdef.CmdBlockUnratedContent, hasUnrated},
		{ccdef.CmdUnblockUnratedContent, hasUnrated},
		{ccdef.CmdSetOnDemandRatingThreshold, hasOnDemand},
		{ccdef.CmdSetScheduledContentRatingThreshold, hasScheduled},
		{ccdef.CmdAddBlockChannels, hasChannels},
		{ccdef.CmdRemoveBlockChannels, hasChannels},
		{ccdef.CmdAddBlockApplications, hasApps},
		{ccdef.CmdRemoveBlockApplications, hasApps},
		{ccdef.CmdSetBlockContentTimeWindow, hasWindows},
		{ccdef.CmdRemoveBlockContentTimeWindow, hasWindows},
	}
	s := &ContentControlServer{}
	h := handlers{}
	type plain = func(ctx context.Context, st *ccdef.State) error
	empty := func(cmdID datatype.CommandID, fn plain) {
		handleState(h, &s.stateful, cmdID, func(ctx context.Context, st *ccdef.State, _ struct{}) (any, error) {
			return nil, fn(ctx, st)
		})
	}
	empty(ccdef.CmdEnable, port.Enable)
	empty(ccdef.CmdDisable, port.Disable)
	if hasPIN {
		handleState(h, &s.stateful, ccdef.CmdUpdatePin, statusOnly(pin.UpdatePin))
		handleState(h, &s.stateful, ccdef.CmdResetPin, func(ctx context.Context, st *ccdef.State, _ struct{}) (any, error) {
			return pin.ResetPin(ctx, st)
		})
	}
	if hasScreen {
		handleState(h, &s.stateful, ccdef.CmdAddBonusTime, statusOnly(screen.AddBonusTime))
		handleState(h, &s.stateful, ccdef.CmdSetScreenDailyTime, statusOnly(screen.SetScreenDailyTime))
	}
	if hasUnrated {
		empty(ccdef.CmdBlockUnratedContent, unrated.BlockUnratedContent)
		empty(ccdef.CmdUnblockUnratedContent, unrated.UnblockUnratedContent)
	}
	if hasOnDemand {
		handleState(h, &s.stateful, ccdef.CmdSetOnDemandRatingThreshold, statusOnly(onDemand.SetOnDemandRatingThreshold))
	}
	if hasScheduled {
		handleState(h, &s.stateful, ccdef.CmdSetScheduledContentRatingThreshold, statusOnly(scheduled.SetScheduledContentRatingThreshold))
	}
	if hasChannels {
		handleState(h, &s.stateful, ccdef.CmdAddBlockChannels, statusOnly(channels.AddBlockChannels))
		handleState(h, &s.stateful, ccdef.CmdRemoveBlockChannels, statusOnly(channels.RemoveBlockChannels))
	}
	if hasApps {
		handleState(h, &s.stateful, ccdef.CmdAddBlockApplications, statusOnly(apps.AddBlockApplications))
		handleState(h, &s.stateful, ccdef.CmdRemoveBlockApplications, statusOnly(apps.RemoveBlockApplications))
	}
	if hasWindows {
		handleState(h, &s.stateful, ccdef.CmdSetBlockContentTimeWindow, statusOnly(windows.SetBlockContentTimeWindow))
		handleState(h, &s.stateful, ccdef.CmdRemoveBlockContentTimeWindow, statusOnly(windows.RemoveBlockContentTimeWindow))
	}
	srv, err := newServer(ccdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: ContentControl: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, contentControlValues, ccdef.State.Clone, storeState[ccdef.State]); err != nil {
		return nil, fmt.Errorf("media: ContentControl: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// EmitRemainingScreenTimeExpired emits RemainingScreenTimeExpired (event
// 0x00, info, ScreenTime; content-control.element.ts:75). ctx is the host's:
// entered (internal/hostcall.Enter), the event's emitter sees it, and the call
// is not abortable.
func (s *ContentControlServer) EmitRemainingScreenTimeExpired(ctx context.Context) error {
	return s.EmitEvent(hostcall.Enter(ctx), ccdef.EventRemainingScreenTimeExpired, ccdef.RemainingScreenTimeExpiredEvent{})
}

// EmitEnteringBlockContentTimeWindow emits EnteringBlockContentTimeWindow
// (event 0x01, info, BlockContentTimeWindow; content-control.element.ts:76).
// ctx is the host's: entered (internal/hostcall.Enter), the event's
// emitter sees it, and the call is not abortable.
func (s *ContentControlServer) EmitEnteringBlockContentTimeWindow(ctx context.Context) error {
	return s.EmitEvent(hostcall.Enter(ctx), ccdef.EventEnteringBlockContentTimeWindow, ccdef.EnteringBlockContentTimeWindowEvent{})
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *ContentControlServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.Server.SetEndpoint(endpoint)
}
