// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Copyright 2019 Nest Labs, Inc, Copyright 2025 NXP, Apache-2.0.

// Structure: parallel to src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp (connectedhomeip) — pin lifts are followed function by function.

package wpasupplicant

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp: log texts and the order of the calls;
//   - src/platform/Linux/WpaSupplicantClient.cpp: the calls cited below.

// The D-Bus names this package speaks: wpa_supplicant's service at its
// root object (connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:64-65
// at 043d5633) and the interfaces of src/platform/Linux/dbus/wpa/DBusWpa.xml,
// DBusWpaInterface.xml and DBusWpaBss.xml there.
const (
	service         = "fi.w1.wpa_supplicant1"
	rootPath        = dbus.ObjectPath("/fi/w1/wpa_supplicant1")
	ifaceRoot       = "fi.w1.wpa_supplicant1"
	ifaceInterface  = "fi.w1.wpa_supplicant1.Interface"
	ifaceBSS        = "fi.w1.wpa_supplicant1.BSS"
	ifaceNetwork    = "fi.w1.wpa_supplicant1.Network"
	ifaceProperties = "org.freedesktop.DBus.Properties"
	methodGet       = ifaceProperties + ".Get"
	methodGetAll    = ifaceProperties + ".GetAll"
	sigPropsChanged = ifaceProperties + ".PropertiesChanged"
	sigScanDone     = ifaceInterface + ".ScanDone"
)

// The interface states the connect follows (DBusWpaInterface.xml's State):
// wpa_supplicant's own state names in lower case (hostap
// wpa_supplicant/dbus/dbus_new_handlers.c:3588-3617 at 6d3d778). Its
// doc/dbus.doxygen:927 does not list "interface_disabled".
const (
	stateAssociating       = "associating"
	stateCompleted         = "completed"
	stateDisconnected      = "disconnected"
	stateInterfaceDisabled = "interface_disabled"
)

// Defaults of [Options]. DefaultInterface is connectedhomeip's
// CHIP_DEVICE_CONFIG_WIFI_STATION_IF_NAME, DefaultConnectTimeout the
// connect deadline its Linux driver advertises as ConnectMaxTimeSeconds
// and enforces, kWiFiConnectNetworkTimeoutSeconds 30
// (src/platform/Linux/NetworkCommissioningDriver.h:60-61, NetworkCommissioningDriver.h:90 at
// 043d5633; 20 at 6170af84, NetworkCommissioningDriver.h:87).
//
// DefaultScanTimeout is a safety net, not the advertised value: the
// cluster keeps advertising ScanMaxTimeSeconds 10 (chip's
// GetScanNetworkTimeoutSeconds, NetworkCommissioningDriver.h:89 at
// 043d5633), but chip's driver sets no timer of its own — it answers at
// wpa_supplicant's ScanDone — and a scan while the station is associated took
// 10.008 s and 9.990 s on the ble-virtual job's mac80211_hwsim radio (run
// 43137917486; 3.72 s unassociated). 30 s ends only a scan that never reports.
const (
	DefaultInterface      = "wlan0"
	DefaultScanTimeout    = 30 * time.Second
	DefaultConnectTimeout = 30 * time.Second
)

// scanReadTimeout bounds reading a finished scan's BSSs: their own
// context derived from the caller's, so a ScanDone close to the scan's
// bound still yields every result.
const scanReadTimeout = 5 * time.Second

// assocMaxRetries and wlanStatusAuthTimeout: an association that ends in
// the IEEE 802.11 status AUTH_TIMEOUT is retried up to eight times
// (connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:57-62,
// src/platform/Linux/WirelessDefs.h:39 at 043d5633).
const (
	assocMaxRetries       = 8
	wlanStatusAuthTimeout = 16
)

// The IEEE 802.11 reason codes connectedhomeip reports as an
// authentication failure (src/platform/Linux/WirelessDefs.h:127-128,
// WirelessDefs.h:140-141, WirelessDefs.h:148 at 043d5633).
const (
	wlanReasonPrevAuthNotValid      = 2
	wlanReasonDeauthLeaving         = 3
	wlanReason4WayHandshakeTimeout  = 15
	wlanReasonGroupKeyUpdateTimeout = 16
	wlanReasonIEEE8021XAuthFailed   = 23
)

const (
	statusSuccess      = uint8(netcommdef.NetworkCommissioningStatusSuccess)
	statusUnknown      = uint8(netcommdef.NetworkCommissioningStatusUnknownError)
	statusNotFound     = uint8(netcommdef.NetworkCommissioningStatusNetworkNotFound)
	statusAuthFailure  = uint8(netcommdef.NetworkCommissioningStatusAuthFailure)
	statusOtherFailure = uint8(netcommdef.NetworkCommissioningStatusOtherConnectionFailure)
)

// disconnectStatus is the NetworkingStatus of a join that wpa_supplicant
// ended with "disconnected" after its association started. Mirrors
// connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp
// at 043d5633 (_OnWpaPropertiesChanged): OtherConnectionFailure by
// default (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:332), AuthFailure for the reasons 2, 3, 15, 16 and 23 of the
// reason's absolute value
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:361, ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:371-379) — wpa_supplicant reports a
// locally generated reason negated.
func disconnectStatus(reason int32) uint8 {
	if reason < 0 {
		reason = -reason
	}
	switch reason {
	case wlanReasonPrevAuthNotValid, wlanReasonDeauthLeaving, wlanReason4WayHandshakeTimeout,
		wlanReasonGroupKeyUpdateTimeout, wlanReasonIEEE8021XAuthFailed:
		return statusAuthFailure
	}
	return statusOtherFailure
}

// timeoutStatus is the NetworkingStatus of a join whose bound expired:
// NetworkNotFound when the association never started, else
// OtherConnectionFailure. Mirrors connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp
// at 043d5633: the connect timer started per attempt
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:922-925) and
// OnWiFiConnectTimeout (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:938-963), errorValue 0.
func timeoutStatus(started bool) uint8 {
	if started {
		return statusOtherFailure
	}
	return statusNotFound
}

// Options configures [New]. The zero value is wlan0 with connectedhomeip's
// maxima. The interface's D-Bus path is resolved once, at New: when
// wpa_supplicant restarts, the Driver's calls fail and the host builds a
// new Driver (its process supervision). When the system-bus connection
// itself is lost (godbus closes the signal channel), the run loop ends and
// every later call fails at once with [debugBusGone].
type Options struct {
	// Interface is the Wi-Fi interface wpa_supplicant manages ("" is
	// wlan0).
	Interface string
	// ScanTimeout bounds the wait for a scan's end (0 is 30 s, see
	// DefaultScanTimeout); ConnectTimeout bounds a join
	// (0 is 30 s). The cluster's own bounds apply as well, through the
	// call's context.
	ScanTimeout, ConnectTimeout time.Duration
	// Logger receives the driver's diagnostics; nil is slog.Default(). The
	// Wi-Fi credential never reaches it.
	Logger *slog.Logger
}

