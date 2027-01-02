// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

// The driver outlives wpa_supplicant and the bus connection: what each loss says
// to the cluster, and what the driver does until the interface is back.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godbus/dbus/v5"

	"thingfabric.dev/go-fabric/contract"
)

// linkLog is what a watcher of the link heard, each change as one word.
type linkLog struct{ heard []string }

// watch has d report its link until the test ends. Read the log after
// synctest.Wait.
func watch(t *testing.T, d any) *linkLog {
	t.Helper()
	w, ok := d.(contract.WiFiLinkWatcher)
	if !ok {
		t.Fatal("the driver tells nobody of a link that changes")
	}
	l := &linkLog{}
	go w.WatchLink(t.Context(), func(c contract.WiFiLinkChange) {
		switch {
		case c.Connected:
			l.heard = append(l.heard, "on "+string(c.SSID))
		case c.NeedsJoin:
			l.heard = append(l.heard, "needs a join")
		case c.ErrorValue != nil:
			l.heard = append(l.heard, fmt.Sprintf("lost %s, reason %d", c.SSID, *c.ErrorValue))
		default:
			l.heard = append(l.heard, "lost "+string(c.SSID))
		}
	})
	return l
}

// expect compares what was heard since the last call.
func (l *linkLog) expect(t *testing.T, when string, want ...string) {
	t.Helper()
	synctest.Wait()
	if !slices.Equal(l.heard, want) {
		t.Fatalf("%s the watcher heard %q, want %q", when, l.heard, want)
	}
	l.heard = nil
}

// join joins lab, which must succeed.
func join(t *testing.T, d *Driver) {
	t.Helper()
	if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
		t.Fatalf("join = %d %q, want Success", status, debug)
	}
}

// count is how often the driver called the interface's method.
func (b *fakeBus) count(method string) (n int) {
	for _, m := range b.called() {
		if m == method {
			n++
		}
	}
	return n
}

// TestARestartOfWpaSupplicantNeedsAJoin: the link of a wpa_supplicant that ended
// is lost, calls meanwhile fail at once by what is missing, and as soon as the
// bus names the next process the driver has its interface again and says that the
// radio needs a join. Nothing of the process before is asked of the new one.
func TestARestartOfWpaSupplicantNeedsAJoin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		b.onSelect = func(b *fakeBus, n int) {
			b.setStateLocked("associating")
			if n != 2 {
				b.setStateLocked(stateCompleted)
			}
		}
		d, logs := startDriver(t, b, Options{ConnectTimeout: time.Hour})
		l := watch(t, d)
		join(t, d)
		l.expect(t, "after a join")

		pending := make(chan string, 1)
		go func() {
			_, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
			pending <- debug
		}()
		synctest.Wait()
		b.stop()
		l.expect(t, "at the end of wpa_supplicant", "lost lab")
		if debug := <-pending; debug != debugServiceGone {
			t.Errorf("the join under way ended with %q, want %q", debug, debugServiceGone)
		}
		if _, debug, _ := d.ScanNetworks(t.Context(), nil); debug != debugServiceGone {
			t.Errorf("a scan without wpa_supplicant = %q, want %q", debug, debugServiceGone)
		}
		if ssid, known := d.CurrentNetwork(t.Context()); ssid != nil || !known {
			t.Errorf("CurrentNetwork without wpa_supplicant = %q %t, want none, known", ssid, known)
		}
		if err := d.DisconnectNetwork(t.Context()); err != nil {
			t.Errorf("DisconnectNetwork without wpa_supplicant = %v, want nil: its networks ended with it", err)
		}

		before := b.count(ifaceInterface + ".RemoveNetwork")
		b.start()
		l.expect(t, "once wpa_supplicant is back", "needs a join")
		join(t, d)
		l.expect(t, "after the join")
		if n := b.count(ifaceInterface+".RemoveNetwork") - before; n != 0 {
			t.Errorf("%d networks of the process before removed from the new one", n)
		}
		if lost, ready := strings.Count(logs.String(), "lost the interface"), strings.Count(logs.String(), "interface ready"); lost != 1 || ready != 2 {
			t.Errorf("the log says %d times lost and %d times ready, want 1 and 2:\n%s", lost, ready, logs)
		}
	})
}

// TestAnOutageOfTheAccessPointNeedsNoJoin: the radio loses its network and comes
// back to it by itself; both are told, and neither asks for a join. A change of
// the access point within the network is no loss.
func TestAnOutageOfTheAccessPointNeedsNoJoin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		d, _ := startDriver(t, b, Options{})
		l := watch(t, d)
		b.setState(stateDisconnected)
		l.expect(t, "before any join")
		join(t, d)

		b.sigs <- &dbus.Signal{Path: fakeIface, Name: sigPropsChanged, Body: []any{ifaceInterface, map[string]dbus.Variant{
			"State": dbus.MakeVariant(stateDisconnected), "DisconnectReason": dbus.MakeVariant(int32(4)),
		}, []string{}}}
		for _, s := range []string{stateScanning, stateDisconnected, stateScanning} {
			b.setState(s)
		}
		l.expect(t, "in the outage", "lost lab, reason 4")
		b.setState("associating")
		b.setState(stateCompleted)
		l.expect(t, "after the outage", "on lab")
		for _, s := range []string{"authenticating", "associating", stateCompleted} {
			b.setState(s)
		}
		l.expect(t, "after roaming")

		if err := d.DisconnectNetwork(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.setState(stateDisconnected)
		l.expect(t, "after the driver left the network")
	})
}

