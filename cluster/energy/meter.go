// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"fmt"

	mtrid "thingfabric.dev/go-fabric/cluster/spec/meteridentification"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// MeterConfig identifies a meter. Every attribute is nullable ("X"); a
// nil field reads as null. ProtocolVersion is optional: served when set.
type MeterConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version           *schema.VersionProfile
	MeterType         *mtrid.MeterTypeEnum
	PointOfDelivery   *string
	MeterSerialNumber *string
	ProtocolVersion   *string
}

// NewMeterIdentification builds a MeterIdentification server without the
// PowerThreshold feature. It is the generated server as it stands:
// matter.js's MeterIdentificationServer adds nothing to the generated
// behavior (packages/node/src/behaviors/meter-identification/
// MeterIdentificationServer.ts:14). A later change of the identification
// is the server's [specserver.Server.Set].
func NewMeterIdentification(cfg MeterConfig) (*specserver.Server, error) {
	if err := versiondef.Check(cfg.Version, "energy.MeterConfig"); err != nil {
		return nil, err
	}
	opts := specserver.Selection{}
	initial := map[datatype.AttributeID]any{
		mtrid.AttrMeterType:         nil,
		mtrid.AttrPointOfDelivery:   nil,
		mtrid.AttrMeterSerialNumber: nil,
	}
	if cfg.MeterType != nil {
		initial[mtrid.AttrMeterType] = *cfg.MeterType
	}
	if cfg.PointOfDelivery != nil {
		initial[mtrid.AttrPointOfDelivery] = *cfg.PointOfDelivery
	}
	if cfg.MeterSerialNumber != nil {
		initial[mtrid.AttrMeterSerialNumber] = *cfg.MeterSerialNumber
	}
	if cfg.ProtocolVersion != nil {
		opts.Attributes = []datatype.AttributeID{mtrid.AttrProtocolVersion}
		initial[mtrid.AttrProtocolVersion] = *cfg.ProtocolVersion
	}
	srv, err := specserver.New(mtrid.Definition(cfg.Version), opts, specserver.Config{Initial: initial})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return srv, nil
}
