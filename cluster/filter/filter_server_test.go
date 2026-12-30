// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package filter_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	carbon "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

type host struct {
	resets   int
	resetErr error
	written  []*uint32
	writeErr error
}

func (h *host) ResetCondition(context.Context) error {
	h.resets++
	return h.resetErr
}

func (h *host) WriteLastChangedTime(_ context.Context, t *uint32) error {
	h.written = append(h.written, t)
	return h.writeErr
}

func statusOf(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return contract.StatusSuccess
}

func u32(v uint32) *uint32 { return &v }

var products = []hepa.ReplacementProductStruct{
	{ProductIdentifierType: hepa.ProductIdentifierTypeUpc, ProductIdentifierValue: "012345678905"},
	{ProductIdentifierType: hepa.ProductIdentifierTypeOem, ProductIdentifierValue: "HEPA-H13"},
}

func full(t *testing.T, h *host) *filter.Server {
	t.Helper()
	srv, err := filter.NewHepaFilterMonitoring(filter.Config{
		Version:               versiontest.Profile(),
		Features:              hepa.FeatureCondition | hepa.FeatureWarning | hepa.FeatureReplacementProductList,
		Attributes:            []datatype.AttributeID{hepa.AttrInPlaceIndicator, hepa.AttrLastChangedTime},
		Commands:              []datatype.CommandID{hepa.CmdResetCondition},
		DegradationDirection:  hepa.DegradationDirectionDown,
		ReplacementProducts:   products,
		Initial:               filter.State{Condition: 40, ChangeIndication: hepa.ChangeIndicationWarning, InPlaceIndicator: true},
		Resetter:              h,
		LastChangedTimeWriter: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestNewRejects(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 21)
	cases := []struct {
		name string
		cfg  filter.Config
		want error
	}{
		{"reset without resetter", filter.Config{Version: versiontest.Profile(), Commands: []datatype.CommandID{hepa.CmdResetCondition}}, filter.ErrNoResetter},
		{"unknown feature", filter.Config{Version: versiontest.Profile(), Features: 1 << 3}, spec.ErrUnknownFeature},
		{"direction", filter.Config{Version: versiontest.Profile(), DegradationDirection: 2}, filter.ErrInvalidValue},
		{"too many products", filter.Config{Version: versiontest.Profile(), ReplacementProducts: slices.Repeat(products[:1], 6)}, filter.ErrInvalidValue},
		{"identifier type", filter.Config{Version: versiontest.Profile(), ReplacementProducts: []hepa.ReplacementProductStruct{{ProductIdentifierType: 5}}}, filter.ErrInvalidValue},
		{"identifier length", filter.Config{Version: versiontest.Profile(), ReplacementProducts: []hepa.ReplacementProductStruct{{ProductIdentifierValue: long}}}, filter.ErrInvalidValue},
		{"condition", filter.Config{Version: versiontest.Profile(), Initial: filter.State{Condition: 101}}, filter.ErrInvalidValue},
		{"warning without WRN", filter.Config{Version: versiontest.Profile(), Initial: filter.State{ChangeIndication: hepa.ChangeIndicationWarning}}, filter.ErrInvalidValue},
		{"null time", filter.Config{Version: versiontest.Profile(), Initial: filter.State{LastChangedTime: u32(0xFFFFFFFF)}}, filter.ErrInvalidValue},
	}
	for _, tc := range cases {
		if _, err := filter.NewHepaFilterMonitoring(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestListsAndReads(t *testing.T) {
	t.Parallel()
	minimal, err := filter.NewActivatedCarbonFilterMonitoring(filter.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if got := minimal.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{hepa.AttrChangeIndication}) {
		t.Errorf("minimal attributes %v", got)
	}
	if minimal.MatterDescribe().ID != carbon.ClusterID || len(minimal.MatterDescribe().AcceptedCommands) != 0 {
		t.Error("minimal identity")
	}
	srv := full(t, &host{})
	if got := srv.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 3, 4, 5}) {
		t.Errorf("attributes %v", got)
	}
	if got := srv.MatterDescribe().Reportable; !slices.Equal(got, []datatype.AttributeID{0, 2, 3, 4}) {
		t.Errorf("reportable %v: DegradationDirection and the product list are fixed", got)
	}
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{hepa.CmdResetCondition}) {
		t.Errorf("accepted %v", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("ResetCondition answers with a status: %v", got)
	}
	want := map[datatype.AttributeID]any{
		spec.AttrFeatureMap: uint32(7), spec.AttrClusterRevision: hepa.Definition(versiontest.Profile()).Revision,
		hepa.AttrCondition: uint8(40), hepa.AttrDegradationDirection: uint8(1), hepa.AttrChangeIndication: uint8(1),
		hepa.AttrInPlaceIndicator: true, hepa.AttrLastChangedTime: nil,
	}
	for id, w := range want {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != w {
			t.Errorf("read 0x%04X = %v (%v), want %v", id, got, ok, w)
		}
	}
	list, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrReplacementProductList)
	if l, isList := list.(spec.List[hepa.ReplacementProductStruct]); !ok || !isList || !slices.Equal(l, products) {
		t.Errorf("ReplacementProductList %#v", list)
	}
	if _, ok := minimal.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); ok {
		t.Error("Condition served without CON")
	}
	if err := srv.SetState(context.Background(), filter.State{LastChangedTime: u32(7)}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); v != uint32(7) {
		t.Errorf("LastChangedTime %v", v)
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	h := &host{}
	srv := full(t, h)
	changes := 0
	srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	before := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(1000)); err != nil {
		t.Fatal(err)
	}
	if st := srv.State(); st.LastChangedTime == nil || *st.LastChangedTime != 1000 || srv.MatterDataVersion() == before || changes != 1 {
		t.Errorf("after write: %+v, version %d, %d changes", st, srv.MatterDataVersion(), changes)
	}
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, nil); err != nil || srv.State().LastChangedTime != nil {
		t.Errorf("null write: %v", err)
	}
	if len(h.written) != 2 {
		t.Errorf("host saw %d writes", len(h.written))
	}
	for _, c := range []struct {
		attr   datatype.AttributeID
		value  any
		status contract.Status
	}{
		{hepa.AttrLastChangedTime, uint64(0xFFFFFFFF), contract.StatusConstraintError},
		{hepa.AttrLastChangedTime, "x", contract.StatusConstraintError},
		{hepa.AttrCondition, uint8(1), contract.StatusUnsupportedWrite},
		{0x30, uint8(1), contract.StatusUnsupportedAttribute},
	} {
		if _, err := srv.MatterWrite(ctx, c.attr, c.value); statusOf(err) != c.status {
			t.Errorf("write 0x%04X = %v: %v", c.attr, c.value, err)
		}
	}
	h.writeErr = errors.New("flash")
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(5)); !errors.Is(err, h.writeErr) || srv.State().LastChangedTime != nil {
		t.Errorf("a refused write: %v", err)
	}
}

