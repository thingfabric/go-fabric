// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// keptHost is the appliance behind a manager: it records each hook with its cause, and
// outlives the servers.
type keptHost struct {
	energy.NopDemManager
	mu     sync.Mutex
	calls  []string
	refuse error         // of the cancel hooks
	hold   chan struct{} // a Pause waits for it, when set
	energy int64
	known  bool
}

func (h *keptHost) did(what string, refuse error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, what)
	return refuse
}

func (h *keptHost) set(refuse error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuse = refuse
}

func (h *keptHost) refusal() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refuse
}

func (h *keptHost) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.calls
	h.calls = nil
	return out
}

func (h *keptHost) PowerAdjust(context.Context, int64, uint32, dem.AdjustmentCauseEnum) error {
	return h.did("adjust", nil)
}
func (h *keptHost) PowerAdjustCompleted(context.Context) error { return h.did("adjusted", nil) }

func (h *keptHost) CancelPowerAdjust(_ context.Context, c dem.CauseEnum) error {
	return h.did(fmt.Sprint("cancel adjust ", c), h.refusal())
}

func (h *keptHost) Pause(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	err := h.did("pause", nil)
	if h.hold != nil {
		<-h.hold
	}
	return err
}
func (h *keptHost) PauseCompleted(context.Context) error { return h.did("paused", nil) }

func (h *keptHost) CancelPause(_ context.Context, c dem.CauseEnum) error {
	err := h.did(fmt.Sprint("cancel pause ", c), h.refusal())
	if h.hold != nil {
		<-h.hold
	}
	return err
}

func (h *keptHost) PowerRangeAdjust(context.Context, *int64, *int64, uint32, dem.AdjustmentCauseEnum) error {
	return h.did("range", nil)
}
func (h *keptHost) PowerRangeAdjustCompleted(context.Context) error { return h.did("ranged", nil) }

func (h *keptHost) CancelPowerRangeAdjust(_ context.Context, c dem.CauseEnum) error {
	return h.did(fmt.Sprint("cancel range ", c), h.refusal())
}

// meteredHost knows the energy of an adjustment the process did not see end.
type meteredHost struct{ keptHost }

func (h *meteredHost) InterruptedSessionEnergy(context.Context) (int64, bool) {
	return h.energy, h.known
}

const (
	keptPA    = demPFRSet
	keptRange = dem.FeaturePowerRangeAdjustment
)

// keptDEM is a server of the appliance, told its state by a store.
func keptDEM(t *testing.T, features dem.Feature, host dem.DemManager) (*energy.DeviceEnergyManagementServer, *energyEvents) {
	t.Helper()
	srv, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{
		Version: versiontest.Of("1.7"), Features: features, EsaType: dem.ESATypeEvse, EsaState: dem.ESAStateOnline,
		AbsMinPower: 1000, AbsMaxPower: 30000000, Manager: host,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closing(srv))
	return srv, &energyEvents{}
}

// serveDEM is what the bridge does with a server it starts to serve.
func serveDEM(t *testing.T, srv *energy.DeviceEnergyManagementServer, ev *energyEvents) {
	t.Helper()
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(3)
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// demSession begins one of the three sessions, for 20 s.
type demSessionCase struct {
	features dem.Feature
	begin    func(t *testing.T, srv *energy.DeviceEnergyManagementServer)
	began    string
	over     string // the hook of its end by time
	cancel   string // and by the cause Offline
	state    dem.ESAStateEnum
	ended    any // its end event with the cause Offline after an hour and 200 mWh
}

func demSessionCases() map[string]demSessionCase {
	offline := dem.CauseOffline
	return map[string]demSessionCase{
		"pause": {keptPA, func(t *testing.T, srv *energy.DeviceEnergyManagementServer) {
			t.Helper()
			if err := srv.SetForecast(t.Context(), triggerForecast(demEpoch(time.Now()))); err != nil {
				t.Fatal(err)
			}
			if err := demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseGridOptimization}); err != nil {
				t.Fatal(err)
			}
		}, "pause", "paused", fmt.Sprint("cancel pause ", offline), dem.ESAStatePaused, dem.ResumedEvent{Cause: offline}},
		"power adjustment": {keptPA, func(t *testing.T, srv *energy.DeviceEnergyManagementServer) {
			t.Helper()
			if err := srv.SetPowerAdjustmentCapability(t.Context(), triggerCapability()); err != nil {
				t.Fatal(err)
			}
			if err := demInvoke(srv, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseGridOptimization}); err != nil {
				t.Fatal(err)
			}
		}, "adjust", "adjusted", fmt.Sprint("cancel adjust ", offline), dem.ESAStatePowerAdjustActive, dem.PowerAdjustEndEvent{Cause: offline, Duration: 3600, EnergyUse: 200}},
		"power range": {keptRange, func(t *testing.T, srv *energy.DeviceEnergyManagementServer) {
			t.Helper()
			if err := demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(new(int64(2000)), nil)); err != nil {
				t.Fatal(err)
			}
		}, "range", "ranged", fmt.Sprint("cancel range ", offline), dem.ESAStatePowerAdjustActive, dem.PowerRangeAdjustEndEvent{Cause: offline, Duration: 3600, EnergyUse: 200}},
	}
}

