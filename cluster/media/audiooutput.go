// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"fmt"

	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// OutputState is the AudioOutput attribute state (audio-output.element.ts:
// 25-29), the cluster's generated State. OutputList is mandatory and has
// no default: nil refuses construction ([ErrMissingState]).
type OutputState = outputdef.State

func outputValues(st OutputState) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		outputdef.AttrOutputList:    listOr(st.OutputList),
		outputdef.AttrCurrentOutput: st.CurrentOutput,
	}
}

// Outputs is the AudioOutput host port (the generated [outputdef.Outputs],
// the declaration's Outputs): SelectOutput (:30-33), status only; the port
// makes the output current in st. A port that also implements
// [OutputRenamer] takes RenameOutput.
type Outputs = outputdef.Outputs

// OutputRenamer is RenameOutput, required with NameUpdates (NU, :34-38).
type OutputRenamer = outputdef.OutputRenamer

// OutputsConfig carries the construction parameters of an AudioOutput
// server.
type OutputsConfig struct {
	// Port carries out the commands; required.
	Port Outputs
	// Features is the FeatureMap (NU).
	Features outputdef.Feature
	// Initial is the state the server starts with.
	Initial OutputState
}

// OutputsServer is an AudioOutput (0x050B) server.
type OutputsServer struct {
	*specserver.Server
	stateful[OutputState]
}

// NewOutputs builds an AudioOutput server over cfg.Port.
func NewOutputs(cfg OutputsConfig) (*OutputsServer, error) {
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: AudioOutput", ErrNilPort)
	}
	renamer, canRename := cfg.Port.(OutputRenamer)
	cmds := []command{{outputdef.CmdSelectOutput, true}, {outputdef.CmdRenameOutput, canRename}}
	s := &OutputsServer{}
	h := handlers{}
	handleState(h, &s.stateful, outputdef.CmdSelectOutput, statusOnly(cfg.Port.SelectOutput))
	if canRename {
		handleState(h, &s.stateful, outputdef.CmdRenameOutput, statusOnly(renamer.RenameOutput))
	}
	srv, err := newServer(outputdef.Definition, specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: AudioOutput: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, outputValues, OutputState.Clone, storeState[OutputState]); err != nil {
		return nil, fmt.Errorf("media: AudioOutput: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *OutputsServer) SetAttributes(values map[datatype.AttributeID]any) error {
	return s.setAttributes(values)
}
