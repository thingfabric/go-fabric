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
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/specbase"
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

// TestChangesAreToldInTheOrderStored: of two changes the listeners hear the
// one stored first first, each of them, also while a listener takes its time
// over it: a command's before the host's Set that followed it.
func TestChangesAreToldInTheOrderStored(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := onoffServer(t, onoff.Config{})
		release := make(chan struct{})
		s.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if c.Origin == contract.OriginCommand {
				<-release
			}
		})
		var told []contract.Origin
		s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Origin) })
		go func() {
			if _, err := s.MatterInvoke(t.Context(), onoffdef.CmdOn, nil); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		go s.Set(t.Context(), false)
		synctest.Wait()
		if s.OnOff() {
			t.Error("the Set waits for the listener")
		}
		close(release)
		synctest.Wait()
		if !slices.Equal(told, []contract.Origin{contract.OriginCommand, contract.OriginHostSet}) {
			t.Errorf("told %v, want the command's change before the Set's", told)
		}
	})
}

// TestAPeersCommandIsToldBeforeItsAnswer: a peer's command that another
// goroutine's telling holds up answers once its own change is told.
func TestAPeersCommandIsToldBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := onoffServer(t, onoff.Config{})
		release := make(chan struct{})
		told := 0
		s.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if c.Origin == contract.OriginHostSet {
				<-release
			}
			told++
		})
		go s.Set(t.Context(), true)
		synctest.Wait()
		answered := false
		go func() {
			peer := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
			if _, err := s.MatterInvoke(peer, onoffdef.CmdOff, nil); err != nil {
				t.Error(err)
			}
			answered = true
		}()
		synctest.Wait()
		if answered {
			t.Error("answered before its change was told")
		}
		close(release)
		synctest.Wait()
		if !answered || told != 2 {
			t.Errorf("answered %v, told %d changes; want both told", answered, told)
		}
	})
}

// TestVersionAdvancesWithTheStore: while a change waits to be told, the data
// version is the new value's already.
func TestVersionAdvancesWithTheStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := onoffServer(t, onoff.Config{})
		release := make(chan struct{})
		s.OnAttributeChange(func(context.Context, contract.Change) { <-release })
		for i, change := range []func(){
			func() { s.Set(t.Context(), true) },
			func() { s.Set(t.Context(), false) },
			func() {
				if _, err := s.MatterWrite(t.Context(), onoffdef.AttrOnTime, uint16(5)); err != nil {
					t.Error(err)
				}
			},
		} {
			v := s.MatterDataVersion()
			go change()
			synctest.Wait()
			if got := s.MatterDataVersion(); got != v+1 {
				t.Errorf("change %d: version +%d while it waits to be told, want +1", i, got-v)
			}
		}
		v := s.MatterDataVersion()
		close(release)
		synctest.Wait()
		if got := s.MatterDataVersion(); got != v {
			t.Errorf("the telling advanced the version by %d", got-v)
		}
	})
}

// TestRestoreTellsItsResult: a restore whose StartUpOnOff turns the kept OnOff
// is one change, from what the server had to what it starts with; an OnOff
// that ends where it was is none.
func TestRestoreTellsItsResult(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		was, kept bool
		want      []bool
	}{
		"back to on": {true, false, nil},
		"to on":      {false, false, []bool{true}},
	} {
		s := onoffServer(t, onoff.Config{Initial: onoffdef.Patch{OnOff: &tc.was}})
		var switched []bool
		if !onoffseam.Follow(s, func(sw onoffseam.Switched) func(ctx context.Context) {
			switched = append(switched, sw.On)
			return nil
		}) {
			t.Fatal("the server cannot be followed")
		}
		var told []contract.Change
		s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
		if err := s.RestoreAttributes(t.Context(), specbase.Values{
			onoffdef.AttrOnOff: tc.kept, onoffdef.AttrStartUpOnOff: uint8(onoffdef.StartUpOnOffOn),
		}); err != nil {
			t.Fatal(err)
		}
		if !s.OnOff() || !slices.Equal(switched, tc.want) || len(told) != 1 || slices.Contains(told[0].Attributes, onoffdef.AttrOnOff) != (tc.want != nil) {
			t.Errorf("%s: OnOff %v, switched %v, told %+v; want one change, switched %v", name, s.OnOff(), switched, told, tc.want)
		}
	}
}
