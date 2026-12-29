// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"fmt"

	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func outputValues(st outputdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		outputdef.AttrOutputList:    listOr(st.OutputList),
		outputdef.AttrCurrentOutput: st.CurrentOutput,
	}
}

// OutputsConfig carries the construction parameters of an AudioOutput
// server.
type OutputsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out the commands; required.
	Port outputdef.Outputs
	// Features is the FeatureMap (NU).
	Features outputdef.Feature
	// Initial is the state the server starts with.
	Initial outputdef.State
}

// OutputsServer is an AudioOutput (0x050B) server.
type OutputsServer struct {
	*specserver.Server
	stateful[outputdef.State]
}

// NewOutputs builds an AudioOutput server over cfg.Port.
func NewOutputs(cfg OutputsConfig) (*OutputsServer, error) {
	if err := versiondef.Check(cfg.Version, "media.OutputsConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: AudioOutput", ErrNilPort)
	}
	renamer, canRename := cfg.Port.(outputdef.OutputRenamer)
	cmds := []command{{outputdef.CmdSelectOutput, true}, {outputdef.CmdRenameOutput, canRename}}
	s := &OutputsServer{}
	h := handlers{}
	handleState(h, &s.stateful, outputdef.CmdSelectOutput, statusOnly(cfg.Port.SelectOutput))
	if canRename {
		handleState(h, &s.stateful, outputdef.CmdRenameOutput, statusOnly(renamer.RenameOutput))
	}
	srv, err := newServer(outputdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: AudioOutput: %w", err)
	}
	if err := checkImplemented(srv, cmds); err != nil {
		return nil, err
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, outputValues, outputdef.State.Clone, storeState[outputdef.State]); err != nil {
		return nil, fmt.Errorf("media: AudioOutput: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}