// Driver is a contract.WiFiDriver over wpa_supplicant's D-Bus interface:
// node.Network.WiFi's Driver on a Linux host. Build it with [New]; it
// holds one system-bus connection until [Driver.Close]. A scan and a join
// run one at a time each; a second one while one runs is UnknownError, as
// in connectedhomeip.
type Driver struct {
	bus            bus
	iface          dbus.ObjectPath
	scanTimeout    time.Duration
	connectTimeout time.Duration
	log            *slog.Logger

	mu         sync.Mutex
	scanning   bool          // a scan runs
	scan       chan struct{} // non-nil from the running scan's arming, before its Scan call: it waits for ScanDone
	connecting bool          // a join runs
	radio      chan struct{} // non-nil while a join or a disconnect has the radio, closed at its end
	connect    *attempt      // non-nil while a join follows State

	// register hands the run loop a join's attempt once the join has
	// selected nothing yet (listen).
	register chan *attempt
	// armScan hands the run loop a scan's waiter before its Scan call
	// (ScanNetworks).
	armScan chan *scanWaiter
	// calls counts the scans and joins in flight: Close lets them finish
	// (a failed join removes its network) before it releases the bus.
	calls sync.WaitGroup
	// owed (mu) are networks whose RemoveNetwork failed — a failed join's
	// own, the one before a successful join — removed by sweep before the
	// next join and at Close while wpa_supplicant still lists them; joined
	// (mu) is the network of the last join that ended in Success, the one
	// a later Success leaves behind even when its CurrentNetwork read
	// fails, and the one DisconnectNetwork removes. joinedSSID (mu) is its
	// SSID as wpa_supplicant writes it, "" when it could not be read.
	owed       map[dbus.ObjectPath]struct{}
	joined     dbus.ObjectPath
	joinedSSID string
	// unsettled (mu), when not nil, is the Networks listed before an
	// AddNetwork that ended without wpa_supplicant's answer and whose
	// settling read failed: sweep diffs Networks against it before the next
	// join and at Close; a path AddNetwork hands the driver meanwhile is
	// added to it.
	unsettled []dbus.ObjectPath

	closed    chan struct{}
	closeOnce sync.Once
	closeErr  error
	loopDone  chan struct{}
}

var _ contract.WiFiDriver = (*Driver)(nil)

// scanWaiter is one scan's wait for ScanDone; ready closes once the run
// loop installed it.
type scanWaiter struct {
	done  chan struct{}
	ready chan struct{}
	// abandoned (d.mu) is set once its scan returned: a waiter the run
	// loop takes after its caller gave up is not installed.
	abandoned bool
}

// attempt is one join's view of the interface's State changes. The run
// loop appends to states and never waits on the join: a join in a bus call
// of its own (a property read, a re-select) does not hold the loop, so the
// loop keeps reading the bus — its signal channel stays short, which the
// hand-over's drain by length relies on ([Driver.run]). The queue lives as
// long as one join, which its timeout bounds.
type attempt struct {
	mu     sync.Mutex
	states []string
	// more is signalled (one slot) when states grew.
	more chan struct{}
	// ready is closed once the run loop installed the attempt.
	ready chan struct{}
	// abandoned (d.mu) is set when listen gave up on the hand-over: the
	// run loop does not install the attempt.
	abandoned bool
}

// push queues a State change for the join; it never blocks.
func (a *attempt) push(state string) {
	a.mu.Lock()
	a.states = append(a.states, state)
	a.mu.Unlock()
	select {
	case a.more <- struct{}{}:
	default:
	}
}

// next takes the oldest queued State change, if any.
func (a *attempt) next() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.states) == 0 {
		return "", false
	}
	state := a.states[0]
	a.states[0] = ""
	a.states = a.states[1:]
	return state, true
}

// debugBusGone is the debug text of a call made after the run loop ended
// because the system-bus connection was lost (its signal channel closed):
// the host builds a new Driver.
const debugBusGone = "the driver's bus connection is gone"

// removeTimeout bounds each call that ends a join — the RemoveNetwork of
// a failed join's network, the SelectNetwork of the network it was on
// before, the RemoveNetwork of that one after a join that succeeded —
// which run after the join's own context may have ended.
const removeTimeout = 2 * time.Second

// newDriver brings the interface up over b and starts following its
// signals. Mirrors connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:484-544
// at 043d5633 (_OnWpaInterfaceReady): GetInterface(ifname), on failure
// CreateInterface({"Ifname": ifname}); then auto scan, which would block
// the driver's own scan, is switched off
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:473-481, StopAutoScan
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1379-1399), a failure of that logged, not fatal.
func newDriver(ctx context.Context, b bus, opts Options) (*Driver, error) {
	d := &Driver{
		bus: b, scanTimeout: opts.ScanTimeout, connectTimeout: opts.ConnectTimeout, log: opts.Logger,
		register: make(chan *attempt), armScan: make(chan *scanWaiter),
		closed: make(chan struct{}), loopDone: make(chan struct{}),
		owed: map[dbus.ObjectPath]struct{}{},
	}
	ifname := opts.Interface
	if ifname == "" {
		ifname = DefaultInterface
	}
	if d.scanTimeout <= 0 {
		d.scanTimeout = DefaultScanTimeout
	}
	if d.connectTimeout <= 0 {
		d.connectTimeout = DefaultConnectTimeout
	}
	if d.log == nil {
		d.log = slog.Default()
	}
	var path dbus.ObjectPath
	body, err := b.Call(ctx, rootPath, ifaceRoot+".GetInterface", ifname)
	if err == nil {
		err = dbus.Store(body, &path)
	}
	if err != nil {
		d.log.Info("wpasupplicant: interface not found, creating it", slog.String("iface", ifname), slog.Any("err", err))
		body, err = b.Call(ctx, rootPath, ifaceRoot+".CreateInterface", map[string]dbus.Variant{"Ifname": dbus.MakeVariant(ifname)})
		if err == nil {
			err = dbus.Store(body, &path)
		}
		if err != nil {
			return nil, fmt.Errorf("wpasupplicant: create interface %s: %w", ifname, err)
		}
	}
	d.iface = path
	if err := b.Watch(ctx, path); err != nil {
		return nil, err
	}
	if _, err := b.Call(ctx, path, ifaceInterface+".AutoScan", ""); err != nil {
		d.log.Warn("wpasupplicant: failed to stop auto scan", slog.Any("err", err))
	}
	d.log.Info("wpasupplicant: interface ready", slog.String("iface", ifname), slog.String("path", string(path)))
	go d.run()
	return d, nil
}

