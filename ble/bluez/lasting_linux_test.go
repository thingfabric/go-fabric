// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bluez

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godbus/dbus/v5"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/transport/btp"
)

// fakeBuses are the connections a radio gets one after the other; while down
// is set, connecting fails with it.
type fakeBuses struct {
	mu    sync.Mutex
	down  error
	next  []*fakeBus
	dials int
}

func (f *fakeBuses) dial(context.Context) (bus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	if f.down != nil {
		return nil, f.down
	}
	b := f.next[0]
	f.next = f.next[1:]
	return b, nil
}

func (f *fakeBuses) setDown(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = err
}

// logLines counts the records that reached a handler, by level and message.
type logLines struct {
	slog.Handler
	mu   sync.Mutex
	seen []string
}

func (l *logLines) Enabled(context.Context, slog.Level) bool { return true }

func (l *logLines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, r.Level.String()+" "+r.Message)
	return nil
}

func (l *logLines) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.seen {
		if strings.Contains(line, s) {
			n++
		}
	}
	return n
}

const lostLine = "WARN bluez: lost the connection to the system bus"

// openFakeBus is a lastingBus over f.
func openFakeBus(t *testing.T, f *fakeBuses, await bool) (*lastingBus, *logLines) {
	t.Helper()
	l := &logLines{}
	b, err := openBus(t.Context(), busConfig{dial: f.dial, adapter: testAdapter, log: slog.New(l), await: await})
	if err != nil {
		t.Fatal(err)
	}
	return b, l
}

var errNoBus = errors.New("dial unix: no such file")

// withoutAdapter is a bus whose BlueZ has no adapter yet.
func withoutAdapter() *fakeBus {
	b := newFakeBus()
	delete(b.objs, testAdapter)
	return b
}

func testAdvertisement() contract.BLEAdvertisement {
	return contract.BLEAdvertisement{Data: btp.EncodeAdvertisementData(3840, 0xFFF1, 0x8001, false, false), Interval: 150 * time.Millisecond}
}

// TestThePeripheralOutlivesTheSystemBus: after a lost connection to the
// system bus the service and the advertisement are registered on the next
// connection, the loss is logged once, and Serve keeps running.
func TestThePeripheralOutlivesTheSystemBus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newFakeBus(), newFakeBus()
		second.owner = ":1.3"
		f := &fakeBuses{next: []*fakeBus{first, second}}
		b, lines := openFakeBus(t, f, false)
		p, err := newPeripheral(t.Context(), b, testAdapter, peripheralConfig{log: b.log})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		svc, err := p.RegisterService(t.Context(), []byte{1})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- svc.Serve(t.Context(), func(contract.BLEConnection) {}) }()
		if err := p.Advertise(t.Context(), testAdvertisement()); err != nil {
			t.Fatal(err)
		}
		f.setDown(errNoBus)
		_ = first.Close()
		time.Sleep(10 * time.Minute)
		if got := lines.count(lostLine); got != 1 {
			t.Errorf("the loss is logged %d times, want once", got)
		}
		if f.dials < 10 || f.dials > 40 {
			t.Errorf("%d connects in ten minutes, want a pause that grows to %v", f.dials, reconnectMost)
		}
		f.setDown(nil)
		time.Sleep(reconnectMost + time.Second)
		if app, adv := second.registered(); app == nil || adv == nil {
			t.Fatalf("registered on the next connection: service %t, advertisement %t, want both", app != nil, adv != nil)
		}
		select {
		case err := <-served:
			t.Fatalf("Serve ended with %v", err)
		default:
		}
	})
}

// TestStopAdvertisingWithoutABusIsDone: what was registered went with the
// connection, so a withdrawal while there is none succeeds, and the
// advertisement stays away on the next one.
func TestStopAdvertisingWithoutABusIsDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newFakeBus(), newFakeBus()
		b, _ := openFakeBus(t, &fakeBuses{next: []*fakeBus{first, second}}, false)
		p, err := newPeripheral(t.Context(), b, testAdapter, peripheralConfig{log: b.log})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		if err := p.Advertise(t.Context(), testAdvertisement()); err != nil {
			t.Fatal(err)
		}
		_ = first.Close()
		synctest.Wait()
		if err := p.StopAdvertising(t.Context()); err != nil {
			t.Errorf("StopAdvertising without a bus = %v", err)
		}
		time.Sleep(time.Minute)
		if _, adv := second.registered(); adv != nil {
			t.Error("the withdrawn advertisement is registered on the next connection")
		}
	})
}

