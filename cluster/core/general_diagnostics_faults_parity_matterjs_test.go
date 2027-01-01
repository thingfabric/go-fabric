// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// faultHost is a host's fault port with matter.js's convenience methods:
// register appends a fault not yet active, clear removes one
// (GeneralDiagnosticsServer.ts registerHardwareFault, clearHardwareFault
// and their radio and network siblings, :307-399 at 2fc8945be), each
// followed by the notification a host fires after a change.
type faultHost struct {
	mu     sync.Mutex
	faults contract.Faults
	cbs    []func(context.Context)
	// underLock fires the callbacks while mu is held, the lock
	// MatterActiveFaults takes; onSubscribe fires a callback at once.
	underLock, onSubscribe bool
}

func (h *faultHost) MatterActiveFaults(context.Context) contract.Faults {
	h.mu.Lock()
	defer h.mu.Unlock()
	return contract.Faults{Hardware: slices.Clone(h.faults.Hardware), Radio: slices.Clone(h.faults.Radio), Network: slices.Clone(h.faults.Network)}
}

func (h *faultHost) OnMatterValueChanged(cb func(context.Context)) func() {
	h.mu.Lock()
	h.cbs = append(h.cbs, cb)
	n := len(h.cbs) - 1
	h.mu.Unlock()
	if h.onSubscribe {
		cb(context.Background())
	}
	return func() {
		h.mu.Lock()
		h.cbs[n] = nil
		h.mu.Unlock()
	}
}

// change edits one list and notifies.
func (h *faultHost) change(edit func(f *contract.Faults)) {
	h.mu.Lock()
	edit(&h.faults)
	cbs := slices.Clone(h.cbs)
	if h.underLock {
		defer h.mu.Unlock()
	} else {
		h.mu.Unlock()
	}
	for _, cb := range cbs {
		if cb != nil {
			cb(context.Background())
		}
	}
}

// changeAndSettle edits the host's faults, notifies and waits for the
// server's re-read.
func changeAndSettle(t *testing.T, g *GeneralDiagnostics, h *faultHost, edit func(f *contract.Faults)) {
	t.Helper()
	h.change(edit)
	settle(t, g)
}

// settle waits until the server's worker read every notification through.
func settle(t *testing.T, g *GeneralDiagnostics) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		g.mu.RLock()
		w := g.faultsWorker
		g.mu.RUnlock()
		if w == nil || (w.pending.Load() == 0 && len(w.signal) == 0) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the fault worker did not settle")
		}
		runtime.Gosched()
	}
}

func register(list *[]uint8, v uint8) {
	if !slices.Contains(*list, v) {
		*list = append(*list, v)
	}
}

func clearFault(list *[]uint8, v uint8) {
	*list = slices.DeleteFunc(slices.Clone(*list), func(x uint8) bool { return x == v })
}

// faultEvents records the change events.
type faultEvents struct {
	mu   sync.Mutex
	seen []faultEmitted
}

type faultEmitted struct {
	event             string
	current, previous []uint8
}

func toU8[E ~uint8](in []E) []uint8 {
	out := make([]uint8, len(in))
	for i, v := range in {
		out[i] = uint8(v)
	}
	return out
}

func (e *faultEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, pri contract.EventPriority) {
	if clusterID != gendiagClusterID || pri != contract.EventPriorityCritical {
		return
	}
	var rec faultEmitted
	switch d := data.(type) {
	case gendiagdef.HardwareFaultChangeEvent:
		rec = faultEmitted{"hardware", toU8(d.Current), toU8(d.Previous)}
	case gendiagdef.RadioFaultChangeEvent:
		rec = faultEmitted{"radio", toU8(d.Current), toU8(d.Previous)}
	case gendiagdef.NetworkFaultChangeEvent:
		rec = faultEmitted{"network", toU8(d.Current), toU8(d.Previous)}
	default:
		return
	}
	_ = event
	e.mu.Lock()
	e.seen = append(e.seen, rec)
	e.mu.Unlock()
}

func (e *faultEvents) take() []faultEmitted {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.seen
	e.seen = nil
	return out
}

// newFaultDevice is the test's createFaultDevice (GeneralDiagnosticsServerTest.ts:421-436): the three
// lists enabled and empty, the change events recorded.
func newFaultDevice(t *testing.T) (*GeneralDiagnostics, *faultHost, *faultEvents) {
	t.Helper()
	host := &faultHost{}
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Faults: host}))
	events := &faultEvents{}
	g.SetMatterEventEmitter(events)
	return g, host, events
}

func readFaults(t *testing.T, g *GeneralDiagnostics, attr datatype.AttributeID) []uint8 {
	t.Helper()
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("attribute 0x%04X not served", attr)
	}
	l, _ := v.(faultList)
	return []uint8(l)
}

