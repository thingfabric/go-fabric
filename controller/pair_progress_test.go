// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/fabrictest"
)

// progressLog collects PairOptions.Progress reports.
type progressLog struct {
	mu    sync.Mutex
	steps []controller.PairingStep
}

func (l *progressLog) add(_ context.Context, s controller.PairingStep) {
	l.mu.Lock()
	l.steps = append(l.steps, s)
	l.mu.Unlock()
}

func (l *progressLog) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.steps))
	for i, s := range l.steps {
		out[i] = fmt.Sprintf("%d.%d %s %s", s.Number, s.Sub, s.Name, s.Phase)
	}
	return out
}

// TestPairProgress: a paired device reports each step started, then
// succeeded or skipped (20.1 uncancelable in between), in execution order under matter.js's step names
// (#initializeCommissioningSteps, ControllerCommissioningFlow.ts:565-685 at
// 2fc8945be) — the discovery and PASE first, the module's own 2.1 and 2.2;
// 8.3, the terms and conditions, is the module's own too. An IP device has no
// network steps (:624-654); this device's regulatory configuration is
// skipped (:1291-1294), time synchronisation always is (:1306-1317), and
// so is the ACL step, whose standard entry is enough (:1629-1635). The
// node's start — the initial read and the default subscription
// (CommissioningClient.ts:357-375) — ends it, the module's own 21.1.
func TestPairProgress(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := &progressLog{}
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: l.add})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if got := l.lines(); !slices.Equal(got, pairProgressWant) {
		t.Fatalf("progress %q,\nwant %q", got, pairProgressWant)
	}
}

// pairProgressWant are the reports of TestPairProgress's pairing.
var pairProgressWant = []string{
	"2.1 Discovery started", "2.1 Discovery succeeded",
	"2.2 PASE started", "2.2 PASE succeeded",
	"0.1 GetInitialData started", "0.1 GetInitialData succeeded",
	"7.1 GeneralCommissioning.ArmFailsafe started", "7.1 GeneralCommissioning.ArmFailsafe succeeded",
	"8.1 GeneralCommissioning.ConfigureRegulatoryInformation started", "8.1 GeneralCommissioning.ConfigureRegulatoryInformation skipped",
	"8.2 TimeSynchronization.SynchronizeTime started", "8.2 TimeSynchronization.SynchronizeTime skipped",
	"8.3 GeneralCommissioning.ConfigureTCAcknowledgements started", "8.3 GeneralCommissioning.ConfigureTCAcknowledgements skipped",
	"10.1 OperationalCredentials.DeviceAttestation started", "10.1 OperationalCredentials.DeviceAttestation succeeded",
	"11.1 OperationalCredentials.Certificates started", "11.1 OperationalCredentials.Certificates succeeded",
	"15.1 AccessControl started", "15.1 AccessControl skipped",
	"18.1 Reconnect started", "18.1 Reconnect succeeded",
	"20.1 GeneralCommissioning.Complete started", "20.1 GeneralCommissioning.Complete uncancelable", "20.1 GeneralCommissioning.Complete succeeded",
	"98.1 OperationalCredentials.UpdateFabricLabel started", "98.1 OperationalCredentials.UpdateFabricLabel succeeded",
	"21.1 Subscribe started", "21.1 Subscribe succeeded",
}

// TestPairProgressAttestationFailure: a device whose attestation the default
// policy rejects — the site's test Certification Declaration — reports
// OperationalCredentials.DeviceAttestation failed with the error Pair returns.
// No step follows, not even Subscribe 21.1. In matter.js the error of a step
// ends the flow as well (ControllerCommissioningFlow.ts:468-494 at 2fc8945be).
func TestPairProgressAttestationFailure(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := &progressLog{}
	var pairErr error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, pairErr = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{Progress: l.add})
		return nil
	})
	if pairErr == nil {
		t.Fatal("Pair accepted a test attestation under the default policy")
	}
	l.mu.Lock()
	last := l.steps[len(l.steps)-1]
	l.mu.Unlock()
	if last.Number != 10 || last.Sub != 1 || last.Name != "OperationalCredentials.DeviceAttestation" || last.Phase != controller.PairingFailed {
		t.Fatalf("last report %+v, want 10.1 DeviceAttestation failed; all %q", last, l.lines())
	}
	if last.Err == nil || !errors.Is(pairErr, last.Err) {
		t.Errorf("failed step's error %v, Pair's %v", last.Err, pairErr)
	}
}

// TestPairProgressSubscribeFailure: a device that stops answering once
// it is commissioned — the site's network drops its datagrams from the
// moment the node starts — fails the node's initial read, and Pair
// reports Subscribe 21.1 started, then failed with the error it returns.
func TestPairProgressSubscribeFailure(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := &progressLog{}
	addr := dev.Addr().String()
	progress := func(ctx context.Context, s controller.PairingStep) {
		l.add(ctx, s)
		if s.Name == "Subscribe" && s.Phase == controller.PairingStarted {
			site.Net().Filter(func(d fabrictest.Datagram) bool { return d.From.String() != addr && d.To.String() != addr })
		}
	}
	var pairErr error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, pairErr = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: progress})
		return nil
	})
	site.Net().Filter(nil)
	if pairErr == nil {
		t.Fatal("Pair succeeded with the device unreachable for its initial read")
	}
	got := l.lines()
	if len(got) < 2 || got[len(got)-2] != "21.1 Subscribe started" || got[len(got)-1] != "21.1 Subscribe failed" {
		t.Fatalf("progress %q, want it to end with Subscribe started, failed", got)
	}
	l.mu.Lock()
	last := l.steps[len(l.steps)-1]
	l.mu.Unlock()
	if last.Err == nil || !errors.Is(pairErr, last.Err) {
		t.Errorf("failed step's error %v, Pair's %v", last.Err, pairErr)
	}
}

// TestPairProgressByAddress: with an address the discovery is skipped.
func TestPairProgressByAddress(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := &progressLog{}
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{Address: dev.Addr(), OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: l.add})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if got := l.lines(); len(got) < 2 || got[0] != "2.1 Discovery skipped" || got[1] != "2.2 PASE started" {
		t.Fatalf("progress %q, want the discovery skipped first", got)
	}
}