// run follows the interface's signals until Close: the scan's end is the
// interface's ScanDone, the State changes come from
// org.freedesktop.DBus.Properties.PropertiesChanged for
// fi.w1.wpa_supplicant1.Interface — connectedhomeip connects "scan-done"
// and GDBus's "g-properties-changed"
// (src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:454-464
// at 043d5633), not wpa_supplicant's own PropertiesChanged signal.
func (d *Driver) run() {
	defer close(d.loopDone)
	sigs := d.bus.Signals()
	for {
		select {
		case <-d.closed:
			return
		case s, ok := <-sigs:
			if !ok {
				return
			}
			d.handle(s)
		case w := <-d.armScan:
			// A scan arms before it calls Scan, as connectedhomeip sets its
			// one-shot scan callback before wpa_supplicant_1_interface_call_scan_sync
			// (src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1419-1420
			// at 043d5633). The signals queued now were sent before that
			// call: a ScanDone among them ended an earlier scan and is
			// dropped. Every ScanDone after the arming ends the wait — also
			// one sent right behind the Scan reply, which a wait armed only
			// after the call returned could find queued already and drop.
			// The accepted consequence, as in connectedhomeip: a ScanDone
			// of a scan another client started that arrives after the
			// arming ends this wait early, and the BSS read returns that
			// scan's results.
			for n := len(sigs); n > 0; n-- {
				s, ok := <-sigs
				if !ok {
					return
				}
				d.handle(s)
			}
			d.installScan(w)
		case a := <-d.register:
			// The signals already queued were sent before the reply of the
			// join's last call before SelectNetwork (godbus delivers a
			// signal into the channel before it reads the next message —
			// while the channel has room: a full channel hands each signal
			// to a goroutine of its own, default_handler.go:316-333 at
			// v5.2.4, so after an overflow len undercounts and order is
			// lost; the run loop keeps the channel short, as nothing it
			// does waits — a join's State changes are queued for it,
			// [attempt]): they belong to the network that
			// was current, to its removal and to the driver's own
			// Disconnect, not to this attempt.
			// They are handled without it — a scan still sees its
			// ScanDone — and the attempt follows only what comes after.
			for n := len(sigs); n > 0; n-- {
				s, ok := <-sigs
				if !ok {
					return
				}
				d.handle(s)
			}
			d.installAttempt(a)
		}
	}
}

// handOverScan hands w to the run loop and waits until the loop installed
// it; a non-empty debug text is why it did not.
func (d *Driver) handOverScan(ctx context.Context, w *scanWaiter) (debugText string) {
	select {
	case d.armScan <- w:
	case <-ctx.Done():
		return "the scan did not start in time"
	case <-d.closed:
		return "the driver is closed"
	case <-d.loopDone:
		return debugBusGone
	}
	select {
	case <-w.ready:
		return ""
	case <-ctx.Done():
		return "the scan did not start in time"
	case <-d.closed:
		return "the driver is closed"
	case <-d.loopDone:
		return debugBusGone
	}
}

// installScan makes w the scan's ScanDone wait, unless its scan already
// returned (its context ended during the hand-over).
func (d *Driver) installScan(w *scanWaiter) {
	d.mu.Lock()
	if !w.abandoned {
		d.scan = w.done
	}
	d.mu.Unlock()
	close(w.ready)
}

// installAttempt makes a the join's view of the State changes, unless
// listen gave up on it.
func (d *Driver) installAttempt(a *attempt) {
	d.mu.Lock()
	if !a.abandoned {
		d.connect = a
	}
	d.mu.Unlock()
	close(a.ready)
}

// loopGone reports whether the run loop ended without Close: the
// system-bus connection was lost.
func (d *Driver) loopGone() bool {
	select {
	case <-d.loopDone:
		return true
	default:
		return false
	}
}

func (d *Driver) handle(s *dbus.Signal) {
	if s == nil || s.Path != d.iface {
		return
	}
	switch s.Name {
	case sigScanDone:
		// The signal's success argument is not read: connectedhomeip's
		// _OnWpaInterfaceScanDone reads the interface's BSSs whatever it
		// says (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1695-1753
		// at 043d5633; success is unused). A ScanDone of a scan another
		// client started ends a waiting scan as well, as there.
		d.mu.Lock()
		ch := d.scan
		d.mu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	case sigPropsChanged:
		if len(s.Body) < 2 {
			return
		}
		if name, _ := s.Body[0].(string); name != ifaceInterface {
			return
		}
		changed, _ := s.Body[1].(map[string]dbus.Variant)
		v, ok := changed["State"]
		if !ok {
			return
		}
		state, ok := v.Value().(string)
		if !ok {
			return
		}
		d.log.Debug("wpasupplicant: interface state", slog.String("state", state))
		d.mu.Lock()
		a := d.connect
		d.mu.Unlock()
		if a != nil {
			a.push(state)
		}
	}
}

// ScanNetworks implements contract.WiFiDriver. Mirrors connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1401-1430
// (StartWiFiScan: one scan at a time, Scan({"Type": "active"})) and
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1695-1753 (_OnWpaInterfaceScanDone: the BSSs read once the scan is
// done, each one's properties, a directed scan filtered by SSID at
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1718-1723) at 043d5633. The wait for ScanDone is armed before the Scan
// call, as connectedhomeip sets its scan callback first
// (SetOneShotScanCallback, ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1419-1420): a
// ScanDone sent right behind the call's reply ends it ([Driver.run]); a
// Scan call that fails disarms it. A scan that does not end within the
// timeout or the call's context is UnknownError — also one whose hand-over
// to the run loop the context or the bound ends first. A scan after the
// system-bus connection was lost fails at once ([debugBusGone]).
func (d *Driver) ScanNetworks(ctx context.Context, ssid []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	d.mu.Lock()
	switch {
	case d.isClosed():
		d.mu.Unlock()
		return statusUnknown, "the driver is closed", nil
	case d.loopGone():
		d.mu.Unlock()
		return statusUnknown, debugBusGone, nil
	case d.scanning:
		d.mu.Unlock()
		return statusUnknown, "a scan is in progress", nil
	}
	d.scanning = true
	d.calls.Add(1)
	d.mu.Unlock()
	var w *scanWaiter
	defer func() {
		d.mu.Lock()
		d.scanning, d.scan = false, nil
		if w != nil {
			w.abandoned = true
		}
		d.mu.Unlock()
		d.calls.Done()
	}()
	// The bound covers the Scan call and the wait for ScanDone only; the
	// reads after it get their own context (scanReadTimeout).
	waitCtx, cancel := context.WithTimeout(ctx, d.scanTimeout)
	defer cancel()

	// Armed before the call, so no ScanDone of this scan can precede it.
	// The hand-over ends with the call's context as well: a run loop held
	// by a join or gone with the bus connection must not keep the call.
	// A waiter the loop takes after the call gave up is marked abandoned
	// by the deferred reset and never installed ([Driver.installScan]).
	w = &scanWaiter{done: make(chan struct{}, 1), ready: make(chan struct{})}
	if debugText := d.handOverScan(waitCtx, w); debugText != "" {
		return statusUnknown, debugText, nil
	}
	if _, err := d.bus.Call(waitCtx, d.iface, ifaceInterface+".Scan", map[string]dbus.Variant{"Type": dbus.MakeVariant("active")}); err != nil {
		// Disarmed at once: no waiter of a scan that never started is
		// left for a ScanDone to fill.
		d.mu.Lock()
		d.scan = nil
		d.mu.Unlock()
		d.log.Info("wpasupplicant: failed to start network scan", slog.Any("err", err))
		return statusUnknown, "scan: " + errName(err), nil
	}
	select {
	case <-w.done:
	case <-waitCtx.Done():
		return statusUnknown, "the scan did not end in time", nil
	case <-d.closed:
		return statusUnknown, "the driver is closed", nil
	case <-d.loopDone:
		return statusUnknown, debugBusGone, nil
	}
	ctx, cancelRead := context.WithTimeout(ctx, scanReadTimeout)
	defer cancelRead()

	var paths []dbus.ObjectPath
	if v, err := d.property(ctx, "BSSs"); err == nil {
		paths, _ = v.Value().([]dbus.ObjectPath)
	} else {
		d.log.Debug("wpasupplicant: no network found", slog.Any("err", err))
	}
	for _, p := range paths {
		props, err := d.getAll(ctx, p, ifaceBSS)
		if err != nil {
			d.log.Debug("wpasupplicant: BSS not found", slog.String("path", string(p)))
			continue
		}
		r, ok := scanResult(props)
		if !ok {
			d.log.Debug("wpasupplicant: BSS dropped", slog.String("path", string(p)))
			continue
		}
		if len(ssid) == 0 || bytes.Equal(r.SSID, ssid) {
			results = append(results, r)
		}
	}
	return statusSuccess, "", results
}

