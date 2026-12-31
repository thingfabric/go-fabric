// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package servicearea_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func ptr[T any](v T) *T { return &v }

// area is a location area on mapID (nil: no map).
func area(id uint32, mapID *uint32, name string) sa.AreaStruct {
	a := sa.AreaStruct{
		AreaId: id,
		MapId:  spec.NullOf[uint32](),
		AreaInfo: sa.AreaInfoStruct{
			LocationInfo: spec.ValueOf(sa.Locationdesc{
				LocationName: name, FloorNumber: spec.NullOf[int16](), AreaType: spec.NullOf[uint8](),
			}),
			LandmarkInfo: spec.NullOf[sa.LandmarkInfoStruct](),
		},
	}
	if mapID != nil {
		a.MapId = spec.ValueOf(*mapID)
	}
	return a
}

// landmark is a landmark-only area without a map.
func landmark(id uint32) sa.AreaStruct {
	return sa.AreaStruct{
		AreaId: id, MapId: spec.NullOf[uint32](),
		AreaInfo: sa.AreaInfoStruct{
			LocationInfo: spec.NullOf[sa.Locationdesc](),
			LandmarkInfo: spec.ValueOf(sa.LandmarkInfoStruct{LandmarkTag: 3, RelativePositionTag: spec.NullOf[uint8]()}),
		},
	}
}

// device is a host: it records the selections and skips it is asked for
// and answers with the configured status.
type device struct {
	mu         sync.Mutex
	selections [][]uint32
	skips      []uint32
	selStatus  sa.SelectAreasStatus
	skipStatus sa.SkipAreaStatus
	err        error
}

func (d *device) SelectAreas(_ context.Context, areas []uint32) (status sa.SelectAreasStatus, text string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.selections = append(d.selections, areas)
	return d.selStatus, "", d.err
}

func (d *device) SkipArea(_ context.Context, a uint32) (status sa.SkipAreaStatus, text string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.skips = append(d.skips, a)
	return d.skipStatus, "", d.err
}

// vacuum is the reference daemon's shape: one map, two areas, PROG and
// MAPS, CurrentArea and EstimatedEndTime, SkipArea.
func vacuum(d *device) servicearea.Config {
	return servicearea.Config{
		Version:  versiontest.Profile(),
		Features: sa.FeatureMaps | sa.FeatureProgressReporting,
		Selector: d, Skipper: d,
		SupportedMaps:  []sa.MapStruct{{MapId: 0, Name: "Ground"}},
		SupportedAreas: []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(9, ptr[uint32](0), "Living Room")},
		CurrentArea:    true, EstimatedEndTime: true,
	}
}

func newServer(t *testing.T, cfg servicearea.Config) *servicearea.Server {
	t.Helper()
	srv, err := servicearea.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// notifications records the attribute changes a server reports on the
// wire (contract.AttributeReportNotifier).
func notifications(srv *servicearea.Server) *[]datatype.AttributeID {
	var mu sync.Mutex
	seen := &[]datatype.AttributeID{}
	srv.OnAttributeReport(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		mu.Lock()
		*seen = append(*seen, ids...)
		mu.Unlock()
	})
	return seen
}

func read[T any](t *testing.T, srv *servicearea.Server, attr datatype.AttributeID) T {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("attribute 0x%04X not read", attr)
	}
	got, ok := v.(T)
	if !ok {
		t.Fatalf("attribute 0x%04X is %T", attr, v)
	}
	return got
}