func wantEmitted(t *testing.T, got, want []faultEmitted) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events %+v, want %+v", got, want)
	}
}

// TestGeneralDiagnosticsFaultsParityMatterJS ports the five "faults"
// cases of matter.js packages/node/test/behaviors/general-diagnostics/
// GeneralDiagnosticsServerTest.ts at 2fc8945be (:420-534) by meaning: the
// host's register and clear become a FaultSource notification, and each
// change of a list emits one change event with the current and the
// previous list.
func TestGeneralDiagnosticsFaultsParityMatterJS(t *testing.T) {
	t.Parallel()
	const (
		hwRadio, hwSensor        = uint8(gendiagdef.HardwareFaultRadio), uint8(gendiagdef.HardwareFaultSensor)
		wifiFault, threadFault   = uint8(gendiagdef.RadioFaultWiFiFault), uint8(gendiagdef.RadioFaultThreadFault)
		jammed, connectionFailed = uint8(gendiagdef.NetworkFaultNetworkJammed), uint8(gendiagdef.NetworkFaultConnectionFailed)
	)

	// GeneralDiagnosticsServerTest.ts:442-464.
	t.Run("registers and clears hardware faults with one event per change", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Hardware, hwRadio) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Hardware, hwSensor) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { clearFault(&f.Hardware, hwRadio) })
		if got := readFaults(t, g, gendiagAttrActiveHardwareFaults); !slices.Equal(got, []uint8{hwSensor}) {
			t.Fatalf("ActiveHardwareFaults %v", got)
		}
		wantEmitted(t, events.take(), []faultEmitted{
			{"hardware", []uint8{hwRadio}, []uint8{}},
			{"hardware", []uint8{hwRadio, hwSensor}, []uint8{hwRadio}},
			{"hardware", []uint8{hwSensor}, []uint8{hwRadio, hwSensor}},
		})
	})

	// GeneralDiagnosticsServerTest.ts:466-478.
	t.Run("registers and clears radio faults with one event per change", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Radio, wifiFault) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { clearFault(&f.Radio, wifiFault) })
		if got := readFaults(t, g, gendiagAttrActiveRadioFaults); len(got) != 0 {
			t.Fatalf("ActiveRadioFaults %v", got)
		}
		wantEmitted(t, events.take(), []faultEmitted{
			{"radio", []uint8{wifiFault}, []uint8{}},
			{"radio", []uint8{}, []uint8{wifiFault}},
		})
	})

	// GeneralDiagnosticsServerTest.ts:480-492.
	t.Run("registers and clears network faults with one event per change", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Network, jammed) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { clearFault(&f.Network, jammed) })
		if got := readFaults(t, g, gendiagAttrActiveNetworkFaults); len(got) != 0 {
			t.Fatalf("ActiveNetworkFaults %v", got)
		}
		wantEmitted(t, events.take(), []faultEmitted{
			{"network", []uint8{jammed}, []uint8{}},
			{"network", []uint8{}, []uint8{jammed}},
		})
	})

	// GeneralDiagnosticsServerTest.ts:494-519 (§11.12.6.6: one instance of a value per list).
	t.Run("emits nothing when an active fault is registered again", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) {
			register(&f.Hardware, hwRadio)
			register(&f.Hardware, hwSensor)
			register(&f.Radio, wifiFault)
			register(&f.Radio, threadFault)
			register(&f.Network, jammed)
			register(&f.Network, connectionFailed)
		})
		events.take()
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Hardware, hwRadio) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Radio, wifiFault) })
		changeAndSettle(t, g, host, func(f *contract.Faults) { register(&f.Network, jammed) })
		// A host that lists a value twice is served it once.
		changeAndSettle(t, g, host, func(f *contract.Faults) { f.Hardware = append(f.Hardware, hwRadio) })
		for attr, want := range map[uint32][]uint8{
			uint32(gendiagAttrActiveHardwareFaults): {hwRadio, hwSensor},
			uint32(gendiagAttrActiveRadioFaults):    {wifiFault, threadFault},
			uint32(gendiagAttrActiveNetworkFaults):  {jammed, connectionFailed},
		} {
			if got := readFaults(t, g, datatype.AttributeID(attr)); !slices.Equal(got, want) {
				t.Errorf("attribute 0x%04X: %v, want %v", attr, got, want)
			}
		}
		wantEmitted(t, events.take(), nil)
	})

	// GeneralDiagnosticsServerTest.ts:521-533.
	t.Run("emits nothing when an absent fault is cleared", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) {
			clearFault(&f.Hardware, hwRadio)
			clearFault(&f.Radio, wifiFault)
			clearFault(&f.Network, jammed)
		})
		wantEmitted(t, events.take(), nil)
	})
}