var _ contract.WiFiLinkReporter = (*Driver)(nil)

// CurrentNetwork implements contract.WiFiLinkReporter: the SSID of the
// interface's CurrentNetwork — the network SelectNetwork chose last, which
// after a failed join is the one [Driver.restore] selected again — read
// from that network's Properties, its quotes stripped, as connectedhomeip's
// WpaSupplicantClient::GetConfiguredNetwork reads it
// (src/platform/Linux/WpaSupplicantClient.cpp:380-427 at 043d5633). A
// CurrentNetwork of "/" is no network (GetCurrentNetworkPath,
// WpaSupplicantClient.cpp:397-403). known is false when a read fails or the
// SSID is not a quoted string: wpa_supplicant's form of an SSID it does not
// quote is not decoded here. Each read is bounded by removeTimeout, as the
// put-back's calls are.
func (d *Driver) CurrentNetwork(ctx context.Context) (ssid []byte, known bool) {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	v, err := d.property(ctx, "CurrentNetwork")
	if err != nil {
		return nil, false
	}
	cur, _ := v.Value().(dbus.ObjectPath)
	if cur == "" || cur == "/" {
		return nil, true
	}
	quoted, err := d.networkSSID(ctx, cur)
	if err != nil {
		return nil, false
	}
	if len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
		return nil, false
	}
	return []byte(quoted[1 : len(quoted)-1]), true
}

// networkSSID is the ssid of a network's Properties as wpa_supplicant writes
// it, "" when they have none.
func (d *Driver) networkSSID(ctx context.Context, network dbus.ObjectPath) (string, error) {
	body, err := d.bus.Call(ctx, network, methodGet, ifaceNetwork, "Properties")
	if err != nil {
		return "", err
	}
	var pv dbus.Variant
	if err := dbus.Store(body, &pv); err != nil {
		return "", err
	}
	props, _ := pv.Value().(map[string]dbus.Variant)
	ssid, _ := props["ssid"].Value().(string)
	return ssid, nil
}

// takeRadio waits until no join and no disconnect has the radio and takes it for
// the caller, who gives it back with releaseRadio. A join does not wait for
// another one. A non-empty debug text is why the caller does not have it.
func (d *Driver) takeRadio(ctx context.Context, join bool) (debugText string) {
	for {
		d.mu.Lock()
		switch {
		case d.isClosed():
			d.mu.Unlock()
			return "the driver is closed"
		case d.loopGone():
			d.mu.Unlock()
			return debugBusGone
		case join && d.connecting:
			d.mu.Unlock()
			return "a connect is in progress"
		case d.radio == nil:
			d.radio, d.connecting = make(chan struct{}), join
			d.calls.Add(1)
			d.mu.Unlock()
			return ""
		}
		held := d.radio
		d.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return "the radio was not free in time"
		}
	}
}

func (d *Driver) releaseRadio() {
	d.mu.Lock()
	close(d.radio)
	d.radio, d.connecting, d.connect = nil, false, nil
	d.mu.Unlock()
	d.calls.Done()
}

var _ contract.WiFiDisconnector = (*Driver)(nil)

// DisconnectNetwork implements contract.WiFiDisconnector: it removes the network
// the driver joined from wpa_supplicant, which leaves it, and every network a
// failed join left behind, so none of the credentials the driver handed over
// stays. A network the driver did not join stays as it is, also when the radio
// is on it, and none is selected in place of the one removed. The path of the
// joined network counts as the driver's only while wpa_supplicant lists it with
// the SSID it had: a wpa_supplicant that started anew numbers its networks from
// the beginning.
//
// At a fail-safe revert without a saved network connectedhomeip's Linux platform
// removes every network of the interface, the host's included (RevertConfiguration,
// src/platform/Linux/NetworkCommissioningWiFiDriver.cpp:170-184; ClearNetworks,
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1036-1040
// at 043d5633). Its factory reset on Linux has no Wi-Fi step.
// BD-chip-WpaSupplicantDriver.
//
// It waits for a join that runs, at most until ctx ends; its own calls are bounded
// by removeTimeout. What could not be removed is the error, by its D-Bus error
// name, and is tried again by the next call, before the next join and at Close.
func (d *Driver) DisconnectNetwork(ctx context.Context) error {
	if debugText := d.takeRadio(ctx, false); debugText != "" {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wpasupplicant: disconnect: %s: %w", debugText, err)
		}
		return errors.New("wpasupplicant: disconnect: " + debugText)
	}
	defer d.releaseRadio()
	d.sweep(ctx)
	if err := d.removeJoined(ctx); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.owed) > 0 || d.unsettled != nil {
		return errors.New("wpasupplicant: disconnect: a network of a failed join could not be removed")
	}
	return nil
}

// removeJoined removes the network of the last join that ended in Success, if
// wpa_supplicant still has it. A wpa_supplicant without a Networks property is
// asked for the removal unseen.
func (d *Driver) removeJoined(ctx context.Context) error {
	d.mu.Lock()
	network, ssid := d.joined, d.joinedSSID
	d.mu.Unlock()
	if network == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	v, err := d.property(ctx, "Networks")
	if err != nil && !unknownProperty(err) {
		return errors.New("wpasupplicant: disconnect: the networks are unreadable: " + errName(err))
	}
	ours := true
	if err == nil {
		listed, _ := v.Value().([]dbus.ObjectPath)
		ours = slices.Contains(listed, network)
	}
	if ours && ssid != "" {
		now, err := d.networkSSID(ctx, network)
		if err != nil {
			return errors.New("wpasupplicant: disconnect: the network is unreadable: " + errName(err))
		}
		ours = now == ssid
	}
	if ours {
		if _, err := d.bus.Call(ctx, d.iface, ifaceInterface+".RemoveNetwork", network); err != nil {
			return errors.New("wpasupplicant: disconnect: remove network: " + errName(err))
		}
		d.log.Info("wpasupplicant: removed the joined network", slog.String("path", string(network)))
	}
	d.mu.Lock()
	d.joined, d.joinedSSID = "", ""
	d.mu.Unlock()
	return nil
}