// TestWriteVerdict: MatterWrite answers a new LastChangedTime
// changed — the host's writer hears it, a read returns it, the version
// advances — the same time again unchanged without the writer or a
// version, and a refused write with MatterWrite's status, unchanged.
func TestWriteVerdict(t *testing.T) {
	t.Parallel()
	h := &host{}
	srv := full(t, h)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	before := srv.MatterDataVersion()
	changedIDs, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(1000))
	changed := len(changedIDs) > 0
	if !changed || err != nil || len(h.written) != 1 || srv.MatterDataVersion() == before {
		t.Fatalf("write 1000: changed %v, %v, writer heard %d, version moved %v; want changed, heard once, moved",
			changed, err, len(h.written), srv.MatterDataVersion() != before)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); v != uint32(1000) {
		t.Errorf("LastChangedTime %v after the write, want 1000", v)
	}
	before = srv.MatterDataVersion()
	changedIDs, err = srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(1000))
	changed = len(changedIDs) > 0
	if changed || err != nil || len(h.written) != 1 || srv.MatterDataVersion() != before {
		t.Errorf("write 1000 again: changed %v, %v, writer heard %d, version moved %v; want unchanged, unheard",
			changed, err, len(h.written), srv.MatterDataVersion() != before)
	}
	for _, c := range []struct {
		attr   datatype.AttributeID
		value  any
		status contract.Status
	}{
		{hepa.AttrLastChangedTime, uint64(0xFFFFFFFF), contract.StatusConstraintError},
		{hepa.AttrCondition, uint8(1), contract.StatusUnsupportedWrite},
		{0x30, uint8(1), contract.StatusUnsupportedAttribute},
	} {
		changedIDs, err := srv.MatterWrite(ctx, c.attr, c.value)
		changed := len(changedIDs) > 0
		if changed || statusOf(err) != c.status || statusOf(func() error { _, err := srv.MatterWrite(ctx, c.attr, c.value); return err }()) != c.status {
			t.Errorf("write 0x%04X = %v: changed %v, %v; want unchanged and %v as MatterWrite", c.attr, c.value, changed, err, c.status)
		}
	}
	h.writeErr = errors.New("flash")
	changedIDs, err = srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(5))
	changed = len(changedIDs) > 0
	if changed || !errors.Is(err, h.writeErr) {
		t.Errorf("a write the host refuses: changed %v, %v; want unchanged and its error", changed, err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); v != uint32(1000) {
		t.Errorf("LastChangedTime %v after a refused write, want 1000 kept", v)
	}
}

