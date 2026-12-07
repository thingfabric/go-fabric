// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package alarm_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/alarm"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// notifyingDevice is a host alarm whose source pushes its changes.
type notifyingDevice struct {
	*device
	cbs []func()
}

func (n *notifyingDevice) OnMatterValueChanged(cb func()) (unsubscribe func()) {
	n.cbs = append(n.cbs, cb)
	return func() { n.cbs = nil }
}

func (n *notifyingDevice) fire() {
	for _, cb := range slices.Clone(n.cbs) {
		cb()
	}
}

// TestOptionalForNamesTheOptionalBitsOfTheAttributes: each optional
// attribute sets its own bit, every other id is ignored.
func TestOptionalForNamesTheOptionalBitsOfTheAttributes(t *testing.T) {
	t.Parallel()

	if got := alarm.OptionalFor(nil); got != 0 {
		t.Errorf("OptionalFor(nil) = %v, want 0", got)
	}
	got := alarm.OptionalFor([]datatype.AttributeID{
		smokedef.AttrExpressedState, // mandatory: ignored
		smokedef.AttrDeviceMuted, smokedef.AttrInterconnectSmokeAlarm, smokedef.AttrInterconnectCoAlarm,
		smokedef.AttrContaminationState, smokedef.AttrSmokeSensitivityLevel, smokedef.AttrExpiryDate, smokedef.AttrUnmounted,
	})
	if got != everyOptional {
		t.Errorf("OptionalFor(all) = %v, want %v", got, everyOptional)
	}
	if got := alarm.OptionalFor([]datatype.AttributeID{smokedef.AttrExpiryDate, 0xFFFF}); got != alarm.OptionalExpiryDate {
		t.Errorf("OptionalFor(ExpiryDate, unknown) = %v, want ExpiryDate", got)
	}
}

// TestHostSetRefusesEveryAttribute: the state is the source's.
func TestHostSetRefusesEveryAttribute(t *testing.T) {
	t.Parallel()

	srv := newFull(t, &device{})
	if err := srv.SetAttributes(nil); err != nil {
		t.Errorf("SetAttributes(nil) = %v, want nil", err)
	}
	err := srv.SetAttributes(map[datatype.AttributeID]any{smokedef.AttrDeviceMuted: uint8(1)})
	if !errors.Is(err, specserver.ErrNotHeld) {
		t.Fatalf("SetAttributes = %v, want ErrNotHeld", err)
	}
	if !strings.Contains(err.Error(), "0x") {
		t.Errorf("error %q does not name the attribute", err)
	}
}

// TestHandleReplacesSelfTestRequest: a host handler replaces the server's
// busy check and the source's test, nil hands the command back, and a
// command the cluster does not accept is refused.
func TestHandleReplacesSelfTestRequest(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)
	d.set(func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateCritical })

	calls := 0
	if err := srv.Handle(smokedef.CmdSelfTestRequest, func(context.Context, any) (any, error) {
		calls++
		return nil, nil
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// Alarming would be BUSY on the server's own logic.
	if _, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil); err != nil || calls != 1 || d.selfTests != 0 {
		t.Errorf("host handler: err %v, calls %d, self-tests %d; want the handler only", err, calls, d.selfTests)
	}
	if err := srv.Handle(smokedef.CmdSelfTestRequest, nil); err != nil {
		t.Fatalf("Handle(nil): %v", err)
	}
	_, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil)
	if statusOf(t, err) != im.StatusBusy {
		t.Errorf("after nil: %v, want Busy", err)
	}
	if !strings.Contains(err.Error(), "while alarming or testing") {
		t.Errorf("busy message = %q", err.Error())
	}
	if err := srv.Handle(0x42, func(context.Context, any) (any, error) { return nil, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle(0x42) = %v, want ErrNotAccepted", err)
	}
}