// TestAFailedJoinIsNoLossOfTheNetworkBefore: a join that fails goes back to the
// network of before; the states on the way there are not told as a loss, and a
// loss after it is.
func TestAFailedJoinIsNoLossOfTheNetworkBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		b.nextNetworks = []dbus.ObjectPath{fakeIface + "/Networks/1", fakeIface + "/Networks/2"}
		b.onSelect = func(b *fakeBus, n int) {
			b.setStateLocked("associating")
			if n == 2 { // the other network refuses
				b.setStateLocked(stateDisconnected)
				return
			}
			b.setStateLocked(stateCompleted)
		}
		d, _ := startDriver(t, b, Options{})
		l := watch(t, d)
		join(t, d)
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("other"), []byte(testCredential)); status == statusSuccess {
			t.Fatal("the join of other succeeded")
		}
		l.expect(t, "after the failed join")
		b.setState(stateDisconnected)
		l.expect(t, "at a loss after it", "lost lab")
	})
}

// TestAnInterfaceLetGoIsTakenAgain: wpa_supplicant runs on without the interface.
// Nothing signals when it can be had again, so the driver asks with a growing
// pause, and logs the failure once.
func TestAnInterfaceLetGoIsTakenAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		d, logs := startDriver(t, b, Options{})
		l := watch(t, d)
		join(t, d)
		b.mu.Lock()
		unknown := dbus.Error{Name: "fi.w1.wpa_supplicant1.InterfaceUnknown"}
		b.fail[ifaceRoot+".GetInterface"], b.fail[ifaceRoot+".CreateInterface"] = unknown, unknown
		b.sigs <- &dbus.Signal{Path: rootPath, Name: sigIfaceRemoved, Body: []any{fakeIface}}
		b.mu.Unlock()
		l.expect(t, "without the interface", "lost lab")

		before := b.count(ifaceRoot + ".GetInterface")
		time.Sleep(10 * time.Minute)
		if n := b.count(ifaceRoot+".GetInterface") - before; n < 10 || n > 20 {
			t.Errorf("%d attempts in ten minutes, want the pause to grow to a minute", n)
		}
		if n := strings.Count(logs.String(), "not back yet"); n != 1 {
			t.Errorf("the failure logged %d times, want once", n)
		}
		if _, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); debug != debugIfaceGone {
			t.Errorf("a join = %q, want %q", debug, debugIfaceGone)
		}
		b.mu.Lock()
		clear(b.fail)
		b.mu.Unlock()
		time.Sleep(resumeMostPause)
		l.expect(t, "with the interface", "needs a join")
	})
}

// TestALostBusConnectionIsDialledAgain: with the same wpa_supplicant behind the
// new connection the radio is where it was, and the network the driver joined is
// still its to remove. With another one the radio needs a join.
func TestALostBusConnectionIsDialledAgain(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newFakeBus()
				d, _ := startDriver(t, b, Options{})
				l := watch(t, d)
				join(t, d)
				b.drop()
				time.Sleep(5 * time.Minute)
				l.expect(t, "without the bus")
				if _, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); debug != debugBusGone {
					t.Errorf("a join without the bus = %q, want %q", debug, debugBusGone)
				}
				if err := d.DisconnectNetwork(t.Context()); err == nil {
					t.Error("DisconnectNetwork without the bus = nil: wpa_supplicant may hold the credential still")
				}
				b.mu.Lock()
				b.busBack = true
				if restarted {
					b.owner = ":1.99"
					b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
				}
				b.mu.Unlock()
				time.Sleep(resumeMostPause)
				if restarted {
					l.expect(t, "with another wpa_supplicant", "needs a join")
					return
				}
				l.expect(t, "with the same wpa_supplicant")
				if err := d.DisconnectNetwork(t.Context()); err != nil {
					t.Fatal(err)
				}
				if left := b.listed(); len(left) != 0 {
					t.Errorf("networks left %v, want none", left)
				}
			})
		})
	}
}

// TestCloseWhileWpaSupplicantIsAway: Close ends the attempts to get it back, and
// releases the bus.
func TestCloseWhileWpaSupplicantIsAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		d, _ := startDriver(t, b, Options{})
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			d.WatchLink(context.Background(), func(contract.WiFiLinkChange) {})
		}()
		b.stop()
		synctest.Wait()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		<-watched
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.closed {
			t.Error("the bus is still open")
		}
	})
}

// TestTheRulesForTheEndOfAService: the driver hears of the name's owner and of an
// interface wpa_supplicant lets go of.
func TestTheRulesForTheEndOfAService(t *testing.T) {
	t.Parallel()
	want := []string{
		"type='signal',sender='org.freedesktop.DBus',interface='org.freedesktop.DBus',member='NameOwnerChanged',path='/org/freedesktop/DBus',arg0='fi.w1.wpa_supplicant1'",
		"type='signal',sender='fi.w1.wpa_supplicant1',interface='fi.w1.wpa_supplicant1',member='InterfaceRemoved',path='/fi/w1/wpa_supplicant1'",
	}
	if got := serviceRules(); !slices.Equal(got, want) {
		t.Fatalf("rules\n%q\nwant\n%q", got, want)
	}
}
