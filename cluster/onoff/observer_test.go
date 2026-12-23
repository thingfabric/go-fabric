// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

func onoffServer(t *testing.T, cfg onoff.Config) *onoff.Server {
	t.Helper()
	cfg.Features = onoffdef.FeatureLighting
	s, err := onoff.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestObserverCallsTheServerBack: an observer sends the server a command from
// inside the change it is told of, whatever made the change, and both
// complete: nothing is told while the server's queue is held.
func TestObserverCallsTheServerBack(t *testing.T) {
	t.Parallel()
	off := func(ctx context.Context, s *onoff.Server) error {
		_, err := s.MatterInvoke(ctx, onoffdef.CmdOff, nil)
		return err
	}
	for name, change := range map[string]func(ctx context.Context, s *onoff.Server) error{
		"a command": func(ctx context.Context, s *onoff.Server) error {
			_, err := s.MatterInvoke(ctx, onoffdef.CmdOn, nil)
			return err
		},
		"Switch": func(ctx context.Context, s *onoff.Server) error { return s.Switch(ctx, true) },
		"a write": func(ctx context.Context, s *onoff.Server) error {
			_, err := s.MatterWrite(ctx, onoffdef.AttrOnTime, uint16(5))
			return err
		},
		"a scene": func(ctx context.Context, s *onoff.Server) error {
			return s.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: 1}, 0)
		},
		"a scene over a second": func(ctx context.Context, s *onoff.Server) error {
			return s.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: 1}, 1000)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := onoffServer(t, onoff.Config{})
				calls := 0
				var answer error
				s.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
					if calls++; calls == 1 {
						answer = off(ctx, s)
					}
				})
				if err := change(contract.WithSubject(t.Context(), contract.InternalSubject()), s); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if calls == 0 || answer != nil || s.OnOff() {
					t.Errorf("%d changes told, the observer's Off answered %v, OnOff %v; want it off", calls, answer, s.OnOff())
				}
			})
		})
	}
}

// TestObserverOfTheCountdownCallsTheServerBack: so does one told by the
// countdown's ticks; the Off it sends ends the countdown.
func TestObserverOfTheCountdownCallsTheServerBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := onoffServer(t, onoff.Config{})
		if _, err := s.MatterInvoke(t.Context(), onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 50}); err != nil {
			t.Fatal(err)
		}
		sent := false
		s.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			if !sent && slices.Contains(c.Attributes, onoffdef.AttrOnTime) {
				sent = true
				if _, err := s.MatterInvoke(ctx, onoffdef.CmdOff, nil); err != nil {
					t.Error(err)
				}
			}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		v, _ := s.MatterRead(t.Context(), onoffdef.AttrOnTime)
		if !sent || s.OnOff() || v != uint16(0) {
			t.Errorf("sent %v, OnOff %v, OnTime %v; want the countdown ended by the Off", sent, s.OnOff(), v)
		}
	})
}

// TestCloseFromInsideTheSink: a MatterClose from inside the host's call does
// not wait for the command the call belongs to. The command ends, and leaves
// no countdown running, whether the host consents or not.
func TestCloseFromInsideTheSink(t *testing.T) {
	t.Parallel()
	for _, refuse := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			sink := &closingSink{refuse: refuse}
			s := onoffServer(t, onoff.Config{Sink: sink})
			if refuse {
				// A countdown that runs already.
				if _, err := s.MatterInvoke(t.Context(), onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 50}); err != nil {
					t.Fatal(err)
				}
			}
			sink.close = s.MatterClose
			_, err := s.MatterInvoke(t.Context(), onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: 50})
			if (err != nil) != refuse || sink.answer != nil {
				t.Errorf("refuse %v: the command answered %v, MatterClose %v", refuse, err, sink.answer)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			if v, _ := s.MatterRead(t.Context(), onoffdef.AttrOnTime); !s.OnOff() || v != uint16(50) {
				t.Errorf("refuse %v: OnOff %v, OnTime %v a minute after the close; want no countdown", refuse, s.OnOff(), v)
			}
		})
	}
}

type closingSink struct {
	close  func(ctx context.Context) error
	refuse bool
	answer error
}

func (s *closingSink) SetOnOff(ctx context.Context, _ bool) error {
	if s.close == nil {
		return nil
	}
	s.answer = s.close(ctx)
	s.close = nil
	if s.refuse {
		return context.DeadlineExceeded
	}
	return nil
}

// panickingScenes panics in its recall and keeps the context it got.
type panickingScenes struct{ ctx context.Context }

func (*panickingScenes) MakeAllFabricSceneInfoEntriesInvalid()                  {}
func (*panickingScenes) StoreGlobalScene(context.Context, datatype.FabricIndex) {}
func (p *panickingScenes) RecallGlobalScene(ctx context.Context, _ datatype.FabricIndex) {
	p.ctx = ctx
	panic("the scenes are gone")
}

// TestRecallThatPanics: the recall's context names the command no longer once
// the recall panicked: a command under it runs.
func TestRecallThatPanics(t *testing.T) {
	t.Parallel()
	scenes := &panickingScenes{}
	s := onoffServer(t, onoff.Config{Scenes: scenes})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		_, _ = s.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), onoffdef.CmdOnWithRecallGlobalScene, nil)
	}()
	if _, err := s.MatterInvoke(scenes.ctx, onoffdef.CmdOn, nil); err != nil {
		t.Errorf("a command under the recall's context: %v", err)
	}
}
