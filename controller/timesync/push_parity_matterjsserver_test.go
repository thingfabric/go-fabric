// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package timesync

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

var pushNow = time.UnixMilli(1_700_000_000_000)

// recorder is a node that answers every command, but one named in fail.
type recorder struct {
	dstRequired bool
	fail        map[datatype.CommandID]error
	answer      func() (interaction.Result, error) // SetTimeZone's, nil: dstRequired
	calls       []spec.RequestPayload
}

func (r *recorder) Invoke(_ context.Context, ep datatype.EndpointNumber, req spec.RequestPayload, _ interaction.InvokeOptions) (interaction.Result, error) {
	cluster, cmd := req.RequestCommand()
	if ep != 0 || cluster != tsdef.ClusterID {
		return interaction.Result{}, errors.New("not the root endpoint's TimeSynchronization")
	}
	if err := r.fail[cmd]; err != nil {
		return interaction.Result{}, err
	}
	r.calls = append(r.calls, req)
	if cmd != tsdef.CmdSetTimeZone {
		return interaction.Result{}, nil
	}
	if r.answer != nil {
		return r.answer()
	}
	return interaction.Result{Command: tsdef.CmdSetTimeZoneResponse, HasFields: true, Fields: node(tsdef.SetTimeZoneResponse{DstOffsetRequired: r.dstRequired})}, nil
}

func (r *recorder) commands() (out []datatype.CommandID) {
	for _, c := range r.calls {
		_, cmd := c.RequestCommand()
		out = append(out, cmd)
	}
	return out
}

