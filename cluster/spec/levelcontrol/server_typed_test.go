// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
	"thingfabric.dev/go-fabric/tlv"
)

func ptr[T any](v T) *T { return &v }

// typedServer is a LevelControl server with MinLevel 10 and MaxLevel 200,
// MoveToLevel left to the typed handler.
func typedServer(t *testing.T) *levelcontroldef.Server {
	t.Helper()
	srv, err := specserver.New(levelcontroldef.Definition(versiontest.Profile()), specserver.Selection{
		Features:   uint32(levelcontroldef.FeatureOnOff),
		Attributes: []datatype.AttributeID{levelcontroldef.AttrMinLevel, levelcontroldef.AttrMaxLevel},
	}, specserver.Config{
		Initial:       map[datatype.AttributeID]any{levelcontroldef.AttrMinLevel: uint8(10), levelcontroldef.AttrMaxLevel: uint8(200)},
		Unimplemented: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return wrapseam.Wrap[levelcontroldef.Server](srv)
}

func TestTypedSetGetOnChanged(t *testing.T) {
	t.Parallel()
	s := typedServer(t)
	var changes [][]datatype.AttributeID
	var states []levelcontroldef.State
	unsubscribe := s.OnChanged(func(_ context.Context, st levelcontroldef.State, change contract.Change) {
		changed := change.Attributes
		states = append(states, st)
		changes = append(changes, changed)
	})
	defer unsubscribe()

	if err := s.Set(context.Background(), levelcontroldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(128))), OnLevel: ptr(spec.ValueOf(uint8(100)))}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if st.CurrentLevel == nil || *st.CurrentLevel != 128 || st.OnLevel == nil || *st.OnLevel != 100 || st.MinLevel != 10 || st.MaxLevel != 200 {
		t.Errorf("state %+v", st)
	}
	if len(changes) != 1 || !slices.Equal(changes[0], []datatype.AttributeID{levelcontroldef.AttrCurrentLevel, levelcontroldef.AttrOnLevel}) {
		t.Fatalf("changes %v", changes)
	}
	if !reflect.DeepEqual(states[0], st) {
		t.Errorf("reported %+v, Get %+v", states[0], st)
	}

	// OnLevel outside "minLevel to maxLevel": neither value is stored.
	if err := s.Set(context.Background(), levelcontroldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(50))), OnLevel: ptr(spec.ValueOf(uint8(250)))}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a patch outside the constraint: %v", err)
	}
	if got := s.Get(context.Background()); *got.CurrentLevel != 128 || *got.OnLevel != 100 || len(changes) != 1 {
		t.Errorf("a refused patch stored %+v (%d changes)", got, len(changes))
	}

	if err := s.Set(context.Background(), levelcontroldef.Patch{OnLevel: new(spec.NullOf[uint8]())}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()); got.OnLevel != nil {
		t.Errorf("OnLevel after the null patch: %d", *got.OnLevel)
	}
}

