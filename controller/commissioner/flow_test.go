// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2024 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package commissioner

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
)

// failsafeDevice answers what the failsafe bookkeeping sends: a read of
// BasicCommissioningInfo and ArmFailSafe, whose expiries it records.
type failsafeDevice struct {
	info gencomm.BasicCommissioningInfo
	code gencomm.CommissioningErrorEnum

	mu   sync.Mutex
	arms []uint16
}

// commissioningInfoWithoutMaximum is a BasicCommissioningInfo that states the
// default fail-safe length alone.
type commissioningInfoWithoutMaximum struct{ expiry uint16 }

func (v commissioningInfoWithoutMaximum) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) {
	e.StartStruct(tag)
	e.PutUint(tlv.ContextTag(0), uint64(v.expiry))
	_ = e.EndContainer()
}

func (d *failsafeDevice) armed() []uint16 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.arms)
}

func encodeTLV(f func(e *tlv.Encoder)) []byte {
	e := tlv.NewEncoder()
	f(e)
	b, _ := e.Bytes()
	return b
}

// reportOf encodes a ReportData with one value on the root endpoint.
func reportOf(cluster datatype.ClusterID, attribute datatype.AttributeID, value spec.Encodable) []byte {
	return encodeTLV(func(e *tlv.Encoder) {
		e.StartStruct(tlv.AnonymousTag())
		e.StartArray(tlv.ContextTag(1))
		e.StartStruct(tlv.AnonymousTag())
		e.StartStruct(tlv.ContextTag(1))
		e.PutUint(tlv.ContextTag(0), 1)
		im.ConcreteAttributePath{Cluster: cluster, Attribute: attribute, HasEndpoint: true, HasCluster: true, HasAttribute: true}.MarshalTLV(e, tlv.ContextTag(1))
		value.EncodeTLV(e, tlv.ContextTag(2))
		_ = e.EndContainer()
		_ = e.EndContainer()
		_ = e.EndContainer()
		_ = e.EndContainer()
	})
}

func invokeResponseOf(path im.ConcreteCommandPath, fields spec.Encodable) []byte {
	return encodeTLV(func(e *tlv.Encoder) {
		im.InvokeResponse{Responses: []im.InvokeResponseEntry{{Path: path, HasResponse: true, Response: fields}}}.MarshalTLV(e, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v any) {
			v.(spec.Encodable).EncodeTLV(e, tag)
		})
	})
}

// decodeInvoke decodes an InvokeRequest's single command and its fields.
func decodeInvoke(payload []byte) (im.ConcreteCommandPath, spec.Node, error) {
	req, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(payload), func(_ im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
		return spec.ReadContainer(dec, el)
	})
	if err != nil || len(req.Invokes) != 1 {
		return im.ConcreteCommandPath{}, spec.Node{}, errors.New("not one command")
	}
	n, _ := req.Invokes[0].Fields.(spec.Node)
	return req.Invokes[0].Path.(im.ConcreteCommandPath), n, nil
}

func (d *failsafeDevice) handle(req imRequest) (opcode uint8, payload []byte, ok bool) {
	switch req.opcode {
	case im.OpcodeReadRequest:
		return im.OpcodeReportData, reportOf(gencomm.ClusterID, gencomm.AttrBasicCommissioningInfo, d.info), true
	case im.OpcodeInvokeRequest:
		path, fields, err := decodeInvoke(req.payload)
		if err != nil || path.Command != gencomm.CmdArmFailSafe {
			return 0, nil, false
		}
		var arm gencomm.ArmFailSafeRequest
		_ = arm.DecodeTLV(fields)
		d.mu.Lock()
		d.arms = append(d.arms, arm.ExpiryLengthSeconds)
		d.mu.Unlock()
		path.Command = gencomm.CmdArmFailSafeResponse
		return im.OpcodeInvokeResponse, invokeResponseOf(path, gencomm.ArmFailSafeResponse{ErrorCode: d.code}), true
	}
	return 0, nil, false
}

// newTestFlow is a flow over a scripted device on a fake clock.
func newTestFlow(t *testing.T, handle func(imRequest) (uint8, []byte, bool)) (*flow, *fakeClock) {
	t.Helper()
	return newLossyTestFlow(t, handle, nil)
}

// newLossyTestFlow is newTestFlow over a device that never receives the
// requests lose names (scriptedDevice.lose).
func newLossyTestFlow(t *testing.T, handle func(imRequest) (uint8, []byte, bool), lose func(imRequest) bool) (f *flow, clock *fakeClock) {
	t.Helper()
	return newPacedTestFlow(t, handle, lose, nil)
}