func wantCalls(t *testing.T, what string, h interface{ take() []string }, want ...string) {
	t.Helper()
	if got := h.take(); !slices.Equal(got, want) {
		t.Errorf("%s: the host was asked %q, want %q", what, got, want)
	}
}

// TestDEMStartEndsWhatTheProcessLeft: the host ends each session of an earlier process
// once, with the cause Offline, and the end is told; an adjustment's only when its
// energy is known. What is stored before the hook begins is gone after its end.
func TestDEMStartEndsWhatTheProcessLeft(t *testing.T) {
	t.Parallel()
	for name, c := range demSessionCases() {
		for _, known := range []bool{true, false} {
			t.Run(fmt.Sprint(name, " energy known ", known), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					time.Sleep(time.Hour) // from the epoch on
					host := &meteredHost{keptHost{energy: 200, known: known}}
					before, ev := keptDEM(t, c.features, host)
					serveDEM(t, before, ev)
					var stored string
					defer keptOf(before).OnChange(func(context.Context) {
						stored = keptOf(before).Value()
						host.did("stored", nil)
					})()
					c.begin(t, before)
					wantCalls(t, "the session", host, "stored", c.began)
					_ = before.MatterClose(t.Context())
					time.Sleep(time.Hour)

					srv, ev := keptDEM(t, c.features, host)
					told := ""
					defer keptOf(srv).OnChange(func(context.Context) { told = keptOf(srv).Value(); host.did("stored", nil) })()
					if err := keptOf(srv).Restore(t.Context(), stored); err != nil {
						t.Fatal(err)
					}
					if got := keptOf(srv).Value(); got != stored || stored == "" {
						t.Errorf("keeps %q until it ended, want %q", got, stored)
					}
					if c.state != dem.ESAStatePaused {
						_ = srv.SetEsaState(t.Context(), c.state) // the host still sees it
					}
					serveDEM(t, srv, ev)
					synctest.Wait()
					got := host.take()
					if i := slices.Index(got, "stored"); i >= 0 {
						got = slices.Delete(got, i, i+1)
					}
					if !slices.Equal(got, []string{c.cancel}) || told != "" || keptOf(srv).Value() != "" {
						t.Errorf("the host was asked %q, stored %q; want %q and nothing kept", got, told, c.cancel)
					}
					if srv.EsaState() != dem.ESAStateOnline {
						t.Errorf("ESAState %v", srv.EsaState())
					}
					events := make([]any, 0, 4)
					for _, e := range ev.take() {
						events = append(events, e.data)
					}
					want := []any{}
					if known || name == "pause" {
						want = []any{c.ended}
					}
					if !reflect.DeepEqual(events, want) {
						t.Errorf("events %+v, want %+v", events, want)
					}
					_ = srv.MatterClose(t.Context())
					serveDEM(t, srv, ev)
					synctest.Wait()
					wantCalls(t, "a second start", host)
				})
			})
		}
	}
}

