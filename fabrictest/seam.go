// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/mdns"
)

// init installs the resolvers the module's own tests reach below the
// harness with (internal/fabrictestseam, review 2026-11 W5-ex-12): a site's
// device's advertiser and endpoints, a controller's client machinery and a
// pair's transport. They are not this package's API.
func init() {
	fabrictestseam.DeviceOf = func(d any) fabrictestseam.Device { return seamDevice{asDevice(d)} }
	fabrictestseam.ControllerOf = func(c any) fabrictestseam.Controller { return seamController{asController(c)} }
	fabrictestseam.PairOf = func(p any) fabrictestseam.Pair { return seamPair{asPair(p)} }
}

// seamDevice is the fabrictestseam view of a device.
type seamDevice struct{ d *Device }

func (s seamDevice) Advertiser() mdns.Advertiser {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return s.d.adv
}

func (s seamDevice) Endpoints() []*endpoint.Endpoint {
	if t := s.d.Node().Bridge().Topology(); t != nil {
		return t.Endpoints
	}
	return nil
}

// seamController is the fabrictestseam view of a controller.
type seamController struct{ c *Controller }

func (s seamController) Exchanges() *exchange.Manager {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	return s.c.stack.Exchanges
}

func (s seamController) Names() *discovery.Names {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	return s.c.stack.Names
}

func (s seamController) Peers() *peer.Set {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	return s.c.set
}

func (s seamController) Resumption() handshake.ResumptionStore {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	return s.c.stack.Resumption
}

func (s seamController) Subscriptions() *interaction.Subscriptions {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	return s.c.stack.Subscriptions
}

// seamPair is the fabrictestseam view of a pair.
type seamPair struct{ p *Pair }

func (s seamPair) Peer() *peer.Peer                      { return s.p.peer }
func (s seamPair) Interaction() *interaction.Interaction { return s.p.interaction }
func (s seamPair) PASESession() *exchange.Session        { return s.p.paseSession }

func (s seamPair) Connect(ctx context.Context) (*interaction.Interaction, error) {
	return connect(ctx, s.p)
}

func (s seamPair) Exchange(ctx context.Context, opcode uint8, payload []byte) (*exchange.Message, error) {
	return rawExchange(ctx, s.p, opcode, payload)
}

// asDevice, asController and asPair take a resolver's argument back to
// fabrictest's own type; another value is a test's programming error.
func asDevice(v any) *Device {
	d, ok := v.(*Device)
	if !ok {
		panic(fmt.Sprintf("fabrictestseam: %T is not a *fabrictest.Device", v))
	}
	return d
}

func asController(v any) *Controller {
	c, ok := v.(*Controller)
	if !ok {
		panic(fmt.Sprintf("fabrictestseam: %T is not a *fabrictest.Controller", v))
	}
	return c
}

func asPair(v any) *Pair {
	p, ok := v.(*Pair)
	if !ok {
		panic(fmt.Sprintf("fabrictestseam: %T is not a *fabrictest.Pair", v))
	}
	return p
}
