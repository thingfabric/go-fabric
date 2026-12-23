// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/jcm"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/im"
)

// consentFlow is a flow over a device that answers ArmFailSafe, armed once
// (60 s, cumulative 900 s), and a trust verification whose Consent is the
// given one, wired as the JCM step wires it.
func consentFlow(t *testing.T, consent func(context.Context, jcm.Info) (bool, error)) (*flow, *fakeClock, *failsafeDevice, *jcmTrust) {
	t.Helper()
	return consentFlowWith(t, gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}, false, consent)
}

// consentFlowWith is consentFlow over a device stating info, on BLE when
// ble is set.
func consentFlowWith(t *testing.T, info gencomm.BasicCommissioningInfo, ble bool, consent func(context.Context, jcm.Info) (bool, error)) (*flow, *fakeClock, *failsafeDevice, *jcmTrust) {
	t.Helper()
	dev := &failsafeDevice{info: info}
	f, clock := newTestFlow(t, dev.handle)
	f.ble = ble
	if _, err := f.armFailsafe(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.stopArmInterval)
	tr := &jcmTrust{opts: &JointFabricOptions{Consent: consent}, info: jcm.NewInfo(), keepArmed: f.keepFailsafeArmed}
	return f, clock, dev, tr
}

// waitingConsent answers what answer gets, or the context's error.
func waitingConsent(answer <-chan bool) func(context.Context, jcm.Info) (bool, error) {
	return func(ctx context.Context, _ jcm.Info) (bool, error) {
		select {
		case ok := <-answer:
			return ok, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// stageEnd is what a stage returned.
type stageEnd struct {
	result jcm.Result
	cause  error
}

func endOf(r jcm.Result, cause error) stageEnd { return stageEnd{r, cause} }

// answerConsent gives the waiting Consent ok and returns the stage's
// result. A stage that ended before Consent took the answer fails the test
// with its result and cause instead of blocking the send forever.
func answerConsent(t *testing.T, answer chan<- bool, ok bool, result <-chan stageEnd) jcm.Result {
	t.Helper()
	select {
	case answer <- ok:
		return (<-result).result
	case r := <-result:
		t.Fatalf("the consent stage ended before the host answered: %s (cause %v)", r.result, r.cause)
		return r.result
	}
}

// TestConsentOutlivesTheFailSafe: a consent that takes longer than the
// fail-safe still completes — the flow re-arms the fail-safe while the
// host decides, and stops re-arming once it has (review II,
// R2-P6-fsm-1860, owner decision 215). Before, the fail-safe ran out under
// a slow consent and the flow failed later at the CSR.
func TestConsentOutlivesTheFailSafe(t *testing.T) {
	t.Parallel()
	answer := make(chan bool)
	f, clock, dev, tr := consentFlow(t, func(ctx context.Context, _ jcm.Info) (bool, error) {
		select {
		case ok := <-answer:
			return ok, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	result := make(chan stageEnd, 1)
	go func() { result <- endOf(tr.askUserForConsent(t.Context())) }()
	eventually(t, "the re-arm started", f.armIntervalRunning)
	for range 6 { // 150 s: two and a half default fail-safes
		armed := len(dev.armed())
		clock.Advance(BTPIdleAliveInterval)
		eventually(t, "a periodic re-arm", func() bool { return len(dev.armed()) > armed })
	}
	if left := f.failSafeTimeLeft(); left <= 0 {
		t.Fatalf("the fail-safe ran out while the host decided (%v left)", left)
	}
	if r := answerConsent(t, answer, true, result); r != jcm.Success {
		t.Fatalf("consent: %s", r)
	}
	if f.armIntervalRunning() {
		t.Fatal("the re-arm outlived the consent")
	}
}

// TestConsentEndsWithTheContext: Commission's context ending while the
// host decides fails the stage with the context's error, even for a Consent
// that ignores its ctx; the re-arm stops (R2-P6-fsm-1860).
func TestConsentEndsWithTheContext(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	f, _, _, tr := consentFlow(t, func(context.Context, jcm.Info) (bool, error) {
		<-release // ignores ctx
		return true, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan stageEnd, 1)
	go func() { result <- endOf(tr.askUserForConsent(ctx)) }()
	eventually(t, "the re-arm started", f.armIntervalRunning)
	cancel()
	if r := receive(t, "the stage to end despite a Consent that ignores its context", result); r.result == jcm.Success || !errors.Is(r.cause, context.Canceled) {
		t.Fatalf("consent %s, cause %v; want a failure caused by the cancellation", r.result, r.cause)
	}
	if f.armIntervalRunning() {
		t.Fatal("the re-arm outlived the stage")
	}
}

// TestConsentErrorFailsTheStage: an error of Consent fails the stage with
// InternalError and the error as the cause.
func TestConsentErrorFailsTheStage(t *testing.T) {
	t.Parallel()
	boom := errors.New("prompt failed")
	_, _, _, tr := consentFlow(t, func(context.Context, jcm.Info) (bool, error) { return false, boom })
	if r := endOf(tr.askUserForConsent(t.Context())); r.result != jcm.InternalError || !errors.Is(r.cause, boom) {
		t.Fatalf("consent %s, cause %v", r.result, r.cause)
	}
}

// TestConsentKeepsAShortFailSafe: with a FailSafeExpiryLengthSeconds of
// 10 s the re-arm comes every 5 s — half the fail-safe, not the 25 s BLE
// period — so the fail-safe does not lapse between two re-arms (Fable
// read F5).
func TestConsentKeepsAShortFailSafe(t *testing.T) {
	t.Parallel()
	answer := make(chan bool)
	f, clock, dev, tr := consentFlowWith(t, gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 10, MaxCumulativeFailsafeSeconds: 900}, false, waitingConsent(answer))
	result := make(chan stageEnd, 1)
	go func() { result <- endOf(tr.askUserForConsent(t.Context())) }()
	eventually(t, "the re-arm started", f.armIntervalRunning)
	for range 8 { // 40 s: four fail-safes
		armed := len(dev.armed())
		clock.Advance(5 * time.Second)
		eventually(t, "a re-arm within half the fail-safe", func() bool { return len(dev.armed()) > armed })
		if left := f.failSafeTimeLeft(); left <= 0 {
			t.Fatalf("the fail-safe lapsed (%v left)", left)
		}
	}
	if r := answerConsent(t, answer, true, result); r != jcm.Success {
		t.Fatalf("consent: %s", r)
	}
}

// TestConsentEndsWhenTheFailSafeCannotBeKept: at the cumulative limit, and
// after a re-arm the device refuses, the consent wait ends at once and the
// stage fails with that cause — not a later step (Fable read F5).
func TestConsentEndsWhenTheFailSafeCannotBeKept(t *testing.T) {
	t.Parallel()
	t.Run("the cumulative limit", func(t *testing.T) {
		t.Parallel()
		answer := make(chan bool)
		defer close(answer)
		f, clock, _, tr := consentFlowWith(t, gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 100}, false, waitingConsent(answer))
		result := make(chan stageEnd, 1)
		go func() { result <- endOf(tr.askUserForConsent(t.Context())) }()
		eventually(t, "the re-arm started", f.armIntervalRunning)
		for range 5 { // 125 s, past the 100 s limit
			clock.Advance(BTPIdleAliveInterval)
		}
		if r := receive(t, "the consent wait to end with the cumulative fail-safe", result); r.result == jcm.Success || !errors.Is(r.cause, ErrCommissioningTimeout) {
			t.Fatalf("consent %s, cause %v; want the cumulative timeout", r.result, r.cause)
		}
	})
	t.Run("a refused re-arm", func(t *testing.T) {
		t.Parallel()
		answer := make(chan bool)
		defer close(answer)
		f, clock, dev, tr := consentFlow(t, waitingConsent(answer))
		result := make(chan stageEnd, 1)
		go func() { result <- endOf(tr.askUserForConsent(t.Context())) }()
		eventually(t, "the re-arm started", f.armIntervalRunning)
		dev.mu.Lock()
		dev.code = gencomm.CommissioningErrorBusyWithOtherAdmin
		dev.mu.Unlock()
		clock.Advance(BTPIdleAliveInterval)
		var ge *GeneralCommissioningError
		if r := receive(t, "the consent wait to end with a refused re-arm", result); r.result == jcm.Success || !errors.As(r.cause, &ge) {
			t.Fatalf("consent %s, cause %v; want the refused re-arm", r.result, r.cause)
		}
	})
}

// TestConsentAwaitsAReArmInFlight: when the stage ends while a periodic
// re-arm waits for the device, the re-arm is cancelled, so the stage need not
// wait for the device's answer (Fable read F6).
func TestConsentAwaitsAReArmInFlight(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
	held := make(chan struct{}, 1)
	var holding atomic.Bool
	handle := func(req imRequest) (uint8, []byte, bool) {
		if req.opcode == im.OpcodeInvokeRequest && holding.Load() {
			select {
			case held <- struct{}{}:
			default:
			}
			<-hold // the device sits on the periodic re-arm
		}
		return dev.handle(req)
	}
	f, clock := newTestFlow(t, handle)
	if _, err := f.armFailsafe(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	tr := &jcmTrust{opts: &JointFabricOptions{Consent: waitingConsent(nil)}, info: jcm.NewInfo(), keepArmed: f.keepFailsafeArmed}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan stageEnd, 1)
	go func() { result <- endOf(tr.askUserForConsent(ctx)) }()
	eventually(t, "the re-arm started", f.armIntervalRunning)
	holding.Store(true)
	rearmed := make(chan struct{})
	go func() {
		defer close(rearmed)
		clock.Advance(BTPIdleAliveInterval) // the fake clock runs the re-arm inside Advance
	}()
	<-held
	cancel()
	receive(t, "the stage to end", result)
	receive(t, "the re-arm to end with the stage, the device still silent", rearmed)
}

// TestConsentEndsAfterTheReArm: the stage does not return before a re-arm in
// flight has (Fable read F6).
func TestConsentEndsAfterTheReArm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, _, _, tr := consentFlow(t, waitingConsent(nil))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan stageEnd, 1)
		go func() { result <- endOf(tr.askUserForConsent(ctx)) }()
		synctest.Wait()
		ai := f.currentArmInterval()
		ai.inflight.Add(1) // a re-arm in flight
		cancel()
		synctest.Wait()
		select {
		case r := <-result:
			t.Errorf("the stage ended (%s) with a re-arm in flight", r.result)
			ai.inflight.Done()
		default:
			ai.inflight.Done()
			<-result
		}
	})
}

// TestConsentOnBLE: on BLE the re-arm timer runs already; the consent wait
// rides on it, the fail-safe outlives a slow consent, and the timer keeps
// running after the stage, as BLE needs (Fable read F7).
func TestConsentOnBLE(t *testing.T) {
	t.Parallel()
	answer := make(chan bool)
	asked := make(chan struct{})
	wait := waitingConsent(answer)
	f, clock, dev, tr := consentFlowWith(t, gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}, true,
		func(ctx context.Context, info jcm.Info) (bool, error) {
			close(asked)
			return wait(ctx, info)
		})
	f.startArmInterval(context.Background())
	result := make(chan stageEnd, 1)
	go func() { result <- endOf(tr.askUserForConsent(t.Context())) }()
	// The stage holds the fail-safe and asks the host before the clock
	// moves: advancing it while the stage still arms races the stage.
	select {
	case <-asked:
	case r := <-result:
		t.Fatalf("the consent stage ended before it asked the host: %s (cause %v)", r.result, r.cause)
	}
	for range 6 {
		armed := len(dev.armed())
		clock.Advance(BTPIdleAliveInterval)
		eventually(t, "a periodic re-arm", func() bool { return len(dev.armed()) > armed })
	}
	if left := f.failSafeTimeLeft(); left <= 0 {
		t.Fatalf("the fail-safe ran out while the host decided (%v left)", left)
	}
	if r := answerConsent(t, answer, true, result); r != jcm.Success {
		t.Fatalf("consent: %s", r)
	}
	if !f.armIntervalRunning() {
		t.Fatal("the BLE re-arm timer ended with the consent")
	}
}
