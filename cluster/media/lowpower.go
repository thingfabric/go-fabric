// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	lowpowerdef "thingfabric.dev/go-fabric/cluster/spec/lowpower"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// LowPowerConfig carries the construction parameters of a LowPower server.
type LowPowerConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out Sleep; required.
	Port lowpowerdef.LowPower
}

// LowPowerServer is a LowPower (0x0508) server.
//
// Mirrors matter.js packages/node/src/behaviors/low-power/
// LowPowerServer.ts:16-18: `sleep()` emits the server's
// `enterLowPowerMode` observable, the hook through which the application
// enters the mode, and answers SUCCESS. Here the port is that hook; an
// error it returns is the command's status.
type LowPowerServer struct {
	*specserver.Server
}

// NewLowPower builds a LowPower server over cfg.Port.
func NewLowPower(cfg LowPowerConfig) (*LowPowerServer, error) {
	if err := versiondef.Check(cfg.Version, "media.LowPowerConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: LowPower", ErrNilPort)
	}
	h := handlers{}
	port := cfg.Port
	handle(h, lowpowerdef.CmdSleep, func(ctx context.Context, _ lowpowerdef.SleepRequest) (any, error) {
		return nil, port.Sleep(ctx)
	})
	srv, err := newServer(lowpowerdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: LowPower: %w", err)
	}
	return &LowPowerServer{Server: srv}, nil
}
