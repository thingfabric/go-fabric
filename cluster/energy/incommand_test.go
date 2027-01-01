// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// askingHost runs ask inside its first PowerRangeAdjust.
type askingHost struct {
	rangeHost
	ask func(ctx context.Context)
}

func (h *askingHost) PowerRangeAdjust(ctx context.Context, _, _ *int64, _ uint32, _ dem.AdjustmentCauseEnum) error {
	if ask := h.ask; ask != nil {
		h.ask = nil
		ask(ctx)
	}
	return nil
}

// TestOptOutInsideAManagersHook: what would wait for the running command is
// refused with the hook's context and changes nothing, a setter that waits for
// nothing is not, and the context is any other once the hook returned.
func TestOptOutInsideAManagersHook(t *testing.T) {
	t.Parallel()
	type server = energy.DeviceEnergyManagementServer
	for name, c := range map[string]struct {
		call func(context.Context, *server) error
		want error
	}{
		"SetOptOutState": {func(ctx context.Context, s *server) error {
			return s.SetOptOutState(ctx, dem.OptOutStateGridOptOut)
		}, energy.ErrInCommand},
		"SetAttributes": {func(ctx context.Context, s *server) error {
			return s.SetAttributes(ctx, specbase.Values{dem.AttrAbsMaxPower: int64(9_000_000_000), dem.AttrOptOutState: dem.OptOutStateGridOptOut})
		}, energy.ErrInCommand},
		"a command": {func(ctx context.Context, s *server) error {
			_, err := s.MatterInvoke(ctx, dem.CmdPowerRangeAdjustRequest, rangeRequest(new(int64(2000)), nil))
			return err
		}, energy.ErrInCommand},
		"SetAbsMaxPower": {func(ctx context.Context, s *server) error { return s.SetAbsMaxPower(ctx, 9_000_000_000) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := &askingHost{}
			srv, err := energy.NewDeviceEnergyManagement(rangeConfig(host))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closing(srv))
			before := srv.AbsMaxPower()
			var kept context.Context
			host.ask = func(ctx context.Context) {
				kept = ctx
				if err := c.call(ctx, srv); !errors.Is(err, c.want) {
					t.Errorf("inside the hook: %v, want %v", err, c.want)
				}
				if c.want != nil && (srv.OptOutState() != dem.OptOutStateNoOptOut || srv.AbsMaxPower() != before) {
					t.Errorf("a refused call left OptOutState %d, AbsMaxPower %d", srv.OptOutState(), srv.AbsMaxPower())
				}
			}
			if err := demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(new(int64(2000)), nil)); err != nil || kept == nil {
				t.Fatalf("the command: %v, the hook was called: %t", err, kept != nil)
			}
			if err := c.call(kept, srv); err != nil {
				t.Errorf("after the command: %v", err)
			}
		})
	}
}