func TestResetCondition(t *testing.T) {
	t.Parallel()
	h := &host{}
	srv := full(t, h)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if resp, err := srv.MatterInvoke(ctx, hepa.CmdResetCondition, hepa.ResetConditionRequest{}); err != nil || resp != nil {
		t.Fatalf("ResetCondition: %v %v", resp, err)
	}
	if st := srv.State(); st.Condition != 100 || st.ChangeIndication != hepa.ChangeIndicationOk || h.resets != 1 {
		t.Errorf("after reset %+v", st)
	}
	h.resetErr = errors.New("busy")
	if _, err := srv.MatterInvoke(ctx, hepa.CmdResetCondition, nil); !errors.Is(err, h.resetErr) {
		t.Errorf("host failure: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, 1, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v", err)
	}
	up, err := filter.NewHepaFilterMonitoring(filter.Config{
		Version:  versiontest.Profile(),
		Features: hepa.FeatureCondition, Commands: []datatype.CommandID{hepa.CmdResetCondition}, Resetter: &host{},
		DegradationDirection: hepa.DegradationDirectionUp, Initial: filter.State{Condition: 80, ChangeIndication: hepa.ChangeIndicationCritical},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.MatterInvoke(ctx, hepa.CmdResetCondition, nil); err != nil || up.State().Condition != 0 {
		t.Errorf("an upward-degrading condition resets to 0: %+v %v", up.State(), err)
	}
	noCon, err := filter.NewHepaFilterMonitoring(filter.Config{Version: versiontest.Profile(), Commands: []datatype.CommandID{hepa.CmdResetCondition}, Resetter: &host{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noCon.MatterInvoke(ctx, hepa.CmdResetCondition, nil); err != nil {
		t.Errorf("reset without CON: %v", err)
	}
	if _, err := noCon.MatterInvoke(ctx, hepa.CmdResetCondition, nil); err != nil {
		t.Errorf("a reset that changes nothing: %v", err)
	}
}

func TestSetState(t *testing.T) {
	t.Parallel()
	srv := full(t, &host{})
	var seen [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids) })
	if err := srv.SetState(context.Background(), filter.State{Condition: 120}); !errors.Is(err, filter.ErrInvalidValue) {
		t.Errorf("Condition 120: %v", err)
	}
	if err := srv.SetState(context.Background(), filter.State{Condition: 10, ChangeIndication: hepa.ChangeIndicationCritical, InPlaceIndicator: true}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || !slices.Equal(seen[0], []datatype.AttributeID{hepa.AttrCondition, hepa.AttrChangeIndication}) {
		t.Errorf("changes %v", seen)
	}
}
