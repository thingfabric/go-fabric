// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// timeDevice is a device with a TimeSynchronization cluster. It serves the
// TimeZone attribute, answers every command and records what it was sent;
// answer overrides its answer to one.
type timeDevice struct {
	answer func(datatype.CommandID) (reply, bool)

	mu   sync.Mutex
	sent []datatype.CommandID // a read is readRequest
}

const readRequest = ^datatype.CommandID(0)

// reply is a scripted answer: none, a status, or response fields.
type reply struct {
	silent bool
	status im.StatusIB
	fields spec.Encodable
}

func (d *timeDevice) requests() []datatype.CommandID {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent)
}

func (d *timeDevice) record(id datatype.CommandID) (reply, bool) {
	d.mu.Lock()
	d.sent = append(d.sent, id)
	d.mu.Unlock()
	if d.answer == nil {
		return reply{}, false
	}
	return d.answer(id)
}

func (d *timeDevice) handle(req imRequest) (opcode uint8, payload []byte, ok bool) {
	if req.opcode == im.OpcodeReadRequest {
		r, scripted := d.record(readRequest)
		switch {
		case scripted && r.silent:
			return 0, nil, false
		case scripted:
			return im.OpcodeStatusResponse, encodeTLV(func(e *tlv.Encoder) { im.StatusResponse{Status: r.status.Status}.MarshalTLV(e, versiontest.IM()) }), true
		}
		return im.OpcodeReportData, reportOf(tsdef.ClusterID, tsdef.AttrTimeZone, uintValue(0)), true
	}
	path, _, err := decodeInvoke(req.payload)
	if err != nil {
		return 0, nil, false
	}
	if path.Cluster == gencomm.ClusterID {
		path.Command = gencomm.CmdArmFailSafeResponse
		return im.OpcodeInvokeResponse, invokeResponseOf(path, gencomm.ArmFailSafeResponse{}), true
	}
	r, scripted := d.record(path.Command)
	switch {
	case scripted && r.silent:
		return 0, nil, false
	case scripted && r.fields == nil:
		return im.OpcodeInvokeResponse, statusOf(path, r.status), true
	case !scripted && path.Command != tsdef.CmdSetTimeZone:
		return im.OpcodeInvokeResponse, statusOf(path, im.StatusIB{}), true
	case !scripted:
		r.fields = tsdef.SetTimeZoneResponse{DstOffsetRequired: true}
	}
	path.Command = tsdef.CmdSetTimeZoneResponse
	return im.OpcodeInvokeResponse, invokeResponseOf(path, r.fields), true
}

func statusOf(path im.ConcreteCommandPath, st im.StatusIB) []byte {
	return encodeTLV(func(e *tlv.Encoder) {
		im.InvokeResponse{Responses: []im.InvokeResponseEntry{{Path: path, IsStatus: true, Status: st}}}.MarshalTLV(e, versiontest.IM(), nil)
	})
}

var hostNow = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

func hostTime() *timesync.Source {
	return &timesync.Source{Clock: clocktest.New(hostNow), Location: time.FixedZone("Test/Zone", 3600)}
}

// timeFlow is a flow before step 8.2 over dev.
func timeFlow(t *testing.T, dev *timeDevice, src *timesync.Source) (*flow, *fakeClock) {
	t.Helper()
	f, clock := newTestFlow(t, dev.handle)
	f.data.rootServerList = []datatype.ClusterID{tsdef.ClusterID}
	f.opts.Time = src
	return f, clock
}