func TestTypedHandleMoveToLevel(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedServer(t)
	if s.Underlying().(*specserver.Server).Accepts(levelcontroldef.CmdMoveToLevel) {
		t.Fatal("MoveToLevel accepted before its handler")
	}
	refusal := spec.Errorf(contract.StatusConstraintError, "no")
	var got []levelcontroldef.MoveToLevelRequest
	if err := s.HandleMoveToLevel(func(_ context.Context, req levelcontroldef.MoveToLevelRequest) (struct{}, error) {
		got = append(got, req)
		if req.Level > 200 {
			return struct{}{}, refusal
		}
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !s.Underlying().(*specserver.Server).Accepts(levelcontroldef.CmdMoveToLevel) {
		t.Fatal("MoveToLevel not accepted with its handler")
	}

	// The request as the bridge hands it over: decoded by the definition.
	want := levelcontroldef.MoveToLevelRequest{Level: 42, TransitionTime: spec.Nullable[uint16]{Value: 10}, OptionsMask: 1, OptionsOverride: 1}
	enc := tlv.NewEncoder()
	want.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	fields, err := levelcontroldef.Definition(versiontest.Profile()).Command(levelcontroldef.CmdMoveToLevel, spec.Request).Decode(n)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := s.Underlying().MatterInvoke(ctx, levelcontroldef.CmdMoveToLevel, fields); resp != nil || err != nil {
		t.Errorf("MoveToLevel answered %#v, %v", resp, err)
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("the handler received %+v, want %+v", got, want)
	}
	if _, err := s.Underlying().MatterInvoke(ctx, levelcontroldef.CmdMoveToLevel, levelcontroldef.MoveToLevelRequest{Level: 250}); !errors.Is(err, refusal) {
		t.Errorf("the handler's refusal: %v", err)
	}

	if err := s.HandleMoveToLevel(nil); err != nil {
		t.Fatal(err)
	}
	if s.Underlying().(*specserver.Server).Accepts(levelcontroldef.CmdMoveToLevel) {
		t.Error("MoveToLevel accepted after its handler was removed")
	}
}

func TestTypedOnWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedServer(t)
	refusal := errors.New("the dimmer is locked")
	var next []levelcontroldef.State
	if err := s.OnWrite(func(_ context.Context, st levelcontroldef.State, attrID datatype.AttributeID) error {
		next = append(next, st)
		if attrID == levelcontroldef.AttrOnLevel && *st.OnLevel > 150 {
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterWrite(ctx, levelcontroldef.AttrOnLevel, uint64(160)); !errors.Is(err, refusal) {
		t.Fatalf("a vetoed write: %v", err)
	}
	// A plain veto carries no status: the dispatcher answers FAILURE.
	var sce im.StatusCodeError
	if _, err := s.Underlying().MatterWrite(ctx, levelcontroldef.AttrOnLevel, uint64(160)); errors.As(err, &sce) {
		t.Errorf("a plain veto carries status %v", sce.MatterStatusCode())
	}
	if got := s.Get(context.Background()); got.OnLevel != nil {
		t.Errorf("a vetoed write stored %d", *got.OnLevel)
	}
	if _, err := s.Underlying().MatterWrite(ctx, levelcontroldef.AttrOnLevel, uint64(120)); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()); got.OnLevel == nil || *got.OnLevel != 120 {
		t.Errorf("an accepted write: %+v", got)
	}
	if len(next) != 3 || *next[2].OnLevel != 120 {
		t.Errorf("the veto saw %d states", len(next))
	}
	if err := s.OnWrite(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterWrite(ctx, levelcontroldef.AttrOnLevel, uint64(180)); err != nil {
		t.Errorf("a removed veto: %v", err)
	}
}

// TestTypedOverTheSelfHeldServer: the typed server over a server that is
// not the generated one reads and reports through it and refuses what it
// cannot reach — here a LevelControl reduced to contract.ClusterServer.
func TestTypedOverTheSelfHeldServer(t *testing.T) {
	t.Parallel()
	inner := typedServer(t).Underlying()
	s := wrapseam.Wrap[levelcontroldef.Server](struct{ contract.ClusterServer }{inner})
	if got := s.Get(context.Background()); got.MinLevel != 10 || got.MaxLevel != 200 {
		t.Errorf("Get through MatterRead: %+v", got)
	}
	if err := s.Set(context.Background(), levelcontroldef.Patch{OnLevel: ptr(spec.ValueOf(uint8(20)))}); !errors.Is(err, specserver.ErrNotSettable) {
		t.Errorf("Set: %v", err)
	}
	if err := s.HandleMoveToLevel(nil); !errors.Is(err, specserver.ErrNoHandlers) {
		t.Errorf("HandleMoveToLevel: %v", err)
	}
	if err := s.OnWrite(nil); !errors.Is(err, specserver.ErrNoWriteVeto) {
		t.Errorf("OnWrite: %v", err)
	}
}

// TestTypedServerIsNotMountable: the typed server is no
// contract.ClusterServer, so a host cannot mount it in place of the
// server it wraps.
func TestTypedServerIsNotMountable(t *testing.T) {
	t.Parallel()
	if reflect.TypeFor[*levelcontroldef.Server]().Implements(reflect.TypeFor[contract.ClusterServer]()) {
		t.Error("*levelcontroldef.Server implements contract.ClusterServer")
	}
}