// TestConstructionRules walks matter.js's initialize assertions
// (ServiceAreaServer.ts:36-73) and the conformance gates of the optional
// elements: every bad configuration is refused.
func TestConstructionRules(t *testing.T) {
	t.Parallel()
	ok := vacuum(&device{})
	for name, mutate := range map[string]func(*servicearea.Config){
		"no selector":            func(c *servicearea.Config) { c.Selector = nil },
		"EstimatedEndTime alone": func(c *servicearea.Config) { c.CurrentArea = false; c.Skipper = nil },
		"SkipArea needs a source": func(c *servicearea.Config) {
			c.Features = sa.FeatureMaps
			c.CurrentArea, c.EstimatedEndTime = false, false
		},
		"current without attribute": func(c *servicearea.Config) {
			c.CurrentArea, c.EstimatedEndTime, c.InitialCurrentArea = false, false, ptr[uint32](7)
		},
		"maps without MAPS": func(c *servicearea.Config) { c.Features = sa.FeatureProgressReporting },
		"progress without PROG": func(c *servicearea.Config) {
			c.Features = sa.FeatureMaps
			c.Progress = []sa.ProgressStruct{{AreaId: 7}}
		},
		"undefined feature": func(c *servicearea.Config) { c.Features |= 1 << 5 },
		"duplicate MapID": func(c *servicearea.Config) {
			c.SupportedMaps = append(c.SupportedMaps, sa.MapStruct{MapId: 0, Name: "Upstairs"})
		},
		"duplicate MapName": func(c *servicearea.Config) {
			c.SupportedMaps = append(c.SupportedMaps, sa.MapStruct{MapId: 1, Name: "Ground"})
		},
		"map name too long": func(c *servicearea.Config) { c.SupportedMaps[0].Name = string(make([]byte, 65)) },
		"duplicate AreaID":  func(c *servicearea.Config) { c.SupportedAreas[1].AreaId = 7 },
		"no location or landmark": func(c *servicearea.Config) {
			c.SupportedAreas[0].AreaInfo.LocationInfo = spec.NullOf[sa.Locationdesc]()
		},
		"location name too long":      func(c *servicearea.Config) { c.SupportedAreas[0] = area(7, ptr[uint32](0), string(make([]byte, 129))) },
		"empty location":              func(c *servicearea.Config) { c.SupportedAreas[0] = area(7, ptr[uint32](0), "") },
		"equal AreaInfo on one map":   func(c *servicearea.Config) { c.SupportedAreas[1] = area(9, ptr[uint32](0), "Kitchen") },
		"null map next to maps":       func(c *servicearea.Config) { c.SupportedAreas[0].MapId = spec.NullOf[uint32]() },
		"selected not supported":      func(c *servicearea.Config) { c.SelectedAreas = []uint32{8} },
		"selected twice":              func(c *servicearea.Config) { c.SelectedAreas = []uint32{7, 7} },
		"current not supported":       func(c *servicearea.Config) { c.InitialCurrentArea = ptr[uint32](8) },
		"progress not supported":      func(c *servicearea.Config) { c.Progress = []sa.ProgressStruct{{AreaId: 8}} },
		"progress twice":              func(c *servicearea.Config) { c.Progress = []sa.ProgressStruct{{AreaId: 7}, {AreaId: 7}} },
		"progress status out of enum": func(c *servicearea.Config) { c.Progress = []sa.ProgressStruct{{AreaId: 7, Status: 9}} },
	} {
		cfg := ok
		cfg.SupportedMaps = slices.Clone(ok.SupportedMaps)
		cfg.SupportedAreas = slices.Clone(ok.SupportedAreas)
		mutate(&cfg)
		if _, err := servicearea.New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Without maps every area must have a null MapID, and areas on
	// different maps are no conflict; a landmark-only area is valid.
	noMaps := servicearea.Config{Version: versiontest.Profile(), Selector: &device{}, SupportedAreas: []sa.AreaStruct{area(1, nil, "Hall"), landmark(2)}}
	newServer(t, noMaps)
	noMaps.SupportedAreas = []sa.AreaStruct{area(1, ptr[uint32](0), "Hall")}
	if _, err := servicearea.New(noMaps); !errors.Is(err, servicearea.ErrInvalidState) {
		t.Errorf("a MapID without SupportedMaps: %v, want ErrInvalidState", err)
	}
	twoMaps := vacuum(&device{})
	twoMaps.SupportedMaps = append(slices.Clone(twoMaps.SupportedMaps), sa.MapStruct{MapId: 1, Name: "Upstairs"})
	twoMaps.SupportedAreas = []sa.AreaStruct{area(7, ptr[uint32](0), "Bath"), area(9, ptr[uint32](1), "Bath")}
	newServer(t, twoMaps)
	// Landmark-only areas compare by their tags; floors compare by value.
	twin := landmark(3)
	noMaps.SupportedAreas = []sa.AreaStruct{landmark(2), twin}
	if _, err := servicearea.New(noMaps); !errors.Is(err, servicearea.ErrInvalidState) {
		t.Errorf("two equal landmarks: %v", err)
	}
	twin.AreaInfo.LandmarkInfo.Value.LandmarkTag = 4
	noMaps.SupportedAreas = []sa.AreaStruct{landmark(2), twin}
	newServer(t, noMaps)
	upper, lower := area(1, nil, "Hall"), area(2, nil, "Hall")
	upper.AreaInfo.LocationInfo.Value.FloorNumber = spec.ValueOf[int16](1)
	lower.AreaInfo.LocationInfo.Value.FloorNumber = spec.ValueOf[int16](0)
	noMaps.SupportedAreas = []sa.AreaStruct{upper, lower}
	newServer(t, noMaps)
}

// TestSelectAreas is matter.js's selectAreas: an unsupported area answers
// UnsupportedArea without asking the device, duplicates are dropped, the
// device's refusal is answered as is, and Success stores the selection
// and resets Progress to Pending.
func TestSelectAreas(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv := newServer(t, vacuum(d))
	seen := notifications(srv)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	resp, err := srv.MatterInvoke(ctx, sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7, 8}})
	if r := resp.(sa.SelectAreasResponse); err != nil || r.Status != sa.SelectAreasStatusUnsupportedArea || r.StatusText == "" {
		t.Errorf("unsupported: %+v %v", resp, err)
	}
	if len(d.selections) != 0 {
		t.Errorf("device asked about an unsupported selection: %v", d.selections)
	}

	d.selStatus = sa.SelectAreasStatusInvalidInMode
	resp, _ = srv.MatterInvoke(ctx, sa.CmdSelectAreas, &sa.SelectAreasRequest{NewAreas: []uint32{9}})
	if resp.(sa.SelectAreasResponse).Status != sa.SelectAreasStatusInvalidInMode {
		t.Errorf("device refusal: %+v", resp)
	}
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); len(got) != 0 {
		t.Errorf("a refused selection was stored: %v", got)
	}

	d.selStatus = sa.SelectAreasStatusSuccess
	resp, _ = srv.MatterInvoke(ctx, sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{9, 7, 9}})
	if resp.(sa.SelectAreasResponse).Status != sa.SelectAreasStatusSuccess {
		t.Errorf("select: %+v", resp)
	}
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); !slices.Equal(got, []uint32{9, 7}) {
		t.Errorf("SelectedAreas %v, want [9 7]", got)
	}
	if last := d.selections[len(d.selections)-1]; !slices.Equal(last, []uint32{9, 7}) {
		t.Errorf("device saw %v", last)
	}
	progress := read[spec.List[sa.ProgressStruct]](t, srv, sa.AttrProgress)
	if len(progress) != 2 || progress[0].AreaId != 9 || progress[1].Status != sa.OperationalStatusPending {
		t.Errorf("Progress %+v", progress)
	}
	if !slices.Contains(*seen, sa.AttrSelectedAreas) || !slices.Contains(*seen, sa.AttrProgress) {
		t.Errorf("reported %v", *seen)
	}

	// An empty selection is valid and leaves Progress alone
	// (ServiceAreaServer.ts:200).
	if resp, _ := srv.MatterInvoke(ctx, sa.CmdSelectAreas, sa.SelectAreasRequest{}); resp.(sa.SelectAreasResponse).Status != sa.SelectAreasStatusSuccess {
		t.Errorf("empty selection: %+v", resp)
	}
	if got := read[spec.List[sa.ProgressStruct]](t, srv, sa.AttrProgress); len(got) != 2 {
		t.Errorf("an empty selection changed Progress: %+v", got)
	}

	d.err = errors.New("offline")
	if _, err := srv.MatterInvoke(ctx, sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7}}); err == nil {
		t.Error("a device error did not fail SelectAreas")
	}
}