// ConnectNetwork implements contract.WiFiDriver. Mirrors connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp
// at 043d5633: ConnectWiFiNetworkAsync
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:989-1020; one join
// at a time, ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1007-1008;
// the network {ssid, psk, key_mgmt "SAE WPA-PSK"},
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1012-1016) and
// _ConnectWiFiNetworkAsync (IsWiFiInterfaceEnabled and WriteNetwork first,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:871-927): AddNetwork
// (WriteNetwork, ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:880,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1099-1100),
// Disconnect with its errors ignored
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:891-894) and
// SelectNetwork
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:903-910). A disabled
// interface fails
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:882,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:912-914;
// WpaSupplicantClient.cpp:209-215): here before AddNetwork, there after
// SelectNetwork, so wpa_supplicant keeps that network and joins when the
// block is lifted. The verdict follows the interface's State as
// _OnWpaPropertiesChanged does
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:288-438):
// "authenticating", "associating", "4way_handshake",
// "group_handshake" and "associated" start the attempt — wpa_supplicant
// batches State changes, so any of them can be the first one seen
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:298-304,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:409-411);
// "completed" after it is Success (OnAssociationCompleted, OnConnectResult,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:419-437);
// "disconnected" after it fails with the interface's DisconnectReason as
// errorValue (`wpa_supplicant_1_interface_get_disconnect_reason`,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:305-307,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:395) — unless
// AssocStatusCode is AUTH_TIMEOUT with retries left, which selects the network
// again (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:334-359).
// Its status is [disconnectStatus]'s. The join's bound (the timeout or a
// deadline of the call's context) ends it with Success when the interface's
// State then reads "completed" (OnWiFiConnectTimeout,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:944-951), else
// with [timeoutStatus]'s status, errorValue 0 — NetworkNotFound for a network
// wpa_supplicant never began to associate with. A "completed" signalled before
// the attempt started is not taken as Success, where connectedhomeip at
// 043d5633 takes it
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:419-434): a
// signal of the network that was current can still arrive after the hand-over
// ([Driver.run]: godbus delivers a signal that finds the channel full from a
// goroutine of its own, default_handler.go:316-333 at v5.2.4), so such a join
// is decided by the State read at the bound. The call's context cancelled and
// Close end it with UnknownError and errorValue 0; connectedhomeip reports no
// result for a cancelled attempt (CancelConnectWiFiNetwork,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:929-936).
//
// The attempt follows the State changes from SelectNetwork on only
// ([Driver.listen]). connectedhomeip removes every network before it adds
// the new one and disables that one after a failed join
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:965-985,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1036-1067 at 043d5633); here the current network is kept
// until the join has ended: a join that ends in Success removes it then,
// and a join that does not removes the network it added
// ([Driver.removeAdded]) and selects the kept one again ([Driver.restore]), so
// a failed join leaves wpa_supplicant on the network it was on. The network's
// arguments are [networkArgs]'s. The committed network is not saved into
// wpa_supplicant's configuration (no SaveConfig): the node's store keeps it and
// the cluster rejoins it.
func (d *Driver) ConnectNetwork(ctx context.Context, ssid, credentials []byte) (status uint8, debugText string, errorValue int32) {
	ctx, cancel := context.WithTimeout(ctx, d.connectTimeout)
	defer cancel()
	if debugText := d.takeRadio(ctx, true); debugText != "" {
		return statusUnknown, debugText, 0
	}
	defer d.releaseRadio()

	d.sweep(ctx)
	ssidAttr := slog.String("ssid", fmt.Sprintf("%q", ssid))
	network, prev, debugText := d.addNetwork(ctx, ssid, credentials, ssidAttr)
	if debugText != "" {
		return statusUnknown, debugText, 0
	}
	_, _ = d.bus.Call(ctx, d.iface, ifaceInterface+".Disconnect")
	a, debugText := d.listen(ctx)
	if a == nil {
		d.removeAdded(ctx, network)
		d.restore(ctx, prev)
		return statusUnknown, debugText, 0
	}
	if err := d.selectNetwork(ctx, network); err != nil {
		d.removeAdded(ctx, network)
		d.restore(ctx, prev)
		return statusUnknown, "select network: " + errName(err), 0
	}
	status, debugText, errorValue = d.await(ctx, a, network, ssidAttr)
	if status != statusSuccess {
		d.removeAdded(ctx, network)
		d.restore(ctx, prev)
		return status, debugText, errorValue
	}
	d.removePrevious(ctx, prev)
	nameCtx, cancelName := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancelName()
	joinedSSID, err := d.networkSSID(nameCtx, network)
	if err != nil {
		d.log.Debug("wpasupplicant: the joined network's SSID is unreadable", slog.String("path", string(network)), slog.String("reason", errName(err)))
	}
	d.mu.Lock()
	joined := d.joined
	d.joined, d.joinedSSID = network, joinedSSID
	d.mu.Unlock()
	if joined != "" && joined != prev && joined != network {
		// The CurrentNetwork read failed, or another client selected a
		// network meanwhile: the earlier join's network goes as well.
		d.removePrevious(ctx, joined)
	}
	return status, debugText, errorValue
}

// owe records a network whose RemoveNetwork failed, for sweep.
func (d *Driver) owe(network dbus.ObjectPath) {
	d.mu.Lock()
	d.owed[network] = struct{}{}
	d.mu.Unlock()
}

