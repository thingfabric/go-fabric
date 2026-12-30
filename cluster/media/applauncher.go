// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func appLauncherValues(st launcherdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		launcherdef.AttrCatalogList: uintsOr(st.CatalogList),
		launcherdef.AttrCurrentApp:  nullOr(st.CurrentApp),
	}
}

// AppLauncherConfig carries the construction parameters of an
// ApplicationLauncher server.
type AppLauncherConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port launcherdef.AppLauncher
	// Features is the FeatureMap (AP).
	Features launcherdef.Feature
	// Attributes lists the optional attributes served: AttrCurrentApp.
	Attributes []datatype.AttributeID
	// Initial is the state the server starts with.
	Initial launcherdef.State
}

// AppLauncherServer is an ApplicationLauncher (0x050C) server.
type AppLauncherServer struct {
	*specserver.Server
	stateful[launcherdef.State]
}

// NewAppLauncher builds an ApplicationLauncher server over cfg.Port.
func NewAppLauncher(cfg AppLauncherConfig) (*AppLauncherServer, error) {
	if err := versiondef.Check(cfg.Version, "media.AppLauncherConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: ApplicationLauncher", ErrNilPort)
	}
	s := &AppLauncherServer{}
	h := handlers{}
	port := cfg.Port
	handleState(h, &s.stateful, launcherdef.CmdLaunchApp, func(ctx context.Context, st *launcherdef.State, req launcherdef.LaunchAppRequest) (any, error) {
		return port.LaunchApp(ctx, st, req)
	})
	handleState(h, &s.stateful, launcherdef.CmdStopApp, func(ctx context.Context, st *launcherdef.State, req launcherdef.StopAppRequest) (any, error) {
		return port.StopApp(ctx, st, req)
	})
	handleState(h, &s.stateful, launcherdef.CmdHideApp, func(ctx context.Context, st *launcherdef.State, req launcherdef.HideAppRequest) (any, error) {
		return port.HideApp(ctx, st, req)
	})
	srv, err := newServer(launcherdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features), Attributes: cfg.Attributes},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: ApplicationLauncher: %w", err)
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, appLauncherValues, launcherdef.State.Clone, storeState[launcherdef.State]); err != nil {
		return nil, fmt.Errorf("media: ApplicationLauncher: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}