// TestSkipArea is matter.js's assertSkipServiceArea, then the device.
func TestSkipArea(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv := newServer(t, vacuum(d))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	resp, err := srv.MatterInvoke(ctx, sa.CmdSkipArea, sa.SkipAreaRequest{SkippedArea: 7})
	if err != nil || resp.(sa.SkipAreaResponse).Status != sa.SkipAreaStatusInvalidAreaList {
		t.Errorf("nothing selected: %+v %v", resp, err)
	}
	if err := srv.SetSelectedAreas(context.Background(), []uint32{9}); err != nil {
		t.Fatal(err)
	}
	resp, _ = srv.MatterInvoke(ctx, sa.CmdSkipArea, &sa.SkipAreaRequest{SkippedArea: 7})
	if r := resp.(sa.SkipAreaResponse); r.Status != sa.SkipAreaStatusInvalidSkippedArea || r.StatusText == "" {
		t.Errorf("not selected: %+v", r)
	}
	d.skipStatus = sa.SkipAreaStatusInvalidInMode
	resp, _ = srv.MatterInvoke(ctx, sa.CmdSkipArea, sa.SkipAreaRequest{SkippedArea: 9})
	if resp.(sa.SkipAreaResponse).Status != sa.SkipAreaStatusInvalidInMode || !slices.Equal(d.skips, []uint32{9}) {
		t.Errorf("device answer: %+v, skips %v", resp, d.skips)
	}
	d.err = errors.New("offline")
	if _, err := srv.MatterInvoke(ctx, sa.CmdSkipArea, sa.SkipAreaRequest{SkippedArea: 9}); err == nil {
		t.Error("a device error did not fail SkipArea")
	}
}

