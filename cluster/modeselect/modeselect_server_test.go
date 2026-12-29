// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package modeselect_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	"thingfabric.dev/go-fabric/cluster/spec"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// fakeSource is a [msdef.ModeSource] whose every answer is set by
// the test, so a read that does not come from the port is visible.
type fakeSource struct {
	description  string
	namespace    uint8
	hasNamespace bool
	modes        []msdef.ModeOptionStruct
	current      uint8

	changed   []uint8
	changeErr error
}

func (f *fakeSource) ModeDescription(context.Context) string { return f.description }

func (f *fakeSource) ModeNamespace(context.Context) (uint8, bool) { return f.namespace, f.hasNamespace }

func (f *fakeSource) SupportedModes(context.Context) []msdef.ModeOptionStruct { return f.modes }

func (f *fakeSource) CurrentMode(context.Context) uint8 { return f.current }

func (f *fakeSource) ChangeToMode(_ context.Context, newMode uint8) error {
	if f.changeErr != nil {
		return f.changeErr
	}
	f.changed = append(f.changed, newMode)
	f.current = newMode
	return nil
}

// coffeeSource is the mode list the read tests project. Milk / Sugar is
// the example the cluster's own spec text uses for two ModeSelect
// instances on one appliance.
func coffeeSource() *fakeSource {
	return &fakeSource{
		description:  "Milk",
		namespace:    7,
		hasNamespace: true,
		current:      2,
		modes: []msdef.ModeOptionStruct{
			{Label: "None", Mode: 0},
			{Label: "Some", Mode: 1, SemanticTags: []msdef.SemanticTagStruct{{MfgCode: 0x1234, Value: 9}}},
			{Label: "Lots", Mode: 2},
		},
	}
}

// TestMatterReadProjectsThePort pins that every mandatory attribute is
// answered from the host port rather than from state this server keeps
// of its own.
func TestMatterReadProjectsThePort(t *testing.T) {
	t.Parallel()

	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))

	tests := []struct {
		name   string
		attrID datatype.AttributeID
		want   any
	}{
		{
			name:   "Description carries the spec's max-64 bound",
			attrID: msdef.AttrDescription,
			want:   tlv.BoundedString{Value: "Milk", MaxBytes: int(msdef.Definition(versiontest.Profile()).Attribute(msdef.AttrDescription).Constraint.Max.Int)},
		},
		{
			name:   "StandardNamespace is the port's enum8",
			attrID: msdef.AttrStandardNamespace,
			want:   uint8(7),
		},
		{
			name:   "SupportedModes is the port's list",
			attrID: msdef.AttrSupportedModes,
			want:   spec.List[msdef.ModeOptionStruct](src.modes),
		},
		{
			name:   "CurrentMode is the port's mode",
			attrID: msdef.AttrCurrentMode,
			want:   uint8(2),
		},
		{
			name:   "FeatureMap advertises nothing, so OnMode stays absent",
			attrID: spec.AttrFeatureMap,
			want:   uint32(0),
		},
		{
			name:   "ClusterRevision comes from the generated snapshot",
			attrID: spec.AttrClusterRevision,
			want:   snapshotRevision(msdef.ClusterID),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID)
			if !ok {
				t.Fatalf("MatterRead(0x%04X) returned ok=false", tc.attrID)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("MatterRead(0x%04X) = %#v, want %#v", tc.attrID, got, tc.want)
			}
		})
	}
}

// TestStandardNamespaceAbsentReadsAsNull pins the "X F" quality: a host
// with no standard namespace produces TLV null, not namespace 0, which
// is a real namespace value.
func TestStandardNamespaceAbsentReadsAsNull(t *testing.T) {
	t.Parallel()

	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: &fakeSource{}}))
	got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.AttrStandardNamespace)
	if !ok {
		t.Fatal("MatterRead(StandardNamespace) returned ok=false")
	}
	if got != nil {
		t.Errorf("StandardNamespace = %#v, want nil (null) when the host has no namespace", got)
	}
}