// TestDEMInterruptedSessionTheHostRefuses: the session stays stored, and the host is
// asked again when it says the appliance answers, not for Offline; a new session of
// the kind takes its place.
func TestDEMInterruptedSessionTheHostRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range demSessionCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				host := &keptHost{}
				before, ev := keptDEM(t, c.features, host)
				serveDEM(t, before, ev)
				c.begin(t, before)
				stored := keptOf(before).Value()
				_ = before.MatterClose(t.Context())
				host.take()

				host.set(errors.New("offline"))
				srv, ev := keptDEM(t, c.features, host)
				if err := keptOf(srv).Restore(t.Context(), stored); err != nil {
					t.Fatal(err)
				}
				serveDEM(t, srv, ev)
				synctest.Wait()
				wantCalls(t, "the start", host, c.cancel)
				if keptOf(srv).Value() != stored || len(ev.take()) != 0 {
					t.Errorf("keeps %q after the refusal, want %q and no event", keptOf(srv).Value(), stored)
				}
				_ = srv.SetEsaState(t.Context(), dem.ESAStateOffline)
				synctest.Wait()
				wantCalls(t, "Offline", host)
				host.set(nil)
				_ = srv.SetEsaState(t.Context(), dem.ESAStateOnline)
				synctest.Wait()
				wantCalls(t, "Online", host, c.cancel)
				if got := keptOf(srv).Value(); got != "" {
					t.Errorf("keeps %q after its end", got)
				}

				host.set(errors.New("offline"))
				again, ev := keptDEM(t, c.features, host)
				if err := keptOf(again).Restore(t.Context(), stored); err != nil {
					t.Fatal(err)
				}
				serveDEM(t, again, ev)
				synctest.Wait()
				c.begin(t, again)
				time.Sleep(21 * time.Second)
				synctest.Wait()
				wantCalls(t, "a new session", host, c.cancel, c.began, c.over)
				if got := keptOf(again).Value(); got != "" {
					t.Errorf("keeps %q after the new session", got)
				}
			})
		})
	}
}

// TestDEMHandOver: the next server goes on with the session, for the time left, under
// the state and the cause it has, and back again.
func TestDEMHandOver(t *testing.T) {
	t.Parallel()
	for name, c := range demSessionCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				host := &keptHost{}
				at := &place{}
				first, ev1 := keptDEM(t, c.features, host)
				second, ev2 := keptDEM(t, c.features, host)
				serveDEM(t, first, ev1)
				c.begin(t, first)
				ev1.take()
				kept := keptOf(first).Value()
				swap := func(from, to *energy.DeviceEnergyManagementServer, ev *energyEvents) {
					t.Helper()
					_ = from.MatterClose(t.Context())
					at.hand(t.Context(), from, to)
					serveDEM(t, to, ev)
					if to.EsaState() != c.state || keptOf(to).Value() != kept || keptOf(from).Value() != "" {
						t.Errorf("ESAState %v, kept %q and %q", to.EsaState(), keptOf(to).Value(), keptOf(from).Value())
					}
					if !reflect.DeepEqual(to.PowerRangeAdjustment(), first.PowerRangeAdjustment()) {
						t.Errorf("PowerRangeAdjustment %+v", to.PowerRangeAdjustment())
					}
				}
				time.Sleep(5 * time.Second)
				swap(first, second, ev2)
				switch name {
				case "pause":
					if got := second.Forecast().ForecastUpdateReason; got != dem.ForecastUpdateReasonGridOptimization {
						t.Errorf("ForecastUpdateReason %v", got)
					}
				case "power adjustment":
					if got := second.PowerAdjustmentCapability().Cause; got != dem.PowerAdjustReasonGridOptimizationAdjustment {
						t.Errorf("Cause %v", got)
					}
				}
				time.Sleep(5 * time.Second)
				swap(second, first, ev1)
				time.Sleep(5 * time.Second)
				swap(first, second, ev2)
				time.Sleep(4 * time.Second)
				synctest.Wait()
				wantCalls(t, "after 19 s", host, c.began)
				time.Sleep(time.Second)
				synctest.Wait()
				wantCalls(t, "after 20 s", host, c.over)
				if n1, n2 := len(ev1.take()), len(ev2.take()); n1 != 0 || n2 != 1 || second.EsaState() != dem.ESAStateOnline {
					t.Errorf("%d and %d events, ESAState %v", n1, n2, second.EsaState())
				}
			})
		})
	}
}

