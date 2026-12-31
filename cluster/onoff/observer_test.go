// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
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
	"thingfabric.dev/go-fabric/internal/versiontest"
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
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
				calls := 0
				var answer error
				s.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
					calls++
					if calls == 1 {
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
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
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
			s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Sink: sink})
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
	s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Scenes: scenes})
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
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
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

// TestAPeersCommandIsToldBeforeItsAnswer: a peer's command whose change another
// goroutine's telling holds up is settled, as the dispatcher settles it before
// the answer, once the change is told.
func TestAPeersCommandIsToldBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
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
			s.SettleChanges(peer)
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
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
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
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Initial: onoffdef.Patch{OnOff: &tc.was}})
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

// TestRestoreRefusesWhole: a restore with a value the model refuses changes
// nothing and tells nothing, whichever value it is.
func TestRestoreRefusesWhole(t *testing.T) {
	t.Parallel()
	for id, bad := range map[datatype.AttributeID]any{
		onoffdef.AttrOnOff: "on", onoffdef.AttrStartUpOnOff: uint8(9), onoffdef.AttrOnTime: "soon",
	} {
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
		told := 0
		s.OnAttributeChange(func(context.Context, contract.Change) { told++ })
		values := specbase.Values{onoffdef.AttrOnOff: true, onoffdef.AttrStartUpOnOff: uint8(onoffdef.StartUpOnOffOn), onoffdef.AttrOnTime: uint16(7)}
		values[id] = bad
		if err := s.RestoreAttributes(t.Context(), values); err == nil {
			t.Errorf("attribute 0x%04X: %v was restored", uint32(id), bad)
		}
		if v, _ := s.MatterRead(t.Context(), onoffdef.AttrOnTime); s.OnOff() || v != uint16(0) || told != 0 {
			t.Errorf("attribute 0x%04X refused, yet OnOff %v, OnTime %v, %d changes told", uint32(id), s.OnOff(), v, told)
		}
	}
}

// TestFollowersHearEachChangeBeforeTheListeners: a follower gets a change with
// its value, origin and author as it is stored, and what it makes of it runs
// before the change listeners, in the order of the followers; a server that is
// not the module's is not followed.
func TestFollowersHearEachChangeBeforeTheListeners(t *testing.T) {
	t.Parallel()
	if onoffseam.Follow(struct{}{}, nil) {
		t.Error("a foreign server is followed")
	}
	s := onoffServer(t, onoff.Config{Version: versiontest.Profile()})
	var log []string
	for _, name := range []string{"first", "second"} {
		onoffseam.Follow(s, func(sw onoffseam.Switched) func(ctx context.Context) {
			if sw.By != "level" || sw.Origin != contract.OriginCommand {
				t.Errorf("%s: %+v", name, sw)
			}
			return func(context.Context) { log = append(log, name) }
		})
	}
	s.OnAttributeChange(func(context.Context, contract.Change) { log = append(log, "listener") })
	if err := s.Switch(onoffseam.WithAuthor(t.Context(), "level"), true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(log, []string{"first", "second", "listener"}) {
		t.Errorf("told %q", log)
	}
}

// joinedScenes recalls by one call of a device that takes On and level
// together, as cluster/core does for a natively ramping one.
type joinedScenes struct {
	panickingScenes
	s     *onoff.Server
	calls int
}

func (j *joinedScenes) RecallGlobalScene(ctx context.Context, _ datatype.FabricIndex) {
	_ = j.s.Switch(onoffseam.With(ctx, func(context.Context) error { j.calls++; return nil }), true)
}

// TestDeviceInTheSinksPlace: a switch that brings the device's own call asks it
// instead of the Sink; its refusal is the answer and changes nothing. Inside
// OnWithRecallGlobalScene the switch is that command's, and the Sink is not
// called for the On that follows.
func TestDeviceInTheSinksPlace(t *testing.T) {
	t.Parallel()
	sink := &insideSink{run: func(context.Context) error { return errors.New("the Sink was called") }}
	scenes := &joinedScenes{}
	s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Sink: sink, Scenes: scenes})
	scenes.s = s
	refused := errors.New("no answer")
	if err := s.Switch(onoffseam.With(t.Context(), func(context.Context) error { return refused }), true); !errors.Is(err, refused) || s.OnOff() {
		t.Errorf("a refused device: %v, OnOff %v", err, s.OnOff())
	}
	peer := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if _, err := s.MatterInvoke(peer, onoffdef.CmdOnWithRecallGlobalScene, nil); err != nil || !s.OnOff() || scenes.calls != 1 {
		t.Errorf("the recall: %v, OnOff %v, %d device calls", err, s.OnOff(), scenes.calls)
	}
	if sink.got != nil {
		t.Error(sink.got)
	}
}

// TestDelayedSceneRefused: a scene's OnOff the Sink refuses when its time has
// come leaves OnOff where it was.
func TestDelayedSceneRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sink := &closingSink{refuse: true}
		s := onoffServer(t, onoff.Config{Version: versiontest.Profile(), Sink: sink})
		sink.close = func(context.Context) error { return nil }
		if err := s.MatterApplySceneValues(t.Context(), map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: 1}, 1000); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if s.OnOff() || sink.close != nil {
			t.Errorf("OnOff %v, the Sink asked %v; want a refused On", s.OnOff(), sink.close == nil)
		}
	})
}
