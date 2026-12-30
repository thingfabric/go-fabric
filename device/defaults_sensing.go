// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"slices"

	"thingfabric.dev/go-fabric/cluster/sensing"
	acsdef "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The kit's AmbientContextSensing server (cluster/sensing). It needs no port — chip's
// delegate is the server's own state and the device's clock — so it is the default
// wherever a device type lists the cluster, with the declaration's feature selection
// and its Initial as the configuration ([take], configfill_gen.go); a selection
// without HA, OC, OI or AUD keeps the generated server. No device type at the pin
// lists the cluster as a server: matter.js has it only as the thermostat's client
// (AmbientContextSensingClient, packages/node/src/devices/thermostat.ts:133-138
// at 2fc8945be). A host mounts it on another type as the declaration's
// HostServer (acsdef.Declare{HostServer: srv} with
// [sensing.NewAmbientContext]), the route for a cluster a type does not
// list ([HostServer]).

// sensingDefaults are the sensing servers ([selfHeldDefaults]).
var sensingDefaults = map[datatype.ClusterID]serverFactory{
	acsdef.ClusterID: newAmbientContextServer,
	occdef.ClusterID: newOccupancyServer,
}

// newAmbientContextServer is the module's AmbientContextSensing server
// ([sensing.NewAmbientContext]); HoldTime, HoldTimeLimits,
// ObjectCountConfig, SimultaneousDetectionLimit and
// AmbientContextTypeSupported start from Initial.
func newAmbientContextServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := sensing.AmbientContextConfig{
		Version:          b.version,
		Features:         acsdef.Feature(b.opts.Features),
		ServeObjectCount: slices.Contains(b.opts.Attributes, acsdef.AttrObjectCount),
		Clock:            b.clock,
	}
	selection := cfg
	fillSensingAmbientContextConfig(&cfg, b.initial)
	srv, err := sensing.NewAmbientContext(cfg)
	if err != nil {
		return nil, sensingError(err, func() error { _, err := sensing.NewAmbientContext(selection); return err })
	}
	return srv, nil
}

// newOccupancyServer is the module's OccupancySensing server
// ([sensing.NewOccupancy]): matter.js's OccupancySensingServer — the
// sensor type from the detector features, OccupancyChanged on every
// Occupancy change with OccupancyEvent
// (packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:22-90
// at 2fc8945be) — and, when the declaration serves HoldTime, chip's hold
// timer on the device's clock. HoldTime and HoldTimeLimits start from
// Initial; it needs no port, so it is the default wherever a device type
// lists the cluster (OccupancySensor).
func newOccupancyServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := sensing.OccupancyConfig{
		Version:    b.version,
		Features:   occdef.Feature(b.opts.Features),
		Attributes: slices.Clone(b.opts.Attributes), Events: slices.Clone(b.opts.Events),
		Clock: b.clock,
	}
	selection := cfg
	fillSensingOccupancyConfig(&cfg, b.initial)
	srv, err := sensing.NewOccupancy(cfg)
	if err != nil {
		return nil, sensingError(err, func() error { _, err := sensing.NewOccupancy(selection); return err })
	}
	return srv, nil
}

// sensingError classifies a sensing constructor's refusal err: the
// selection alone refused (selectionOnly builds the server with the
// selection and none of the Initial values) is the self-held server
// declining the selection ([ErrSelectionNotServed]); otherwise a value of
// the host's Initial is refused, which New reports as [ErrConfiguration].
func sensingError(err error, selectionOnly func() error) error {
	if selectionOnly() != nil {
		return notServed(err)
	}
	return err
}