// TestInvokeRefusals: an unaccepted command, and fields of the wrong
// shape.
func TestInvokeRefusals(t *testing.T) {
	t.Parallel()
	srv := newServer(t, servicearea.Config{Version: versiontest.Profile(), Selector: &device{}})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	_, err := srv.MatterInvoke(ctx, sa.CmdSkipArea, sa.SkipAreaRequest{})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
		t.Errorf("SkipArea not accepted: %v", err)
	}
	for _, fields := range []any{nil, (*sa.SelectAreasRequest)(nil), sa.SkipAreaRequest{}} {
		_, err := srv.MatterInvoke(ctx, sa.CmdSelectAreas, fields)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
			t.Errorf("SelectAreas %T: %v", fields, err)
		}
	}
	full := newServer(t, vacuum(&device{}))
	_, err = full.MatterInvoke(ctx, sa.CmdSkipArea, sa.SelectAreasRequest{})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("SkipArea with SelectAreas fields: %v", err)
	}
	if _, err := full.MatterWrite(ctx, sa.AttrSelectedAreas, []uint32{}); specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("a write to SelectedAreas: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
	if changedIDs, err := full.MatterWrite(ctx, sa.AttrSelectedAreas, []uint32{}); (len(changedIDs) > 0) || specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("MatterWrite of SelectedAreas: %v, %v; want unchanged and %v", (len(changedIDs) > 0), err, contract.StatusUnsupportedWrite)
	}
}

