// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// synchronizeTimeLimit bounds step 8.2 as a whole, its read and its up to
// three commands. A command over the armed fail-safe may otherwise wait 30 s
// for its answer
// ([interaction.DefaultMinimumResponseTimeoutWithFailsafe]), and a step
// that decides nothing about the commissioning must not use up the 60 s the
// device armed.
const synchronizeTimeLimit = 10 * time.Second

// synchronizeTime is step 8.2, a stub in matter.js
// (ControllerCommissioningFlow.ts:1306-1318 at 2fc8945be) and here the push of
// [Options.Time]: Skipped without one, and without the cluster on the
// device's root. The certificates the device checks at the operational
// connection are the reason it comes before them.
//
// Whatever the device makes of it, the commissioning goes on: a refusal, a
// broken answer or none within [synchronizeTimeLimit] is logged
// (BD-chip-Commissioner-SynchronizeTime). The step is Skipped when the device
// did not get the time, and a success when it got the time without the zone.
// Only the caller's cancel and the loss of the session end it with an error.
func (f *flow) synchronizeTime(ctx context.Context) (stepResult, error) {
	if !slices.Contains(f.data.rootServerList, tsdef.ClusterID) {
		return stepSkipped, nil
	}
	f.log.Debug("matter.controller.commissioning.time_synchronization_supported")
	src := f.opts.Time
	if src == nil {
		return stepSkipped, nil
	}
	if _, err := src.Now(); err != nil {
		f.log.Warn("matter.controller.commissioning.time_not_sent", slog.Any("err", err))
		return stepSkipped, nil
	}
	bounded, cancel := clock.WithTimeout(ctx, f.c.cfg.Clock, synchronizeTimeLimit)
	defer cancel()
	var target timesync.Target
	if src.Location != nil {
		var err error
		if target, err = f.timeTarget(bounded); err != nil {
			if stepEnded(ctx, err) {
				return 0, err
			}
			// The time needs nothing of the read, so it goes out without the zone.
			f.log.Warn("matter.controller.commissioning.time_zone_not_read", slog.Any("err", err))
			target = timesync.Target{}
		}
	}
	res, err := timesync.Push(bounded, rootInvoker{f}, target, *src)
	if err != nil {
		if stepEnded(ctx, err) {
			return 0, err
		}
		f.log.Warn("matter.controller.commissioning.time_not_synchronized", slog.Any("err", err))
		return stepSkipped, nil
	}
	if res.Declined {
		f.log.Info("matter.controller.commissioning.time_declined")
	}
	if res.Zone != nil {
		if stepEnded(ctx, res.Zone) {
			return 0, res.Zone
		}
		f.log.Warn("matter.controller.commissioning.time_zone_not_set", slog.Any("err", res.Zone))
	}
	return stepSuccess, nil
}

// stepEnded is whether err is the caller's cancel or the loss of the
// session, and not an answer of the device.
func stepEnded(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, exchange.ErrSessionClosed)
}

// timeTarget reads what the device takes of a time zone.
func (f *flow) timeTarget(ctx context.Context) (timesync.Target, error) {
	ids := []datatype.AttributeID{tsdef.AttrTimeZone, tsdef.AttrTimeZoneListMaxSize, tsdef.AttrDstOffsetListMaxSize}
	paths := make([]im.ConcreteAttributePath, len(ids))
	for i, id := range ids {
		paths[i] = rootAttr(tsdef.ClusterID, id)
	}
	v, ok, err := f.readValues(ctx, paths...)
	if err != nil {
		return timesync.Target{}, err
	}
	reported := spec.AttributeValues{Cluster: tsdef.Definition(f.peerVersion()), Nodes: map[datatype.AttributeID]spec.Node{}}
	for i, id := range ids {
		if ok[i] {
			reported.Nodes[id] = v[i]
		}
	}
	t, _ := timesync.TargetOf(reported)
	return t, nil
}

// rootInvoker sends a push's commands over the flow's interaction; they all
// go to the root endpoint.
type rootInvoker struct{ f *flow }

func (i rootInvoker) Invoke(ctx context.Context, _ datatype.EndpointNumber, req spec.RequestPayload, opts interaction.InvokeOptions) (interaction.Result, error) {
	return i.f.invokeWith(ctx, req, opts)
}