// TestEmitServedAndUnservedEvents: an event of the EventList reaches the
// emitter, one outside it is ErrNotEmitted.
func TestEmitServedAndUnservedEvents(t *testing.T) {
	t.Parallel()

	srv, err := alarm.NewServer(alarm.Config{Source: &device{}, Features: smokedef.FeatureCoAlarm})
	if err != nil {
		t.Fatal(err)
	}
	// Without an emitter a served event is not emitted: the server is not
	// in the topology.
	if err := srv.EmitEvent(smokedef.EventLowBattery, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitEvent without an emitter = %v, want ErrNotMounted", err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(3)
	if err := srv.EmitEvent(smokedef.EventLowBattery, "data"); err != nil {
		t.Fatalf("Emit(LowBattery) = %v", err)
	}
	got := rec.take()
	if len(got) != 1 || got[0].endpoint != 3 || got[0].event != smokedef.EventLowBattery || got[0].data != "data" {
		t.Errorf("emitted %+v, want one LowBattery on endpoint 3", got)
	}
	// SmokeAlarm needs the SMOKE feature, which this server lacks.
	if err := srv.EmitEvent(smokedef.EventSmokeAlarm, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit(SmokeAlarm) = %v, want ErrNotEmitted", err)
	}
	if got := rec.take(); len(got) != 0 {
		t.Errorf("an unserved event was emitted: %v", ids(got))
	}
}

// TestSetBeforeWriteVetoesTheSensitivityWrite: the veto refuses a
// controller's write before the source takes it, and nil removes it.
func TestSetBeforeWriteVetoesTheSensitivityWrite(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)
	veto := errors.New("vetoed")
	var seenAttr uint32
	srv.SetBeforeWrite(func(_ context.Context, attrID datatype.AttributeID, _ any) error {
		seenAttr = uint32(attrID)
		return veto
	})
	before := srv.MatterDataVersion()
	// The level the device holds (High) reaches no veto (R2-P5-apispec-02).
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityHigh)); err != nil || seenAttr != 0 {
		t.Fatalf("a write of the held level: %v, veto heard 0x%X", err, seenAttr)
	}
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); !errors.Is(err, veto) {
		t.Fatalf("MatterWrite = %v, want the veto", err)
	}
	if datatype.AttributeID(seenAttr) != smokedef.AttrSmokeSensitivityLevel || len(d.written) != 0 || srv.MatterDataVersion() != before {
		t.Errorf("attr 0x%X, source saw %v, version moved %v; want a refusal with no effect",
			seenAttr, d.written, srv.MatterDataVersion() != before)
	}
	srv.SetBeforeWrite(nil)
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil {
		t.Errorf("MatterWrite after removing the veto = %v", err)
	}
}

// TestOnMatterValueChangedRefreshesThenNotifies: a source that pushes
// changes makes the server emit the events of the change before the
// subscriber's callback runs; a source that does not, or a nil callback,
// gives a no-op unsubscribe.
func TestOnMatterValueChangedRefreshesThenNotifies(t *testing.T) {
	t.Parallel()

	nd := &notifyingDevice{device: &device{}}
	srv, err := alarm.NewServer(alarm.Config{
		Source:   nd,
		Features: smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm,
		Optional: alarm.OptionalDeviceMuted,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)

	var atCallback []datatype.EventID
	notified := 0
	unsub := srv.OnMatterValueChanged(func() {
		notified++
		atCallback = ids(rec.take())
	})
	nd.set(func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateCritical })
	nd.fire()
	if notified != 1 {
		t.Fatalf("callback ran %d times, want 1", notified)
	}
	if !slices.Contains(atCallback, smokedef.EventSmokeAlarm) {
		t.Errorf("events at the callback = %v, want SmokeAlarm already emitted", atCallback)
	}
	unsub()
	nd.fire()
	if notified != 1 {
		t.Errorf("callback ran after unsubscribe")
	}

	if srv.OnMatterValueChanged(nil) == nil {
		t.Error("nil callback returned a nil unsubscribe")
	}
	srv.OnMatterValueChanged(nil)()

	// A source that pushes nothing never calls back.
	plain := newFull(t, &device{})
	called := false
	plain.OnMatterValueChanged(func() { called = true })()
	if called {
		t.Error("callback ran for a source without a notifier")
	}
}
