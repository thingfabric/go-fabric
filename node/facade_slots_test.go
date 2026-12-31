// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
)

// TestHostHooksAddToTheFacades: a host that registers a callback on the
// events the facade observes — the window's OnTransition,
// GeneralCommissioning's OnCommissioningComplete, OperationalCredentials'
// OnFabricRemoved and OnFabricUpdated — adds to the facade's handler and
// runs after it: the facade still announces the window, reports the
// commissioning and removes the fabric. A second host callback adds to the
// first instead of replacing it, and a host callback that panics stops
// neither the facade's removal nor the host callback after it.
func TestHostHooksAddToTheFacades(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}
	var mu sync.Mutex
	var events []string
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}
	cfg.Observers.OnCommissioningComplete = func(context.Context, datatype.FabricIndex) { record("facade complete") }
	cfg.Observers.OnFabricRemoved = func(context.Context, node.FabricInfo) { record("facade removed") }
	n := newNode(t, cfg)
	n.Bridge().CommissioningWindow().OnTransition(func(bridge.WindowState) { record("host transition") })
	n.Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) { record("host complete") })
	n.Root().OperationalCredentials.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { record("host removed") })
	n.Root().OperationalCredentials.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { panic("host panics") })
	n.Root().OperationalCredentials.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { record("host removed again") })
	n.Root().OperationalCredentials.OnFabricUpdated(func(context.Context, datatype.FabricIndex) { record("host updated") })
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The facade's transition handler announced the own window.
	waitRecord(t, adv, "the own window", func(_, mode uint64, ok bool) bool { return ok && mode == 1 })

	opts := commissionerOptions()
	opts.Advertiser = adv
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), opts)
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	if err := n.RemoveFabric(ctx, c.FabricIndex()); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	if fabrics, err := n.FabricInfos(ctx); err != nil || len(fabrics) != 0 {
		t.Fatalf("fabrics after RemoveFabric: %+v (%v)", fabrics, err)
	}
	waitLive(t, "the facade's complete and removed, each before the host's, both host removals and the host's transition", func() bool {
		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		return before(got, "facade complete", "host complete") && before(got, "facade removed", "host removed") &&
			before(got, "host removed", "host removed again") && contains(got, "host transition")
	})
}

func contains(s []string, e string) bool {
	for _, x := range s {
		if x == e {
			return true
		}
	}
	return false
}

// before reports whether a occurs in s, b occurs in s, and the first a
// comes before the first b.
func before(s []string, a, b string) bool {
	ia, ib := -1, -1
	for i, x := range s {
		if x == a && ia < 0 {
			ia = i
		}
		if x == b && ib < 0 {
			ib = i
		}
	}
	return ia >= 0 && ib >= 0 && ia < ib
}