// TestSupportedModesReadIsACopy pins that a caller cannot reach into the
// host's mode list through the value it read.
func TestSupportedModesReadIsACopy(t *testing.T) {
	t.Parallel()

	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
	got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.AttrSupportedModes)
	modes, ok := got.(spec.List[msdef.ModeOptionStruct])
	if !ok {
		t.Fatalf("SupportedModes = %T, want spec.List[ModeOptionStruct]", got)
	}
	modes[0].Label = "clobbered"
	modes[1].SemanticTags[0].Value = 0xFFFF
	if src.modes[0].Label != "None" {
		t.Errorf("host Label = %q, want %q — the read handed out the host's own slice", src.modes[0].Label, "None")
	}
	if src.modes[1].SemanticTags[0].Value != 9 {
		t.Errorf("host SemanticTag Value = %d, want 9 — the read shared the host's tag slice",
			src.modes[1].SemanticTags[0].Value)
	}
}

// TestChangeToModeReachesThePort pins the command path for the payload
// the server accepts: the generated request, by value and by pointer.
func TestChangeToModeReachesThePort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		fields any
	}{
		{name: "typed request", fields: msdef.ChangeToModeRequest{NewMode: 1}},
		{name: "pointer to typed request", fields: &msdef.ChangeToModeRequest{NewMode: 1}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := coffeeSource()
			srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
			if got := currentMode(srv); got != uint8(2) {
				t.Fatalf("CurrentMode %v before the command, want 2", got)
			}

			resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.CmdChangeToMode, tc.fields)
			if err != nil {
				t.Fatalf("MatterInvoke: %v", err)
			}
			if resp != nil {
				t.Errorf("response = %#v, want nil — ChangeToMode is status-only", resp)
			}
			if !reflect.DeepEqual(src.changed, []uint8{1}) {
				t.Errorf("port saw %v, want [1]", src.changed)
			}
			if got := currentMode(srv); got != uint8(1) {
				t.Errorf("CurrentMode %v after a successful ChangeToMode to 1", got)
			}
		})
	}
}

// TestChangeToModeUnsupportedModeIsInvalidCommand pins the status the
// spec names for a mode outside SupportedModes: INVALID_COMMAND (0x85),
// not ConstraintError. matter.js raises it from #assertModeValue,
// ModeSelectServer.ts:108-115.
func TestChangeToModeUnsupportedModeIsInvalidCommand(t *testing.T) {
	t.Parallel()

	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))

	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.CmdChangeToMode,
		msdef.ChangeToModeRequest{NewMode: 42})
	if err == nil {
		t.Fatal("MatterInvoke accepted mode 42, which is not in SupportedModes")
	}
	var sc im.StatusCodeError
	if !errors.As(err, &sc) {
		t.Fatalf("err %v does not carry a Matter status code", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusInvalidCommand {
		t.Errorf("MatterStatusCode() = %v, want InvalidCommand (0x85)", got)
	}
	if len(src.changed) != 0 {
		t.Errorf("port saw %v, want no call — an unsupported mode must not reach the device", src.changed)
	}
}

// TestUnknownCommandIsUnsupportedCommand pins that probing a command
// this cluster does not define reports 0x81 rather than a device fault.
func TestUnknownCommandIsUnsupportedCommand(t *testing.T) {
	t.Parallel()

	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: coffeeSource()}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x07, nil)
	if !errors.Is(err, im.ErrUnsupportedCommand) {
		t.Fatalf("err = %v, want an UnsupportedCommand-typed error", err)
	}
}

