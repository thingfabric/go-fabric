// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package modebase_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	"thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	"thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	"thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	"thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	rtcc "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	"thingfabric.dev/go-fabric/im"
)

// changer is a host device: it records the modes asked for and answers
// with status / text.
type changer struct {
	mu     sync.Mutex
	asked  []uint8
	status modebase.Status
	text   string
	err    error
}

func (c *changer) ChangeToMode(_ context.Context, mode uint8) (modebase.Status, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, mode)
	return c.status, c.text, c.err
}

func tags(values ...uint16) []modebase.ModeTag {
	out := make([]modebase.ModeTag, 0, len(values))
	for _, v := range values {
		out = append(out, modebase.ModeTag{Value: v})
	}
	return out
}

func mfg(code datatype.VendorID, value uint16) modebase.ModeTag {
	return modebase.ModeTag{MfgCode: &code, Value: value}
}

var runModes = []modebase.ModeOption{
	{Label: "Idle", Mode: 0, Tags: tags(modebase.RvcRunTagIdle)},
	{Label: "Cleaning", Mode: 1, Tags: tags(modebase.RvcRunTagCleaning)},
	{Label: "Mapping", Mode: 2, Tags: tags(modebase.RvcRunTagMapping)},
}

var cleanModes = []modebase.ModeOption{
	{Label: "Vacuum", Mode: 1, Tags: tags(modebase.RvcCleanTagVacuum)},
	{Label: "Mop", Mode: 2, Tags: tags(modebase.RvcCleanTagMop)},
}

var laundryModes = []modebase.ModeOption{
	{Label: "Normal", Mode: 0, Tags: tags(modebase.LaundryTagNormal)},
	{Label: "Delicate", Mode: 1, Tags: tags(modebase.LaundryTagDelicate, modebase.TagLowEnergy)},
}

var dishModes = []modebase.ModeOption{
	{Label: "Normal", Mode: 0, Tags: tags(modebase.DishwasherTagNormal)},
	{Label: "Heavy", Mode: 1, Tags: tags(modebase.DishwasherTagHeavy, modebase.TagMax)},
}

func newRun(t *testing.T, c *changer) *modebase.Server {
	t.Helper()
	srv, err := modebase.NewRvcRunMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: runModes})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func change(t *testing.T, srv *modebase.Server, mode uint8) modeResponse {
	t.Helper()
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, changeRequest(srv, mode))
	if err != nil {
		t.Fatalf("ChangeToMode %d: %v", mode, err)
	}
	r, ok := responseOf(srv, resp)
	if !ok {
		t.Fatalf("ChangeToMode %d answered %T, not the cluster's own ChangeToModeResponse", mode, resp)
	}
	return r
}

// modeResponse is a ChangeToModeResponse with the derivation's types
// taken off, so one comparison serves every derivation.
type modeResponse struct {
	Status     uint8
	StatusText string
}

// responseOf reads resp as srv's own generated ChangeToModeResponse: a
// spec.ResponsePayload naming srv's cluster and ChangeToModeResponse
// (0x01), with the Status and StatusText fields every derivation
// generates.
func responseOf(srv *modebase.Server, resp any) (modeResponse, bool) {
	p, ok := resp.(spec.ResponsePayload)
	if !ok {
		return modeResponse{}, false
	}
	if clusterID, cmd := p.ResponseCommand(); clusterID != srv.MatterDescribe().ID || cmd != 0x01 {
		return modeResponse{}, false
	}
	v := reflect.ValueOf(resp)
	return modeResponse{Status: uint8(v.FieldByName("Status").Uint()), StatusText: v.FieldByName("StatusText").String()}, true
}

