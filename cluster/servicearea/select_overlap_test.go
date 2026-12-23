// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"

	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
)

// removingSelector stands for a device whose map changes while it takes a
// selection: SelectAreas removes area 9 through the host's setter.
type removingSelector struct{ srv *servicearea.Server }

func (r *removingSelector) SelectAreas(context.Context, []uint32) (status sa.SelectAreasStatus, text string, err error) {
	if err := r.srv.SetSupportedAreas(context.Background(), []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen")}); err != nil {
		return 0, "", err
	}
	return sa.SelectAreasStatusSuccess, "", nil
}

// TestSelectAreasDoesNotStoreAnAreaRemovedMeanwhile (R2-P6-conc-1510): a
// selection naming an area the host removed while the device took it is
// answered UnsupportedArea and not stored.
func TestSelectAreasDoesNotStoreAnAreaRemovedMeanwhile(t *testing.T) {
	t.Parallel()
	sel := &removingSelector{}
	cfg := vacuum(&device{})
	cfg.Selector = sel
	srv := newServer(t, cfg)
	sel.srv = srv
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7, 9}})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := resp.(sa.SelectAreasResponse); r.Status != sa.SelectAreasStatusUnsupportedArea {
		t.Errorf("response %+v, want UnsupportedArea", resp)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrSelectedAreas); len(v.([]uint32)) != 0 {
		t.Errorf("SelectedAreas %v names an area that is no longer supported", v)
	}
}

// TestProgressIsCopiedDeep (decision 142): a Progress list handed in or
// read out shares no field with the one the server holds — through every
// host path that takes one: SetProgress and SetAttributes (R2-C2-api-1552).
func TestProgressIsCopiedDeep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*servicearea.Server, []sa.ProgressStruct) error
	}{
		{"SetProgress", func(srv *servicearea.Server, p []sa.ProgressStruct) error {
			return srv.SetProgress(context.Background(), p)
		}},
		{"SetAttributes", func(srv *servicearea.Server, p []sa.ProgressStruct) error {
			return srv.SetAttributes(context.Background(), specbase.Values{sa.AttrProgress: p})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newServer(t, vacuum(&device{}))
			in := []sa.ProgressStruct{{
				AreaId: 7, Status: sa.OperationalStatusPending,
				TotalOperationalTime: &spec.Nullable[uint32]{Value: 10},
				EstimatedTime:        &spec.Nullable[uint32]{Value: 10},
			}}
			if err := tc.set(srv, in); err != nil {
				t.Fatal(err)
			}
			in[0].TotalOperationalTime.Value = 99
			in[0].EstimatedTime.Value = 99
			read := func() (uint32, uint32) {
				v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrProgress)
				p := v.(spec.List[sa.ProgressStruct])[0]
				return p.TotalOperationalTime.Value, p.EstimatedTime.Value
			}
			if total, est := read(); total != 10 || est != 10 {
				t.Errorf("Progress follows the caller's list after %s: %d, %d", tc.name, total, est)
			}
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrProgress)
			v.(spec.List[sa.ProgressStruct])[0].TotalOperationalTime.Value = 77
			if total, _ := read(); total != 10 {
				t.Errorf("Progress follows a list a read returned: %d", total)
			}
		})
	}
}
