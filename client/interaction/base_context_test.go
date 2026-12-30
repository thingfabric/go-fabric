// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// SubscriptionsConfig.BaseContext (issue 814): the role's values reach
// every request the server serves; the base's own end does not.

type baseKey struct{}

// surfaceDispatcher is the fake dispatcher recording the baseKey value of
// each invoke's context.
type surfaceDispatcher struct {
	*fakeDispatcher
	seen chan string
}

// Version implements [im.Dispatcher].
func (*surfaceDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *surfaceDispatcher) Invoke(ctx context.Context, subject contract.Subject, p im.ConcreteCommandPath, f any) im.InvokeResult {
	v, _ := ctx.Value(baseKey{}).(string)
	d.seen <- v
	return d.fakeDispatcher.Invoke(ctx, subject, p, f)
}

// baseRig is serverRig over a registry built on base().
func baseRig(t *testing.T, base func() context.Context) (*scripted, *surfaceDispatcher) {
	t.Helper()
	s := newScripted(t)
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock, BaseContext: base()})
	reg.Register(s.mgr)
	t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
	d := &surfaceDispatcher{fakeDispatcher: &fakeDispatcher{sizes: map[uint32]int{20: 10}}, seen: make(chan string, 4)}
	serve(t, s, reg, interaction.ServerConfig{Dispatcher: d})
	return s, d
}

// TestServeUnderBaseContext: an invoke the server serves runs under the
// registry's base values, and a base that is already cancelled ends
// nothing — the request is served.
func TestServeUnderBaseContext(t *testing.T) {
	t.Parallel()
	for name, cancelled := range map[string]bool{"live": false, "cancelled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				base, cancel := context.WithCancel(context.WithValue(context.Background(), baseKey{}, "host"))
				if cancelled {
					cancel()
				} else {
					defer cancel()
				}
				s, d := baseRig(t, func() context.Context { return base })
				s.push(t, 0x7301, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
				m := expectOpcode(t, s, im.OpcodeInvokeResponse)
				s.ackPushed(t, m)
				if got := <-d.seen; got != "host" {
					t.Fatalf("the dispatcher saw %q, want the base's %q", got, "host")
				}
			})
		})
	}
}

// TestSubscriptionsBaseContextNil: no base keeps context.Background() —
// the dispatcher sees no value.
func TestSubscriptionsBaseContextNil(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, d := baseRig(t, func() context.Context { return nil })
		s.push(t, 0x7302, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeInvokeResponse))
		if got := <-d.seen; got != "" {
			t.Fatalf("the dispatcher saw %q without a base", got)
		}
	})
}