// supportedModes reads srv's SupportedModes, a list of the derivation's
// generated ModeOptionStruct, back as [modebase.ModeOption]s.
func supportedModes(t *testing.T, srv *modebase.Server) []modebase.ModeOption {
	t.Helper()
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrSupportedModes)
	list := reflect.ValueOf(v)
	if list.Kind() != reflect.Slice || list.Type().Elem().Name() != "ModeOptionStruct" ||
		list.Type().Elem().PkgPath() == "thingfabric.dev/go-fabric/cluster/wire" {
		t.Fatalf("SupportedModes is %T, want the derivation's generated []ModeOptionStruct", v)
	}
	out := make([]modebase.ModeOption, list.Len())
	for i := range out {
		e := list.Index(i)
		out[i] = modebase.ModeOption{Label: e.FieldByName("Label").String(), Mode: uint8(e.FieldByName("Mode").Uint())}
		tags := e.FieldByName("ModeTags")
		for j := range tags.Len() {
			tag := tags.Index(j)
			mt := modebase.ModeTag{Value: uint16(tag.FieldByName("Value").Uint())}
			if mfg := tag.FieldByName("MfgCode"); !mfg.IsNil() {
				id := datatype.VendorID(mfg.Elem().Uint())
				mt.MfgCode = &id
			}
			out[i].Tags = append(out[i].Tags, mt)
		}
	}
	return out
}

func current(srv *modebase.Server) uint8 {
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrCurrentMode)
	return v.(uint8)
}

func TestConstructionRefusesWhatMatterJSRefuses(t *testing.T) {
	t.Parallel()
	c := &changer{}
	with := func(base []modebase.ModeOption, extra ...modebase.ModeOption) []modebase.ModeOption {
		return append(slices.Clone(base), extra...)
	}
	cases := []struct {
		name  string
		build func(modebase.Config) (*modebase.Server, error)
		cfg   modebase.Config
		want  error
	}{
		{"no changer", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), SupportedModes: runModes}, modebase.ErrNoChanger},
		{"feature on LaundryWasherMode", modebase.NewLaundryWasherMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: laundryModes, Features: modebase.Feature(rvcrunmode.FeatureDirectModeChange)}, modebase.ErrUnknownFeature},
		{"one mode", modebase.NewLaundryWasherMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: laundryModes[:1]}, modebase.ErrModeCount},
		{"duplicate label", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "Idle", Mode: 9, Tags: tags(modebase.TagQuick)})}, modebase.ErrDuplicateLabel},
		{"duplicate mode", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "X", Mode: 1, Tags: tags(modebase.TagQuick)})}, modebase.ErrDuplicateMode},
		{"long label", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: strings.Repeat("x", 65), Mode: 9, Tags: tags(modebase.TagQuick)})}, modebase.ErrLabel},
		{"no tag", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "X", Mode: 9})}, modebase.ErrTagCount},
		{"nine tags", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "X", Mode: 9, Tags: tags(0, 1, 2, 3, 4, 5, 6, 7, 8)})}, modebase.ErrTagCount},
		{"tag twice", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "X", Mode: 9, Tags: tags(modebase.TagQuick, modebase.TagQuick)})}, modebase.ErrDuplicateTag},
		{"manufacturer tags only", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "X", Mode: 9, Tags: []modebase.ModeTag{mfg(0xFFF1, 0x8000)}})}, modebase.ErrNoStandardTag},
		{"same tag set", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "Again", Mode: 9, Tags: tags(modebase.RvcRunTagCleaning)})}, modebase.ErrDuplicateTagSet},
		{"no Idle", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: runModes[1:]}, modebase.ErrRequiredTag},
		{"no Cleaning", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: []modebase.ModeOption{runModes[0], runModes[2]}}, modebase.ErrRequiredTag},
		{"Idle and Cleaning together", modebase.NewRvcRunMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: with(runModes, modebase.ModeOption{Label: "Both", Mode: 9, Tags: tags(modebase.RvcRunTagIdle, modebase.RvcRunTagCleaning)})}, modebase.ErrExclusiveTags},
		{"no Vacuum or Mop", modebase.NewRvcCleanMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: []modebase.ModeOption{{Label: "A", Mode: 0, Tags: tags(modebase.RvcCleanTagDeepClean)}, {Label: "B", Mode: 1, Tags: tags(modebase.TagQuick)}}}, modebase.ErrRequiredTag},
		{"no Normal (laundry)", modebase.NewLaundryWasherMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: []modebase.ModeOption{laundryModes[1], {Label: "H", Mode: 2, Tags: tags(modebase.LaundryTagHeavy)}}}, modebase.ErrRequiredTag},
		{"no Normal (dishwasher)", modebase.NewDishwasherMode, modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: []modebase.ModeOption{dishModes[1], {Label: "L", Mode: 2, Tags: tags(modebase.DishwasherTagLight)}}}, modebase.ErrRequiredTag},
	}
	for _, tc := range cases {
		if _, err := tc.build(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	// The same tags in another order are the same set; a manufacturer tag
	// next to a standard one is fine.
	ok := with(runModes,
		modebase.ModeOption{Label: "Quiet A", Mode: 8, Tags: []modebase.ModeTag{{Value: modebase.TagQuiet}, mfg(0xFFF1, 0x8000)}},
		modebase.ModeOption{Label: "Quiet B", Mode: 9, Tags: []modebase.ModeTag{mfg(0xFFF1, 0x8000), {Value: modebase.TagQuiet}}})
	if _, err := modebase.NewRvcRunMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: ok}); !errors.Is(err, modebase.ErrDuplicateTagSet) {
		t.Errorf("reordered tag set: %v", err)
	}
	ok[len(ok)-1].Tags = []modebase.ModeTag{mfg(0xFFF2, 0x8000), {Value: modebase.TagQuiet}}
	if _, err := modebase.NewRvcRunMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: ok, Features: modebase.Feature(rvcrunmode.FeatureDirectModeChange)}); err != nil {
		t.Errorf("distinct manufacturer tags: %v", err)
	}
}

func TestReadsAndLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		build func(modebase.Config) (*modebase.Server, error)
		modes []modebase.ModeOption
		id    uint32
	}{
		{modebase.NewLaundryWasherMode, laundryModes, uint32(laundrywashermode.ClusterID)},
		{modebase.NewDishwasherMode, dishModes, uint32(dishwashermode.ClusterID)},
		{modebase.NewRvcRunMode, runModes, uint32(rvcrunmode.ClusterID)},
		{modebase.NewRvcCleanMode, cleanModes, uint32(rvccleanmode.ClusterID)},
	} {
		srv, err := tc.build(modebase.Config{Version: versiontest.Profile(), Changer: &changer{}, SupportedModes: tc.modes, CurrentMode: tc.modes[1].Mode})
		if err != nil {
			t.Fatal(err)
		}
		if srv.MatterDescribe().ID != datatype.ClusterID(tc.id) || srv.Revision() == 0 {
			t.Errorf("0x%04X: id / revision", tc.id)
		}
		if rev, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); rev != srv.Revision() {
			t.Errorf("0x%04X ClusterRevision %v", tc.id, rev)
		}
		if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(0) {
			t.Errorf("0x%04X FeatureMap %v", tc.id, fm)
		}
		if current(srv) != tc.modes[1].Mode {
			t.Errorf("0x%04X CurrentMode %d", tc.id, current(srv))
		}
		list := supportedModes(t, srv)
		if !reflect.DeepEqual(list, tc.modes) {
			t.Errorf("0x%04X SupportedModes %+v", tc.id, list)
		}
		if !slices.Equal(srv.MatterDescribe().Attributes, []datatype.AttributeID{0, 1}) || !slices.Equal(srv.MatterDescribe().Reportable, []datatype.AttributeID{1}) ||
			!slices.Equal(srv.MatterDescribe().AcceptedCommands, []datatype.CommandID{0}) || !slices.Equal(srv.MatterDescribe().GeneratedCommands, []datatype.CommandID{1}) ||
			len(srv.MatterDescribe().Events) != 0 {
			t.Errorf("0x%04X lists", tc.id)
		}
		for _, attr := range []uint32{0x0002, 0x0003} { // StartUpMode, OnMode: "X"
			if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attr)); ok {
				t.Errorf("0x%04X serves attribute 0x%04X", tc.id, attr)
			}
		}
	}
	srv, err := modebase.NewRvcCleanMode(modebase.Config{Version: versiontest.Profile(), Changer: &changer{}, SupportedModes: cleanModes, CurrentMode: 1, Features: modebase.Feature(rvcrunmode.FeatureDirectModeChange)})
	if err != nil {
		t.Fatal(err)
	}
	if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(1<<20) {
		t.Errorf("FeatureMap with DIRECTMODECH = %v", fm)
	}
}