// node is v as it comes off the wire.
func node(v spec.Encodable) spec.Node {
	e := tlv.NewEncoder()
	v.EncodeTLV(e, tlv.AnonymousTag())
	b, err := e.Bytes()
	if err != nil {
		panic(err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		panic(err)
	}
	return n
}

func stub(p Plan, seen *[]Limits) func(*time.Location, time.Time, Limits) Plan {
	return func(_ *time.Location, _ time.Time, l Limits) Plan {
		if seen != nil {
			*seen = append(*seen, l)
		}
		return p
	}
}

var (
	berlin   = time.FixedZone("Europe/Berlin", 3600)
	withZone = Target{TimeZone: true}
	cet      = []Regime{{Offset: time.Hour}}
	allThree = []datatype.CommandID{tsdef.CmdSetUtcTime, tsdef.CmdSetTimeZone, tsdef.CmdSetDstOffset}
	start    = pushNow.Add(time.Second)
	end      = pushNow.Add(2 * time.Second)
)

func source() Source { return Source{Clock: clocktest.New(pushNow), Location: berlin} }

func us(t time.Time) uint64 { v, _ := clock.MatterMicros(t); return v }

// TestPushParityMatterjsServer are the cases of matterjs-server's
// packages/ws-controller/test/TimeSyncCommandsTest.ts at 9df552b, by name.
func TestPushParityMatterjsServer(t *testing.T) {
	t.Parallel()
	name := "Europe/Berlin"
	plan := Plan{Regimes: cet, Windows: []Window{{Offset: time.Hour, From: start, Until: end}}}
	do := func(t *testing.T, r *recorder, target Target, p Plan) Result {
		t.Helper()
		res, err := push(t.Context(), r, target, source(), stub(p, nil))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	dstOf := func(t *testing.T, r *recorder) []tsdef.DSTOffsetStruct {
		t.Helper()
		if !slices.Equal(r.commands(), allThree) {
			t.Fatalf("commands %v", r.commands())
		}
		return r.calls[2].(tsdef.SetDstOffsetRequest).DstOffset
	}
	entry := func(offset int32, from uint64, until spec.Nullable[uint64]) []tsdef.DSTOffsetStruct {
		return []tsdef.DSTOffsetStruct{{Offset: offset, ValidStarting: from, ValidUntil: until}}
	}

	t.Run("sends UtcTime, TimeZone, then DstOffset when the node requires DST", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true}
		do(t, r, withZone, plan)
		admin := tsdef.TimeSourceAdmin
		want := []spec.RequestPayload{
			tsdef.SetUtcTimeRequest{UtcTime: us(pushNow), Granularity: tsdef.GranularityMillisecondsGranularity, TimeSource: &admin},
			tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, ValidAt: 0, Name: &name}}},
			tsdef.SetDstOffsetRequest{DstOffset: entry(3600, us(start), spec.ValueOf(us(end)))},
		}
		if !reflect.DeepEqual(r.calls, want) {
			t.Errorf("sent %+v, want %+v", r.calls, want)
		}
	})
	t.Run("omits DstOffset when the node handles DST itself", func(t *testing.T) {
		t.Parallel()
		r := &recorder{}
		if res := do(t, r, withZone, plan); res != (Result{}) || !slices.Equal(r.commands(), allThree[:2]) {
			t.Errorf("%+v after %v", res, r.commands())
		}
	})
	t.Run("sends only UtcTime for a node without the TimeZone feature", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true}
		do(t, r, Target{}, plan)
		if !slices.Equal(r.commands(), allThree[:1]) {
			t.Errorf("commands %v", r.commands())
		}
	})
	boom := errors.New("boom")
	t.Run("does not fail the sync when the time-zone push throws", func(t *testing.T) {
		t.Parallel()
		r := &recorder{fail: map[datatype.CommandID]error{tsdef.CmdSetTimeZone: boom}}
		if res := do(t, r, withZone, plan); !errors.Is(res.Zone, boom) || !slices.Equal(r.commands(), allThree[:1]) {
			t.Errorf("%+v after %v", res, r.commands())
		}
	})
	t.Run("does not fail the sync when the DST offset push throws", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true, fail: map[datatype.CommandID]error{tsdef.CmdSetDstOffset: boom}}
		if res := do(t, r, withZone, plan); !errors.Is(res.Zone, boom) || !slices.Equal(r.commands(), allThree[:2]) {
			t.Errorf("%+v after %v", res, r.commands())
		}
	})
	t.Run("sends a second TimeZone entry for a pending standard-offset change", func(t *testing.T) {
		t.Parallel()
		change := utc(2024, 2, 29, 18)
		r := &recorder{dstRequired: true}
		do(t, r, withZone, Plan{Regimes: []Regime{{Offset: 6 * time.Hour}, {Offset: 5 * time.Hour, From: change}}})
		want := []tsdef.TimeZoneStruct{{Offset: 21600, Name: &name}, {Offset: 18000, ValidAt: us(change), Name: &name}}
		if got := r.calls[1].(tsdef.SetTimeZoneRequest).TimeZone; !reflect.DeepEqual(got, want) || got[1].ValidAt == 0 {
			t.Errorf("sent %+v, want %+v", got, want)
		}
	})
	t.Run("maps a null validUntil through unchanged", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true}
		do(t, r, withZone, Plan{Regimes: cet, Windows: []Window{{Offset: time.Hour, From: start}}})
		if got := dstOf(t, r); !reflect.DeepEqual(got, entry(3600, us(start), spec.NullOf[uint64]())) {
			t.Errorf("sent %+v", got)
		}
	})
	t.Run("maps a null validStarting to the Matter epoch so an already-active window applies at once", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true}
		do(t, r, withZone, Plan{Regimes: cet, Windows: []Window{{Offset: time.Hour, Until: end}}})
		if got := dstOf(t, r); !reflect.DeepEqual(got, entry(3600, 0, spec.ValueOf(us(end)))) {
			t.Errorf("sent %+v", got)
		}
	})
	t.Run("sends the canonical no-DST entry instead of an empty list for a no-DST zone", func(t *testing.T) {
		t.Parallel()
		r := &recorder{dstRequired: true}
		do(t, r, withZone, Plan{Regimes: cet})
		if got := dstOf(t, r); !reflect.DeepEqual(got, entry(0, 0, spec.NullOf[uint64]())) {
			t.Errorf("sent %+v", got)
		}
	})
	// "emits a first-entry validAt the matter.js TlvEpochUs codec accepts"
	// and this one: the generated structs carry the instants there and back.
	t.Run("emits DST validStarting/validUntil the TlvEpochUs codec round-trips", func(t *testing.T) {
		t.Parallel()
		from, until := utc(2026, 3, 29, 1), utc(2026, 10, 25, 1)
		r := &recorder{dstRequired: true}
		do(t, r, withZone, Plan{Regimes: cet, Windows: []Window{{Offset: time.Hour, From: from, Until: until}}})
		var zones tsdef.SetTimeZoneRequest
		if err := zones.DecodeTLV(node(r.calls[1].(tsdef.SetTimeZoneRequest))); err != nil || zones.TimeZone[0].ValidAt != 0 {
			t.Errorf("SetTimeZone comes back as %+v, %v", zones, err)
		}
		var dst tsdef.SetDstOffsetRequest
		if err := dst.DecodeTLV(node(r.calls[2].(tsdef.SetDstOffsetRequest))); err != nil || !reflect.DeepEqual(dst.DstOffset, entry(3600, us(from), spec.ValueOf(us(until)))) {
			t.Errorf("SetDSTOffset comes back as %+v, %v", dst, err)
		}
	})
}