// TestSetters holds every host setter to the reactor it mirrors.
func TestSetters(t *testing.T) {
	t.Parallel()
	srv := newServer(t, vacuum(&device{}))
	if err := srv.SetSupportedMaps(context.Background(), []sa.MapStruct{{MapId: 0, Name: "Ground"}, {MapId: 1, Name: "Upstairs"}}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetSupportedMaps(context.Background(), []sa.MapStruct{{MapId: 0, Name: "A"}, {MapId: 0, Name: "B"}}); !errors.Is(err, servicearea.ErrInvalidState) {
		t.Errorf("duplicate MapID: %v", err)
	}
	areas := []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(10, ptr[uint32](1), "Bedroom")}
	if err := srv.SetSupportedAreas(context.Background(), areas); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetSupportedAreas(context.Background(), []sa.AreaStruct{area(7, nil, "Kitchen")}); !errors.Is(err, servicearea.ErrInvalidState) {
		t.Errorf("null MapID next to maps: %v", err)
	}
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 2 || got[1].AreaId != 10 {
		t.Errorf("SupportedAreas %+v", got)
	}
	if got := read[spec.List[sa.MapStruct]](t, srv, sa.AttrSupportedMaps); len(got) != 2 {
		t.Errorf("SupportedMaps %+v", got)
	}
	if err := srv.SetSelectedAreas(context.Background(), []uint32{9}); err == nil {
		t.Error("a removed area was selected")
	}
	if err := srv.SetCurrentArea(context.Background(), ptr[uint32](9)); err == nil {
		t.Error("an unsupported CurrentArea was accepted")
	}
	if err := srv.SetProgress(context.Background(), []sa.ProgressStruct{{AreaId: 9}}); err == nil {
		t.Error("an unsupported Progress entry was accepted")
	}
	if err := srv.SetProgress(context.Background(), []sa.ProgressStruct{{AreaId: 10, Status: sa.OperationalStatusOperating}}); err != nil {
		t.Error(err)
	}
	if err := srv.SetCurrentArea(context.Background(), ptr[uint32](10)); err != nil {
		t.Fatal(err)
	}
	if got := read[uint32](t, srv, sa.AttrCurrentArea); got != 10 {
		t.Errorf("CurrentArea %v", got)
	}

	// The setters of elements the server does not serve are refused.
	bare := newServer(t, servicearea.Config{Version: versiontest.Profile(), Selector: &device{}, SupportedAreas: []sa.AreaStruct{area(1, nil, "Hall")}})
	if err := bare.SetSupportedMaps(context.Background(), nil); !errors.Is(err, servicearea.ErrConfig) {
		t.Errorf("SetSupportedMaps without MAPS: %v", err)
	}
	if err := bare.SetProgress(context.Background(), nil); !errors.Is(err, servicearea.ErrConfig) {
		t.Errorf("SetProgress without PROG: %v", err)
	}
	if err := bare.SetCurrentArea(context.Background(), nil); !errors.Is(err, servicearea.ErrConfig) {
		t.Errorf("SetCurrentArea unserved: %v", err)
	}
	if err := bare.SetEstimatedEndTime(context.Background(), nil); !errors.Is(err, servicearea.ErrConfig) {
		t.Errorf("SetEstimatedEndTime unserved: %v", err)
	}
	if _, ok := bare.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrCurrentArea); ok {
		t.Error("an unserved attribute was read")
	}
	if v, ok := bare.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD); !ok || v != sa.Definition(versiontest.Profile()).Revision {
		t.Errorf("ClusterRevision %v", v)
	}
	bare.RemoveSupportedMapsEntry(context.Background(), 0) // no maps: nothing to do
	empty := newServer(t, servicearea.Config{Version: versiontest.Profile(), Selector: &device{}})
	empty.RemoveSupportedAreasEntry(context.Background(), 1) // no areas: nothing to do
}

