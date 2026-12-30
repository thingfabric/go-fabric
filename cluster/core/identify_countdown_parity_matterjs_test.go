// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/identify/IdentifyServerTest.ts
// describe "IdentifyServer countdown" at 2fc8945be (80f8636b8): the reports
// of IdentifyTime and the coupling of TriggerEffect to the countdown.
//
// matter.js logs its events in one list (start, stop, effect, report). Here
// the host's handler stands for start and stop — MatterIdentify with a time
// is the request the host is handed, 0 is the stop — and MatterTriggerEffect
// for effectTriggered; the reports are a list of their own, because the
// countdown's zero is reported by the server's notifier while the host's
// stop runs on a goroutine of its own, so the two have no order. A
// request's report is what the bridge reports for it: the write names the
// attribute (MatterWrite), a command's change is found by comparing the
// value before and after it (bridge/receive_dispatch.go reportInvokeChanges).
//
// The host is called before the value is stored (contract.IdentifyHandler),
// and with every Identify command, not only at the start of identifying:
// "continues the countdown from a new time without starting again" sees
// the second time at the host. Not ported: "triggers an effect that ends a
// countdown started in the same transaction" (two commands in one
// transaction have no Go form) and "reports a new time after a countdown
// step was refused" (no veto of a countdown step); the close and reset
// cases are in identify_lifecycle_parity_matterjs_test.go and
// identify_close_test.go.
package core_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// countdownHost records the host's calls in order; refuseEffect refuses
// MatterTriggerEffect.
type countdownHost struct {
	mu           sync.Mutex
	log          []string
	refuseEffect bool
}

func (h *countdownHost) MatterIdentify(_ context.Context, t uint16) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, fmt.Sprintf("identify %d", t))
	return nil
}

func (h *countdownHost) MatterTriggerEffect(_ context.Context, effect, _ uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, fmt.Sprintf("effect %d", effect))
	if h.refuseEffect {
		return errors.New("rolled back")
	}
	return nil
}

func (h *countdownHost) calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.log)
}

// countdownCase is the case's endpoint: the server, its host and the
// reports of IdentifyTime.
type countdownCase struct {
	t       *testing.T
	id      *core.Identify
	host    *countdownHost
	mu      sync.Mutex
	reports []uint16
}

func newCountdownCase(t *testing.T) *countdownCase {
	t.Helper()
	c := &countdownCase{t: t, host: &countdownHost{}}
	c.id = mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Handler: c.host}))
	c.id.OnAttributeChange(func(context.Context, contract.Change) { c.report() })
	return c
}

func (c *countdownCase) ctx() context.Context {
	return contract.WithSubject(context.Background(), contract.InternalSubject())
}

func (c *countdownCase) report() {
	v := identifyTimeOf(c.t, c.id)
	c.mu.Lock()
	c.reports = append(c.reports, v)
	c.mu.Unlock()
}

// command invokes cmd and reports IdentifyTime when the command changed
// it, as the bridge's invoke path does.
func (c *countdownCase) command(cmd datatype.CommandID, fields any) error {
	before := identifyTimeOf(c.t, c.id)
	_, err := c.id.MatterInvoke(c.ctx(), cmd, fields)
	if identifyTimeOf(c.t, c.id) != before {
		c.report()
	}
	synctest.Wait()
	return err
}

func (c *countdownCase) identify(seconds uint16) {
	c.t.Helper()
	if err := c.command(identifydef.CmdIdentify, seconds); err != nil {
		c.t.Fatalf("Identify %d: %v", seconds, err)
	}
}

func (c *countdownCase) triggerEffect(effect identifydef.EffectIdentifierEnum) error {
	return c.command(identifydef.CmdTriggerEffect, identifydef.TriggerEffectRequest{
		EffectIdentifier: effect, EffectVariant: identifydef.EffectVariantDefault,
	})
}

// write is endpoint.setStateOf(IdentifyServer, { identifyTime }): a write
// the bridge reports by the attribute MatterWrite names.
func (c *countdownCase) write(seconds uint16) {
	c.t.Helper()
	changed, err := c.id.MatterWrite(c.ctx(), identifydef.AttrIdentifyTime, seconds)
	if err != nil {
		c.t.Fatalf("write IdentifyTime %d: %v", seconds, err)
	}
	if slices.Contains(changed, identifydef.AttrIdentifyTime) {
		c.report()
	}
	synctest.Wait()
}