// newPacedTestFlow is newLossyTestFlow over a device that stated params, whose
// intervals pace the exchange's retransmissions to it.
func newPacedTestFlow(t *testing.T, handle func(imRequest) (uint8, []byte, bool), lose func(imRequest) bool, params *sessionparams.Parameters) (f *flow, clock *fakeClock) {
	t.Helper()
	clock = newFakeClock()
	dev := &scriptedDevice{session: 0x0101, inbox: make(chan []byte, 1024), stop: make(chan struct{}), handle: handle, lose: lose, params: params}
	defer func() { flowDevices.Store(f, dev) }()
	mgr, err := exchange.NewManager(&deviceConn{dev: dev}, exchange.Config{Version: versiontest.Profile(), Clock: clock, Rand: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	s := newScriptedSession(t, mgr, dev)
	go dev.run()
	t.Cleanup(func() { close(dev.stop) })
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	// The CA issues on a clock of its own: inside a synctest bubble
	// (runDriven's callers) the wall clock starts at 2000-01-01, and the CA's
	// back-dated notBefore would leave the Matter epoch.
	authority, err := ca.New(context.Background(), ca.Config{Clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := NewFabric(context.Background(), authority, FabricConfig{FabricID: 7, RootNodeID: 112233, VendorID: 0xFFF1, Label: "test"})
	if err != nil {
		t.Fatal(err)
	}
	c := &Commissioner{cfg: Context{Exchanges: mgr, Attestation: attestation.Unchecked(), Clock: clock, Rand: rand.Reader, Logger: discard()}, log: discard()}
	loc := DefaultRegulatoryLocation
	f = newFlow(c, interaction.Bind(interaction.SessionProvider(mgr, s), interaction.Config{Logger: discard()}), Options{Fabric: fabric, RegulatoryLocation: &loc, RegulatoryCountryCode: "XX"},
		fabric.AddressOf(0x55), s.AttestationChallenge(),
		func(context.Context, exchange.PeerAddress, bool) (*interaction.Interaction, error) { return nil, nil })
	return f, clock
}

// advanceStep is a step that moves the fake clock.
func advanceStep(clock *fakeClock, d time.Duration, n uint8) step {
	return step{number: n, sub: 1, name: "advance", run: func(context.Context) (stepResult, error) {
		clock.Advance(d)
		return stepSuccess, nil
	}}
}

// TestFlowRearmsBelowHalf: after a step with less than half the default
// failsafe left the failsafe is re-armed (ControllerCommissioningFlow.ts:441-454); with more it is not.
// The first arm reads BasicCommissioningInfo for the default and the
// cumulative budget (:893-909).
func TestFlowRearmsBelowHalf(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
	f, clock := newTestFlow(t, dev.handle)
	f.steps = []step{
		{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
		advanceStep(clock, 29*time.Second, 8),  // 31 s left: no re-arm
		advanceStep(clock, 2*time.Second, 9),   // 29 s left: re-arm
		advanceStep(clock, 20*time.Second, 10), // 40 s left: no re-arm
	}
	if err := f.execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := dev.armed(); !slices.Equal(got, []uint16{60, 60}) {
		t.Fatalf("ArmFailSafe expiries %v, want [60 60]", got)
	}
	if f.defaultFailSafe != time.Minute || f.lastBreadcrumb != 1 {
		t.Fatalf("default %v breadcrumb %d", f.defaultFailSafe, f.lastBreadcrumb)
	}
	// The requested length is capped by the cumulative maximum (ControllerCommissioningFlow.ts:911-916).
	if _, err := f.armFailsafe(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := dev.armed(); got[len(got)-1] != 900 {
		t.Fatalf("capped arm %v", got)
	}
}

// TestFlowRefusesAnInfoWithoutTheMaximum: a BasicCommissioningInfo without
// MaxCumulativeFailsafeSeconds ends the step. Read as 0 it would cap the length to
// 0, and an ArmFailSafe of 0 seconds ends the fail-safe instead of arming it.
func TestFlowRefusesAnInfoWithoutTheMaximum(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{}
	f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
		if req.opcode == im.OpcodeReadRequest {
			return im.OpcodeReportData, reportOf(gencomm.ClusterID, gencomm.AttrBasicCommissioningInfo, commissioningInfoWithoutMaximum{expiry: 60}), true
		}
		return dev.handle(req)
	})
	if _, err := f.armFailsafe(context.Background(), 0); !errors.Is(err, errUnexpectedResponse) || !strings.Contains(err.Error(), "MaxCumulativeFailsafeSeconds") {
		t.Errorf("error %v, want the missing field refused", err)
	}
	if got := dev.armed(); len(got) != 0 {
		t.Errorf("ArmFailSafe expiries %v, want none", got)
	}
}

// TestFlowCumulativeTimeout: past the maximum cumulative failsafe a step's
// success is a CommissioningTimeoutError (ControllerCommissioningFlow.ts:430-439), and the failsafe is
// disarmed (:477).
func TestFlowCumulativeTimeout(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 100}}
	f, clock := newTestFlow(t, dev.handle)
	ran := false
	f.steps = []step{
		{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
		advanceStep(clock, 101*time.Second, 8),
		{number: 9, sub: 1, name: "never", run: func(context.Context) (stepResult, error) { ran = true; return stepSuccess, nil }},
	}
	err := f.execute(context.Background())
	if !errors.Is(err, ErrCommissioningTimeout) || !errors.Is(err, ErrCommissioning) || err.Error() != "commissioner: Commissioning time exceeds the maximum timeframe of 100s" {
		t.Fatalf("error %v", err)
	}
	if ran || !slices.Equal(dev.armed(), []uint16{60, 0}) || !f.failSafeEnd.IsZero() {
		t.Fatalf("ran %v, arms %v", ran, dev.armed())
	}
}

// TestFlowErrorClasses: a CommissioningError disarms and is returned as
// is; an IM status error disarms and is repacked as a CommissioningError;
// any other error disarms and is returned as is (ControllerCommissioningFlow.ts:468-493
// at 2fc8945be, #4928); a recoverable error is logged and the next step
// runs (:459-466); Stop ends the loop (:425-427).
func TestFlowErrorClasses(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	status := &interaction.StatusError{Status: contract.StatusFailure}
	rows := []struct {
		name   string
		err    error
		check  func(error) bool
		disarm bool
	}{
		{"commissioning error", newError(ErrDeviceAlreadyCommissionedToThisFabric, "x", nil), func(e error) bool { return errors.Is(e, ErrDeviceAlreadyCommissionedToThisFabric) }, true},
		{"status error", status, func(e error) bool {
			var ce *CommissioningError
			return errors.As(e, &ce) && ce.Kind == ErrCommissioning && errors.Is(e, status) //nolint:errorlint // the identity of the kind
		}, true},
		{"other error", boom, func(e error) bool { return e == boom }, true}, //nolint:errorlint // returned as is
	}
	for _, r := range rows {
		dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
		f, _ := newTestFlow(t, dev.handle)
		f.steps = []step{
			{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
			{number: 8, sub: 1, name: "fail", run: func(context.Context) (stepResult, error) { return 0, r.err }},
		}
		err := f.execute(context.Background())
		want := []uint16{60}
		if r.disarm {
			want = append(want, 0)
		}
		if !r.check(err) || !slices.Equal(dev.armed(), want) {
			t.Errorf("%s: error %v, arms %v", r.name, err, dev.armed())
		}
	}

	dev := &failsafeDevice{}
	f, _ := newTestFlow(t, dev.handle)
	var order []int
	f.steps = []step{
		{number: 10, sub: 2, name: "recoverable", run: func(context.Context) (stepResult, error) {
			order = append(order, 10)
			return 0, newError(errRecoverable, "continue", nil)
		}},
		{number: 18, sub: 1, name: "reconnect", run: func(context.Context) (stepResult, error) { order = append(order, 18); return stepStop, nil }},
		{number: 20, sub: 1, name: "complete", run: func(context.Context) (stepResult, error) { order = append(order, 20); return stepSuccess, nil }},
		{number: 98, sub: 1, name: "label", run: func(context.Context) (stepResult, error) {
			order = append(order, 98)
			return 0, newError(errRecoverable, "label", nil)
		}},
	}
	if err := f.execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []int{10, 18}) || len(dev.armed()) != 0 {
		t.Fatalf("order %v, arms %v", order, dev.armed())
	}
}

// TestFlowResetsFailsafeAfterContextEnded: a step that fails because the
// caller's context ended still expires the fail-safe on the device —
// matter.js's expiry is sent with a signal of its own, not the caller's
// (expiryWait, ControllerCommissioningFlow.ts:1164, :1188 at 2fc8945be).
// Sent on the caller's context the reset would fail with "context
// canceled" and the device would keep its fail-safe. Such a step is the
// caller's cancel: the expiry is still sent, and the cancel is what returns
// (`throw asError(cancel.reason)`, ControllerCommissioningFlow.ts:477-487
// at 2fc8945be).
func TestFlowResetsFailsafeAfterContextEnded(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
	f, _ := newTestFlow(t, dev.handle)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.steps = []step{
		{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
		{number: 18, sub: 1, name: "reconnect", run: func(ctx context.Context) (stepResult, error) {
			cancel()
			return 0, newError(ErrOperativeConnectionFailed, "Operative reconnection with device failed", ctx.Err())
		}},
	}
	err := f.execute(ctx)
	if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60, 0}) { //nolint:errorlint // the cancel's reason itself
		t.Fatalf("error %v, arms %v, want context.Canceled and the reset (0) after the ended context", err, dev.armed())
	}
}

// abortStep is a step during which the caller gives the commissioning up:
// it ends the caller's context and returns that context's error bare, as a
// step's read or invoke does.
func abortStep(n uint8, end context.CancelFunc) step {
	return step{number: n, sub: 1, name: "abort", run: func(ctx context.Context) (stepResult, error) {
		end()
		<-ctx.Done()
		return 0, ctx.Err()
	}}
}

// TestFlowDisarmsFailsafeWhenCallerAborts: a commissioning whose context
// ends — cancelled or past its deadline — expires the fail-safe it armed,
// on a context of its own, and returns the cancel's reason — matter.js
// ControllerCommissioningFlow.ts:477-487 at 2fc8945be; the expiry is
// bounded by canceledExpiryWait from the cancel (:1166-1173) and a failure
// of it is only logged (:1192-1197).
func TestFlowDisarmsFailsafeWhenCallerAborts(t *testing.T) {
	t.Parallel()
	info := gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}
	arm := func(f *flow) step {
		return step{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }}
	}

	t.Run("before the flow arms, the fail-safe armed with the PASE session is expired", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		f, _ := newTestFlow(t, dev.handle)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.steps = []step{abortStep(0, cancel), arm(f)}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{0}) || f.failsafeMayBeArmed() { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [0]", err, dev.armed())
		}
	})

	t.Run("after the fail-safe is armed it is expired once", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		f, _ := newTestFlow(t, dev.handle)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.steps = []step{arm(f), abortStep(8, cancel)}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60, 0}) || !f.failSafeEnd.IsZero() { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [60 0]", err, dev.armed())
		}
	})

	t.Run("a deadline that passes is an abort too", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		f, _ := newTestFlow(t, dev.handle)
		// The deadline passes in the step, not after a wall-clock budget the
		// arming before it may use up on a slow host.
		ctx := newStepDeadline()
		f.steps = []step{arm(f), abortStep(8, ctx.expire)}
		err := f.execute(ctx)
		if err != context.DeadlineExceeded || !slices.Equal(dev.armed(), []uint16{60, 0}) { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.DeadlineExceeded and ArmFailSafe [60 0]", err, dev.armed())
		}
	})

	t.Run("a cancel after CommissioningComplete was started reaches no later step", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
			if req.opcode == im.OpcodeInvokeRequest {
				if path, _, err := decodeInvoke(req.payload); err == nil && path.Command == gencomm.CmdCommissioningComplete {
					path.Command = gencomm.CmdCommissioningCompleteResponse
					return im.OpcodeInvokeResponse, invokeResponseOf(path, gencomm.CommissioningCompleteResponse{}), true
				}
			}
			return dev.handle(req)
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The commit cut-off (ControllerCommissioningFlow.ts:2176, #requestAbort :557-559): the step after
		// it runs on a context the cancel does not end.
		var stepErr error
		f.steps = []step{arm(f), {number: 20, sub: 1, name: "complete", run: f.completeCommissioning}, {number: 98, sub: 1, name: "after", run: func(ctx context.Context) (stepResult, error) {
			cancel()
			stepErr = ctx.Err()
			return stepSuccess, nil
		}}}
		err := f.execute(ctx)
		if err != nil || stepErr != nil || !slices.Equal(dev.armed(), []uint16{60}) {
			t.Fatalf("error %v, the step's context %v, arms %v, want nil, nil and ArmFailSafe [60]", err, stepErr, dev.armed())
		}
	})

	t.Run("on a closed session nothing is sent", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		f, _ := newTestFlow(t, dev.handle)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.steps = []step{arm(f), {number: 8, sub: 1, name: "close and abort", run: func(ctx context.Context) (stepResult, error) {
			f.interaction().Session().Close()
			cancel()
			return 0, ctx.Err()
		}}}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60}) { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [60]", err, dev.armed())
		}
	})

	t.Run("a disarm that fails is logged and the abort is what returns", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The device takes ArmFailSafe(0) and never answers it.
			dev := &failsafeDevice{info: info}
			var silent atomic.Int32
			f, clock := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
				if req.opcode == im.OpcodeInvokeRequest {
					if _, fields, err := decodeInvoke(req.payload); err == nil {
						var arm gencomm.ArmFailSafeRequest
						if arm.DecodeTLV(fields) == nil && arm.ExpiryLengthSeconds == 0 {
							silent.Add(1)
							return 0, nil, false
						}
					}
				}
				return dev.handle(req)
			})
			var logged syncBuffer
			f.log = slog.New(slog.NewTextHandler(&logged, nil))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var canceledAt time.Time
			f.steps = []step{arm(f), abortStep(8, func() { canceledAt = clock.Now(); cancel() })}
			end, err := runDriven(t, clock, func() error { return f.execute(ctx) })
			if err != context.Canceled || silent.Load() != 1 { //nolint:errorlint // returned as is
				t.Fatalf("error %v, ArmFailSafe(0) sent %d times, want context.Canceled and once", err, silent.Load())
			}
			if waited := end.Sub(canceledAt); waited >= canceledExpiryWait+time.Second {
				t.Fatalf("the expiry waited %v after the cancel, want less than %v (CommissioningCancelTest.ts: settled in less than 3 s)", waited, canceledExpiryWait+time.Second)
			}
			if !strings.Contains(logged.String(), "matter.controller.commissioning.reset_failsafe_failed") {
				t.Fatalf("the failed disarm is not logged: %q", logged.String())
			}
			if f.failSafeEnd.IsZero() {
				t.Fatal("the fail-safe counts as disarmed although the device never confirmed")
			}
		})
	})
}