// TestMatterWriteRefusesEveryAttribute pins the access column: the four
// implemented attributes are "R V" and report UnsupportedWrite, while
// the two writable ones this server does not implement report
// UnsupportedAttribute — absent, not read-only. MatterWrite answers
// each with the same status, unchanged: the server stores no written value.
func TestMatterWriteRefusesEveryAttribute(t *testing.T) {
	t.Parallel()

	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: coffeeSource()}))

	tests := []struct {
		name   string
		attrID datatype.AttributeID
		want   contract.Status
	}{
		{name: "Description is R V", attrID: msdef.AttrDescription, want: contract.StatusUnsupportedWrite},
		{name: "StandardNamespace is R V", attrID: msdef.AttrStandardNamespace, want: contract.StatusUnsupportedWrite},
		{name: "SupportedModes is R V", attrID: msdef.AttrSupportedModes, want: contract.StatusUnsupportedWrite},
		{name: "CurrentMode is R V", attrID: msdef.AttrCurrentMode, want: contract.StatusUnsupportedWrite},
		{name: "StartUpMode is not implemented", attrID: msdef.AttrStartUpMode, want: contract.StatusUnsupportedAttribute},
		{name: "OnMode needs DEPONOFF", attrID: msdef.AttrOnMode, want: contract.StatusUnsupportedAttribute},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID, uint8(1))
			var sc im.StatusCodeError
			if !errors.As(err, &sc) {
				t.Fatalf("err %v does not carry a Matter status code", err)
			}
			if got := sc.MatterStatusCode(); got != tc.want {
				t.Errorf("MatterStatusCode() = %v, want %v", got, tc.want)
			}
			changedIDs, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID, uint8(1))
			changed := len(changedIDs) > 0
			if !errors.As(err, &sc) || sc.MatterStatusCode() != tc.want || changed {
				t.Errorf("MatterWrite = %v, %v; want unchanged and %v", changed, err, tc.want)
			}
		})
	}
}

// TestAdvertisedSurface pins the cluster identity and the lists the IM
// dispatcher synthesises the global attributes from.
func TestAdvertisedSurface(t *testing.T) {
	t.Parallel()

	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: coffeeSource()}))
	if got := srv.MatterDescribe().ID; got != 0x0050 {
		t.Errorf("description ID = %#04x, want 0x0050", got)
	}
	wantAttrs := []datatype.AttributeID{0x0000, 0x0001, 0x0002, 0x0003}
	if got := srv.MatterDescribe().Attributes; !reflect.DeepEqual(got, wantAttrs) {
		t.Errorf("description Attributes = %#v, want %#v", got, wantAttrs)
	}
	if got := srv.MatterDescribe().AcceptedCommands; !reflect.DeepEqual(got, []datatype.CommandID{0x00}) {
		t.Errorf("description AcceptedCommands = %#v, want [0x00]", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; got != nil {
		t.Errorf("description GeneratedCommands = %#v, want nil — ChangeToMode responds with a status", got)
	}
	// Only CurrentMode carries quality N; the other three are quality F
	// and never report.
	if got := srv.MatterDescribe().Reportable; !reflect.DeepEqual(got, []datatype.AttributeID{msdef.AttrCurrentMode}) {
		t.Errorf("description Reportable = %#v, want [CurrentMode]", got)
	}
}

// notifyingSource is a [msdef.ModeSource] that also implements
// [contract.ChangeNotifier], the way a host whose device pushes mode
// changes does.
type notifyingSource struct {
	*fakeSource
	cb    func(context.Context)
	unsub int
}

func (n *notifyingSource) OnMatterValueChanged(cb func(context.Context)) func() {
	n.cb = cb
	return func() { n.unsub++ }
}

// TestChangeToModeOfTheCurrentModeChangesNothing: a ChangeToMode to the
// mode the device is in leaves CurrentMode; one to another mode serves the
// new mode. The bridge's before/after comparison of the command then
// advances the endpoint's DataVersion only for the second. Mirrors
// matter.js packages/node/src/behaviors/mode-select/ModeSelectServer.ts:73-77
// at 2fc8945be (changeToMode writes state.currentMode) under
// packages/node/src/behavior/state/managed/Datasource.ts:1692-1696
// (#noteIfChanged returns for an equal value).
func TestChangeToModeOfTheCurrentModeChangesNothing(t *testing.T) {
	t.Parallel()
	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
	before := currentMode(srv)
	if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: src.current}); err != nil {
		t.Fatal(err)
	}
	if got := currentMode(srv); got != before {
		t.Errorf("ChangeToMode to the current mode moved CurrentMode %v -> %v", before, got)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); err != nil {
		t.Fatal(err)
	}
	if got := currentMode(srv); got != uint8(1) {
		t.Errorf("ChangeToMode to another mode moved CurrentMode %v -> %v, want 1", before, got)
	}
}