// seconds lets n countdown steps happen.
func (c *countdownCase) seconds(n int) {
	time.Sleep(time.Duration(n)*time.Second + time.Millisecond)
	synctest.Wait()
}

func (c *countdownCase) want(identifyTime uint16, calls []string, reports []uint16) {
	c.t.Helper()
	if v := identifyTimeOf(c.t, c.id); v != identifyTime {
		c.t.Errorf("IdentifyTime %d, want %d", v, identifyTime)
	}
	if got := c.host.calls(); !slices.Equal(got, calls) {
		c.t.Errorf("host calls %q, want %q", got, calls)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.reports, reports) {
		c.t.Errorf("reports %v, want %v", c.reports, reports)
	}
}

var (
	blink        = identifydef.EffectIdentifierBlink
	breathe      = identifydef.EffectIdentifierBreathe
	finishEffect = identifydef.EffectIdentifierFinishEffect
	stopEffect   = identifydef.EffectIdentifierStopEffect
)

func TestParityMatterJS_IdentifyServerCountdown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(c *countdownCase)
	}{
		{"counts down once a second and stops at 0", func(c *countdownCase) {
			c.identify(3)
			c.seconds(2)
			c.want(1, []string{"identify 3"}, []uint16{3})
			c.seconds(1)
			c.seconds(2)
			c.want(0, []string{"identify 3", "identify 0"}, []uint16{3, 0})
		}},
		{"continues the countdown from a new time without starting again", func(c *countdownCase) {
			c.identify(5)
			c.seconds(1)
			c.identify(10)
			c.seconds(1)
			c.want(9, []string{"identify 5", "identify 10"}, []uint16{5, 10})
		}},
		{"stops at once on Identify with 0", func(c *countdownCase) {
			c.identify(5)
			c.identify(0)
			c.want(0, []string{"identify 5", "identify 0"}, []uint16{5, 0})
		}},
		{"reports a new time written during the countdown at once", func(c *countdownCase) {
			c.identify(5)
			c.seconds(1)
			c.write(30)
			c.want(30, []string{"identify 5", "identify 30"}, []uint16{5, 30})
		}},
		{"finishes at the next countdown step on FinishEffect while identifying", func(c *countdownCase) {
			c.identify(10)
			if err := c.triggerEffect(finishEffect); err != nil {
				c.t.Fatal(err)
			}
			c.want(1, []string{"identify 10"}, []uint16{10, 1})
			c.seconds(1)
			c.want(0, []string{"identify 10", "identify 0"}, []uint16{10, 1, 0})
		}},
		{"stops on StopEffect while identifying", func(c *countdownCase) {
			c.identify(10)
			if err := c.triggerEffect(stopEffect); err != nil {
				c.t.Fatal(err)
			}
			c.seconds(2)
			c.want(0, []string{"identify 10", "identify 0"}, []uint16{10, 0})
		}},
		{"stops identifying before it triggers another effect", func(c *countdownCase) {
			c.identify(10)
			if err := c.triggerEffect(blink); err != nil {
				c.t.Fatal(err)
			}
			c.seconds(2)
			c.want(0, []string{"identify 10", "identify 0", "effect 0"}, []uint16{10, 0})
		}},
		{"triggers effects in order when one ends the countdown in the same transaction", func(c *countdownCase) {
			// Two commands one after the other: Go has no transaction
			// spanning both, the order of the effects is what is held.
			c.identify(10)
			if err := c.triggerEffect(blink); err != nil {
				c.t.Fatal(err)
			}
			if err := c.triggerEffect(breathe); err != nil {
				c.t.Fatal(err)
			}
			c.want(0, []string{"identify 10", "identify 0", "effect 0", "effect 1"}, []uint16{10, 0})
		}},
		{"keeps counting down when the transaction of an effect rolls back", func(c *countdownCase) {
			c.identify(10)
			c.host.mu.Lock()
			c.host.refuseEffect = true
			c.host.mu.Unlock()
			if err := c.triggerEffect(blink); err == nil {
				c.t.Fatal("a refused effect answered success")
			}
			c.seconds(1)
			c.want(9, []string{"identify 10", "identify 0", "effect 0"}, []uint16{10})
		}},
		{"triggers FinishEffect and StopEffect when not identifying", func(c *countdownCase) {
			if err := c.triggerEffect(finishEffect); err != nil {
				c.t.Fatal(err)
			}
			if err := c.triggerEffect(stopEffect); err != nil {
				c.t.Fatal(err)
			}
			c.want(0, []string{"effect 254", "effect 255"}, nil)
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
}
