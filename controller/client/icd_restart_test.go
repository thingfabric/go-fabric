// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"testing"
	"time"

	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/transport/message"
)

// restartingLITPair is a long-idle-time device with an idle period of 30 s and
// a controller without endpoints of its own, which the device registered.
func restartingLITPair(t *testing.T) *icdPair {
	t.Helper()
	const idle = 30 * time.Second
	p := newICDPair(t, icdPairOptions{cfg: node.ICDConfig{
		Mode: node.ICDModeLIT, ActiveModeThreshold: 5 * time.Second, IdleModeDuration: idle,
		ActiveModeDuration: time.Second, MaximumCheckInBackoff: idle,
		UserActiveModeTrigger: &node.ICDUserActiveModeTrigger{Hint: icddef.UserActiveModeTriggerPowerCycle},
		DynamicSITLIT:         true,
	}, forceLIT: true})
	p.settleAutoRegistration(t)
	p.advance(t, time.Minute)
	if !p.node.SubscriptionActive() {
		t.Fatal("no subscription before the restart")
	}
	return p
}

// loseDevice restarts the device without a word of it on the network, as a
// change of its battery does.
func (p *icdPair) loseDevice(t *testing.T) {
	t.Helper()
	p.silence(true)
	if err := p.pair.Device.Stop(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	p.silence(false)
	if err := p.pair.Device.Start(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
}

// sleepUntil has the device sleep and wake every five minutes until the node
// has a subscription, and returns how long that took; it fails after limit. The
// old subscription's loss is noticed first.
func (p *icdPair) sleepUntil(t *testing.T, limit time.Duration, what string) time.Duration {
	t.Helper()
	lost := false
	for since := 5 * time.Minute; since <= limit; since += 5 * time.Minute {
		p.device().ICD().EnterIdleMode()
		p.advance(t, 5*time.Minute)
		lost = lost || !p.node.SubscriptionActive()
		p.device().ICD().RequestActiveMode()
		p.advance(t, 2*time.Second)
		if lost && p.node.SubscriptionActive() {
			return since
		}
	}
	t.Fatalf("%s: no subscription %v after the restart, the loss seen: %v; the node is %v", what, limit, lost, p.node.ConnectionState())
	return 0
}

// TestLITDeviceRestartIsNoticed: a sleeping device that lost its sessions sends
// its Check-In to the address the controller announces. A controller that
// serves no endpoints of its own announces one as well, so the subscription
// returns with a wake of the device.
func TestLITDeviceRestartIsNoticed(t *testing.T) {
	p := restartingLITPair(t)
	checkIns := 0
	defer p.icd().OnCheckIn(func(context.Context, client.ICDCheckIn) { checkIns++ })()
	p.loseDevice(t)
	p.sleepUntil(t, 20*time.Minute, "a device that finds the controller")
	if checkIns == 0 {
		t.Error("no Check-In arrived: the device did not find the controller by its record")
	}
}

// TestLITDeviceThatNeverChecksInIsAsked: no Check-In ever arrives from a device
// that finds no address for the controller. The controller asks it by itself
// once one was missed, and the device answers when it is awake.
func TestLITDeviceThatNeverChecksInIsAsked(t *testing.T) {
	p := restartingLITPair(t)
	p.loseDevice(t)
	// The device begins nothing: neither a Check-In nor a session.
	dev := p.pair.Device.Addr()
	p.site.Net().Filter(func(d fabrictest.Datagram) bool {
		if !sameUDP(d.From, dev) {
			return true
		}
		h, n, err := message.UnmarshalHeader(d.Payload)
		if err != nil || h.SessionID != 0 {
			return err == nil
		}
		ph, _, err := message.UnmarshalProtocolHeader(d.Payload[n:])
		return err == nil && !ph.Initiator
	})
	p.sleepUntil(t, time.Hour, "a device that does not find the controller")
}