// TestANameOfTheOldBusIsNotBlueZ: a restarted system bus gives the unique
// name bluetoothd had to another process; that one is refused.
func TestANameOfTheOldBusIsNotBlueZ(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newFakeBus(), newFakeBus()
		second.owner = ":1.3"
		b, _ := openFakeBus(t, &fakeBuses{next: []*fakeBus{first, second}}, false)
		p, err := newPeripheral(t.Context(), b, testAdapter, peripheralConfig{log: b.log})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		if derr := p.fromBluez(bluezSender); derr != nil {
			t.Fatal(derr)
		}
		_ = first.Close()
		time.Sleep(time.Minute)
		if derr := p.fromBluez(bluezSender); derr == nil {
			t.Error("the name bluetoothd had on the lost bus is still admitted")
		}
		if derr := p.fromBluez(":1.3"); derr != nil {
			t.Errorf("bluetoothd on the new bus is refused: %v", derr)
		}
	})
}

const startDiscovery = ifaceAdapter + ".StartDiscovery"

// TestAScanOutlivesTheSystemBus: the discovery is started again on the next
// connection, and its advertisements reach the scanner.
func TestAScanOutlivesTheSystemBus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newFakeBus(), newFakeBus()
		b, lines := openFakeBus(t, &fakeBuses{next: []*fakeBus{first, second}}, false)
		c, err := newCentral(t.Context(), b, testAdapter, centralConfig{log: b.log})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		heard := make(chan string, 8)
		c.SetDiscoveryCallback(func(p ble.Peripheral, _ []byte) { heard <- p.Address })
		if err := c.StartScanning(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = first.Close()
		time.Sleep(time.Minute)
		if got := callsOf(second, startDiscovery); got != 1 {
			t.Fatalf("%d discoveries started on the next connection, want 1", got)
		}
		if got := lines.count(lostLine); got != 1 {
			t.Errorf("the loss is logged %d times, want once", got)
		}
		const addr = "C0:00:00:00:00:01"
		second.addDevice(&bletest.Peripheral{Address: addr}, 0).advertise(make([]byte, matterServiceDataLength))
		synctest.Wait()
		select {
		case got := <-heard:
			if got != addr {
				t.Errorf("heard %s, want %s", got, addr)
			}
		default:
			t.Error("an advertisement on the next connection is not reported")
		}
	})
}

// TestAScanIsStartedAgainWithTheAdapter: a discovery belongs to the adapter
// of the bluetoothd it was started at. A wanted one is started again when the
// adapter is back, repeated while BlueZ refuses it, and an unwanted one is
// not.
func TestAScanIsStartedAgainWithTheAdapter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newFakeBus()
		l := &logLines{}
		c, err := newCentral(t.Context(), b, testAdapter, centralConfig{log: slog.New(l)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if err := c.StartScanning(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.failWith(startDiscovery, dbus.Error{Name: "org.bluez.Error.NotReady"})
		adapterRemoved(b, testAdapter)
		adapterAdded(b, testAdapter)
		time.Sleep(time.Minute)
		refused := callsOf(b, startDiscovery) - 1
		if refused < 2 {
			t.Fatalf("a refused discovery was started %d times after the adapter's return, want it repeated", refused)
		}
		if got := l.count("WARN"); got != 1 {
			t.Errorf("the refusal is logged %d times, want once", got)
		}
		b.clearErr(startDiscovery)
		time.Sleep(time.Minute)
		if got := callsOf(b, startDiscovery) - 1 - refused; got != 1 {
			t.Errorf("%d discoveries started once BlueZ accepts them, want 1", got)
		}
		if err := c.StopScanning(t.Context()); err != nil {
			t.Fatal(err)
		}
		before := callsOf(b, startDiscovery)
		adapterRemoved(b, testAdapter)
		adapterAdded(b, testAdapter)
		time.Sleep(time.Minute)
		if got := callsOf(b, startDiscovery) - before; got != 0 {
			t.Errorf("%d discoveries started after the scan ended, want none", got)
		}
	})
}

// TestTheAdapterTakesTheDevicesWithIt: what an adapter knew is forgotten when
// it leaves, and when a bluetoothd that died without a word is back.
func TestTheAdapterTakesTheDevicesWithIt(t *testing.T) {
	for name, leave := range map[string]func(*fakeBus){
		"removed":  func(b *fakeBus) { adapterRemoved(b, testAdapter) },
		"replaced": func(b *fakeBus) { adapterAdded(b, testAdapter) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newFakeBus()
				c, err := newCentral(t.Context(), b, testAdapter, centralConfig{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = c.Close() }()
				b.addDevice(&bletest.Peripheral{Address: "C0:00:00:00:00:01"}, 0).advertise(make([]byte, matterServiceDataLength))
				synctest.Wait()
				leave(b)
				synctest.Wait()
				heard := 0
				c.SetDiscoveryCallback(func(ble.Peripheral, []byte) { heard++ })
				if heard != 0 {
					t.Error("a device of the adapter that is gone is still reported")
				}
			})
		})
	}
}