type num uint64

func (v num) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) { e.PutUint(tag, uint64(v)) }

type text string

func (v text) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, string(v)) }

// values are a report's values of the TimeSynchronization cluster.
func values(nodes map[datatype.AttributeID]spec.Node) spec.AttributeValues {
	return spec.AttributeValues{Cluster: tsdef.Definition(versiontest.Profile()), Nodes: nodes}
}

// TestTargetParityMatterjsServer are the list-size cases of
// TimeSyncCommandsTest.ts and the predicates of TimeSyncManagerTest.ts
// (packages/ws-controller/test, 9df552b). That they are read on endpoint 0
// is the caller's.
func TestTargetParityMatterjsServer(t *testing.T) {
	t.Parallel()
	granularity := values(map[datatype.AttributeID]spec.Node{tsdef.AttrGranularity: node(num(1))})
	for _, c := range []struct {
		name  string
		v     spec.AttributeValues
		want  Target
		serve bool
	}{
		{"returns true when Granularity attribute (1) is present", granularity, Target{}, true},
		{"returns false when only non-Granularity attributes are present", values(map[datatype.AttributeID]spec.Node{tsdef.AttrUtcTime: node(num(1))}), Target{}, false},
		{"returns false when no attributes are present", values(nil), Target{}, false},
		{"returns true when the TimeZone attribute (5) is present", values(map[datatype.AttributeID]spec.Node{tsdef.AttrTimeZone: node(num(0))}), Target{TimeZone: true}, false},
		{"returns the numeric attribute value", values(map[datatype.AttributeID]spec.Node{tsdef.AttrDstOffsetListMaxSize: node(num(4)), tsdef.AttrTimeZoneListMaxSize: node(num(1))}), Target{Limits: Limits{TimeZones: 1, DSTOffsets: 4}}, false},
		{"returns undefined when absent or non-numeric", values(map[datatype.AttributeID]spec.Node{tsdef.AttrDstOffsetListMaxSize: node(text("x"))}), Target{}, false},
		{"leaves a DSTOffsetListMaxSize below the spec minimum to the plan builder", values(map[datatype.AttributeID]spec.Node{tsdef.AttrDstOffsetListMaxSize: node(num(0))}), Target{Limits: Limits{DSTOffsets: 1}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := TargetOf(c.v); got != c.want || ok != c.serve {
				t.Errorf("TargetOf = %+v %v, want %+v %v", got, ok, c.want, c.serve)
			}
		})
	}
	t.Run("forwards TimeZoneListMaxSize from attributes and defaults it to 2", func(t *testing.T) {
		t.Parallel()
		var seen []Limits
		for _, l := range []Limits{{}, {TimeZones: 1, DSTOffsets: 5}} {
			if _, err := push(t.Context(), &recorder{}, Target{TimeZone: true, Limits: l}, source(), stub(Plan{Regimes: cet}, &seen)); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(seen, []Limits{{}, {TimeZones: 1, DSTOffsets: 5}}) {
			t.Errorf("the plan got %+v", seen)
		}
		if limit(0) != 2 {
			t.Errorf("the default is %d", limit(0))
		}
	})
}

// TestPushDeclined: a node that keeps its own time still gets the zone; any
// other refusal ends the push with its error.
func TestPushDeclined(t *testing.T) {
	t.Parallel()
	code := uint8(tsdef.StatusCodeTimeNotAccepted)
	r := &recorder{fail: map[datatype.CommandID]error{tsdef.CmdSetUtcTime: &interaction.StatusError{Status: contract.StatusFailure, ClusterStatus: &code, Received: true}}}
	res, err := Push(t.Context(), r, withZone, source())
	if err != nil || !res.Declined || res.Zone != nil || !slices.Equal(r.commands(), allThree[1:2]) {
		t.Errorf("%+v, %v after %v", res, err, r.commands())
	}
	refused := &interaction.StatusError{Status: contract.StatusUnsupportedCommand, Received: true}
	r = &recorder{fail: map[datatype.CommandID]error{tsdef.CmdSetUtcTime: refused}}
	if res, err := Push(t.Context(), r, withZone, source()); !errors.Is(err, refused) || res != (Result{}) || len(r.calls) != 0 {
		t.Errorf("%+v, %v after %v", res, err, r.commands())
	}
}

// TestPushClock: a clock before the floor or the Matter epoch sends
// nothing, one at the floor does.
func TestPushClock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		now, floor time.Time
		sent       int
	}{
		{"before the epoch", utc(1999, 12, 31, 23), time.Time{}, 0},
		{"before the floor", pushNow, pushNow.Add(time.Nanosecond), 0},
		{"at the floor", pushNow, pushNow, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := &recorder{}
			_, err := Push(t.Context(), r, Target{}, Source{Clock: clocktest.New(c.now), Floor: c.floor})
			if len(r.calls) != c.sent || errors.Is(err, ErrClock) != (c.sent == 0) {
				t.Errorf("%d commands, %v", len(r.calls), err)
			}
		})
	}
}

