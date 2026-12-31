// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// fabricOne is ctx of a session of fabric 1, whose global scene is recalled.
func fabricOne(ctx context.Context) context.Context {
	return contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
}

func scene(on uint64) map[datatype.AttributeID]uint64 {
	return map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: on}
}

// TestRecallAndALaterOperation: what another operation makes of OnOff while the
// scene is recalled stands, and the rest of the recall changes nothing any more.
func TestRecallAndALaterOperation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start bool
		cmd   datatype.CommandID
		calls []string
		end   lt
	}{
		{"a later Off", true, onoffdef.CmdOff, []string{"recall:1", "invalidate", "invalidate"}, lt{}},
		{"a later On", false, onoffdef.CmdOn, []string{"recall:1", "invalidate"}, lt{OnOff: true, GSC: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OnOff: new(tc.start), GlobalSceneControl: new(false)})
			sc := &recScenes{}
			sc.recall = func(ctx context.Context) {
				f.mustInvokeCtx(fabricOne(t.Context()), tc.cmd, nil)
				if err := f.srv.MatterApplySceneValues(ctx, scene(1), 0); err != nil { // late: left out
					t.Error(err)
				}
			}
			f.srv.SetScenes(sc)
			f.mustInvokeCtx(fabricOne(t.Context()), onoffdef.CmdOnWithRecallGlobalScene, nil)
			if !slices.Equal(sc.calls, tc.calls) {
				t.Errorf("scenes calls %v, want %v", sc.calls, tc.calls)
			}
			f.want(tc.end)
		})
	}
}

// TestRecallOfAnOffScene: a scene that stores Off is applied, and the command
// turns the device on after it.
func TestRecallOfAnOffScene(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{OnOff: new(true), GlobalSceneControl: new(false)})
	sc := &recScenes{}
	sc.recall = func(ctx context.Context) {
		if err := f.srv.MatterApplySceneValues(ctx, scene(0), 0); err != nil {
			t.Error(err)
		}
	}
	f.srv.SetScenes(sc)
	f.mustInvokeCtx(fabricOne(t.Context()), onoffdef.CmdOnWithRecallGlobalScene, nil)
	f.want(lt{OnOff: true, GSC: true})
	if !slices.Equal(f.sink.calls, []bool{false, true}) {
		t.Errorf("the device was told %v, want off, then on", f.sink.calls)
	}
}

// TestRecallTheDeviceRefuses: a device that refuses fails the scene's value and
// the command, and nothing is stored.
func TestRecallTheDeviceRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onoffdef.FeatureLighting, onoffdef.Patch{GlobalSceneControl: new(false)})
	f.sink.refuse = true
	sc := &recScenes{}
	var applied error
	sc.recall = func(ctx context.Context) { applied = f.srv.MatterApplySceneValues(ctx, scene(1), 0) }
	f.srv.SetScenes(sc)
	if _, err := f.srv.MatterInvoke(fabricOne(t.Context()), onoffdef.CmdOnWithRecallGlobalScene, nil); err == nil || applied == nil {
		t.Errorf("the command: %v, the scene's value: %v, want both refused", err, applied)
	}
	f.want(lt{})
}

// heldSink is a device that answers when released.
type heldSink struct{ release chan struct{} }

func (s heldSink) SetOnOff(context.Context, bool) error { <-s.release; return nil }

// TestWaitsEndWithTheirContext: a command and a close behind a running command,
// and a recall behind a running one, end with their own context.
func TestWaitsEndWithTheirContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ended, cancel := context.WithCancel(fabricOne(t.Context()))
		cancel()
		invoke := func(s *onoff.Server, cmd datatype.CommandID) error {
			_, err := s.MatterInvoke(ended, cmd, nil)
			return err
		}

		sink := heldSink{make(chan struct{})}
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Sink: sink})
		go func() { _, _ = s.MatterInvoke(fabricOne(t.Context()), onoffdef.CmdOn, nil) }()
		synctest.Wait()
		if err := invoke(s, onoffdef.CmdOff); !errors.Is(err, context.Canceled) {
			t.Errorf("a command behind a running one: %v", err)
		}
		if err := s.MatterClose(ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a close behind a running command: %v", err)
		}
		close(sink.release)
		synctest.Wait()

		release := make(chan struct{})
		scenes := &recScenes{recall: func(context.Context) { <-release }}
		s = onoffServer(t, onoff.Config{Version: versiontest.Profile(), Scenes: scenes})
		go func() { _, _ = s.MatterInvoke(fabricOne(t.Context()), onoffdef.CmdOnWithRecallGlobalScene, nil) }()
		synctest.Wait()
		if err := invoke(s, onoffdef.CmdOnWithRecallGlobalScene); !errors.Is(err, context.Canceled) {
			t.Errorf("a recall behind a running one: %v", err)
		}
		close(release)
		synctest.Wait()
	})
}
