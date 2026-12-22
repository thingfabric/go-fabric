// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/servicearea"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetest"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// TestServiceAreaRepeatTellsNothing: a selection or a host's report that
// finds the areas as it leaves them reports no attribute.
func TestServiceAreaRepeatTellsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	areas := []sa.AreaStruct{area(7, ptr[uint32](0), "Kitchen"), area(8, ptr[uint32](0), "Hall")}
	progress := []sa.ProgressStruct{{AreaId: 7, Status: sa.OperationalStatusPending}}
	for name, op := range map[string]func(s *servicearea.Server) error{
		"SelectAreas": func(s *servicearea.Server) error {
			_, err := s.MatterInvoke(contract.WithSubject(ctx, contract.InternalSubject()), sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{7}})
			return err
		},
		"SupportedAreas": func(s *servicearea.Server) error { return s.SetSupportedAreas(ctx, areas) },
		"SupportedMaps": func(s *servicearea.Server) error {
			return s.SetSupportedMaps(ctx, []sa.MapStruct{{MapId: 0, Name: "Floor"}})
		},
		"SelectedAreas":    func(s *servicearea.Server) error { return s.SetSelectedAreas(ctx, []uint32{7}) },
		"no SelectedAreas": func(s *servicearea.Server) error { return s.SetSelectedAreas(ctx, []uint32{}) },
		"CurrentArea":      func(s *servicearea.Server) error { return s.SetCurrentArea(ctx, ptr[uint32](7)) },
		"no CurrentArea":   func(s *servicearea.Server) error { return s.SetCurrentArea(ctx, nil) },
		"Progress":         func(s *servicearea.Server) error { return s.SetProgress(ctx, progress) },
		"RemoveArea":       func(s *servicearea.Server) error { s.RemoveSupportedAreasEntry(ctx, 9); return nil },
		"RemoveMap":        func(s *servicearea.Server) error { s.RemoveSupportedMapsEntry(ctx, 0); return nil },
		"a set of several": func(s *servicearea.Server) error {
			return s.SetAttributes(ctx, specbase.Values{sa.AttrSupportedAreas: areas, sa.AttrProgress: progress})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, vacuum(&device{}))
			changetest.Repeat(t, s, func() {
				if err := op(s); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