// TestPushZone: no Location sends no zone; a name goes out only when it is
// one and fits; an answer without the response is a zone error.
func TestPushZone(t *testing.T) {
	t.Parallel()
	s := source()
	s.Location = nil
	r := &recorder{}
	if _, err := Push(t.Context(), r, withZone, s); err != nil || len(r.calls) != 1 {
		t.Errorf("without a Location: %v after %v", err, r.commands())
	}
	for name, named := range map[string]bool{"Local": false, "": false, strings.Repeat("z", 64): true, strings.Repeat("z", 65): false} {
		if got := timeZoneRequest(name, cet).TimeZone[0].Name; (got != nil) != named {
			t.Errorf("zone %q: name sent %v", name, got != nil)
		}
	}
	for what, answer := range map[string]interaction.Result{
		"a bare status":    {},
		"another response": {HasFields: true, Command: tsdef.CmdSetDstOffset, Fields: node(tsdef.SetTimeZoneResponse{})},
		"broken fields":    {HasFields: true, Command: tsdef.CmdSetTimeZoneResponse, Fields: node(text("x"))},
	} {
		r := &recorder{answer: func() (interaction.Result, error) { return answer, nil }}
		if res, err := Push(t.Context(), r, withZone, source()); err != nil || res.Zone == nil || len(r.calls) != 2 {
			t.Errorf("%s: %+v, %v after %v", what, res, err, r.commands())
		}
	}
}
