// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// insideSink runs a function from inside SetOnOff, once.
type insideSink struct {
	run func(ctx context.Context) error
	got error
}

func (s *insideSink) SetOnOff(ctx context.Context, _ bool) error {
	if run := s.run; run != nil {
		s.run = nil
		s.got = run(ctx)
	}
	return nil
}

// TestInsideTheSink: what waits for the running command — a command, a write,
// a switch, a scene's values — is refused from inside its Sink, under the
// call's context; a Set is not. The command itself goes on.
func TestInsideTheSink(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run  func(ctx context.Context, s *onoff.Server) error
		want error
	}{
		"a command": {func(ctx context.Context, s *onoff.Server) error {
			_, err := s.MatterInvoke(ctx, onoffdef.CmdOff, nil)
			return err
		}, onoff.ErrInCommand},
		"a recall": {func(ctx context.Context, s *onoff.Server) error {
			_, err := s.MatterInvoke(ctx, onoffdef.CmdOnWithRecallGlobalScene, nil)
			return err
		}, onoff.ErrInCommand},
		"a write": {func(ctx context.Context, s *onoff.Server) error {
			_, err := s.MatterWrite(ctx, onoffdef.AttrOnTime, uint16(5))
			return err
		}, onoff.ErrInCommand},
		"Switch": {func(ctx context.Context, s *onoff.Server) error { return s.Switch(ctx, false) }, onoff.ErrInCommand},
		"a scene": {func(ctx context.Context, s *onoff.Server) error {
			return s.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: 0}, 0)
		}, onoff.ErrInCommand},
		"Set": {func(ctx context.Context, s *onoff.Server) error { s.Set(ctx, true); return nil }, nil},
	} {
		sink := &insideSink{}
		s, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink})
		if err != nil {
			t.Fatal(err)
		}
		sink.run = func(ctx context.Context) error { return tc.run(ctx, s) }
		if _, err := s.MatterInvoke(t.Context(), onoffdef.CmdOn, nil); err != nil {
			t.Fatalf("%s: On: %v", name, err)
		}
		if !errors.Is(sink.got, tc.want) {
			t.Errorf("%s from inside the Sink: %v, want %v", name, sink.got, tc.want)
		}
		if !s.OnOff() {
			t.Errorf("%s: the command that ran did not switch on", name)
		}
	}
}
