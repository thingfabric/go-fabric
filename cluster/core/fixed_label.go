// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// FixedLabelConfig is a FixedLabel server's configuration.
type FixedLabelConfig struct {
	// Labels is the LabelList.
	Labels []fixedlabeldef.LabelStruct
}

// NewFixedLabel builds a FixedLabel (0x0040) server whose LabelList holds
// cfg.Labels. It is the generated server with nothing added.
//
// Mirrors matter.js packages/node/src/behaviors/fixed-label/FixedLabelServer.ts,
// `export class FixedLabelServer extends FixedLabelBehavior {}`: the
// behavior generated from the model, with no server logic of its own.
func NewFixedLabel(cfg FixedLabelConfig) (*specserver.Server, error) {
	labels := cfg.Labels
	srv, err := specserver.New(fixedlabeldef.Definition, specserver.Selection{}, specserver.Config{
		Initial: map[datatype.AttributeID]any{
			fixedlabeldef.AttrLabelList: spec.List[fixedlabeldef.LabelStruct](slices.Clone(labels)),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: FixedLabel: %w", err)
	}
	return srv, nil
}