// armRequest is the expiry of the ArmFailSafe req carries; false when req
// is anything else.
func armRequest(req imRequest) (uint16, bool) {
	if req.opcode != im.OpcodeInvokeRequest {
		return 0, false
	}
	path, fields, err := decodeInvoke(req.payload)
	if err != nil || path.Cluster != gencomm.ClusterID || path.Command != gencomm.CmdArmFailSafe {
		return 0, false
	}
	var arm gencomm.ArmFailSafeRequest
	if arm.DecodeTLV(fields) != nil {
		return 0, false
	}
	return arm.ExpiryLengthSeconds, true
}

// TestFlowDisarmsFailsafeStartedNotAnswered: the disarm after an abort is owed from the
// moment the flow starts an ArmFailSafe on the commissioning session, not from the
// device's answer — a request under way may have armed the device, and the flow cannot
// know. connectedhomeip's cancel branch sends its ArmFailSafe(0) whatever
// stage was cancelled (src/controller/CHIPDeviceController.cpp:2302-2330
// at 043d5633; a failed stage goes to kCleanup whatever it was,
// src/controller/AutoCommissioner.cpp:477-480); here it is owed from the
// PASE session on, as in matter.js (#failSafeMayBeArmed,
// ControllerCommissioningFlow.ts:354-355). A device without a fail-safe
// answers ArmFailSafe(0) with success and no effect (matter.js
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:97-99
// at 2fc8945be).
func TestFlowDisarmsFailsafeStartedNotAnswered(t *testing.T) {
	t.Parallel()
	info := gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}
	arm := func(f *flow) step {
		return step{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }}
	}
	// unanswered is a device that takes the nth ArmFailSafe with an expiry
	// — it arms — and never answers it; the caller gives up at that
	// moment.
	unanswered := func(dev *failsafeDevice, n int, giveUp context.CancelFunc) func(imRequest) (uint8, []byte, bool) {
		var seen atomic.Int32
		return func(req imRequest) (uint8, []byte, bool) {
			if expiry, ok := armRequest(req); ok && expiry != 0 && int(seen.Add(1)) == n {
				dev.mu.Lock()
				dev.arms = append(dev.arms, expiry)
				dev.mu.Unlock()
				giveUp()
				return 0, nil, false
			}
			return dev.handle(req)
		}
	}

	t.Run("the first ArmFailSafe in flight, the device armed", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f, _ := newTestFlow(t, unanswered(dev, 1, cancel))
		f.steps = []step{arm(f)}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60, 0}) { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [60 0]: the device armed and was left armed", err, dev.armed())
		}
		if !f.failSafeEnd.IsZero() || f.failsafeMayBeArmed() {
			t.Fatalf("after the confirmed disarm the flow still counts a fail-safe: end %v", f.failSafeEnd)
		}
	})

	t.Run("the first ArmFailSafe in flight, the device never received it", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var lost atomic.Int32
		f, _ := newLossyTestFlow(t, dev.handle, func(req imRequest) bool {
			if expiry, ok := armRequest(req); ok && expiry != 0 {
				lost.Add(1)
				cancel()
				return true
			}
			return false
		})
		f.steps = []step{arm(f)}
		err := f.execute(ctx)
		// The flow cannot tell this from the case above: one disarm, which
		// the device answers with success and no effect.
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{0}) || lost.Load() != 1 { //nolint:errorlint // returned as is
			t.Fatalf("error %v, the device saw %v after %d lost ArmFailSafe, want context.Canceled, [0] and 1", err, dev.armed(), lost.Load())
		}
	})

	t.Run("the read before the first ArmFailSafe in flight: the disarm alone", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Step 7.1 reads BasicCommissioningInfo before it arms.
		f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
			if req.opcode == im.OpcodeReadRequest {
				cancel()
				return 0, nil, false
			}
			return dev.handle(req)
		})
		f.steps = []step{arm(f)}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{0}) || f.failsafeMayBeArmed() { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [0]: no arm, the PASE session's fail-safe expired", err, dev.armed())
		}
	})

	t.Run("a re-arm in flight", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f, clock := newTestFlow(t, unanswered(dev, 2, cancel))
		// 29 s left after the second step: its bookkeeping re-arms.
		f.steps = []step{arm(f), advanceStep(clock, 31*time.Second, 8)}
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60, 60, 0}) || !f.failSafeEnd.IsZero() { //nolint:errorlint // returned as is
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [60 60 0]", err, dev.armed())
		}
	})

	t.Run("the disarm of an unanswered first ArmFailSafe failing", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The device takes both and answers neither.
			dev := &failsafeDevice{info: info}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := unanswered(dev, 1, cancel)
			var disarms atomic.Int32
			var disarmAt atomic.Int64
			var clock *fakeClock
			var f *flow
			f, clock = newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
				if expiry, ok := armRequest(req); ok && expiry == 0 {
					if disarms.Add(1) == 1 {
						disarmAt.Store(clock.Now().UnixNano())
					}
					return 0, nil, false
				}
				return first(req)
			})
			var logged syncBuffer
			f.log = slog.New(slog.NewTextHandler(&logged, nil))
			f.steps = []step{arm(f)}
			end, err := runDriven(t, clock, func() error { return f.execute(ctx) })
			if err != context.Canceled || disarms.Load() != 1 { //nolint:errorlint // returned as is
				t.Fatalf("error %v, ArmFailSafe(0) sent %d times, want context.Canceled and once", err, disarms.Load())
			}
			if waited := end.Sub(time.Unix(0, disarmAt.Load())); waited >= canceledExpiryWait+time.Second {
				t.Fatalf("the expiry waited %v, want less than %v from the cancel (CommissioningCancelTest.ts: settled in less than 3 s)", waited, canceledExpiryWait+time.Second)
			}
			if !strings.Contains(logged.String(), "matter.controller.commissioning.reset_failsafe_failed") {
				t.Fatalf("the failed disarm is not logged: %q", logged.String())
			}
			if !f.failsafeMayBeArmed() {
				t.Fatal("the fail-safe counts as disarmed although the device never confirmed")
			}
		})
	})
}