// TestEstimatedEndTime follows matter.js's shouldEmit
// (ServiceAreaServer.ts:57-71) and the CurrentArea null rule (:162-167): a
// null CurrentArea nulls it; a change to or from null or 0, or a decrease,
// reports at once; an increase goes through the quiet throttle; an equal
// value changes nothing.
func TestEstimatedEndTime(t *testing.T) {
	t.Parallel()
	srv := newServer(t, vacuum(&device{}))
	seen := notifications(srv)
	count := func() int {
		n := 0
		for _, id := range *seen {
			if id == sa.AttrEstimatedEndTime {
				n++
			}
		}
		return n
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrEstimatedEndTime); v != nil {
		t.Errorf("EstimatedEndTime starts at %v, want null", v)
	}
	if err := srv.SetEstimatedEndTime(context.Background(), ptr[uint32](1000)); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("from null: %d reports", count())
	}
	_ = srv.SetEstimatedEndTime(context.Background(), ptr[uint32](1000)) // equal: nothing
	_ = srv.SetEstimatedEndTime(context.Background(), ptr[uint32](900))  // decrease: now
	if count() != 2 {
		t.Errorf("decrease: %d reports", count())
	}
	_ = srv.SetEstimatedEndTime(context.Background(), ptr[uint32](950)) // increase: throttled
	if count() != 2 {
		t.Errorf("an increase inside the interval reported at once")
	}
	if got := read[uint32](t, srv, sa.AttrEstimatedEndTime); got != 950 {
		t.Errorf("a throttled value reads %v", got)
	}
	_ = srv.SetEstimatedEndTime(context.Background(), ptr[uint32](0)) // to 0: now
	if count() != 3 {
		t.Errorf("to 0: %d reports", count())
	}
	if err := srv.SetCurrentArea(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrEstimatedEndTime); v != nil {
		t.Errorf("a null CurrentArea left EstimatedEndTime %v", v)
	}
	if got := srv.MatterDescribe().Reportable; slices.Contains(got, sa.AttrEstimatedEndTime) || !slices.Contains(got, sa.AttrCurrentArea) {
		t.Errorf("description Reportable %v", got)
	}
}

// TestEstimatedEndTimeAdvancesTheDataVersionAtTheChange: every change of
// EstimatedEndTime advances the DataVersion when it happens, a throttled
// one included, and the throttle's deferred report advances nothing more.
// EstimatedEndTime is ordinary state in matter.js: the commit that
// changed it advances the version
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be), and the quiet emit adds an advance only for a dynamic
// property (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-264
// calls advanceVersionFor, Datasource.ts:845-854), which
// ServiceAreaServer declares none of.
func TestEstimatedEndTimeAdvancesTheDataVersionAtTheChange(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(5000, 0))
	cfg := vacuum(&device{})
	cfg.Clock = clk
	srv := newServer(t, cfg)
	seen := notifications(srv)
	v0 := srv.MatterDataVersion()
	step := func(when string, advance uint32, reports int) {
		t.Helper()
		if got := srv.MatterDataVersion(); got != v0+datatype.DataVersion(advance) {
			t.Fatalf("%s: DataVersion %d, want %d", when, got, v0+datatype.DataVersion(advance))
		}
		if n := len(*seen); n != reports {
			t.Fatalf("%s: %d reports, want %d", when, n, reports)
		}
	}
	if err := srv.SetEstimatedEndTime(context.Background(), ptr[uint32](1000)); err != nil {
		t.Fatal(err)
	}
	step("from null, reported at once", 1, 1)
	if err := srv.SetEstimatedEndTime(context.Background(), ptr[uint32](1050)); err != nil {
		t.Fatal(err)
	}
	step("an increase the throttle holds", 2, 1)
	clk.Advance(time.Second)
	step("the throttle's deferred report", 2, 2)
}