// TestAwaitRadio: opened before the system bus is up, a radio is taken up
// when BlueZ brings the adapter; without the option it is an error.
func TestAwaitRadio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := withoutAdapter()
		f := &fakeBuses{down: errNoBus, next: []*fakeBus{b}}
		if _, err := openBus(t.Context(), busConfig{dial: f.dial, adapter: testAdapter, log: slog.Default()}); !errors.Is(err, errNoBus) {
			t.Fatalf("without AwaitRadio = %v, want the connect's error", err)
		}
		lb, _ := openFakeBus(t, f, true)
		p, err := newPeripheral(t.Context(), lb, testAdapter, peripheralConfig{log: lb.log, await: true})
		if err != nil {
			t.Fatalf("with AwaitRadio = %v", err)
		}
		defer func() { _ = p.Close() }()
		radio := &Peripheral{p}
		if _, err := p.RegisterService(t.Context(), nil); err == nil {
			t.Error("a service registered without a radio")
		}
		if err := radio.RadioErr(); !errors.Is(err, errNoBus) {
			t.Errorf("RadioErr without a system bus = %v, want the connect's error", err)
		}
		f.setDown(nil)
		time.Sleep(time.Minute)
		if err := radio.RadioErr(); !errors.Is(err, ErrNoAdapter) {
			t.Errorf("RadioErr without an adapter = %v, want ErrNoAdapter", err)
		}
		adapterAdded(b, testAdapter)
		synctest.Wait()
		if err := radio.RadioErr(); err != nil {
			t.Errorf("RadioErr once the adapter is there = %v", err)
		}
		if _, err := p.RegisterService(t.Context(), nil); err != nil {
			t.Errorf("RegisterService once the adapter is there = %v", err)
		}
		if err := p.Advertise(t.Context(), testAdvertisement()); err != nil {
			t.Errorf("Advertise once the adapter is there = %v", err)
		}
	})
}

// TestAwaitRadioTellsAMissingRight: waiting does not give a caller the right
// to call BlueZ, so its refusal is the constructor's error.
func TestAwaitRadioTellsAMissingRight(t *testing.T) {
	b := newFakeBus()
	b.failWith(methodGetManaged, dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied"})
	f := &fakeBuses{next: []*fakeBus{b}}
	if _, err := openBus(t.Context(), busConfig{dial: f.dial, adapter: testAdapter, log: slog.Default(), await: true}); dbusName(err) != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Fatalf("openBus = %v, want AccessDenied", err)
	}
}

// TestRadioErrFollowsTheAdapter: a radio that opened says at any time whether its
// adapter is there, through a lost adapter and a lost system bus, and that it is
// closed.
func TestRadioErrFollowsTheAdapter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, next := newFakeBus(), newFakeBus()
		f := &fakeBuses{next: []*fakeBus{b, next}}
		lb, _ := openFakeBus(t, f, false)
		c, err := newCentral(t.Context(), lb, testAdapter, centralConfig{log: lb.log})
		if err != nil {
			t.Fatal(err)
		}
		radio := &Central{c}
		check := func(when string, want error) {
			t.Helper()
			synctest.Wait()
			if err := radio.RadioErr(); !errors.Is(err, want) {
				t.Errorf("%s: RadioErr = %v, want %v", when, err, want)
			}
		}
		check("open", nil)
		adapterRemoved(b, testAdapter)
		check("the adapter is gone", ErrNoAdapter)
		adapterAdded(b, testAdapter)
		check("the adapter is back", nil)
		f.setDown(errNoBus)
		_ = b.Close()
		check("the system bus is gone", errBusLost)
		time.Sleep(time.Minute)
		check("the system bus stays away", errNoBus)
		f.setDown(nil)
		time.Sleep(time.Minute)
		check("the system bus is back", nil)
		_ = radio.Close()
		check("closed", errBusLost)
	})
}

// TestTheConnectsErrorNamesTheBus: the error of a system bus that is not there
// says which one was tried.
func TestTheConnectsErrorNamesTheBus(t *testing.T) {
	for address, want := range map[string]string{
		"":                       "bluez: connect to the default system bus (DBUS_SYSTEM_BUS_ADDRESS is not set): ",
		"unix:path=/nowhere/bus": "bluez: connect to the system bus at unix:path=/nowhere/bus: ",
	} {
		t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", address)
		b, err := dialSystemBus(t.Context(), testAdapter)
		if err == nil {
			_ = b.Close()
			t.Logf("%q: a system bus is there", address)
			continue
		}
		if !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: %v, want %s…", address, err, want)
		}
	}
}