// notifyingInCommand reports, inside ChangeToMode, the change it just
// applied, as a host whose port notifies for every change it makes.
type notifyingInCommand struct{ *notifyingSource }

func (n notifyingInCommand) ChangeToMode(ctx context.Context, mode uint8) error {
	if err := n.fakeSource.ChangeToMode(ctx, mode); err != nil {
		return err
	}
	if n.cb != nil {
		n.cb(context.Background())
	}
	return nil
}

// TestChangeToModeServesTheNewModeWithTheHostsNotification: a ChangeToMode
// serves the new mode, and the server forwards the host's notification
// exactly as often as the host fires it — once when it reports the change
// while the command runs, not at all when it stays silent; the server adds
// no report of its own. Mirrors matter.js
// packages/node/src/behaviors/mode-select/ModeSelectServer.ts:73-77 at
// 2fc8945be (changeToMode assigns state.currentMode once).
func TestChangeToModeServesTheNewModeWithTheHostsNotification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		src       msdef.ModeSource
		wantFired int
	}{
		{"the notifier fires inside the command", notifyingInCommand{&notifyingSource{fakeSource: coffeeSource()}}, 1},
		{"the notifier stays silent", &notifyingSource{fakeSource: coffeeSource()}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: tc.src}))
			fired := 0
			defer srv.OnMatterValueChanged(func(context.Context) { fired++ })()
			if got := currentMode(srv); got != uint8(2) {
				t.Fatalf("CurrentMode %v before the command, want 2", got)
			}
			if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); err != nil {
				t.Fatal(err)
			}
			if got := currentMode(srv); got != uint8(1) {
				t.Errorf("ChangeToMode to another mode serves CurrentMode %v, want 1", got)
			}
			if fired != tc.wantFired {
				t.Errorf("the subscriber fired %d times, want %d", fired, tc.wantFired)
			}
		})
	}
}

// earlyNotifying reports, inside ChangeToMode, a change of something else
// of the same source before the mode moves, and moves it silently.
type earlyNotifying struct{ *notifyingSource }

func (n earlyNotifying) ChangeToMode(ctx context.Context, mode uint8) error {
	if n.cb != nil {
		n.cb(context.Background())
	}
	return n.fakeSource.ChangeToMode(ctx, mode)
}

// TestChangeToModeServesEveryModeOnItsOwn: every mode the device takes on
// while a ChangeToMode runs is reported through the host's notifier or
// read on its own, whenever the notifier fires — after the change, or
// before it for a change of something else — so the bridge, which
// advances the endpoint's DataVersion for each report and for the
// command, never serves two modes under one DataVersion.
func TestChangeToModeServesEveryModeOnItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		src      func(*notifyingSource) msdef.ModeSource
		reported []any // CurrentMode as served at each notification
	}{
		{"the notifier reports the change", func(n *notifyingSource) msdef.ModeSource { return notifyingInCommand{n} }, []any{uint8(1)}},
		{"the notifier fires before the change", func(n *notifyingSource) msdef.ModeSource { return earlyNotifying{n} }, []any{uint8(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: tc.src(&notifyingSource{fakeSource: coffeeSource()})}))
			if got := currentMode(srv); got != uint8(2) {
				t.Fatalf("CurrentMode %v before the command, want 2", got)
			}
			var reported []any
			defer srv.OnMatterValueChanged(func(context.Context) { reported = append(reported, currentMode(srv)) })()
			if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); err != nil {
				t.Fatal(err)
			}
			if got := currentMode(srv); got != uint8(1) {
				t.Fatalf("CurrentMode is %v, want 1", got)
			}
			if !reflect.DeepEqual(reported, tc.reported) {
				t.Errorf("the notifications served CurrentMode %v, want %v", reported, tc.reported)
			}
		})
	}
}

