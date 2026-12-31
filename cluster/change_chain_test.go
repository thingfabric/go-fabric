// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/onoff"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// chains are the servers whose changes are held to the order of their stores
// ([paritytest.ChangesFormAChain]), each with the ways that store one attribute.
// A server that states its values belongs here.
var chains = map[string]func(t *testing.T) (srv paritytest.ChainServer, act func(i int) error){
	"specserver.Server": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		srv := chainHepa(t)
		return srv, func(i int) error { return srv.Set(t.Context(), hepa.AttrLastChangedTime, uint32(i+1)) }
	},
	"specserver.Server, a host set and a controller's write": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		srv := chainHepa(t)
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		return srv, func(i int) error {
			if i%2 == 1 {
				_, err := srv.MatterWrite(peer, hepa.AttrLastChangedTime, uint64(i+1))
				return err
			}
			tx := srv.Begin(t.Context())
			defer tx.Commit()
			if err := tx.SetAttributes(contract.OriginHostSet, specbase.Values{hepa.AttrCondition: uint8(i % 100)}); err != nil {
				return err
			}
			return tx.SetAttributes(contract.OriginHostSet, specbase.Values{hepa.AttrLastChangedTime: uint32(i + 1)})
		}
	},
	"onoff.Server": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		return srv, func(i int) error {
			return srv.SetAttributes(t.Context(), specbase.Values{onoffdef.AttrOnOff: i%2 == 0})
		}
	},
	"cover.WindowCoveringServer": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		srv := chainCover(t, nil)
		return srv, func(i int) error {
			return srv.SetAttributes(t.Context(), specbase.Values{wcdef.AttrOperationalStatus: uint8(i%2) * 5})
		}
	},
	"cover.WindowCoveringServer, every way in": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		return everyCoverWay(t, chainCover(t, nil))
	},
	"cover.WindowCoveringServer with a Mover": func(t *testing.T) (paritytest.ChainServer, func(i int) error) {
		t.Helper()
		m := &balkyMover{}
		m.srv = chainCover(t, m)
		return everyCoverWay(t, m.srv)
	},
	"opstate.Server":          chainOperationalState,
	"modebase.Server":         chainMode,
	"servicearea.Server":      chainServiceArea,
	"closure.ControlServer":   chainClosureControl,
	"closure.DimensionServer": chainClosureDimension,
}

// balkyMover refuses every other movement, and reports a position from inside
// the ones it takes, as a device may.
type balkyMover struct {
	n   atomic.Uint32
	srv *cover.WindowCoveringServer
}

func (m *balkyMover) GoTo(ctx context.Context, lift, _ *uint16) error {
	if m.n.Add(1)%2 == 0 {
		return errors.New("the motor is off")
	}
	m.srv.SetCurrentPosition(ctx, lift, nil)
	return nil
}

func (m *balkyMover) Stop(ctx context.Context) error { return m.GoTo(ctx, new(uint16(77)), nil) }

func chainHepa(t *testing.T) *specserver.Server {
	t.Helper()
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()),
		specserver.Selection{Features: uint32(hepa.FeatureCondition), Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}},
		specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func chainCover(t *testing.T, mover cover.Mover) *cover.WindowCoveringServer {
	t.Helper()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift, Mover: mover})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// everyCoverWay changes a covering by each of its host setters, a write and
// two commands.
func everyCoverWay(t *testing.T, srv *cover.WindowCoveringServer) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		position := uint16(i % 10000)
		switch i % 7 {
		case 0:
			srv.SetCurrentPosition(t.Context(), &position, nil)
		case 1:
			srv.SetTargetPosition(t.Context(), &position, nil)
		case 2:
			srv.SetOperationalStatus(t.Context(), uint8(i%3)*5)
		case 3:
			return srv.SetAttributes(t.Context(), specbase.Values{
				wcdef.AttrCurrentPositionLiftPercent100ths: position, wcdef.AttrTargetPositionLiftPercent100ths: position,
			})
		case 4:
			_, err := srv.MatterWrite(peer, wcdef.AttrMode, uint64(i%2))
			return err
		case 5:
			// The Mover refuses every other one, which restores the target.
			_, _ = srv.MatterInvoke(peer, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: position})
		case 6:
			_, _ = srv.MatterInvoke(peer, wcdef.CmdStopMotion, nil)
		}
		return nil
	}
}

// TestChangesFormAChain holds chains.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	rounds := 5000
	if testing.Short() {
		rounds = 500
	}
	for name, build := range chains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, act := build(t)
			paritytest.ChangesFormAChain(t, name, srv, rounds, func(i int) {
				if err := act(i); err != nil {
					t.Error(err)
				}
			})
		})
	}
}
