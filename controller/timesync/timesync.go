// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Package timesync gives a node the time: the commands SetUTCTime,
// SetTimeZone and SetDSTOffset of its TimeSynchronization cluster, in the
// order and under the conditions matterjs-server sends them ([Push]), and
// the split of a time zone into what the last two carry ([PlanOf]).
//
// A host does not push by hand. It names its time once, in
// controller.Config.Time, and the controller pushes: at commissioning, and
// with the time service on, after a node connected, once a day and when a
// node reports that it has no time. [Source] is that statement.
package timesync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/datatype"
)

// ErrClock is a source whose clock is wrong for certain: it reads a time
// before [Source].Floor or before the Matter epoch. Nothing is sent.
var ErrClock = errors.New("timesync: the clock reads a time that has passed")

// Source is the time a host vouches for. A node takes it as given: it
// judges certificates, schedules and time-bound access by it, and cannot
// tell a wrong one. A clock that is behind is noticed when it is behind
// Floor; one that is ahead is not noticed at all, for lack of anything to
// compare it with. So a host names a source only when its clock is set by a
// reliable service.
type Source struct {
	// Clock is the clock the time is read from, when a command is sent; nil
	// is the system clock.
	Clock clock.Clock
	// Location is the time zone a node with the TimeZone feature gets, from
	// time.LoadLocation. It replaces the zone the node has, another
	// administrator's too. nil sends neither SetTimeZone nor SetDSTOffset.
	//
	// The node also learns the zone's name when it has one of at most 64
	// bytes. time.Local has none: it works, and the node gets the offsets.
	Location *time.Location
	// Floor is an instant known to have passed, the program's build time for
	// example: while Clock reads an earlier one, nothing is sent
	// ([ErrClock]). Zero is no floor beyond the Matter epoch.
	Floor time.Time
}

// Now is the time to send; [ErrClock] for one that cannot be right.
func (s Source) Now() (time.Time, error) {
	now := clock.Or(s.Clock).Now()
	if _, ok := clock.MatterMicros(now); !ok || now.Before(s.Floor) {
		return time.Time{}, fmt.Errorf("%w: %s", ErrClock, now.UTC().Format(time.RFC3339))
	}
	return now, nil
}

// Invoker is who sends a command to the node: *client.Node, or the
// interaction of a commissioning.
type Invoker interface {
	Invoke(ctx context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, opts interaction.InvokeOptions) (interaction.Result, error)
}

// Target is what a node says of its TimeSynchronization cluster, as far as
// a push depends on it.
type Target struct {
	// TimeZone is whether it takes a time zone.
	TimeZone bool
	// Limits are the lengths of its lists.
	Limits Limits
}

// TargetOf reads a node's Target from its root endpoint's
// TimeSynchronization attributes; ok is whether the node has the cluster.
// The attributes decide, not the FeatureMap: Granularity for the cluster,
// TimeZone for the feature, 2 for a list size that is absent or no number.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/TimeSyncManager.ts:123-150
// at 9df552b (hasTimeSyncCluster, hasTimeZoneFeature, dstOffsetListMaxSize,
// timeZoneListMaxSize).
func TargetOf(v spec.Values) (t Target, ok bool) {
	_, ok = v.Value(tsdef.AttrGranularity)
	_, t.TimeZone = v.Value(tsdef.AttrTimeZone)
	size := func(id datatype.AttributeID) int {
		n, ok := v.Value(id)
		if !ok {
			return 0
		}
		size, err := spec.DecodeUint[uint8](8)(n)
		if err != nil {
			return 0
		}
		// A reported 0 is a node's error, not a node that reports none.
		return max(int(size), 1)
	}
	t.Limits = Limits{TimeZones: size(tsdef.AttrTimeZoneListMaxSize), DSTOffsets: size(tsdef.AttrDstOffsetListMaxSize)}
	return t, ok
}

// Result is what a node made of a push.
type Result struct {
	// Declined is set when the node refused the time with TimeNotAccepted:
	// it has one it takes for better. That is no failure.
	Declined bool
	// Zone is why the time zone or the DST offsets did not reach the node,
	// nil when they did or were not to be sent. The time itself stands.
	Zone error
}