// sweep removes the networks owed (a RemoveNetwork that failed) that
// wpa_supplicant still lists in the interface's Networks; one it no longer
// lists is forgotten, one whose removal fails again stays owed. An
// unsettled AddNetwork is settled first: every path listed now and not in
// unsettled is owed. It runs before a join and at Close, on a context of
// its own bounded by removeTimeout; a failed read of Networks leaves
// everything owed and unsettled.
func (d *Driver) sweep(ctx context.Context) {
	d.mu.Lock()
	unsettled := d.unsettled
	pending := len(d.owed)
	d.mu.Unlock()
	if unsettled == nil && pending == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	v, err := d.property(ctx, "Networks")
	if err != nil {
		d.log.Warn("wpasupplicant: failed to read the networks to remove", slog.String("reason", errName(err)))
		return
	}
	listed, _ := v.Value().([]dbus.ObjectPath)
	if unsettled != nil {
		d.mu.Lock()
		for _, n := range listed {
			if !slices.Contains(d.unsettled, n) {
				d.log.Info("wpasupplicant: an unanswered AddNetwork added a network", slog.String("path", string(n)))
				d.owed[n] = struct{}{}
			}
		}
		d.unsettled = nil
		d.mu.Unlock()
	}
	d.mu.Lock()
	owed := make([]dbus.ObjectPath, 0, len(d.owed))
	for n := range d.owed {
		owed = append(owed, n)
	}
	d.mu.Unlock()
	for _, n := range owed {
		if slices.Contains(listed, n) {
			if _, err := d.bus.Call(ctx, d.iface, ifaceInterface+".RemoveNetwork", n); err != nil {
				d.log.Warn("wpasupplicant: failed to remove a network left behind", slog.String("path", string(n)), slog.String("reason", errName(err)))
				continue
			}
			d.log.Debug("wpasupplicant: removed a network left behind", slog.String("path", string(n)))
		}
		d.mu.Lock()
		delete(d.owed, n)
		d.mu.Unlock()
	}
}

// listen starts the join's attempt: from here on the interface's State
// changes are its own. It runs after the driver's Disconnect has returned
// and right before SelectNetwork, so a change caused by the network that
// was current, its removal or the Disconnect does not decide the join
// (the run loop drains them first). Nil, with the debug text, when the
// driver closed, the run loop ended with the bus connection, or ctx ended
// before the loop took the attempt over; an attempt handed over by then
// is marked abandoned, so the loop does not install it
// ([Driver.installAttempt]).
func (d *Driver) listen(ctx context.Context) (a *attempt, debugText string) {
	a = &attempt{more: make(chan struct{}, 1), ready: make(chan struct{})}
	select {
	case d.register <- a:
		select {
		case <-a.ready:
			return a, ""
		case <-ctx.Done():
			debugText = "the connect did not complete in time"
		case <-d.closed:
			debugText = "the driver is closed"
		case <-d.loopDone:
			debugText = debugBusGone
		}
		d.mu.Lock()
		a.abandoned = true
		d.mu.Unlock()
		return nil, debugText
	case <-ctx.Done():
		return nil, "the connect did not complete in time"
	case <-d.closed:
		return nil, "the driver is closed"
	case <-d.loopDone:
		return nil, debugBusGone
	}
}

// removeAdded removes the network a join added once the join did not end
// in Success — its select failed, the interface disconnected, the timeout,
// the call's context or Close ended it. The credential lives in the node's
// store only, and wpa_supplicant must not keep trying a network whose
// join the node already reported as failed. connectedhomeip disables
// the network and removes it at the next join
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:965-987,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1069-1078 at 043d5633). The call runs on a context of
// its own, since the join's may have ended; a failure is logged by its
// D-Bus error name.
func (d *Driver) removeAdded(ctx context.Context, network dbus.ObjectPath) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if _, err := d.bus.Call(ctx, d.iface, ifaceInterface+".RemoveNetwork", network); err != nil {
		d.log.Warn("wpasupplicant: failed to remove the network of a failed join", slog.String("path", string(network)), slog.String("reason", errName(err)))
		d.owe(network)
		return
	}
	d.log.Debug("wpasupplicant: removed the network of a failed join", slog.String("path", string(network)))
}

// restore selects prev — the network that was current before a join that
// did not end in Success — again, so wpa_supplicant goes back to it; ""
// when there was none. It runs after the added network was removed, on a
// context of its own as [Driver.removeAdded] does; a failure is logged by
// its D-Bus error name.
func (d *Driver) restore(ctx context.Context, prev dbus.ObjectPath) {
	if prev == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if err := d.selectNetwork(ctx, prev); err != nil {
		d.log.Warn("wpasupplicant: failed to select the network of before a failed join", slog.String("path", string(prev)), slog.String("reason", errName(err)))
		return
	}
	d.log.Info("wpasupplicant: selected the network of before a failed join again", slog.String("path", string(prev)))
}

// removePrevious removes prev — the network that was current before a
// join that ended in Success — so wpa_supplicant holds the joined network
// only, as connectedhomeip's removal of every network before a join leaves
// it (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1036-1078
// at 043d5633); "" when there was none. A failure is logged.
func (d *Driver) removePrevious(ctx context.Context, prev dbus.ObjectPath) {
	if prev == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if _, err := d.bus.Call(ctx, d.iface, ifaceInterface+".RemoveNetwork", prev); err != nil {
		d.log.Warn("wpasupplicant: failed to remove the network of before the join", slog.String("path", string(prev)), slog.String("reason", errName(err)))
		d.owe(prev)
		return
	}
	d.log.Debug("wpasupplicant: removed network", slog.String("path", string(prev)))
}

// addNetwork hands the network to wpa_supplicant: the part of
// ConnectNetwork before the State walk. prev is the interface's
// CurrentNetwork, kept until the join has ended ("" when none); when
// that read fails, the network the driver joined last while wpa_supplicant
// still lists it, so a failed join selects it again. A non-empty debugText
// is the failure; then the driver holds no network of this join: an
// AddNetwork that ended without wpa_supplicant's answer is settled by
// [Driver.settleUnanswered], and one whose settlement could not tell its
// network apart — the read of the interface's Networks before it stalled
// or failed — is not sent. A wpa_supplicant that answers it serves no
// Networks property (errUnknownProperty) gets the AddNetwork all the same,
// unsettled when it goes unanswered.
func (d *Driver) addNetwork(ctx context.Context, ssid, credentials []byte, ssidAttr slog.Attr) (network, prev dbus.ObjectPath, debugText string) {
	args, refusal := networkArgs(ssid, credentials)
	if refusal != "" {
		d.log.Warn("wpasupplicant: network refused", slog.String("reason", refusal))
		return "", "", refusal
	}
	if v, err := d.property(ctx, "State"); err == nil {
		if s, _ := v.Value().(string); s == stateInterfaceDisabled {
			d.log.Warn("wpasupplicant: the Wi-Fi interface is disabled (blocked)")
			return "", "", "the Wi-Fi interface is disabled"
		}
	}
	v, curErr := d.property(ctx, "CurrentNetwork")
	if curErr == nil {
		if cur, _ := v.Value().(dbus.ObjectPath); cur != "" && cur != "/" {
			prev = cur
		}
	}
	// The networks listed before the call, to tell the one an unanswered
	// AddNetwork may have added. When the read stalls or fails such a
	// network could not be told apart, so the join fails here and the
	// credential is not sent. A wpa_supplicant that answers it has no such
	// property — chip's mock — is joined without the list, as if the list
	// were not asked: before stays nil and an unanswered AddNetwork cannot
	// be settled.
	var before []dbus.ObjectPath
	v, err := d.property(ctx, "Networks")
	switch {
	case unknownProperty(err):
		d.log.Debug("wpasupplicant: wpa_supplicant serves no Networks property; an unanswered AddNetwork cannot be settled", ssidAttr)
	case err != nil:
		d.log.Warn("wpasupplicant: failed to read the networks before adding one; the network is not added", ssidAttr, slog.String("reason", errName(err)))
		return "", "", "add network: the networks are unreadable: " + errName(err)
	default:
		before, _ = v.Value().([]dbus.ObjectPath)
		if before == nil {
			before = []dbus.ObjectPath{}
		}
	}
	if curErr != nil {
		// The CurrentNetwork is unreadable: the network joined last is
		// the one to go back to, while wpa_supplicant lists it.
		d.mu.Lock()
		joined := d.joined
		d.mu.Unlock()
		if joined != "" && slices.Contains(before, joined) {
			prev = joined
		}
	}
	// The one call that carries the credential: neither its arguments nor
	// its error's text (which a service may build from them) is logged or
	// returned — only the D-Bus error name.
	body, err := d.bus.Call(ctx, d.iface, ifaceInterface+".AddNetwork", args)
	if err == nil {
		err = dbus.Store(body, &network)
	}
	if err != nil {
		d.log.Warn("wpasupplicant: failed to add network", ssidAttr, slog.String("reason", errName(err)))
		if !refused(err) {
			d.settleUnanswered(ctx, before)
		}
		return "", "", "add network: " + errName(err)
	}
	// A path wpa_supplicant hands out now is this join's network, not one
	// owed from before: a removal that failed by its answer may have been
	// carried out, and the path numbered anew.
	d.mu.Lock()
	delete(d.owed, network)
	if d.unsettled != nil {
		d.unsettled = append(d.unsettled, network)
	}
	d.mu.Unlock()
	d.log.Info("wpasupplicant: added network", ssidAttr, slog.String("path", string(network)))
	return network, prev, ""
}