// currentMode is CurrentMode as srv serves it.
func currentMode(srv *modeselect.Server) any {
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.AttrCurrentMode)
	return v
}

// TestDeviceSideChangeReachesSubscribers pins the change hop: a mode the
// device changed on its own reaches a subscriber. CurrentMode is
// quality N and is listed as reportable, so without a push path from
// the port the report would never fire and the DataVersion would never
// move outside a command.
func TestDeviceSideChangeReachesSubscribers(t *testing.T) {
	t.Parallel()

	src := &notifyingSource{fakeSource: coffeeSource()}
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
	if got := currentMode(srv); got != uint8(2) {
		t.Fatalf("CurrentMode %v before the change, want 2", got)
	}

	fired := 0
	unsub := srv.OnMatterValueChanged(func(context.Context) { fired++ })
	if src.cb == nil {
		t.Fatal("the server did not subscribe to the port's notifier")
	}

	src.current = 1
	src.cb(context.Background())
	if fired != 1 {
		t.Errorf("subscriber fired %d times, want 1", fired)
	}
	if got := currentMode(srv); got != uint8(1) {
		t.Errorf("CurrentMode %v after a device-side change to 1", got)
	}
	unsub()
	if src.unsub != 1 {
		t.Errorf("port saw %d unsubscribes, want 1", src.unsub)
	}
}

// TestChangeNotifierIsANoOpWithoutAPortThatPushes pins that a port
// which cannot notify yields a usable no-op rather than a nil closure
// the bridge would call.
func TestChangeNotifierIsANoOpWithoutAPortThatPushes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		src  msdef.ModeSource
	}{
		{name: "port without a notifier", src: coffeeSource()},
		{name: "no port at all", src: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: tc.src}))
			unsub := srv.OnMatterValueChanged(func(context.Context) { t.Error("callback fired without a notifying port") })
			if unsub == nil {
				t.Fatal("OnMatterValueChanged returned a nil unsubscribe")
			}
			unsub()
		})
	}
}

// TestNilSourceReadsNullAndRefusesCommands pins the missing-port
// behaviour: every projected attribute reads as TLV null and
// ChangeToMode fails, rather than the server dereferencing a nil port
// or answering with a mode nothing reported.
func TestNilSourceReadsNullAndRefusesCommands(t *testing.T) {
	t.Parallel()

	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile()}))
	for _, attrID := range srv.MatterDescribe().Attributes {
		got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
		if !ok {
			t.Errorf("MatterRead(0x%04X) returned ok=false, want a null value", attrID)
		}
		if got != nil {
			t.Errorf("MatterRead(0x%04X) = %#v, want nil (TLV null) without a port", attrID, got)
		}
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), msdef.CmdChangeToMode,
		msdef.ChangeToModeRequest{NewMode: 1}); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("ChangeToMode without a host port: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
}

// TestRevisionComesFromTheGeneratedSnapshot pins that the revision is
// read from the generated matter.js schema rather than restated, so a
// regeneration that moves it carries this server along.
func TestRevisionComesFromTheGeneratedSnapshot(t *testing.T) {
	t.Parallel()

	want, ok := schema.ClusterRevision(msdef.ClusterID)
	if !ok {
		t.Fatalf("cluster %#04x missing from the generated schema", msdef.ClusterID)
	}
	if got := msdef.Definition(versiontest.Profile()).Revision; got != want {
		t.Errorf("Revision() = %d, want %d from the snapshot", got, want)
	}
}

// snapshotRevision is the cluster's revision in the generated schema
// snapshot, 0 for a cluster it does not hold.
func snapshotRevision(id datatype.ClusterID) uint16 {
	rev, _ := schema.ClusterRevision(id)
	return rev
}