// TestHostCannotReplaceTheFacadesFailSafe: what the facade wires into the
// root's commissioning servers is no slot a host can replace. At compile
// time: neither GeneralCommissioning nor OperationalCredentials has an
// exported Set… or Attach… method that takes a hook (a func or an
// interface) other than the once-only AttachCommissioningSessions, and no
// exported method hands out the fail-safe's control. At run time: the
// bridge's CommissioningSessions port stays attached when a host attaches
// its own, and the facade's rollback still runs — the fail-safe a host's
// port would have closed nothing for is rolled back and the bridge's port
// closes the PASE sessions.
func TestHostCannotReplaceTheFacadesFailSafe(t *testing.T) {
	t.Parallel()
	control := reflect.TypeFor[*mattercore.FailSafeControl]()
	for _, typ := range []reflect.Type{reflect.TypeFor[*mattercore.GeneralCommissioning](), reflect.TypeFor[*mattercore.OperationalCredentials](), reflect.TypeFor[*mattercore.AdministratorCommissioning]()} {
		for m := range typ.Methods() {
			for i := range m.Type.NumOut() {
				if m.Type.Out(i) == control {
					t.Errorf("%s.%s hands out the fail-safe's control", typ.Elem().Name(), m.Name)
				}
			}
			if !strings.HasPrefix(m.Name, "Set") && !strings.HasPrefix(m.Name, "Attach") {
				continue
			}
			if m.Name == "AttachCommissioningSessions" || m.Name == "AttachWindowController" {
				continue // attached once (contract.ErrCommissioningSessionsAttached, mattercore.ErrWindowControllerAttached)
			}
			if m.Name == "SettleChanges" {
				continue // waits for the listeners, sets nothing: its context is no hook
			}
			for i := 1; i < m.Type.NumIn(); i++ {
				if k := m.Type.In(i).Kind(); k == reflect.Func || k == reflect.Interface {
					t.Errorf("%s.%s takes a %s: a setter that replaces a hook", typ.Elem().Name(), m.Name, m.Type.In(i))
				}
			}
		}
	}

	// The fail-safe's operations a host could drive through the root's
	// servers or the bridge's window are the control's or the
	// construction's.
	for typ, names := range map[reflect.Type][]string{
		reflect.TypeFor[*mattercore.GeneralCommissioning]():   {"Close"},
		reflect.TypeFor[*mattercore.OperationalCredentials](): {"PrepareFreshFailSafe", "CommitFailSafe", "OnFailSafeExpiry", "ClearPendingState"},
		reflect.TypeFor[*bridge.CommissioningWindow]():        {"SetFailSafeChecker", "SetFailSafeExpirer"},
	} {
		for _, name := range names {
			if _, ok := typ.MethodByName(name); ok {
				t.Errorf("%s.%s is exported: a host reaches the fail-safe through it", typ.Elem().Name(), name)
			}
		}
	}

	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	if err := n.Root().AdministratorCommissioning.AttachWindowController(n.Bridge().CommissioningWindow()); err != nil {
		t.Fatalf("the node's own window again: %v, want nil", err)
	}
	hostWindow, err := bridge.NewCommissioningWindow(bridge.CommissioningWindowConfig{FailSafeChecker: n.Root().GeneralCommissioning})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Root().AdministratorCommissioning.AttachWindowController(hostWindow); !errors.Is(err, mattercore.ErrWindowControllerAttached) {
		t.Fatalf("a host's window controller: %v, want ErrWindowControllerAttached", err)
	}
	gc := n.Root().GeneralCommissioning
	host := &hostSessions{}
	if err := gc.AttachCommissioningSessions(host); !errors.Is(err, contract.ErrCommissioningSessionsAttached) {
		t.Fatalf("a host's CommissioningSessions port: %v, want ErrCommissioningSessionsAttached", err)
	}
	// The facade's role and the bridge's port are still the server's: a
	// CASE arm and its expiry over ArmFailSafe(0) reach the bridge's
	// closer, never the host's.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	for _, seconds := range []uint16{60, 0} {
		raw, err := gc.MatterInvoke(ctx, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
		if resp, ok := raw.(gencommdef.ArmFailSafeResponse); err != nil || !ok || resp.ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(%d) = %#v, %v; want OK", seconds, raw, err)
		}
	}
	if gc.FailSafeArmed() {
		t.Fatal("ArmFailSafe(0) left the fail-safe armed")
	}
	if host.closes != 0 {
		t.Fatalf("the host's port closed sessions %d time(s); the bridge's port is the one attached", host.closes)
	}
}

// hostSessions is a host's own CommissioningSessions port.
type hostSessions struct{ closes int }

func (h *hostSessions) CloseFailSafeSessions(context.Context) []datatype.SessionID {
	h.closes++
	return nil
}
func (*hostSessions) TrackFailSafeAttempt(context.Context, bool) {}
func (*hostSessions) EndCommissioning()                          {}
func (*hostSessions) CommissioningWindowOpen() bool              { return false }
func (*hostSessions) CloseCommissioningSessions()                {}