// TestGeneralDiagnosticsFaultsAbsentWithoutPort: without a fault port the
// lists and their events stay off the cluster's surface; with
// one they join the attribute and event lists.
func TestGeneralDiagnosticsFaultsAbsentWithoutPort(t *testing.T) {
	t.Parallel()
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	for _, a := range gendiagFaultAttrs {
		if _, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a); ok || slices.Contains(g.MatterDescribe().Attributes, a) {
			t.Fatalf("attribute 0x%04X served without a fault port", a)
		}
	}
	for _, e := range gendiagFaultEvents {
		if slices.Contains(g.MatterDescribe().Events, e) {
			t.Fatalf("event 0x%02X listed without a fault port", e)
		}
	}
	g = mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Faults: &faultHost{}}))
	t.Cleanup(func() { _ = g.Stop(context.Background()) })
	for _, a := range gendiagFaultAttrs {
		if _, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a); !ok || !slices.Contains(g.MatterDescribe().Attributes, a) {
			t.Fatalf("attribute 0x%04X not served with a fault port", a)
		}
	}
	for _, e := range gendiagFaultEvents {
		if !slices.Contains(g.MatterDescribe().Events, e) {
			t.Fatalf("event 0x%02X not listed with a fault port", e)
		}
	}
}

// TestGeneralDiagnosticsFaultsHostCallbacks: the host may fire its
// notification under the lock its MatterActiveFaults takes, or
// synchronously while the server subscribes — the server re-reads on its
// own goroutine and neither deadlocks; after Stop a notification emits
// nothing; a value outside its enum or past the list's maximum is dropped.
func TestGeneralDiagnosticsFaultsHostCallbacks(t *testing.T) {
	t.Parallel()
	const sensor = uint8(gendiagdef.HardwareFaultSensor)
	t.Run("fires under the host's own lock", func(t *testing.T) {
		t.Parallel()
		host := &faultHost{underLock: true}
		g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Faults: host}))
		events := &faultEvents{}
		g.SetMatterEventEmitter(events)
		changeAndSettle(t, g, host, func(f *contract.Faults) { f.Hardware = []uint8{sensor} })
		wantEmitted(t, events.take(), []faultEmitted{{"hardware", []uint8{sensor}, []uint8{}}})
		_ = g.Stop(t.Context())
	})
	t.Run("fires synchronously on subscribe", func(t *testing.T) {
		t.Parallel()
		host := &faultHost{onSubscribe: true, faults: contract.Faults{Hardware: []uint8{sensor}}}
		g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Faults: host}))
		settle(t, g)
		if got := readFaults(t, g, gendiagAttrActiveHardwareFaults); !slices.Equal(got, []uint8{sensor}) {
			t.Fatalf("ActiveHardwareFaults %v", got)
		}
		_ = g.Stop(t.Context())
	})
	t.Run("emits nothing after Stop", func(t *testing.T) {
		t.Parallel()
		g, host, events := newFaultDevice(t)
		_ = g.Stop(t.Context())
		host.mu.Lock()
		detached := !slices.ContainsFunc(host.cbs, func(cb func(context.Context)) bool { return cb != nil })
		host.mu.Unlock()
		if !detached {
			t.Fatal("Stop left the host's notifier attached")
		}
		host.change(func(f *contract.Faults) { f.Hardware = []uint8{sensor} })
		settle(t, g)
		wantEmitted(t, events.take(), nil)
		if got := readFaults(t, g, gendiagAttrActiveHardwareFaults); len(got) != 0 {
			t.Fatalf("ActiveHardwareFaults %v after Stop, want the last read", got)
		}
	})
	t.Run("drops values outside the enum and past the maximum", func(t *testing.T) {
		t.Parallel()
		g, host, _ := newFaultDevice(t)
		changeAndSettle(t, g, host, func(f *contract.Faults) {
			f.Hardware = []uint8{sensor, 200}
			f.Network = []uint8{0, 1, 2, 3, 0, 1} // four values, the list's maximum
		})
		if got := readFaults(t, g, gendiagAttrActiveHardwareFaults); !slices.Equal(got, []uint8{sensor}) {
			t.Errorf("ActiveHardwareFaults %v, want the unknown value dropped", got)
		}
		if got := readFaults(t, g, gendiagAttrActiveNetworkFaults); !slices.Equal(got, []uint8{0, 1, 2, 3}) {
			t.Errorf("ActiveNetworkFaults %v", got)
		}
		_ = g.Stop(t.Context())
	})
}
