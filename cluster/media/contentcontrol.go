// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"context"
	"fmt"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/contentcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// ContentControlState is the ContentControl attribute state
// (content-control.element.ts:35-74), the generated State; each attribute
// is served with the feature its conformance names. The lists of a
// selected feature have no default: nil refuses construction
// ([ErrMissingState]).
type ContentControlState = ccdef.State

func contentControlValues(st ContentControlState) map[datatype.AttributeID]any {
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

// The ContentControl host ports are the generated ones (contentcontroldef):
// ContentControl carries out Enable and Disable (:87-88), status only, and
// each feature's commands are a further interface, required with the
// feature — PinManagement (PM, :77-86), ScreenTime (ST, :89-101),
// BlockUnrated (BU, :103-107), OnDemandContentRating (OCR, :109-115),
// ScheduledContentRating (SCR, :117-123), BlockChannels (BC, :125-142),
// BlockApplications (BA, :144-164), BlockContentTimeWindow (BTW,
// :166-184).
type (
	// ContentControl is Enable and Disable.
	ContentControl = ccdef.ContentControl
	// ContentControlPIN is UpdatePin and ResetPin (PM).
	ContentControlPIN = ccdef.ContentControlPIN
	// ContentControlScreenTime is AddBonusTime and SetScreenDailyTime (ST).
	ContentControlScreenTime = ccdef.ContentControlScreenTime
	// ContentControlUnrated is BlockUnratedContent and UnblockUnratedContent (BU).
	ContentControlUnrated = ccdef.ContentControlUnrated
	// ContentControlOnDemandRating is SetOnDemandRatingThreshold (OCR).
	ContentControlOnDemandRating = ccdef.ContentControlOnDemandRating
	// ContentControlScheduledRating is SetScheduledContentRatingThreshold (SCR).
	ContentControlScheduledRating = ccdef.ContentControlScheduledRating
	// ContentControlChannels is AddBlockChannels and RemoveBlockChannels (BC).
	ContentControlChannels = ccdef.ContentControlChannels
	// ContentControlApps is AddBlockApplications and RemoveBlockApplications (BA).
	ContentControlApps = ccdef.ContentControlApps
	// ContentControlTimeWindows is SetBlockContentTimeWindow and
	// RemoveBlockContentTimeWindow (BTW).
	ContentControlTimeWindows = ccdef.ContentControlTimeWindows
)

// ContentControlConfig carries the construction parameters of a
// ContentControl server.
type ContentControlConfig struct {
	// Port carries out the commands; required.
	Port ContentControl
	// Features is the FeatureMap (ST, PM, BU, OCR, SCR, BC, BA, BTW).
	Features ccdef.Feature
	// Initial is the state the server starts with.
	Initial ContentControlState
}

// ContentControlServer is a ContentControl (0x050F) server. Its events
// (RemainingScreenTimeExpired with ST, EnteringBlockContentTimeWindow with
// BTW; :75-76) are the host's to raise.
type ContentControlServer struct {
	*specserver.Server
	stateful[ContentControlState]
}

// NewContentControl builds a ContentControl server over cfg.Port.
func NewContentControl(cfg ContentControlConfig) (*ContentControlServer, error) { //nolint:funlen // one registration per command of eight features
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: ContentControl", ErrNilPort)
	}
	port := cfg.Port
	pin, hasPIN := port.(ContentControlPIN)
	screen, hasScreen := port.(ContentControlScreenTime)
	unrated, hasUnrated := port.(ContentControlUnrated)
	onDemand, hasOnDemand := port.(ContentControlOnDemandRating)
	scheduled, hasScheduled := port.(ContentControlScheduledRating)
	channels, hasChannels := port.(ContentControlChannels)
	apps, hasApps := port.(ContentControlApps)
	windows, hasWindows := port.(ContentControlTimeWindows)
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
	type plain = func(ctx context.Context, st *ContentControlState) error
	empty := func(cmdID datatype.CommandID, fn plain) {
		handleState(h, &s.stateful, cmdID, func(ctx context.Context, st *ContentControlState, _ struct{}) (any, error) {
			return nil, fn(ctx, st)
		})
	}
	empty(ccdef.CmdEnable, port.Enable)
	empty(ccdef.CmdDisable, port.Disable)
	if hasPIN {
		handleState(h, &s.stateful, ccdef.CmdUpdatePin, statusOnly(pin.UpdatePin))
		handleState(h, &s.stateful, ccdef.CmdResetPin, func(ctx context.Context, st *ContentControlState, _ struct{}) (any, error) {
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
	srv, err := newServer(ccdef.Definition, specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: ContentControl: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, contentControlValues, ContentControlState.Clone, storeState[ContentControlState]); err != nil {
		return nil, fmt.Errorf("media: ContentControl: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *ContentControlServer) SetAttributes(values map[datatype.AttributeID]any) error {
	return s.setAttributes(values)
}

// EmitRemainingScreenTimeExpired emits RemainingScreenTimeExpired (event
// 0x00, info, ScreenTime; :75).
func (s *ContentControlServer) EmitRemainingScreenTimeExpired() error {
	return s.EmitEvent(ccdef.EventRemainingScreenTimeExpired, ccdef.RemainingScreenTimeExpiredEvent{})
}

// EmitEnteringBlockContentTimeWindow emits EnteringBlockContentTimeWindow
// (event 0x01, info, BlockContentTimeWindow; :76).
func (s *ContentControlServer) EmitEnteringBlockContentTimeWindow() error {
	return s.EmitEvent(ccdef.EventEnteringBlockContentTimeWindow, ccdef.EnteringBlockContentTimeWindowEvent{})
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *ContentControlServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.Server.SetEndpoint(endpoint)
}