// TestRemoveEntries is matter.js removeSupportedAreasEntry and
// removeSupportedMapsEntry: an area leaves SelectedAreas, Progress and
// CurrentArea with it; a map takes its area along. Only one is left on the
// map here: with several matter.js takes the first (affectedArea,
// ServiceAreaServer.ts:283-286), this server every one
// (TestAreasNameASupportedMap).
func TestRemoveEntries(t *testing.T) {
	t.Parallel()
	cfg := vacuum(&device{})
	cfg.SupportedMaps = []sa.MapStruct{{MapId: 0, Name: "Ground"}, {MapId: 1, Name: "Upstairs"}}
	cfg.SupportedAreas = []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(9, ptr[uint32](0), "Hall"), area(10, ptr[uint32](1), "Bedroom")}
	cfg.SelectedAreas = []uint32{7, 9, 10}
	cfg.Progress = []sa.ProgressStruct{{AreaId: 7}, {AreaId: 9}, {AreaId: 10}}
	cfg.InitialCurrentArea = ptr[uint32](7)
	srv := newServer(t, cfg)
	_ = srv.SetEstimatedEndTime(context.Background(), ptr[uint32](500))
	before := srv.MatterDataVersion()

	srv.RemoveSupportedAreasEntry(context.Background(), 7)
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); !slices.Equal(got, []uint32{9, 10}) {
		t.Errorf("SelectedAreas %v", got)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrCurrentArea); v != nil {
		t.Errorf("CurrentArea %v, want null", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrEstimatedEndTime); v != nil {
		t.Errorf("EstimatedEndTime %v, want null", v)
	}
	if got := read[spec.List[sa.ProgressStruct]](t, srv, sa.AttrProgress); len(got) != 2 {
		t.Errorf("Progress %+v", got)
	}
	if srv.MatterDataVersion() == before {
		t.Error("a removal did not bump the data version")
	}

	srv.RemoveSupportedMapsEntry(context.Background(), 0) // takes area 9, the one left on map 0
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 1 || got[0].AreaId != 10 {
		t.Errorf("SupportedAreas %+v", got)
	}
	if got := read[spec.List[sa.MapStruct]](t, srv, sa.AttrSupportedMaps); len(got) != 1 || got[0].MapId != 1 {
		t.Errorf("SupportedMaps %+v", got)
	}
	srv.RemoveSupportedMapsEntry(context.Background(), 5) // unknown: nothing
	srv.RemoveSupportedMapsEntry(context.Background(), 1)
	if got := read[spec.List[sa.MapStruct]](t, srv, sa.AttrSupportedMaps); len(got) != 0 {
		t.Errorf("SupportedMaps %+v", got)
	}

	// A map without areas goes alone.
	cfg = vacuum(&device{})
	cfg.SupportedMaps = append(slices.Clone(cfg.SupportedMaps), sa.MapStruct{MapId: 3, Name: "Garage"})
	srv = newServer(t, cfg)
	srv.RemoveSupportedMapsEntry(context.Background(), 3)
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 2 {
		t.Errorf("SupportedAreas %+v", got)
	}
}