// TestDEMHandOverToNobody: a session nobody takes ends with the server, one a refused
// end left as well: a removed appliance does not stay paused.
func TestDEMHandOverToNobody(t *testing.T) {
	t.Parallel()
	for name, c := range demSessionCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				host := &keptHost{}
				other := keptPA
				if c.features == keptPA {
					other = keptRange
				}
				for what, next := range map[string]func() *energy.DeviceEnergyManagementServer{
					"removed":               func() *energy.DeviceEnergyManagementServer { return nil },
					"without the feature":   func() *energy.DeviceEnergyManagementServer { s, _ := keptDEM(t, other, host); return s },
					"left by a process ago": nil,
				} {
					srv, ev := keptDEM(t, c.features, host)
					serveDEM(t, srv, ev)
					c.begin(t, srv)
					host.take()
					if next == nil {
						host.set(errors.New("offline"))
						left, lev := keptDEM(t, c.features, host)
						_ = keptOf(left).Restore(t.Context(), keptOf(srv).Value())
						serveDEM(t, left, lev)
						synctest.Wait()
						host.set(nil)
						host.take()
						_ = left.MatterClose(t.Context())
						leave(t.Context(), left)
						wantCalls(t, what, host, c.cancel)
						continue
					}
					_ = srv.MatterClose(t.Context())
					if n := next(); n != nil {
						(&place{}).hand(t.Context(), srv, n)
						if n.EsaState() != dem.ESAStateOnline || keptOf(n).Value() != "" {
							t.Errorf("%s: ESAState %v, keeps %q", what, n.EsaState(), keptOf(n).Value())
						}
					} else {
						leave(t.Context(), srv)
					}
					wantCalls(t, what, host, c.cancel)
					if got := keptOf(srv).Value(); got != "" {
						t.Errorf("%s: keeps %q", what, got)
					}
				}
			})
		})
	}
}

// TestDEMHandOverDuringACommand: the bridge does not wait for a host that takes its
// time over a Pause; the session follows when the hook returns.
func TestDEMHandOverDuringACommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &keptHost{hold: make(chan struct{})}
		first, ev1 := keptDEM(t, keptPA, host)
		second, ev2 := keptDEM(t, keptPA, host)
		serveDEM(t, first, ev1)
		done := make(chan struct{})
		go func() { defer close(done); demSessionCases()["pause"].begin(t, first) }()
		synctest.Wait()
		_ = first.MatterClose(t.Context())
		(&place{}).hand(t.Context(), first, second)
		serveDEM(t, second, ev2)
		time.Sleep(5 * time.Second)
		close(host.hold)
		<-done
		if got := second.EsaState(); got != dem.ESAStatePaused {
			t.Errorf("ESAState %v once the command ended", got)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		wantCalls(t, "after 20 s", host, "pause", "paused")
	})
}

// TestDEMOptOutIsKept: the user's opt-out holds on the next server, unless the host
// stated one there. A state that cannot be read changes nothing.
func TestDEMOptOutIsKept(t *testing.T) {
	t.Parallel()
	host := &keptHost{}
	first, _ := keptDEM(t, keptPA, host)
	if err := first.SetOptOutState(t.Context(), dem.OptOutStateGridOptOut); err != nil {
		t.Fatal(err)
	}
	fresh, _ := keptDEM(t, keptPA, host)
	stated, _ := keptDEM(t, keptPA, host)
	if err := stated.SetOptOutState(t.Context(), dem.OptOutStateNoOptOut); err != nil {
		t.Fatal(err)
	}
	for srv, want := range map[*energy.DeviceEnergyManagementServer]dem.OptOutStateEnum{fresh: dem.OptOutStateGridOptOut, stated: dem.OptOutStateNoOptOut} {
		if err := keptOf(srv).Restore(t.Context(), keptOf(first).Value()); err != nil || srv.OptOutState() != want {
			t.Errorf("restored: %v, OptOutState %v, want %v", err, srv.OptOutState(), want)
		}
	}
	next, _ := keptDEM(t, keptPA, host)
	(&place{}).hand(t.Context(), fresh, next)
	(&place{}).hand(t.Context(), stated, stated)
	if next.OptOutState() != dem.OptOutStateGridOptOut || keptOf(next).Value() != keptOf(first).Value() {
		t.Errorf("handed over: OptOutState %v, keeps %q", next.OptOutState(), keptOf(next).Value())
	}
	for _, bad := range []string{"{", `{"optOut":9}`} {
		srv, _ := keptDEM(t, keptPA, host)
		if err := keptOf(srv).Restore(t.Context(), bad); err == nil || srv.OptOutState() != dem.OptOutStateNoOptOut {
			t.Errorf("%s: %v, OptOutState %v", bad, err, srv.OptOutState())
		}
	}
}

