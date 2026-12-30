// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	logindef "thingfabric.dev/go-fabric/cluster/spec/accountlogin"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// AccountLoginConfig carries the construction parameters of an
// AccountLogin server.
type AccountLoginConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port logindef.AccountLogin
	// Events lists the optional events emitted: EventLoggedOut.
	Events []datatype.EventID
}

// AccountLoginServer is an AccountLogin (0x050E) server; the cluster has no
// attributes beyond the globals.
type AccountLoginServer struct {
	*specserver.Server
}

// NewAccountLogin builds an AccountLogin server over cfg.Port.
func NewAccountLogin(cfg AccountLoginConfig) (*AccountLoginServer, error) {
	if err := versiondef.Check(cfg.Version, "media.AccountLoginConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: AccountLogin", ErrNilPort)
	}
	h := handlers{}
	port := cfg.Port
	handle(h, logindef.CmdGetSetupPin, func(ctx context.Context, req logindef.GetSetupPinRequest) (any, error) {
		return port.GetSetupPIN(ctx, req)
	})
	handle(h, logindef.CmdLogin, func(ctx context.Context, req logindef.LoginRequest) (any, error) {
		return nil, port.Login(ctx, req)
	})
	handle(h, logindef.CmdLogout, func(ctx context.Context, req logindef.LogoutRequest) (any, error) {
		return nil, port.Logout(ctx, req)
	})
	srv, err := newServer(logindef.Definition(cfg.Version), specserver.Selection{Events: cfg.Events}, specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: AccountLogin: %w", err)
	}
	return &AccountLoginServer{Server: srv}, nil
}

// EmitLoggedOut emits LoggedOut (event 0x00, critical; account-login.element.ts:21-24), which the
// server emits when cfg.Events lists it.
// ctx is the host's: entered (internal/hostcall.Enter), the event's
// emitter sees it, and the call is not abortable.
func (s *AccountLoginServer) EmitLoggedOut(ctx context.Context, ev logindef.LoggedOutEvent) error {
	return s.EmitEvent(hostcall.Enter(ctx), logindef.EventLoggedOut, ev)
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *AccountLoginServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.Server.SetEndpoint(endpoint)
}
