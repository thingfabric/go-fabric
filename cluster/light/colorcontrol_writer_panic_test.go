// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import (
	"context"
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingWriter is a colour writer whose driver panics while broken is set.
type panickingWriter struct{ broken bool }

func (w *panickingWriter) SetColor(context.Context, ccdef.Color) error { w.call(); return nil }

func (w *panickingWriter) SetColorTemperatureMireds(context.Context, uint16) error {
	w.call()
	return nil
}

func (w *panickingWriter) call() {
	if w.broken {
		panic("the driver is broken")
	}
}

// TestAWriterThatPanicsLeavesTheColourSettable: a command or a scene whose writer
// panics leaves the colour, its mode included, as it was, and no colour behind that a
// later set would be taken to confirm.
func TestAWriterThatPanicsLeavesTheColourSettable(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for name, run := range map[string]func(s *ColorControlServer){
		"a command": func(s *ColorControlServer) {
			_, _ = s.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300})
		},
		"a scene": func(s *ColorControlServer) {
			_ = s.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{
				ccdef.AttrEnhancedColorMode: uint64(ccdef.EnhancedColorModeColorTemperatureMireds), ccdef.AttrColorTemperatureMireds: 300,
			}, 0)
		},
	} {
		for port, wire := range map[string]func(s *ColorControlServer, w *panickingWriter){
			"ColorWriter":            func(s *ColorControlServer, w *panickingWriter) { s.SetColorWriter(w) },
			"ColorTemperatureWriter": func(s *ColorControlServer, w *panickingWriter) { s.SetWriter(w) },
		} {
			t.Run(name+", "+port, func(t *testing.T) {
				t.Parallel()
				hs := ColorModeHueSaturation
				s, err := New(Config{
					Version: versiontest.Profile(), Features: ccdef.FeatureHueSaturation | ccdef.FeatureColorTemperature,
					MinMireds: 153, MaxMireds: 500, InitialMireds: 250, InitialColorMode: &hs,
				})
				if err != nil {
					t.Fatal(err)
				}
				w := &panickingWriter{broken: true}
				wire(s, w)
				s.mu.Lock()
				before := s.st
				s.mu.Unlock()
				func() {
					defer func() {
						if recover() == nil {
							t.Error("the writer's panic does not reach the caller")
						}
					}()
					run(s)
				}()
				s.mu.Lock()
				after, inflight := s.st, s.inflight
				s.mu.Unlock()
				if after != before || inflight != nil {
					t.Errorf("the state is %+v with %v in flight, want %+v and nothing", after, inflight, before)
				}
				w.broken = false
				run(s)
				s.mu.Lock()
				mireds := s.st.mireds
				s.mu.Unlock()
				if mireds != 300 {
					t.Errorf("the next one left %d mireds, want 300", mireds)
				}
			})
		}
	}
}