// TestFlowReconnectAbort: the
// caller's context ending in the Reconnect step — the flow's longest wait —
// is the cancel it is in any other step, although the step wraps the
// transition's error in ErrOperativeConnectionFailed: the expiry is bounded
// by canceledExpiryWait from the cancel, skipped on a closed session, and
// the cancel's reason is returned, not the step's error
// (ControllerCommissioningFlow.ts:477-487 at 2fc8945be). An error that only
// looks like the context's, on a context that has not ended, stays the
// step's failure.
func TestFlowReconnectAbort(t *testing.T) {
	t.Parallel()
	info := gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}
	// rig is a flow of step 7.1 and the real step 18.1 whose transition
	// is the operational connection's wait: it returns what transition
	// does. logged takes the flow's log.
	rig := func(t *testing.T, handle func(imRequest) (uint8, []byte, bool), transition func(ctx context.Context, f *flow) error) (*flow, *syncBuffer) {
		t.Helper()
		f, _ := newTestFlow(t, handle)
		logged := &syncBuffer{}
		f.log = slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
		f.transition = func(ctx context.Context, _ exchange.PeerAddress, _ bool) (*interaction.Interaction, error) {
			return nil, transition(ctx, f)
		}
		f.steps = []step{
			{number: 7, sub: 1, name: "arm", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
			{number: 18, sub: 1, name: "Reconnect", run: f.reconnectWithDevice},
		}
		return f, logged
	}
	// waitForContext is peer.Peer.Connect giving the wait up with the
	// caller's context: that context's error, bare (peer.waitFor).
	waitForContext := func(ctx context.Context, _ *flow) error {
		<-ctx.Done()
		return ctx.Err()
	}

	t.Run("the cancel's reason is returned, not the step's error", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f, logged := rig(t, dev.handle, func(ctx context.Context, f *flow) error {
			cancel()
			return waitForContext(ctx, f)
		})
		err := f.execute(ctx)
		if err != context.Canceled { //nolint:errorlint // the reason itself
			t.Fatalf("error %#v, want context.Canceled", err)
		}
		// The first arm, the extension for the CASE reconnect (320 s,
		// TestEnsureFailsafeTimerFor), the disarm.
		if got := dev.armed(); !slices.Equal(got, []uint16{60, 320, 0}) || f.failsafeMayBeArmed() {
			t.Fatalf("arms %v, want [60 320 0]", got)
		}
		if l := logged.String(); !strings.Contains(l, "matter.controller.commissioning.aborted") || strings.Contains(l, "matter.controller.commissioning.step_failed") {
			t.Fatalf("the abort is logged as a failed step: %q", l)
		}
	})

	t.Run("a deadline that passes in the step", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		// The deadline passes as the reconnect's wait begins, not after a
		// wall-clock budget the arming before it may use up on a slow host.
		ctx := newStepDeadline()
		f, logged := rig(t, dev.handle, func(c context.Context, f *flow) error {
			ctx.expire()
			return waitForContext(c, f)
		})
		err := f.execute(ctx)
		if err != context.DeadlineExceeded || !slices.Equal(dev.armed(), []uint16{60, 320, 0}) { //nolint:errorlint // the reason itself
			t.Fatalf("error %v, arms %v, want context.DeadlineExceeded and [60 320 0]", err, dev.armed())
		}
		if l := logged.String(); !strings.Contains(l, "matter.controller.commissioning.aborted") {
			t.Fatalf("the abort is not logged: %q", l)
		}
	})

	t.Run("the expiry is bounded from the cancel", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The device takes ArmFailSafe(0) and never answers it.
			dev := &failsafeDevice{info: info}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var disarms atomic.Int32
			var canceledAt time.Time
			var clock *fakeClock
			f, logged := rig(t, func(req imRequest) (uint8, []byte, bool) {
				if expiry, ok := armRequest(req); ok && expiry == 0 {
					disarms.Add(1)
					return 0, nil, false
				}
				return dev.handle(req)
			}, func(ctx context.Context, f *flow) error {
				canceledAt = f.now()
				cancel()
				return waitForContext(ctx, f)
			})
			clock = f.c.cfg.Clock.(*fakeClock)
			end, err := runDriven(t, clock, func() error { return f.execute(ctx) })
			if err != context.Canceled || disarms.Load() != 1 { //nolint:errorlint // the reason itself
				t.Fatalf("error %v, ArmFailSafe(0) sent %d times, want context.Canceled and once", err, disarms.Load())
			}
			if waited := end.Sub(canceledAt); waited >= canceledExpiryWait+time.Second {
				t.Fatalf("the expiry waited %v after the cancel, want less than %v (CommissioningCancelTest.ts: settled in less than 3 s)", waited, canceledExpiryWait+time.Second)
			}
			if !strings.Contains(logged.String(), "matter.controller.commissioning.reset_failsafe_failed") {
				t.Fatalf("the failed disarm is not logged: %q", logged.String())
			}
		})
	})

	t.Run("on a closed session nothing is sent", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// A device without concurrent connection: the transition closes
		// the commissioning session before it connects
		// (Commissioner.transitionToCase).
		f, logged := rig(t, dev.handle, func(ctx context.Context, f *flow) error {
			f.interaction().Session().Close()
			cancel()
			return waitForContext(ctx, f)
		})
		concurrent := false
		f.data.supportsConcurrentConnection = &concurrent
		err := f.execute(ctx)
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60}) { //nolint:errorlint // the reason itself
			t.Fatalf("error %v, arms %v, want context.Canceled and ArmFailSafe [60]", err, dev.armed())
		}
		l := logged.String()
		if strings.Contains(l, "matter.controller.commissioning.reset_failsafe_failed") {
			t.Fatalf("a disarm was attempted on the closed session: %q", l)
		}
		if !strings.Contains(l, "matter.controller.commissioning.abort_disarm_skipped") {
			t.Fatalf("the skipped disarm is not logged: %q", l)
		}
	})

	t.Run("an error that looks like the context's on a live context is the step's failure", func(t *testing.T) {
		t.Parallel()
		// A wait of the connection's own that ran out: not the caller's.
		dev := &failsafeDevice{info: info}
		f, logged := rig(t, dev.handle, func(context.Context, *flow) error {
			return fmt.Errorf("case: %w", context.DeadlineExceeded)
		})
		err := f.execute(context.Background())
		if !errors.Is(err, ErrOperativeConnectionFailed) || !slices.Equal(dev.armed(), []uint16{60, 320, 0}) {
			t.Fatalf("error %v, arms %v, want ErrOperativeConnectionFailed and the reset [60 320 0]", err, dev.armed())
		}
		if l := logged.String(); strings.Contains(l, "matter.controller.commissioning.aborted") || !strings.Contains(l, "matter.controller.commissioning.step_failed") {
			t.Fatalf("a failed step on a live context is logged as an abort: %q", l)
		}
	})

	t.Run("a failure of the step's own beside an ended context returns the cancel", func(t *testing.T) {
		t.Parallel()
		dev := &failsafeDevice{info: info}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f, logged := rig(t, dev.handle, func(context.Context, *flow) error {
			cancel()
			return errors.New("peer: unreachable")
		})
		err := f.execute(ctx)
		// matter.js: the signal is aborted when the step fails, whatever the
		// error (ControllerCommissioningFlow.ts:458), and the cancel is what returns (:479-487).
		if err != context.Canceled || !slices.Equal(dev.armed(), []uint16{60, 320, 0}) { //nolint:errorlint // the reason itself
			t.Fatalf("error %v, arms %v, want context.Canceled and the reset [60 320 0]", err, dev.armed())
		}
		if l := logged.String(); !strings.Contains(l, "matter.controller.commissioning.aborted") || strings.Contains(l, "matter.controller.commissioning.step_failed") {
			t.Fatalf("the cancel is not logged as one: %q", l)
		}
	})
}