// TestSynchronizeTime: what step 8.2 sends, and that no answer of the
// device, nor its silence, ends the commissioning or holds it up past the
// step's bound (BD-chip-Commissioner-SynchronizeTime).
func TestSynchronizeTime(t *testing.T) {
	t.Parallel()
	const utcCmd, zoneCmd, dst = tsdef.CmdSetUtcTime, tsdef.CmdSetTimeZone, tsdef.CmdSetDstOffset
	declined := uint8(tsdef.StatusCodeTimeNotAccepted)
	on := func(id datatype.CommandID, r reply) func(datatype.CommandID) (reply, bool) {
		return func(got datatype.CommandID) (reply, bool) { return r, got == id }
	}
	noZone, early := hostTime(), hostTime()
	noZone.Location = nil
	early.Floor = hostNow.Add(time.Second)
	for _, c := range []struct {
		name   string
		src    *timesync.Source
		absent bool
		answer func(datatype.CommandID) (reply, bool)
		sent   []datatype.CommandID
		want   stepResult
		took   time.Duration
	}{
		{name: "accepted", src: hostTime(), sent: []datatype.CommandID{readRequest, utcCmd, zoneCmd, dst}, want: stepSuccess},
		{name: "no location", src: noZone, sent: []datatype.CommandID{utcCmd}, want: stepSuccess},
		{name: "no source", want: stepSkipped},
		{name: "no cluster", src: hostTime(), absent: true, want: stepSkipped},
		{name: "the clock before the floor", src: early, want: stepSkipped},
		{
			name: "declined", src: hostTime(), answer: on(utcCmd, reply{status: im.StatusIB{Status: contract.StatusFailure, ClusterStatus: declined, HasClusterStatus: true}}),
			sent: []datatype.CommandID{readRequest, utcCmd, zoneCmd, dst}, want: stepSuccess,
		},
		{name: "an error", src: hostTime(), answer: on(utcCmd, reply{status: im.StatusIB{Status: contract.StatusFailure}}), sent: []datatype.CommandID{readRequest, utcCmd}, want: stepSkipped},
		{name: "the zone refused", src: hostTime(), answer: on(zoneCmd, reply{status: im.StatusIB{Status: contract.StatusConstraintError}}), sent: []datatype.CommandID{readRequest, utcCmd, zoneCmd}, want: stepSuccess},
		{name: "a broken response", src: hostTime(), answer: on(zoneCmd, reply{fields: uintValue(3)}), sent: []datatype.CommandID{readRequest, utcCmd, zoneCmd}, want: stepSuccess},
		{name: "the read refused", src: hostTime(), answer: on(readRequest, reply{status: im.StatusIB{Status: contract.StatusBusy}}), sent: []datatype.CommandID{readRequest, utcCmd}, want: stepSuccess},
		{name: "no answer to the read", src: hostTime(), answer: on(readRequest, reply{silent: true}), sent: []datatype.CommandID{readRequest}, want: stepSkipped, took: synchronizeTimeLimit},
		{name: "no answer to the time", src: hostTime(), answer: on(utcCmd, reply{silent: true}), sent: []datatype.CommandID{readRequest, utcCmd}, want: stepSkipped, took: synchronizeTimeLimit},
		{name: "no answer to the zone", src: hostTime(), answer: on(zoneCmd, reply{silent: true}), sent: []datatype.CommandID{readRequest, utcCmd, zoneCmd}, want: stepSuccess, took: synchronizeTimeLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dev := &timeDevice{answer: c.answer}
				f, clock := timeFlow(t, dev, c.src)
				if c.absent {
					f.data.rootServerList = nil
				}
				received := &scriptedOf(t, f).received
				before, start := received.Load(), clock.Now()
				var res stepResult
				end, err := runDriven(t, clock, func() (err error) {
					res, err = f.synchronizeTime(context.Background())
					return err
				})
				if err != nil || res != c.want {
					t.Errorf("step 8.2: %v, %v, want %v", res, err, c.want)
				}
				if got := dev.requests(); !slices.Equal(got, c.sent) {
					t.Errorf("sent %v, want %v", got, c.sent)
				}
				if got := received.Load() - before; len(c.sent) == 0 && got != 0 {
					t.Errorf("%d datagrams from a step that sends nothing", got)
				}
				if took := end.Sub(start); took != c.took {
					t.Errorf("the step took %v, want %v", took, c.took)
				}
			})
		})
	}
}

// TestSynchronizeTimeGoesOn: the flow runs the step behind a silent one.
func TestSynchronizeTimeGoesOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := &timeDevice{answer: func(datatype.CommandID) (reply, bool) { return reply{silent: true}, true }}
		f, clock := timeFlow(t, dev, hostTime())
		reached := false
		f.steps = []step{
			{number: 8, sub: 2, name: "TimeSynchronization.SynchronizeTime", run: f.synchronizeTime},
			{number: 8, sub: 3, name: "next", run: func(context.Context) (stepResult, error) { reached = true; return stepSuccess, nil }},
		}
		if _, err := runDriven(t, clock, func() error { return f.execute(context.Background()) }); err != nil || !reached {
			t.Errorf("the flow ended with %v, the next step ran: %v", err, reached)
		}
	})
}

// TestSynchronizeTimeEnds: the caller's cancel and a lost session are not
// the device's answer; they end the step with their error.
func TestSynchronizeTimeEnds(t *testing.T) {
	t.Parallel()
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dev := &timeDevice{answer: func(id datatype.CommandID) (reply, bool) {
				if id == tsdef.CmdSetTimeZone {
					cancel()
				}
				return reply{silent: true}, id == tsdef.CmdSetTimeZone
			}}
			f, clock := timeFlow(t, dev, hostTime())
			if _, err := runDriven(t, clock, func() error { _, err := f.synchronizeTime(ctx); return err }); !errors.Is(err, context.Canceled) {
				t.Errorf("a canceled step returned %v", err)
			}
		})
	})
	t.Run("session closed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f, clock := timeFlow(t, &timeDevice{}, hostTime())
			_ = f.interaction().Provider().Manager().Close(context.Background())
			if _, err := runDriven(t, clock, func() error { _, err := f.synchronizeTime(context.Background()); return err }); !errors.Is(err, exchange.ErrSessionClosed) {
				t.Errorf("a step on a closed session returned %v", err)
			}
		})
	})
}
