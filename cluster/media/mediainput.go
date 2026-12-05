// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"context"
	"fmt"

	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// InputState is the MediaInput attribute state (media-input.element.ts:
// 25-29), the cluster's generated State. InputList is mandatory and has no
// default: nil refuses construction ([ErrMissingState]).
type InputState = inputdef.State

func inputValues(st InputState) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		inputdef.AttrInputList:    listOr(st.InputList),
		inputdef.AttrCurrentInput: st.CurrentInput,
	}
}

// Inputs is the MediaInput host port (the generated [inputdef.Inputs], the
// declaration's Inputs): SelectInput, ShowInputStatus and HideInputStatus
// (:30-35), status only. A port that also implements [InputRenamer] takes
// RenameInput.
type Inputs = inputdef.Inputs

// InputRenamer is RenameInput, required with NameUpdates (NU, :36-40).
type InputRenamer = inputdef.InputRenamer

// InputsConfig carries the construction parameters of a MediaInput server.
type InputsConfig struct {
	// Port carries out the commands; required.
	Port Inputs
	// Features is the FeatureMap (NU).
	Features inputdef.Feature
	// Initial is the state the server starts with.
	Initial InputState
}

// InputsServer is a MediaInput (0x0507) server.
type InputsServer struct {
	*specserver.Server
	stateful[InputState]
}

// NewInputs builds a MediaInput server over cfg.Port.
func NewInputs(cfg InputsConfig) (*InputsServer, error) {
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: MediaInput", ErrNilPort)
	}
	port := cfg.Port
	renamer, canRename := port.(InputRenamer)
	cmds := []command{
		{inputdef.CmdSelectInput, true},
		{inputdef.CmdShowInputStatus, true},
		{inputdef.CmdHideInputStatus, true},
		{inputdef.CmdRenameInput, canRename},
	}
	s := &InputsServer{}
	h := handlers{}
	handleState(h, &s.stateful, inputdef.CmdSelectInput, statusOnly(port.SelectInput))
	handleState(h, &s.stateful, inputdef.CmdShowInputStatus, func(ctx context.Context, st *InputState, _ inputdef.ShowInputStatusRequest) (any, error) {
		return nil, port.ShowInputStatus(ctx, st)
	})
	handleState(h, &s.stateful, inputdef.CmdHideInputStatus, func(ctx context.Context, st *InputState, _ inputdef.HideInputStatusRequest) (any, error) {
		return nil, port.HideInputStatus(ctx, st)
	})
	if canRename {
		handleState(h, &s.stateful, inputdef.CmdRenameInput, statusOnly(renamer.RenameInput))
	}
	srv, err := newServer(inputdef.Definition, specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: MediaInput: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, inputValues, InputState.Clone, storeState[InputState]); err != nil {
		return nil, fmt.Errorf("media: MediaInput: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *InputsServer) SetAttributes(values map[datatype.AttributeID]any) error {
	return s.setAttributes(values)
}
