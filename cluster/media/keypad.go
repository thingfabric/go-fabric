// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	keypaddef "thingfabric.dev/go-fabric/cluster/spec/keypadinput"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// KeypadConfig carries the construction parameters of a KeypadInput
// server.
type KeypadConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out SendKey; required.
	Port keypaddef.Keypad
	// Features is the FeatureMap (NV, LK, NK;
	// keypad-input.element.ts:22-27 at 2fc8945be): the key groups the
	// device takes.
	Features keypaddef.Feature
}

// KeypadServer is a KeypadInput (0x0509) server; the cluster has no
// attributes beyond the globals.
type KeypadServer struct {
	*specserver.Server
}

// NewKeypad builds a KeypadInput server over cfg.Port.
func NewKeypad(cfg KeypadConfig) (*KeypadServer, error) {
	if err := versiondef.Check(cfg.Version, "media.KeypadConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: KeypadInput", ErrNilPort)
	}
	h := handlers{}
	port := cfg.Port
	handle(h, keypaddef.CmdSendKey, func(ctx context.Context, req keypaddef.SendKeyRequest) (any, error) {
		return port.SendKey(ctx, req)
	})
	srv, err := newServer(keypaddef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: KeypadInput: %w", err)
	}
	return &KeypadServer{Server: srv}, nil
}
