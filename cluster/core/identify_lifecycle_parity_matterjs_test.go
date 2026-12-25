// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/identify/IdentifyServerTest.ts
// at effbe2151: the close, reset and startup cases of describe "IdentifyServer
// countdown" and "IdentifyServer startup", and the effectTriggered
// observation of describe "triggerEffect".
//
// The countdown cases use the countdownCase of
// identify_countdown_parity_matterjs_test.go: the host's MatterIdentify
// stands for start (a time) and stop (0). The endpoint's close is
// [core.Identify.Close], its reset [core.Identify.MatterClose] (the
// quiesce after which the server stays usable). The effectTriggered
// observation is the host's HandleTriggerEffect of an identifydef.Declare
// on the device (device/identify.go), invoked over the wire. "stops
// identifying at close without waiting for a transaction that holds the
// lock" is TestIdentify_CloseDoesNotWaitForTheHostsHandler's first subtest:
// a request's host call in flight stands for the transaction holding the
// lock, Close returns without it, and the stop follows. "stops identifying
// at close when the start has not finished its commit" is
// TestParityMatterJS_IdentifyServerCloseBeforeTheStartCommits.
package core_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

// TestParityMatterJS_IdentifyServerLifecycle ports the close, reset and
// startup cases.
func TestParityMatterJS_IdentifyServerLifecycle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(c *countdownCase)
	}{
		{"stops identifying when the endpoint closes", func(c *countdownCase) {
			c.identify(10)
			c.id.Close()
			synctest.Wait()
			c.want(10, []string{"identify 10", "identify 0"}, []uint16{10})
		}},
		{"stops identifying when the endpoint resets", func(c *countdownCase) {
			c.identify(10)
			if err := c.id.MatterClose(c.ctx()); err != nil {
				c.t.Fatal(err)
			}
			synctest.Wait()
			// matter.js reports nothing after the stop; the server that
			// outlives the reset holds 0, unreported.
			c.want(0, []string{"identify 10", "identify 0"}, []uint16{10})
		}},
		{"closes without a stop event when not identifying", func(c *countdownCase) {
			c.id.Close()
			synctest.Wait()
			c.want(0, nil, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newCountdownCase(t)
				tc.run(c)
				c.id.Close()
				synctest.Wait()
			})
		})
	}

	t.Run("resets a stored IdentifyTime to 0 on restart", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			first := newCountdownCase(t)
			first.identify(30)
			first.id.Close()
			synctest.Wait()
			// The restart is a new server: the module stores no
			// IdentifyTime, a new Identify starts at 0 and stays there.
			second := newCountdownCase(t)
			second.seconds(2)
			second.want(0, nil, nil)
			second.id.Close()
			synctest.Wait()
		})
	})

	t.Run("resets an IdentifyTime given at construction to 0", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// IdentifyConfig carries no IdentifyTime and an
			// identifydef.Declare's Initial.IdentifyTime is refused
			// (device/identify.go declareIdentify): the server constructed
			// reads 0 and nothing starts.
			c := newCountdownCase(t)
			c.seconds(2)
			c.want(0, nil, nil)
			c.id.Close()
			synctest.Wait()
		})
	})
}

// TestParityMatterJS_IdentifyServerEffectTriggered ports the two
// triggerEffect cases whose effects == [EFFECT] observation the countdown
// test leaves out: the host's HandleTriggerEffect sees the effect a
// controller's TriggerEffect carries.
func TestParityMatterJS_IdentifyServerEffectTriggered(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(device.Options, ...device.Declaration) (node.Endpoint, error)
	}{
		{"is supported on a device type that requires it", func(o device.Options, d ...device.Declaration) (node.Endpoint, error) {
			return device.NewOnOffLight(context.Background(), o, d...)
		}},
		// MyIdentifyServer's triggerEffect override is the host's handler
		// on a ContactSensor.
		{"is supported when explicitly implemented", func(o device.Options, d ...device.Declaration) (node.Endpoint, error) {
			return device.NewContactSensor(context.Background(), o, d...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var effects []identifydef.TriggerEffectRequest
			n := newIdentifyNode(t, func(o device.Options) (node.Endpoint, error) {
				return tc.build(o, identifydef.Declare{
					HandleTriggerEffect: func(_ context.Context, req identifydef.TriggerEffectRequest) (struct{}, error) {
						mu.Lock()
						effects = append(effects, req)
						mu.Unlock()
						return struct{}{}, nil
					},
				})
			})
			n.wantSupported(t, true)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(effects, []identifydef.TriggerEffectRequest{identifyEffect}) {
				t.Errorf("effects %+v, want [%+v]", effects, identifyEffect)
			}
		})
	}
}