// TestDEMRefusedCancelIsAskedAgain: a host that refuses to end the session of an
// appliance that left, or whose next server has no such feature, is asked again at its
// return and at the next start; the opt-out goes on meanwhile, and a forgotten
// appliance keeps nothing.
func TestDEMRefusedCancelIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, c := range demSessionCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				optOut := dem.OptOutStateLocalOptOut
				if name == "power range" { // whose cause is the local one
					optOut = dem.OptOutStateGridOptOut
				}
				refused := func() (*energy.DeviceEnergyManagementServer, *keptHost) {
					host := &keptHost{}
					srv, ev := keptDEM(t, c.features, host)
					serveDEM(t, srv, ev)
					if err := srv.SetOptOutState(t.Context(), optOut); err != nil {
						t.Fatal(err)
					}
					c.begin(t, srv)
					host.take()
					host.set(errors.New("offline"))
					_ = srv.MatterClose(t.Context())
					leave(t.Context(), srv)
					host.set(nil)
					wantCalls(t, "left", host, c.cancel)
					return srv, host
				}
				for what, next := range map[string]func(t *testing.T, left, n *energy.DeviceEnergyManagementServer){
					"return": func(t *testing.T, left, n *energy.DeviceEnergyManagementServer) {
						t.Helper()
						(&place{}).hand(t.Context(), left, n)
					},
					"start": func(t *testing.T, left, n *energy.DeviceEnergyManagementServer) {
						t.Helper()
						if err := keptOf(n).Restore(t.Context(), keptOf(left).Value()); err != nil {
							t.Fatal(err)
						}
					},
				} {
					left, host := refused()
					n, ev := keptDEM(t, c.features, host)
					next(t, left, n)
					serveDEM(t, n, ev)
					synctest.Wait()
					wantCalls(t, what, host, c.cancel)
					if got := n.OptOutState(); got != optOut {
						t.Errorf("%s: OptOutState %v", what, got)
					}
				}
				left, _ := refused()
				keptOf(left).Drop(t.Context())
				if got := keptOf(left).Value(); got != "" || left.OptOutState() != dem.OptOutStateNoOptOut {
					t.Errorf("a forgotten one keeps %q", got)
				}
			})
		})
	}
}

// TestDEMCloseWaitsForTheCancel: Close returns once the host has answered for the
// session an earlier process left, or when its context ends, and begins no cancel after.
func TestDEMCloseWaitsForTheCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &keptHost{}
		left, ev := keptDEM(t, keptPA, host)
		serveDEM(t, left, ev)
		demSessionCases()["pause"].begin(t, left)
		kept := keptOf(left).Value()
		start := func() *energy.DeviceEnergyManagementServer {
			srv, ev := keptDEM(t, keptPA, host)
			if err := keptOf(srv).Restore(t.Context(), kept); err != nil {
				t.Fatal(err)
			}
			host.take()
			serveDEM(t, srv, ev)
			return srv
		}
		srv := start()
		if err := srv.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		asked := host.take()
		synctest.Wait()
		if late := host.take(); len(late) != 0 {
			t.Errorf("asked %q after the close, %q before", late, asked)
		}

		host.hold = make(chan struct{})
		srv = start()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := srv.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Close during a cancel that takes its time: %v", err)
		}
		close(host.hold)
		if err := srv.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
}
