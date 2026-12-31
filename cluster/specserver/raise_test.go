// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// tellings is what a server told, in order.
type tellings []string

func (l *tellings) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	ev, _ := data.(bsdef.StateChangeEvent)
	*l = append(*l, fmt.Sprint("event ", ev.StateValue))
}

func (l *tellings) take() []string {
	defer func() { *l = nil }()
	return *l
}

// raisingServer is a BooleanState with its event, whose tellings l records.
func raisingServer(t *testing.T, cfg specserver.Config, features bsdef.Feature) (*specserver.Server, *tellings) {
	t.Helper()
	srv, err := specserver.New(bsdef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(features)}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	l := &tellings{}
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		*l = append(*l, fmt.Sprint("change ", c.Values[0].New))
	})
	srv.SetMatterEventEmitter(l)
	srv.SetEndpoint(1)
	return srv, l
}

// TestATxEmitsBehindItsChanges: an event of a host set is told once the set
// commits, behind what was stored before it; one raised after the commit is told
// at once, and one the server does not emit is refused.
func TestATxEmitsBehindItsChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, l := raisingServer(t, specserver.Config{}, bsdef.FeatureChangeEvent)
	version := srv.MatterDataVersion()
	tx := srv.Begin(ctx)
	if err := tx.SetAttributes(contract.OriginHostSet, bsdef.Patch{StateValue: new(true)}); err != nil {
		t.Fatal(err)
	}
	if err := tx.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.EmitEvent(0x7F, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event the cluster lacks: %v, want ErrNotEmitted", err)
	}
	if got := l.take(); len(got) != 0 {
		t.Errorf("told %v before the commit", got)
	}
	tx.Commit()
	if got, want := l.take(), []string{"change true", "event true"}; !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	if err := tx.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil {
		t.Fatal(err)
	}
	if got, want := l.take(), []string{"event false"}; !slices.Equal(got, want) {
		t.Errorf("told %v after the commit, want %v", got, want)
	}
	if got := srv.MatterDataVersion() - version; got != 1 {
		t.Errorf("the DataVersion advanced %d times, want 1: an event advances nothing", got)
	}
}

// TestAReactionEmitsBehindTheChange: an event the keep step of an AroundStore
// queues is told behind the change of the store, for a Tx once it commits; it is
// refused outside the step and for an event the selection does not emit.
func TestAReactionEmitsBehindTheChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var kept error
	config := specserver.Config{AroundStore: func(_ context.Context, call specserver.StoreCall, store func(func(specserver.Siblings)) error) error {
		if err := call.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{}); !errors.Is(err, specserver.ErrNotStoring) {
			t.Errorf("before the store: %v, want ErrNotStoring", err)
		}
		err := store(func(stored specserver.Siblings) {
			v, _ := stored(bsdef.AttrStateValue)
			on, _ := v.(bool)
			kept = call.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: on})
		})
		if err := call.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{}); !errors.Is(err, specserver.ErrNotStoring) {
			t.Errorf("after the store: %v, want ErrNotStoring", err)
		}
		return err
	}}
	srv, l := raisingServer(t, config, bsdef.FeatureChangeEvent)
	if err := srv.Set(ctx, bsdef.AttrStateValue, true); err != nil || kept != nil {
		t.Fatal(err, kept)
	}
	if got, want := l.take(), []string{"change true", "event true"}; !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	tx := srv.Begin(ctx)
	if err := tx.SetAttributes(contract.OriginHostSet, bsdef.Patch{StateValue: new(false)}); err != nil {
		t.Fatal(err)
	}
	if got := l.take(); len(got) != 0 {
		t.Errorf("told %v before the commit", got)
	}
	tx.Commit()
	if got, want := l.take(), []string{"change false", "event false"}; !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}

	without, l := raisingServer(t, config, 0)
	if err := without.Set(ctx, bsdef.AttrStateValue, true); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(kept, specserver.ErrNotEmitted) {
		t.Errorf("without the feature: %v, want ErrNotEmitted", kept)
	}
	if got, want := l.take(), []string{"change true"}; !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	if err := (specserver.StoreCall{}).EmitEvent(bsdef.EventStateChange, nil); !errors.Is(err, specserver.ErrNotStoring) {
		t.Errorf("a StoreCall of no store: %v, want ErrNotStoring", err)
	}
}