// syncBuffer is a log sink the flow and its timers may write beside each
// other.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestEnsureFailsafeTimerFor: the failsafe must outlive the response wait
// plus the margin; with less left it re-arms for at least the default
// (ControllerCommissioningFlow.ts:941-1001).
func TestEnsureFailsafeTimerFor(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
	f, _ := newTestFlow(t, dev.handle)
	ctx := context.Background()
	if _, err := f.armFailsafe(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.ensureFailsafeTimerFor(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := dev.armed(); len(got) != 1 {
		t.Fatalf("a 60 s failsafe re-armed for a 5 s wait: %v", got)
	}
	if err := f.ensureFailsafeTimerFor(ctx, CASEReconnectTimeout); err != nil {
		t.Fatal(err)
	}
	// min(maximum response time, 5 min + 10 s) + 10 s = 320 s.
	if got := dev.armed(); len(got) != 2 || got[1] != 320 {
		t.Fatalf("arms %v, want a re-arm for 320 s", got)
	}
	dev.code = gencomm.CommissioningErrorBusyWithOtherAdmin
	_, err := f.armFailsafe(ctx, 0)
	if !errors.Is(err, ErrCommissioning) || err.Error() != `commissioner: Commission error for "armFailSafe": BusyWithOtherAdmin (4)` {
		t.Fatalf("ArmFailSafe error %v", err)
	}
}

// stepDeadline is a context whose deadline passes when the test says so:
// Done closes and Err is context.DeadlineExceeded, as a timer's would be.
// A context derived from it is cancelled with that error.
type stepDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newStepDeadline() *stepDeadline {
	return &stepDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (d *stepDeadline) expire() { d.once.Do(func() { close(d.done) }) }

func (d *stepDeadline) Done() <-chan struct{} { return d.done }

func (d *stepDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// runDriven runs run and moves clock forward only while everything of the
// bubble waits — the flow, the scripted device and the manager durably
// blocked (synctest.Wait) — and then to the earliest armed deadline and
// no further (clocktest.Fake.AdvanceToNext). The flow's waits — the
// exchange's response timeout, the expiry's canceledExpiryWait — run on
// clock, so the time it returns is the flow's own: a goroutine the
// scheduler stalls stalls the clock with it. It returns clock's time at
// run's return and run's error, and fails the test when everything waits
// and nothing is armed. It runs inside the synctest.Test bubble that built
// the flow (newTestFlow), so the scripted device and the manager belong to
// it.
func runDriven(t *testing.T, clock *fakeClock, run func() error) (time.Time, error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	for {
		synctest.Wait()
		select {
		case err := <-done:
			return clock.Now(), err
		default:
		}
		if _, ok := clock.AdvanceToNext(); !ok {
			t.Fatal("the flow waits and no timer is armed")
		}
	}
}
