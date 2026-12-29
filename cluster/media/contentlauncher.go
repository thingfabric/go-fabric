// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	launchdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func contentLauncherValues(st launchdef.State) map[datatype.AttributeID]any {
	header := st.AcceptHeader
	if header == nil {
		header = []string{} // the element's default, content-launcher.element.ts:34
	}
	return map[datatype.AttributeID]any{
		launchdef.AttrAcceptHeader:                header,
		launchdef.AttrSupportedStreamingProtocols: st.SupportedStreamingProtocols,
	}
}

// ContentLauncherConfig carries the construction parameters of a
// ContentLauncher server.
type ContentLauncherConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port launchdef.ContentLauncher
	// Features is the FeatureMap (CS, UP, AS, TT, AT).
	Features launchdef.Feature
	// Initial is the state the server starts with.
	Initial launchdef.State
}

// ContentLauncherServer is a ContentLauncher (0x050A) server.
type ContentLauncherServer struct {
	*specserver.Server
	stateful[launchdef.State]
}

// NewContentLauncher builds a ContentLauncher server over cfg.Port.
func NewContentLauncher(cfg ContentLauncherConfig) (*ContentLauncherServer, error) {
	if err := versiondef.Check(cfg.Version, "media.ContentLauncherConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: ContentLauncher", ErrNilPort)
	}
	s := &ContentLauncherServer{}
	h := handlers{}
	port := cfg.Port
	handleState(h, &s.stateful, launchdef.CmdLaunchContent, func(ctx context.Context, st *launchdef.State, req launchdef.LaunchContentRequest) (any, error) {
		return port.LaunchContent(ctx, st, req)
	})
	handleState(h, &s.stateful, launchdef.CmdLaunchUrl, func(ctx context.Context, st *launchdef.State, req launchdef.LaunchUrlRequest) (any, error) {
		return port.LaunchURL(ctx, st, req)
	})
	srv, err := newServer(launchdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: ContentLauncher: %w", err)
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, contentLauncherValues, launchdef.State.Clone, storeState[launchdef.State]); err != nil {
		return nil, fmt.Errorf("media: ContentLauncher: %w", err)
	}
	return s, nil
}