// TestAreasNameASupportedMap: with SupportedMaps non-empty every area's MapID
// names one of them, as connectedhomeip requires (ServiceAreaCluster.cpp:506-512
// at 043d5633): SetSupportedAreas refuses an area on another map, and
// SetSupportedMaps and RemoveSupportedMapsEntry take every area on a map that
// goes along, as chip's ClearSupportedMaps and RemoveSupportedMap (:944-947,
// :964-998). matter.js judges null or not null only and removes the first area
// (ServiceAreaServer.ts:137-143, :276-289 at 2fc8945be).
func TestAreasNameASupportedMap(t *testing.T) {
	t.Parallel()
	cfg := vacuum(&device{})
	cfg.SupportedMaps = []sa.MapStruct{{MapId: 0, Name: "Ground"}, {MapId: 1, Name: "Upstairs"}}
	cfg.SupportedAreas = []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(9, ptr[uint32](0), "Hall"), area(10, ptr[uint32](1), "Bedroom")}
	cfg.SelectedAreas = []uint32{7, 9, 10}
	srv := newServer(t, cfg)

	stray := []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(11, ptr[uint32](4), "Shed")}
	if err := srv.SetSupportedAreas(context.Background(), stray); !errors.Is(err, servicearea.ErrInvalidState) {
		t.Errorf("SetSupportedAreas with an area on map 4: %v, want ErrInvalidState", err)
	}

	// A new maps list without map 1 takes area 10 along, as chip's
	// RemoveSupportedMap.
	if err := srv.SetSupportedMaps(context.Background(), []sa.MapStruct{{MapId: 0, Name: "Ground"}}); err != nil {
		t.Fatalf("SetSupportedMaps dropping map 1: %v", err)
	}
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 2 || slices.ContainsFunc(got, func(a sa.AreaStruct) bool { return a.AreaId == 10 }) {
		t.Errorf("SupportedAreas %+v after map 1 left the list, want areas 7 and 9", got)
	}
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); !slices.Equal(got, []uint32{7, 9}) {
		t.Errorf("SelectedAreas %v, want [7 9]", got)
	}

	srv.RemoveSupportedMapsEntry(context.Background(), 0)
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 0 {
		t.Errorf("SupportedAreas %+v after map 0 went, want none", got)
	}
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); len(got) != 0 {
		t.Errorf("SelectedAreas %v, want none", got)
	}

	// An empty maps list takes every area along, null-MapID ones included
	// (chip ClearSupportedMaps, ServiceAreaCluster.cpp:944-947).
	cfg = vacuum(&device{})
	cfg.SupportedMaps = []sa.MapStruct{{MapId: 0, Name: "Ground"}}
	cfg.SupportedAreas = []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen")}
	srv = newServer(t, cfg)
	if err := srv.SetSupportedMaps(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 0 {
		t.Errorf("SupportedAreas %+v after the maps were cleared, want none", got)
	}

	// An empty maps list set on an empty one keeps the areas — valid with
	// no maps — and the selection: chip clears the areas only when the
	// maps were not already empty.
	cfg = vacuum(&device{})
	cfg.SupportedMaps = nil
	cfg.SupportedAreas = []sa.AreaStruct{area(7, nil, "Kitchen"), area(9, nil, "Hall")}
	cfg.SelectedAreas = []uint32{9}
	srv = newServer(t, cfg)
	if err := srv.SetSupportedMaps(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if got := read[spec.List[sa.AreaStruct]](t, srv, sa.AttrSupportedAreas); len(got) != 2 {
		t.Errorf("SupportedAreas %+v after an empty maps list was set on an empty one, want both", got)
	}
	if got := read[[]uint32](t, srv, sa.AttrSelectedAreas); !slices.Equal(got, []uint32{9}) {
		t.Errorf("SelectedAreas %v, want [9]", got)
	}
}

// TestANullCurrentAreaIsOneChange: CurrentArea that becomes null takes
// EstimatedEndTime along in one change: one advance of the data version, one call
// of a change listener with both values, whether the device says so or its area
// is removed.
func TestANullCurrentAreaIsOneChange(t *testing.T) {
	t.Parallel()
	for name, act := range map[string]func(ctx context.Context, srv *servicearea.Server) error{
		"SetCurrentArea": func(ctx context.Context, srv *servicearea.Server) error { return srv.SetCurrentArea(ctx, nil) },
		"RemoveSupportedAreasEntry": func(ctx context.Context, srv *servicearea.Server) error {
			srv.RemoveSupportedAreasEntry(ctx, 7)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := vacuum(&device{})
			cfg.InitialCurrentArea = ptr[uint32](7)
			srv := newServer(t, cfg)
			if err := srv.SetEstimatedEndTime(t.Context(), ptr[uint32](500)); err != nil {
				t.Fatal(err)
			}
			var told []contract.Change
			srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
			before := srv.MatterDataVersion()
			if err := act(t.Context(), srv); err != nil {
				t.Fatal(err)
			}
			if got := srv.MatterDataVersion(); got != before+1 {
				t.Errorf("DataVersion advanced by %d, want 1", got-before)
			}
			if len(told) != 1 {
				t.Fatalf("told %d changes, want 1: %v", len(told), told)
			}
			for id, was := range map[datatype.AttributeID]uint32{sa.AttrCurrentArea: 7, sa.AttrEstimatedEndTime: 500} {
				now, stated := told[0].Value(id)
				if old, _ := told[0].Old(id); !stated || now != nil || old != was {
					t.Errorf("0x%04X from %v to %v (stated %v), want from %d to null", id, old, now, stated, was)
				}
			}
		})
	}
}