// Push sends the source's time to the node behind to: SetUTCTime, then, for
// a target with a time zone and a source with a Location, SetTimeZone, then
// SetDSTOffset if the node's answer asks for it. The time is read
// immediately before the first command, so a caller that has to wait for a
// sleeping node waits before the call.
//
// The time goes out with milliseconds granularity: a node refuses a coarser
// one than it has, so seconds would be refused by every node that ever got
// milliseconds (connectedhomeip
// src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp:1130-1137
// at 043d5633).
//
// The error is [ErrClock], or why SetUTCTime failed; after that nothing
// else is sent. A node that declined the time still gets the zone, which it
// has no other source for. A zone that fails is Result.Zone.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/timeSyncCommands.ts:55-108
// at 9df552b (pushNodeTime), where a declined time ends the push.
func Push(ctx context.Context, to Invoker, t Target, s Source) (Result, error) {
	return push(ctx, to, t, s, PlanOf)
}

func push(ctx context.Context, to Invoker, t Target, s Source, planOf func(*time.Location, time.Time, Limits) Plan) (Result, error) {
	now, err := s.Now()
	if err != nil {
		return Result{}, err
	}
	us, _ := clock.MatterMicros(now)
	admin := tsdef.TimeSourceAdmin
	var res Result
	if _, err := to.Invoke(ctx, 0, tsdef.SetUtcTimeRequest{
		UtcTime: us, Granularity: tsdef.GranularityMillisecondsGranularity, TimeSource: &admin,
	}, interaction.InvokeOptions{}); err != nil {
		if !declined(err) {
			return Result{}, fmt.Errorf("timesync: SetUTCTime: %w", err)
		}
		res.Declined = true
	}
	if t.TimeZone && s.Location != nil {
		res.Zone = pushZone(ctx, to, s.Location.String(), planOf(s.Location, now, t.Limits))
	}
	return res, nil
}

// declined reports the cluster's TimeNotAccepted.
func declined(err error) bool {
	var se *interaction.StatusError
	return errors.As(err, &se) && se.ClusterStatus != nil && tsdef.StatusCodeEnum(*se.ClusterStatus) == tsdef.StatusCodeTimeNotAccepted
}

// errNoResponse is a SetTimeZone answered with a bare status.
var errNoResponse = errors.New("the node answered without a SetTimeZoneResponse")

func pushZone(ctx context.Context, to Invoker, zone string, p Plan) error {
	res, err := to.Invoke(ctx, 0, timeZoneRequest(zone, p.Regimes), interaction.InvokeOptions{})
	if err != nil {
		return fmt.Errorf("timesync: SetTimeZone: %w", err)
	}
	var resp tsdef.SetTimeZoneResponse
	if !res.HasFields || res.Command != tsdef.CmdSetTimeZoneResponse {
		return fmt.Errorf("timesync: SetTimeZone: %w", errNoResponse)
	}
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return fmt.Errorf("timesync: SetTimeZoneResponse: %w", err)
	}
	if !resp.DstOffsetRequired {
		return nil
	}
	if _, err := to.Invoke(ctx, 0, dstOffsetRequest(p.Windows), interaction.InvokeOptions{}); err != nil {
		return fmt.Errorf("timesync: SetDSTOffset: %w", err)
	}
	return nil
}

// maxZoneName is the longest name a TimeZone entry carries.
const maxZoneName = 64

func timeZoneRequest(zone string, regimes []Regime) tsdef.SetTimeZoneRequest {
	var name *string
	if zone != "" && zone != time.Local.String() && len(zone) <= maxZoneName {
		name = &zone
	}
	var req tsdef.SetTimeZoneRequest
	for _, r := range regimes {
		req.TimeZone = append(req.TimeZone, tsdef.TimeZoneStruct{Offset: seconds(r.Offset), ValidAt: micros(r.From), Name: name})
	}
	return req
}

func dstOffsetRequest(windows []Window) tsdef.SetDstOffsetRequest {
	if len(windows) == 0 {
		// An empty list leaves a node without a local time: a zone without
		// DST is one entry of offset 0 that does not end
		// (matterjs-server packages/ws-controller/src/controller/timeSyncCommands.ts:98-102 at 9df552b).
		windows = []Window{{}}
	}
	var req tsdef.SetDstOffsetRequest
	for _, w := range windows {
		until := spec.NullOf[uint64]()
		if !w.Until.IsZero() {
			until = spec.ValueOf(micros(w.Until))
		}
		req.DstOffset = append(req.DstOffset, tsdef.DSTOffsetStruct{Offset: seconds(w.Offset), ValidStarting: micros(w.From), ValidUntil: until})
	}
	return req
}

// micros is t on the wire; 0, the Matter epoch, for "since ever".
func micros(t time.Time) uint64 {
	us, _ := clock.MatterMicros(t)
	return us
}

func seconds(d time.Duration) int32 { return int32(d / time.Second) } //nolint:gosec // an offset of a day at most