// refused reports whether err is wpa_supplicant's own answer to a call —
// a D-Bus error reply other than the bus daemon's NoReply — taken to mean
// the call was not carried out: AddNetwork removes the network it had added
// before it answers an error (hostap
// wpa_supplicant/dbus/dbus_new_handlers.c:2170-2229 at 6d3d778;
// BD-chip-WpaSupplicantDriver).
// A context error, NoReply, a closed connection or an answer the driver
// cannot read leaves open whether it was.
func refused(err error) bool {
	var de dbus.Error
	var dep *dbus.Error
	switch {
	case errors.As(err, &de):
		return de.Name != errNoReply
	case errors.As(err, &dep):
		return dep.Name != errNoReply
	}
	return false
}

// errNoReply is the bus daemon's error for a call the service never
// answered: the request may still be carried out.
const errNoReply = "org.freedesktop.DBus.Error.NoReply"

// errUnknownProperty is the error chip's wpa_supplicant mock
// (matter/testing/linux/wifi.py at connectedhomeip 6170af84, on
// python-sdbus 0.14.3 in the CHIP harness image) answers a Get of the
// interface's Networks with — it declares no such property —, measured
// over dbus-send in that image.
const errUnknownProperty = "org.freedesktop.DBus.Error.UnknownProperty"

// unknownProperty reports whether err is the service's answer that it
// serves no such property — errUnknownProperty exactly; any other error,
// a timeout or a closed bus included, is not.
func unknownProperty(err error) bool {
	var de dbus.Error
	var dep *dbus.Error
	switch {
	case errors.As(err, &de):
		return de.Name == errUnknownProperty
	case errors.As(err, &dep):
		return dep.Name == errUnknownProperty
	}
	return false
}

// settleUnanswered handles an AddNetwork that ended without
// wpa_supplicant's answer: wpa_supplicant may have carried it out, and
// the network it added — with the credential — has a path the driver was
// never handed. Every path the interface's Networks lists now and did not
// list in before is owed and swept at once (and, while its removal fails,
// before the next join and at Close), so the credential stays in the
// node's store only. The read runs on a context of its own bounded by
// removeTimeout, as the join's may have ended. When it fails
// (wpa_supplicant stalled), before is kept as unsettled and sweep diffs
// against it before the next join and at Close — an earlier unsettled
// list is kept, being the older. before is nil only when wpa_supplicant
// serves no Networks property: then nothing can be told apart and nothing
// is owed, which is logged.
func (d *Driver) settleUnanswered(ctx context.Context, before []dbus.ObjectPath) {
	if before == nil {
		d.log.Warn("wpasupplicant: cannot tell whether the unanswered network was added", slog.String("reason", "wpa_supplicant serves no Networks property"))
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	v, err := d.property(rctx, "Networks")
	if err != nil {
		d.log.Warn("wpasupplicant: cannot tell yet whether the unanswered network was added; settled before the next join or at Close", slog.String("reason", errName(err)))
		d.mu.Lock()
		if d.unsettled == nil {
			d.unsettled = before
		}
		d.mu.Unlock()
		return
	}
	listed, _ := v.Value().([]dbus.ObjectPath)
	added := false
	for _, n := range listed {
		if !slices.Contains(before, n) {
			d.log.Info("wpasupplicant: an unanswered AddNetwork added a network", slog.String("path", string(n)))
			d.owe(n)
			added = true
		}
	}
	if added {
		d.sweep(ctx)
	}
}

// await follows the interface's State to the join's verdict.
func (d *Driver) await(ctx context.Context, a *attempt, network dbus.ObjectPath, ssidAttr slog.Attr) (status uint8, debugText string, errorValue int32) {
	retries := assocMaxRetries
	started := false
	for {
		state, ok := a.next()
		if !ok {
			select {
			case <-ctx.Done():
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					d.log.Info("wpasupplicant: connect cancelled", ssidAttr)
					return statusUnknown, "the connect was cancelled", 0
				}
				if d.completedNow(ctx) {
					d.log.Info("wpasupplicant: connected", ssidAttr)
					return statusSuccess, "", 0
				}
				d.log.Info("wpasupplicant: connect did not complete in time", ssidAttr)
				return timeoutStatus(started), "the connect did not complete in time", 0
			case <-d.closed:
				return statusUnknown, "the driver is closed", 0
			case <-d.loopDone:
				// The bus connection is gone: no State change will come.
				return statusUnknown, debugBusGone, 0
			case <-a.more:
			}
			continue
		}
		switch state {
		case "authenticating", stateAssociating, "4way_handshake", "group_handshake", "associated":
			started = true
		case stateCompleted:
			if started {
				d.log.Info("wpasupplicant: connected", ssidAttr)
				return statusSuccess, "", 0
			}
		case stateDisconnected:
			if !started {
				continue
			}
			started = false
			reason := d.int32Property(ctx, "DisconnectReason")
			assoc := d.int32Property(ctx, "AssocStatusCode")
			d.log.Debug("wpasupplicant: disconnected", slog.Int("code", int(reason)), slog.Int("status_code", int(assoc)))
			if assoc == wlanStatusAuthTimeout && retries > 0 {
				retries--
				d.log.Debug("wpasupplicant: association timeout, retrying", slog.Int("left", retries))
				if err := d.selectNetwork(ctx, network); err == nil {
					continue
				}
			}
			d.log.Info("wpasupplicant: connect failed", ssidAttr, slog.Int("code", int(reason)))
			return disconnectStatus(reason), fmt.Sprintf("disconnected, reason %d", reason), reason
		}
	}
}

