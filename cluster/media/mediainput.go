// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func inputValues(st inputdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		inputdef.AttrInputList:    listOr(st.InputList),
		inputdef.AttrCurrentInput: st.CurrentInput,
	}
}

// InputsConfig carries the construction parameters of a MediaInput server.
type InputsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port inputdef.Inputs
	// Features is the FeatureMap (NU).
	Features inputdef.Feature
	// Initial is the state the server starts with.
	Initial inputdef.State
}

// InputsServer is a MediaInput (0x0507) server.
type InputsServer struct {
	*specserver.Server
	stateful[inputdef.State]
}

// NewInputs builds a MediaInput server over cfg.Port.
func NewInputs(cfg InputsConfig) (*InputsServer, error) {
	if err := versiondef.Check(cfg.Version, "media.InputsConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: MediaInput", ErrNilPort)
	}
	port := cfg.Port
	renamer, canRename := port.(inputdef.InputRenamer)
	cmds := []command{
		{inputdef.CmdSelectInput, true},
		{inputdef.CmdShowInputStatus, true},
		{inputdef.CmdHideInputStatus, true},
		{inputdef.CmdRenameInput, canRename},
	}
	s := &InputsServer{}
	h := handlers{}
	handleState(h, &s.stateful, inputdef.CmdSelectInput, statusOnly(port.SelectInput))
	handleState(h, &s.stateful, inputdef.CmdShowInputStatus, func(ctx context.Context, st *inputdef.State, _ inputdef.ShowInputStatusRequest) (any, error) {
		return nil, port.ShowInputStatus(ctx, st)
	})
	handleState(h, &s.stateful, inputdef.CmdHideInputStatus, func(ctx context.Context, st *inputdef.State, _ inputdef.HideInputStatusRequest) (any, error) {
		return nil, port.HideInputStatus(ctx, st)
	})
	if canRename {
		handleState(h, &s.stateful, inputdef.CmdRenameInput, statusOnly(renamer.RenameInput))
	}
	srv, err := newServer(inputdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: MediaInput: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, inputValues, inputdef.State.Clone, storeState[inputdef.State]); err != nil {
		return nil, fmt.Errorf("media: MediaInput: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}