// TestChangeToModeFollowsModeUtils walks ModeUtils.assertModeChange and
// the device's answer.
func TestChangeToModeFollowsModeUtils(t *testing.T) {
	t.Parallel()
	c := &changer{}
	srv := newRun(t, c)
	var notes [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; notes = append(notes, ids) })

	// The current mode: Success, the device is not asked.
	if r := change(t, srv, 0); r != (modeResponse{Status: 0}) || len(c.asked) != 0 {
		t.Errorf("current mode: %+v, asked %v", r, c.asked)
	}
	// An unsupported mode: UnsupportedMode with the mode in the text.
	if r := change(t, srv, 9); r != (modeResponse{Status: 1, StatusText: "Unsupported mode: 9"}) || len(c.asked) != 0 {
		t.Errorf("unsupported mode: %+v", r)
	}
	// The device accepts: CurrentMode moves, a change is reported.
	if r := change(t, srv, 1); r.Status != 0 || current(srv) != 1 {
		t.Errorf("accepted change: %+v, current %d", r, current(srv))
	}
	if len(notes) != 1 || !slices.Equal(notes[0], []datatype.AttributeID{rvcrunmode.AttrCurrentMode}) {
		t.Errorf("notifications %v", notes)
	}
	// The device refuses with a derivation status and text; nothing moves.
	// The target is Idle: a change between two non-Idle run modes is the
	// server's own refusal without DIRECTMODECH (TestRvcRunModeDirectModeChange).
	c.status, c.text = modebase.Status(rvcrunmode.ModeChangeStatusStuck), strings.Repeat("ü", 40)
	r := change(t, srv, 0)
	if r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusStuck)) || current(srv) != 1 || len(r.StatusText) > 64 || !strings.HasPrefix(r.StatusText, "ü") {
		t.Errorf("refused change: %+v, current %d", r, current(srv))
	}
	for _, st := range []modebase.Status{modebase.Status(rvcrunmode.ModeChangeStatusGenericFailure), modebase.Status(rvcrunmode.ModeChangeStatusInvalidInMode), 0x80, 0xBF} {
		c.status = st
		if r := change(t, srv, 0); r.Status != uint8(st) {
			t.Errorf("status 0x%02X answered %+v", uint8(st), r)
		}
	}
	// Reserved statuses from the device: FAILURE. 0xC0 and above lie past
	// the manufacturer range MfgCodes (128..191) the definition carries.
	var sce im.StatusCodeError
	for _, st := range []modebase.Status{modebase.Status(rvcrunmode.ModeChangeStatusUnsupportedMode), modebase.Status(rvccleanmode.ModeChangeStatusCleaningInProgress), 0x04, 0xC0, 0xFF} {
		c.status = st
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, changeRequest(srv, 0))
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure || !strings.Contains(err.Error(), modebase.ErrInvalidHostStatus.Error()) {
			t.Errorf("host status 0x%02X: %v", uint8(st), err)
		}
	}
	// A device error fails the invoke.
	c.status, c.err = modebase.Status(rvcrunmode.ModeChangeStatusSuccess), errors.New("offline")
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, changeRequest(srv, 0)); err == nil || current(srv) != 1 {
		t.Errorf("device error: %v", err)
	}
	// Malformed fields and other commands.
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, map[uint8]any{0: uint64(1)}); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("untyped fields: %v", err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToModeResponse, nil); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
		t.Errorf("ChangeToModeResponse invoked: %v", err)
	}
	// RvcCleanMode answers its own CleaningInProgress.
	cc := &changer{status: modebase.Status(rvccleanmode.ModeChangeStatusCleaningInProgress)}
	clean, err := modebase.NewRvcCleanMode(modebase.Config{Version: versiontest.Profile(), Changer: cc, SupportedModes: cleanModes, CurrentMode: 1})
	if err != nil {
		t.Fatal(err)
	}
	if r := change(t, clean, 2); r.Status != uint8(modebase.Status(rvccleanmode.ModeChangeStatusCleaningInProgress)) {
		t.Errorf("RvcCleanMode CleaningInProgress = %+v", r)
	}
}