// completedNow reads the interface's State once a join's bound expired:
// "completed" is a join that succeeded unseen. Mirrors connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp
// at 043d5633: OnWiFiConnectTimeout reports Success when the station is
// connected
// (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:944-951). The read has a bound of its own, the join's
// context having ended.
func (d *Driver) completedNow(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	v, err := d.property(rctx, "State")
	if err != nil {
		return false
	}
	state, _ := v.Value().(string)
	return state == stateCompleted
}

// selectNetwork selects network, logging a failure.
func (d *Driver) selectNetwork(ctx context.Context, network dbus.ObjectPath) error {
	_, err := d.bus.Call(ctx, d.iface, ifaceInterface+".SelectNetwork", network)
	if err != nil {
		d.log.Warn("wpasupplicant: failed to select network", slog.Any("err", err))
	}
	return err
}

// rawPSKHexLength is the length of a raw WPA PSK written as hex digits:
// 32 bytes.
const rawPSKHexLength = 64

// networkArgs is AddNetwork's argument for the network, or why it is
// refused. The refusal names no byte of the credential.
//
// wpa_supplicant turns a D-Bus string entry into a quoted configuration
// value unless its key is in dont_quote ("ssid" and "psk" are not), and a
// byte array into an unquoted hex string (hostap
// wpa_supplicant/dbus/dbus_new_handlers.c:141-170, dont_quote and
// should_quote_opt, and dbus_new_handlers.c:225-257 in set_network_properties, at 6d3d778).
// A quoted psk is a passphrase of 8 to 63 characters, an unquoted one
// 64 hex digits, the raw PSK (wpa_supplicant/config.c:620-695,
// wpa_config_parse_psk; wpa_supplicant/wpa_supplicant.conf:1171-1175); an
// ssid is a quoted string, a hex string of its octets or an escaped string
// (wpa_supplicant.conf:971-974). So:
//
//   - the SSID goes as a string when it is valid UTF-8 without NUL —
//     connectedhomeip's form
//     (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1012-1014 at
//     043d5633) and what its test mock
//     sees — and as a byte array otherwise, which reaches wpa_supplicant as
//     the hex form of its octets;
//   - a credential of exactly 64 hex digits is the raw PSK and goes as a
//     byte array of its 32 bytes: as a string (connectedhomeip's form)
//     wpa_supplicant would quote it and refuse it as an over-long
//     passphrase. Every other credential goes as a string; one that is not
//     valid UTF-8 or holds a NUL cannot be a D-Bus string and is refused;
//   - a network with a credential offers protected management frames
//     without demanding them, ieee80211w 1, as connectedhomeip
//     (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1016-1017
//     at 043d5633), for an access point that requires them.
//
// Empty credentials join an open network: key_mgmt "NONE" without a psk
// (connectedhomeip sends psk "" with "SAE WPA-PSK").
func networkArgs(ssid, credentials []byte) (args map[string]dbus.Variant, refusal string) {
	args = map[string]dbus.Variant{}
	if utf8.Valid(ssid) && bytes.IndexByte(ssid, 0) < 0 {
		args["ssid"] = dbus.MakeVariant(string(ssid))
	} else {
		args["ssid"] = dbus.MakeVariant(bytes.Clone(ssid))
	}
	if len(credentials) == 0 {
		args["key_mgmt"] = dbus.MakeVariant("NONE")
		return args, ""
	}
	if len(credentials) == rawPSKHexLength {
		if psk, err := hex.DecodeString(string(credentials)); err == nil {
			return withKey(args, psk), ""
		}
	}
	if !utf8.Valid(credentials) || bytes.IndexByte(credentials, 0) >= 0 {
		return nil, "the credential is not valid UTF-8 or holds a NUL; wpa_supplicant's D-Bus AddNetwork takes a passphrase as a string"
	}
	return withKey(args, string(credentials)), ""
}

// withKey adds the settings of a network with a credential, psk a
// passphrase (string) or a raw PSK (bytes).
func withKey(args map[string]dbus.Variant, psk any) map[string]dbus.Variant {
	args["psk"] = dbus.MakeVariant(psk)
	args["key_mgmt"] = dbus.MakeVariant("SAE WPA-PSK")
	args["ieee80211w"] = dbus.MakeVariant(int32(1)) // capable
	return args
}

// int32Property is one of the interface's int properties, 0 when the
// service does not serve it (connectedhomeip's test mock serves
// DisconnectReason but no AssocStatusCode, matter/testing/linux/wifi.py:786-824
// at 043d5633).
func (d *Driver) int32Property(ctx context.Context, name string) int32 {
	v, err := d.property(ctx, name)
	if err != nil {
		return 0
	}
	n, _ := v.Value().(int32)
	return n
}

// property reads one of the interface's properties
// (org.freedesktop.DBus.Properties.Get).
func (d *Driver) property(ctx context.Context, name string) (dbus.Variant, error) {
	body, err := d.bus.Call(ctx, d.iface, methodGet, ifaceInterface, name)
	if err != nil {
		return dbus.Variant{}, err
	}
	var v dbus.Variant
	if err := dbus.Store(body, &v); err != nil {
		return dbus.Variant{}, fmt.Errorf("%s.%s: %w", ifaceInterface, name, err)
	}
	return v, nil
}

// getAll reads an object's properties (org.freedesktop.DBus.Properties.GetAll),
// as a GDBus proxy loads them.
func (d *Driver) getAll(ctx context.Context, path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	body, err := d.bus.Call(ctx, path, methodGetAll, iface)
	if err != nil {
		return nil, err
	}
	var props map[string]dbus.Variant
	if err := dbus.Store(body, &props); err != nil {
		return nil, fmt.Errorf("%s: %w", iface, err)
	}
	return props, nil
}

// isClosed reports whether Close ran.
func (d *Driver) isClosed() bool {
	select {
	case <-d.closed:
		return true
	default:
		return false
	}
}

// Close ends a waiting scan or join (UnknownError) and releases the bus.
// It is idempotent.
func (d *Driver) Close() error {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		close(d.closed)
		d.mu.Unlock()
		// A join ended by Close removes its network over the bus first,
		// and the networks still owed go with it.
		d.calls.Wait()
		d.sweep(context.Background())
		d.closeErr = d.bus.Close()
		<-d.loopDone
	})
	return d.closeErr
}

// errName is err's D-Bus error name, "failed" when it has none: the text
// a debug text carries.
func errName(err error) string {
	var de dbus.Error
	var dep *dbus.Error
	switch {
	case errors.As(err, &de):
		return de.Name
	case errors.As(err, &dep):
		return dep.Name
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err.Error()
	}
	return "failed"
}
