// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol

import (
	"context"
	"testing"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingLevel is a level source whose driver panics.
type panickingLevel struct{ lvldef.LevelSource }

func (panickingLevel) CurrentLevel(context.Context) (uint8, bool) { return 10, true }

func (panickingLevel) Options(context.Context) lvldef.OptionsBitmap { return 0 }

func (panickingLevel) OnLevel(context.Context) (uint8, bool) { return 0, false }

func (panickingLevel) MoveToLevel(context.Context, lvldef.MoveToLevelRequest) error {
	panic("the driver is broken")
}

// TestASourceThatPanicsEndsItsCommand: what the device changes after a command whose
// source panicked is its own, not that command's.
func TestASourceThatPanicsEndsItsCommand(t *testing.T) {
	t.Parallel()
	for name, transitions := range map[string]*Transitions{"handed off": nil, "with transitions": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := New(PortConfig{Version: versiontest.Profile(), Source: panickingLevel{}, Transitions: transitions})
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if p := recover(); p != "the driver is broken" {
						t.Errorf("the panic is %v, want the source's", p)
					}
				}()
				_, _ = s.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 90})
				t.Error("the source's panic does not reach the caller")
			}()
			if n := s.forwarding.Load(); n != 0 {
				t.Errorf("%d commands count as at the source, want none", n)
			}
		})
	}
}