func TestSetCurrentModeAndWrites(t *testing.T) {
	t.Parallel()
	srv := newRun(t, &changer{})
	var notes int
	srv.OnAttributeChange(func(context.Context, contract.Change) { notes++ })
	if err := srv.SetCurrentMode(context.Background(), 7); !errors.Is(err, modebase.ErrUnsupportedMode) {
		t.Errorf("unsupported mode: %v", err)
	}
	if err := srv.SetCurrentMode(context.Background(), 0); err != nil || notes != 0 {
		t.Errorf("same mode: %v, %d notes", err, notes)
	}
	if err := srv.SetCurrentMode(context.Background(), 2); err != nil || notes != 1 || current(srv) != 2 {
		t.Errorf("out-of-band change: %v, %d notes", err, notes)
	}
	var sce im.StatusCodeError
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrCurrentMode, uint64(1)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("CurrentMode write: %v", err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002, uint64(1)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedAttribute {
		t.Errorf("StartUpMode write: %v", err)
	}
	if err := srv.SetCurrentMode(context.Background(), 1); err != nil || notes != 2 {
		t.Errorf("an out-of-band change: %v, %d notes, want 2", err, notes)
	}
}

// TestRvcRunModeDirectModeChange: without DIRECTMODECH a change between two
// non-Idle run modes answers InvalidInMode before the host is asked; a
// change to or from Idle reaches the host; with DIRECTMODECH every change
// does. The rule of rvc-run-mode.resource.ts:24-28 as connectedhomeip's
// robotic vacuum applies it (SimulatedRoboticVacuumCleaner.cpp:702-707
// at 043d5633; TC_RVCRUNM_2_2 steps 6-7).
func TestRvcRunModeDirectModeChange(t *testing.T) {
	t.Parallel()
	c := &changer{}
	srv := newRun(t, c)
	if r := change(t, srv, 1); r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusSuccess)) || current(srv) != 1 {
		t.Fatalf("Idle → Cleaning: %+v, current %d", r, current(srv))
	}
	r := change(t, srv, 2)
	if r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusInvalidInMode)) || current(srv) != 1 {
		t.Errorf("Cleaning → Mapping without DIRECTMODECH: %+v, current %d, want InvalidInMode, 1", r, current(srv))
	}
	if len(c.asked) != 1 {
		t.Errorf("host asked %v, want only the first change", c.asked)
	}
	if r := change(t, srv, 0); r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusSuccess)) || current(srv) != 0 {
		t.Errorf("Cleaning → Idle: %+v, current %d", r, current(srv))
	}

	direct, err := modebase.NewRvcRunMode(modebase.Config{
		Version: versiontest.Profile(),
		Changer: c, SupportedModes: runModes, CurrentMode: 1, Features: modebase.Feature(rvcrunmode.FeatureDirectModeChange),
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := change(t, direct, 2); r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusSuccess)) || current(direct) != 2 {
		t.Errorf("Cleaning → Mapping with DIRECTMODECH: %+v, current %d", r, current(direct))
	}
}

// changeRequest is the ChangeToMode request of srv's derivation, as the
// bridge decodes it: the derivation's generated request.
func changeRequest(srv *modebase.Server, mode uint8) any {
	switch srv.MatterDescribe().ID {
	case laundrywashermode.ClusterID:
		return laundrywashermode.ChangeToModeRequest{NewMode: mode}
	case rvcrunmode.ClusterID:
		return rvcrunmode.ChangeToModeRequest{NewMode: mode}
	case rvccleanmode.ClusterID:
		return rvccleanmode.ChangeToModeRequest{NewMode: mode}
	case dishwashermode.ClusterID:
		return dishwashermode.ChangeToModeRequest{NewMode: mode}
	case ovenmode.ClusterID:
		return ovenmode.ChangeToModeRequest{NewMode: mode}
	case rtcc.ClusterID:
		return rtcc.ChangeToModeRequest{NewMode: mode}
	case microwaveovenmode.ClusterID:
		return microwaveovenmode.ChangeToModeRequest{NewMode: mode}
	case energyevsemode.ClusterID:
		return energyevsemode.ChangeToModeRequest{NewMode: mode}
	case waterheatermode.ClusterID:
		return waterheatermode.ChangeToModeRequest{NewMode: mode}
	default:
		return deviceenergymanagementmode.ChangeToModeRequest{NewMode: mode}
	}
}

// isResponse reports whether resp is srv's own ChangeToModeResponse
// carrying want.
func isResponse(srv *modebase.Server, resp any, want modeResponse) bool {
	r, ok := responseOf(srv, resp)
	return ok && r == want
}
