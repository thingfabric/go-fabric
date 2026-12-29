// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	lcfg "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration"
	tfl "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// countingSink counts the writes that reach it.
type countingSink struct{ writes int }

func (s *countingSink) MatterWriteAttribute(context.Context, datatype.AttributeID, any) error {
	s.writes++
	return nil
}

// TestConstraintInParityMatterJS: a controller write of an attribute whose
// constraint is "in <peer>" is refused with CONSTRAINT_ERROR unless the
// value is an entry of the peer attribute's current list — before the sink
// sees it — and an unresolved peer admits nothing. Mirrors matter.js
// packages/node/src/behavior/state/validation/constraint.ts:157-168 and
// packages/model/src/aspects/Constraint.ts:164-170 at 2fc8945be. The attributes
// are found from the definitions of LocalizationConfiguration and
// TimeFormatLocalization, not listed; UnitLocalization's TemperatureUnit,
// "in supportedTemperatureUnits", has no case here.
func TestConstraintInParityMatterJS(t *testing.T) {
	t.Parallel()
	type fixture struct {
		opts     specserver.Selection
		set      any // the peer list
		member   any // a written value the peer holds
		outsider any // a written value it does not
	}
	fixtures := map[*spec.Cluster]fixture{
		lcfg.Definition(versiontest.Profile()): {
			set:    []string{"en-US", "de-DE"},
			member: "de-DE", outsider: "fr-FR",
		},
		tfl.Definition(versiontest.Profile()): {
			opts:   specserver.Selection{Features: uint32(tfl.FeatureCalendarFormat)},
			set:    []tfl.CalendarTypeEnum{tfl.CalendarTypeGregorian, tfl.CalendarTypeBuddhist},
			member: uint64(tfl.CalendarTypeBuddhist), outsider: uint64(tfl.CalendarTypeChinese),
		},
	}
	found := 0
	for def, fx := range fixtures {
		for _, a := range def.Attributes {
			if a.Constraint.In == "" {
				continue
			}
			found++
			peer := def.AttributeByName(a.Constraint.In)
			if peer == nil {
				t.Fatalf("%s.%s: \"in\" names %q, which the definition lacks", def.Name, a.Name, a.Constraint.In)
			}
			t.Run(def.Name+"."+a.Name, func(t *testing.T) {
				t.Parallel()
				sink := &countingSink{}
				srv, err := specserver.New(def, fx.opts, specserver.Config{
					Sink:    sink,
					Initial: map[datatype.AttributeID]any{peer.ID: fx.set},
				})
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), a.ID, fx.member); err != nil {
					t.Fatalf("write of a member %v: %v", fx.member, err)
				}
				_, err = srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), a.ID, fx.outsider)
				var se *spec.StatusError
				if !errors.As(err, &se) || se.Status != contract.StatusConstraintError {
					t.Fatalf("write of %v outside %s: %v, want CONSTRAINT_ERROR", fx.outsider, a.Constraint.In, err)
				}
				if sink.writes != 1 {
					t.Errorf("sink saw %d writes, want 1 (the refused value must not reach it)", sink.writes)
				}
				// An unresolved peer is an empty set (Constraint.ts:166-168).
				inst, err := specserver.NewElements(def, fx.opts)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				if _, err := inst.ValidateWrite(a.ID, fx.member, nil); !errors.As(err, &se) || se.Status != contract.StatusConstraintError {
					t.Errorf("write with no peers: %v, want CONSTRAINT_ERROR", err)
				}
			})
		}
	}
	if found != len(fixtures) {
		t.Errorf("found %d \"in\" constraints over %d definitions, want one each", found, len(fixtures))
	}
}

// TestConstraintInStartUpAndSetParityMatterJS: an "in" constraint holds
// the initial state — judged after every initial value is applied, so the
// id order of the two attributes does not matter — and a host Set, judged
// against the state with the change applied. Mirrors matter.js, which
// validates the whole state after the initializer (finalizeState,
// ServerBehaviorBacking.ts:50-68 at 2fc8945be) and an assigned property
// against its siblings (acceptInvalid, StructManager.ts:278-298).
func TestConstraintInStartUpAndSetParityMatterJS(t *testing.T) {
	t.Parallel()
	type startUp struct {
		def          *spec.Cluster
		opts         specserver.Selection
		active, list datatype.AttributeID
		set          any
		member       any
		outsider     any
	}
	cases := map[string]startUp{
		"LocalizationConfiguration": {
			def: lcfg.Definition(versiontest.Profile()), active: lcfg.AttrActiveLocale, list: lcfg.AttrSupportedLocales,
			set: []string{"en-US", "de-DE"}, member: "de-DE", outsider: "fr-FR",
		},
		"TimeFormatLocalization": {
			def: tfl.Definition(versiontest.Profile()), opts: specserver.Selection{Features: uint32(tfl.FeatureCalendarFormat)},
			active: tfl.AttrActiveCalendarType, list: tfl.AttrSupportedCalendarTypes,
			set:    []tfl.CalendarTypeEnum{tfl.CalendarTypeGregorian, tfl.CalendarTypeBuddhist},
			member: tfl.CalendarTypeBuddhist, outsider: tfl.CalendarTypeChinese,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.active >= c.list {
				t.Fatalf("fixture: the active attribute 0x%X must precede its list 0x%X to test the order", c.active, c.list)
			}
			srv, err := specserver.New(c.def, c.opts, specserver.Config{
				Initial: map[datatype.AttributeID]any{c.active: c.member, c.list: c.set},
			})
			if err != nil {
				t.Fatalf("NewServer with a member: %v", err)
			}
			_, err = specserver.New(c.def, c.opts, specserver.Config{
				Initial: map[datatype.AttributeID]any{c.active: c.outsider, c.list: c.set},
			})
			var se *spec.StatusError
			if !errors.Is(err, specserver.ErrInvalidValue) || !errors.As(err, &se) || se.Status != contract.StatusConstraintError {
				t.Fatalf("NewServer with an outsider: %v, want ErrInvalidValue / CONSTRAINT_ERROR", err)
			}
			if err := srv.Set(context.Background(), c.active, c.outsider); !errors.Is(err, specserver.ErrInvalidValue) {
				t.Errorf("Set of an outsider: %v, want ErrInvalidValue", err)
			}
			if v, _ := srv.Value(c.active); v == nil {
				t.Errorf("refused Set cleared the value")
			}
			if err := srv.SetAttributes(context.Background(), specbase.Values{c.active: c.outsider, c.list: []any{c.outsider}}); err != nil {
				t.Errorf("SetAttributes of an outsider with a list holding it: %v", err)
			}
		})
	}
}
