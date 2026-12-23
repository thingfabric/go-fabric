// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
)

const testCredential = "s3cr3t-Pa55phrase-NEVER-LOGGED"

// syncBuffer is a log sink safe for the driver's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// startDriver brings a driver up over b, its log at Debug into the
// returned buffer.
func startDriver(t *testing.T, b *fakeBus, opts Options) (*Driver, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	opts.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d, err := newDriver(t.Context(), b, opts)
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	b.mu.Lock()
	b.scanArmed = func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.scan != nil
	}
	b.mu.Unlock()
	t.Cleanup(func() { _ = d.Close() })
	return d, logs
}

// TestBringUp: GetInterface names the interface; when wpa_supplicant does
// not manage it, CreateInterface({"Ifname": …}) does; auto scan is
// switched off, and its failure is not fatal. Both failing is New's error.
func TestBringUp(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	d, _ := startDriver(t, b, Options{Interface: "wlp2s0"})
	if d.iface != fakeIface {
		t.Errorf("interface %q", d.iface)
	}
	calls := b.callsCopy()
	if len(calls) != 2 || calls[0].method != ifaceRoot+".GetInterface" || calls[0].path != rootPath || calls[0].args[0] != "wlp2s0" ||
		calls[1].method != ifaceInterface+".AutoScan" || calls[1].path != fakeIface || calls[1].args[0] != "" {
		t.Fatalf("calls %+v", calls)
	}

	b = newFakeBus()
	b.fail[ifaceRoot+".GetInterface"] = dbus.NewError("fi.w1.wpa_supplicant1.InterfaceUnknown", nil)
	b.fail[ifaceInterface+".AutoScan"] = dbus.NewError("fi.w1.wpa_supplicant1.UnknownError", nil)
	startDriver(t, b, Options{})
	calls = b.callsCopy()
	if len(calls) != 3 || calls[1].method != ifaceRoot+".CreateInterface" {
		t.Fatalf("calls %+v", calls)
	}
	args, _ := calls[1].args[0].(map[string]dbus.Variant)
	if v, _ := args["Ifname"].Value().(string); v != "wlan0" || len(args) != 1 {
		t.Errorf("CreateInterface args %v", args)
	}

	b = newFakeBus()
	b.fail[ifaceRoot+".GetInterface"] = dbus.NewError("fi.w1.wpa_supplicant1.InterfaceUnknown", nil)
	b.fail[ifaceRoot+".CreateInterface"] = dbus.NewError("fi.w1.wpa_supplicant1.UnknownError", nil)
	if _, err := newDriver(t.Context(), b, Options{Logger: slog.New(slog.DiscardHandler)}); err == nil || !strings.Contains(err.Error(), "wlan0") {
		t.Errorf("newDriver = %v, want the create error", err)
	}
}

func bssProps(ssid string, bssid []byte, signal int16, freq uint16, wpa, rsn []string) map[string]dbus.Variant {
	p := map[string]dbus.Variant{
		"SSID": dbus.MakeVariant([]byte(ssid)), "BSSID": dbus.MakeVariant(bssid),
		"Signal": dbus.MakeVariant(signal), "Frequency": dbus.MakeVariant(freq),
	}
	if wpa != nil {
		p["WPA"] = dbus.MakeVariant(map[string]dbus.Variant{"KeyMgmt": dbus.MakeVariant(wpa)})
	}
	if rsn != nil {
		p["RSN"] = dbus.MakeVariant(map[string]dbus.Variant{"KeyMgmt": dbus.MakeVariant(rsn)})
	}
	return p
}

var bssid1 = []byte{0x02, 0, 0x5E, 0x10, 0, 1}

// TestScan: an active scan, its results read once ScanDone arrives —
// signal clamped into int8, band and channel from the frequency, the
// security from the key managements — a malformed or vanished BSS
// dropped, and a directed scan filtered by SSID.
func TestScan(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	paths := []dbus.ObjectPath{"/b/1", "/b/2", "/b/3", "/b/4", "/b/gone", "/b/longssid", "/b/badbssid"}
	b.props["BSSs"] = dbus.MakeVariant(paths)
	b.bss["/b/1"] = bssProps("lab", bssid1, -200, 2437, nil, []string{"wpa-psk", "sae"})
	b.bss["/b/2"] = bssProps("lab5", bssid1, 300, 5180, []string{"wpa-psk"}, nil)
	b.bss["/b/3"] = bssProps("lab6", bssid1, -40, 5975, nil, []string{"wpa-eap"})
	b.bss["/b/4"] = bssProps("open", bssid1, -60, 2412, nil, nil)
	b.bss["/b/longssid"] = bssProps(strings.Repeat("x", 33), bssid1, -60, 2412, nil, nil)
	b.bss["/b/badbssid"] = bssProps("bad", []byte{1, 2, 3}, -60, 2412, nil, nil)
	d, _ := startDriver(t, b, Options{})

	status, debug, results := d.ScanNetworks(t.Context(), nil)
	if status != statusSuccess || debug != "" {
		t.Fatalf("ScanNetworks = %d %q", status, debug)
	}
	calls := b.callsCopy()
	scan := calls[2]
	if scan.method != ifaceInterface+".Scan" {
		t.Fatalf("calls %+v", calls)
	}
	if args, _ := scan.args[0].(map[string]dbus.Variant); len(args) != 1 || args["Type"].Value() != "active" {
		t.Errorf("Scan args %v", scan.args)
	}
	type want struct {
		ssid    string
		sec     netcommdef.WiFiSecurityBitmap
		band    netcommdef.WiFiBandEnum
		channel uint16
		rssi    int8
	}
	wants := []want{
		{"lab", netcommdef.WiFiSecurityWpa2Personal | netcommdef.WiFiSecurityWpa3Personal, netcommdef.WiFiBandV2G4, 6, -128},
		{"lab5", netcommdef.WiFiSecurityWpaPersonal, netcommdef.WiFiBandV5G, 36, 127},
		{"lab6", 0, netcommdef.WiFiBandV6G, 5, -40},
		{"open", netcommdef.WiFiSecurityUnencrypted, netcommdef.WiFiBandV2G4, 1, -60},
	}
	if len(results) != len(wants) {
		t.Fatalf("%d results: %+v", len(results), results)
	}
	for i, w := range wants {
		r := results[i]
		if string(r.SSID) != w.ssid || r.Security != uint8(w.sec) || r.Band != uint8(w.band) || !r.HasBand || r.Channel != w.channel ||
			r.RSSI != w.rssi || !r.HasRSSI || !bytes.Equal(r.BSSID, bssid1) {
			t.Errorf("result %d = %+v, want %+v", i, r, w)
		}
	}

	_, _, results = d.ScanNetworks(t.Context(), []byte("lab5"))
	if len(results) != 1 || string(results[0].SSID) != "lab5" {
		t.Errorf("directed scan %+v", results)
	}
}

// TestScanWithoutBSSs: a scan whose BSSs the service does not serve is a
// Success without networks (chip's "no network found").
func TestScanWithoutBSSs(t *testing.T) {
	t.Parallel()
	d, _ := startDriver(t, newFakeBus(), Options{})
	if status, _, results := d.ScanNetworks(t.Context(), nil); status != statusSuccess || len(results) != 0 {
		t.Errorf("ScanNetworks = %d, %v", status, results)
	}
}

// TestScanOneAtATime: a second scan while one waits is UnknownError; the
// scan's timeout is UnknownError; Close ends a waiting scan.
func TestScanOneAtATime(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.noScanDone = true
	d, _ := startDriver(t, b, Options{ScanTimeout: time.Hour})
	first := make(chan uint8)
	go func() {
		status, _, _ := d.ScanNetworks(context.Background(), nil)
		first <- status
	}()
	waitFor(t, func() bool { return slices.Contains(b.called(), ifaceInterface+".Scan") })
	if status, debug, _ := d.ScanNetworks(t.Context(), nil); status != statusUnknown || debug == "" {
		t.Errorf("second scan = %d %q", status, debug)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if status := <-first; status != statusUnknown {
		t.Errorf("scan ended by Close = %d", status)
	}

	b = newFakeBus()
	b.noScanDone = true
	d, _ = startDriver(t, b, Options{ScanTimeout: 20 * time.Millisecond})
	if status, debug, _ := d.ScanNetworks(t.Context(), nil); status != statusUnknown || !strings.Contains(debug, "in time") {
		t.Errorf("timed-out scan = %d %q", status, debug)
	}
}

// waitFor waits until cond holds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatal("condition not reached")
		case <-tick.C:
		}
	}
}

// addNetworkArgs is the argument of the driver's last AddNetwork.
func addNetworkArgs(t *testing.T, b *fakeBus) map[string]dbus.Variant {
	t.Helper()
	calls := b.callsCopy()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].method == ifaceInterface+".AddNetwork" {
			args, _ := calls[i].args[0].(map[string]dbus.Variant)
			return args
		}
	}
	t.Fatal("no AddNetwork")
	return nil
}

// TestConnect: the current network is removed, the network added
// ({ssid, psk, key_mgmt "SAE WPA-PSK", ieee80211w 1}), the interface disconnected and
// the network selected, in that order; "completed" after "associating" is
// Success.
func TestConnect(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["CurrentNetwork"] = dbus.MakeVariant(dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/7"))
	b.props["State"] = dbus.MakeVariant(stateCompleted)
	d, _ := startDriver(t, b, Options{})
	status, debug, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	if status != statusSuccess || debug != "" || errValue != 0 {
		t.Fatalf("ConnectNetwork = %d %q %d", status, debug, errValue)
	}
	want := []string{
		ifaceRoot + ".GetInterface", ifaceInterface + ".AutoScan",
		ifaceInterface + ".AddNetwork", ifaceInterface + ".Disconnect", ifaceInterface + ".SelectNetwork", ifaceInterface + ".RemoveNetwork",
	}
	if got := b.called(); !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
	calls := b.callsCopy()
	for _, c := range calls {
		switch c.method {
		case ifaceInterface + ".RemoveNetwork":
			if c.args[0] != dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/7") {
				t.Errorf("RemoveNetwork %v", c.args)
			}
		case ifaceInterface + ".SelectNetwork":
			if c.args[0] != fakeNetwork {
				t.Errorf("SelectNetwork %v", c.args)
			}
		}
	}
	args := addNetworkArgs(t, b)
	if len(args) != 4 || args["ieee80211w"].Value() != int32(1) || args["ssid"].Value() != "lab" || args["psk"].Value() != testCredential || args["key_mgmt"].Value() != "SAE WPA-PSK" {
		t.Errorf("AddNetwork %v", args)
	}
}

// TestConnectCompletedNeedsAssociating: a "completed" signalled without
// an association state before it is no verdict (it may be the previous
// network's, delivered late); the one after it is.
func TestConnectCompletedNeedsAssociating(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) { b.setStateLocked(stateCompleted) }
	d, _ := startDriver(t, b, Options{})
	result := make(chan uint8, 1)
	go func() {
		status, _, _ := d.ConnectNetwork(context.Background(), []byte("lab"), []byte(testCredential))
		result <- status
	}()
	<-b.selected
	select {
	case s := <-result:
		t.Fatalf("verdict %d on a completed without associating", s)
	case <-time.After(50 * time.Millisecond):
	}
	b.setState("associating")
	b.setState(stateCompleted)
	if s := <-result; s != statusSuccess {
		t.Errorf("verdict %d", s)
	}
}

// TestConnectDisconnected: a "disconnected" after "associating" fails
// with the interface's DisconnectReason as errorValue — AuthFailure for
// the locally generated -3 (DEAUTH_LEAVING, by its absolute value); a
// "disconnected" before it (the Disconnect call's own) is not.
func TestConnectDisconnected(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["State"] = dbus.MakeVariant(stateCompleted) // Disconnect walks to disconnected first
	b.props["DisconnectReason"] = dbus.MakeVariant(int32(-3))
	b.props["AssocStatusCode"] = dbus.MakeVariant(int32(1))
	b.onSelect = func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
	}
	d, logs := startDriver(t, b, Options{})
	status, debug, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	if status != statusAuthFailure || errValue != -3 || !strings.Contains(debug, "-3") {
		t.Errorf("ConnectNetwork = %d %q %d", status, debug, errValue)
	}
	if strings.Contains(logs.String(), testCredential) || strings.Contains(debug, testCredential) {
		t.Error("the credential leaked")
	}
}

// TestConnectAuthTimeoutRetry: a disconnect with AssocStatusCode
// AUTH_TIMEOUT selects the network again, up to eight times; the ninth
// is the failure. A retry that then completes is Success.
func TestConnectAuthTimeoutRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completes int // the select that completes; 0 none
		selects   int
		status    uint8
	}{
		{"exhausted", 0, 1 + assocMaxRetries, statusAuthFailure}, // reason 15
		{"recovers", 5, 5, statusSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			b.props["AssocStatusCode"] = dbus.MakeVariant(int32(wlanStatusAuthTimeout))
			b.props["DisconnectReason"] = dbus.MakeVariant(int32(15))
			b.onSelect = func(b *fakeBus, n int) {
				b.setStateLocked("associating")
				if n == tc.completes {
					b.setStateLocked(stateCompleted)
					return
				}
				b.setStateLocked(stateDisconnected)
			}
			d, _ := startDriver(t, b, Options{})
			status, _, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
			if status != tc.status {
				t.Errorf("status %d, want %d", status, tc.status)
			}
			if tc.status != statusSuccess && errValue != 15 {
				t.Errorf("errorValue %d", errValue)
			}
			b.mu.Lock()
			selects := b.selects
			b.mu.Unlock()
			if selects != tc.selects {
				t.Errorf("%d selects, want %d", selects, tc.selects)
			}
		})
	}
}

// TestConnectWithoutStatusProperties: a service that serves neither
// DisconnectReason nor AssocStatusCode fails with OtherConnectionFailure,
// errorValue 0 and no retry.
func TestConnectWithoutStatusProperties(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
	}
	d, _ := startDriver(t, b, Options{})
	status, _, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	b.mu.Lock()
	selects := b.selects
	b.mu.Unlock()
	if status != statusOtherFailure || errValue != 0 || selects != 1 {
		t.Errorf("ConnectNetwork = %d %d after %d selects", status, errValue, selects)
	}
}

// TestConnectFailureStatus: the NetworkingStatus of a failed join, as
// connectedhomeip's driver at 043d5633 reports it and TC-CNET-4.23 reads
// it from LastNetworkingStatus: a network wpa_supplicant never begins to
// associate with (its mock stays "scanning" on a wrong SSID) is
// NetworkNotFound at the timeout; a disconnect with reason 2, 3, 15, 16 or
// 23 (the mock's wrong passphrase is -23) is AuthFailure; any other reason
// is OtherConnectionFailure. errorValue is the reason as read.
func TestConnectFailureStatus(t *testing.T) {
	t.Parallel()
	scans := func(b *fakeBus, _ int) { b.setStateLocked("scanning") }
	disconnectsWith := func(reason int32) func(b *fakeBus) {
		return func(b *fakeBus) {
			b.props["DisconnectReason"] = dbus.MakeVariant(reason)
			b.props["AssocStatusCode"] = dbus.MakeVariant(int32(0))
			b.onSelect = func(b *fakeBus, _ int) {
				b.setStateLocked("associating")
				b.setStateLocked("associated")
				b.setStateLocked(stateDisconnected)
			}
		}
	}
	for _, tc := range []struct {
		name     string
		setup    func(b *fakeBus)
		status   uint8
		errValue int32
	}{
		{"wrong ssid", func(b *fakeBus) { b.onSelect = scans }, statusNotFound, 0},
		{"reason -23", disconnectsWith(-23), statusAuthFailure, -23},
		{"reason 23", disconnectsWith(23), statusAuthFailure, 23},
		{"reason 2", disconnectsWith(2), statusAuthFailure, 2},
		{"reason 3", disconnectsWith(3), statusAuthFailure, 3},
		{"reason 15", disconnectsWith(15), statusAuthFailure, 15},
		{"reason 16", disconnectsWith(16), statusAuthFailure, 16},
		{"reason 4", disconnectsWith(4), statusOtherFailure, 4},
		{"reason 1", disconnectsWith(1), statusOtherFailure, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			tc.setup(b)
			d, _ := startDriver(t, b, Options{ConnectTimeout: 50 * time.Millisecond})
			status, debug, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
			if status != tc.status || errValue != tc.errValue {
				t.Errorf("ConnectNetwork = %d %q %d, want %d with errorValue %d", status, debug, errValue, tc.status, tc.errValue)
			}
		})
	}
}

// TestConnectAssociationStates: each of the states connectedhomeip at
// 043d5633 counts as the start of an association, seen as the first one
// (wpa_supplicant batches State changes), starts the attempt: a
// "disconnected" after it is the disconnect's status, a timeout after it
// OtherConnectionFailure, a "completed" after it Success.
func TestConnectAssociationStates(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"authenticating", "associating", "4way_handshake", "group_handshake", "associated"} {
		for _, tc := range []struct {
			end    string // "" stalls until the timeout
			status uint8
		}{
			{stateDisconnected, statusAuthFailure},
			{"", statusOtherFailure},
			{stateCompleted, statusSuccess},
		} {
			t.Run(first+"/"+tc.end, func(t *testing.T) {
				t.Parallel()
				b := newFakeBus()
				b.props["DisconnectReason"] = dbus.MakeVariant(int32(23))
				b.onSelect = func(b *fakeBus, _ int) {
					b.setStateLocked(first)
					if tc.end != "" {
						b.setStateLocked(tc.end)
					}
				}
				d, _ := startDriver(t, b, Options{ConnectTimeout: 50 * time.Millisecond})
				if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != tc.status {
					t.Errorf("ConnectNetwork = %d %q, want %d", status, debug, tc.status)
				}
			})
		}
	}
}

// TestConnectStateAtTheBound: at the join's bound the interface's State
// is read once — "completed" is Success, as connectedhomeip's
// OnWiFiConnectTimeout reports a station connected by then; a "completed"
// signalled without an association before it whose State no longer reads
// so is not.
func TestConnectStateAtTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		live   string
		status uint8
	}{
		{"completed", stateCompleted, statusSuccess},
		{"stale completed", "scanning", statusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			b.onSelect = func(b *fakeBus, _ int) {
				b.setStateLocked(stateCompleted)
				b.props["State"] = dbus.MakeVariant(tc.live)
			}
			d, _ := startDriver(t, b, Options{ConnectTimeout: 50 * time.Millisecond})
			if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != tc.status {
				t.Errorf("ConnectNetwork = %d %q, want %d", status, debug, tc.status)
			}
		})
	}
}

// TestConnectInterfaceDisabled: a disabled interface fails before any
// network is added.
func TestConnectInterfaceDisabled(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["State"] = dbus.MakeVariant(stateInterfaceDisabled)
	d, _ := startDriver(t, b, Options{})
	status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	if status != statusUnknown || !strings.Contains(debug, "disabled") || slices.Contains(b.called(), ifaceInterface+".AddNetwork") {
		t.Errorf("ConnectNetwork = %d %q, calls %v", status, debug, b.called())
	}
}

// TestConnectTimeoutAndOneAtATime: a join that associates and never
// completes is OtherConnectionFailure with errorValue 0 at the timeout; a
// second join while one waits is UnknownError; Close ends a waiting join.
func TestConnectTimeoutAndOneAtATime(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) { b.setStateLocked("associating") }
	d, _ := startDriver(t, b, Options{ConnectTimeout: 20 * time.Millisecond})
	if status, debug, errValue := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusOtherFailure || errValue != 0 || !strings.Contains(debug, "in time") {
		t.Errorf("timed-out connect = %d %q %d", status, debug, errValue)
	}

	b = newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) { b.setStateLocked("associating") }
	d, _ = startDriver(t, b, Options{ConnectTimeout: time.Hour})
	first := make(chan uint8)
	go func() {
		status, _, _ := d.ConnectNetwork(context.Background(), []byte("lab"), []byte(testCredential))
		first <- status
	}()
	<-b.selected
	if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusUnknown || !strings.Contains(debug, "in progress") {
		t.Errorf("second connect = %d %q", status, debug)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if status := <-first; status != statusUnknown {
		t.Errorf("connect ended by Close = %d", status)
	}
	if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), nil); status != statusUnknown {
		t.Errorf("connect after Close = %d", status)
	}
}

// TestConnectOpenNetwork: empty credentials add the network with key_mgmt
// "NONE" and no psk.
func TestConnectOpenNetwork(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	d, _ := startDriver(t, b, Options{})
	if status, _, _ := d.ConnectNetwork(t.Context(), []byte("guest"), nil); status != statusSuccess {
		t.Fatalf("status %d", status)
	}
	args := addNetworkArgs(t, b)
	if _, ok := args["psk"]; ok || len(args) != 2 || args["ssid"].Value() != "guest" || args["key_mgmt"].Value() != "NONE" {
		t.Errorf("AddNetwork %v", args)
	}
}

// TestConnectNonUTF8SSID: an SSID that is not valid UTF-8 or holds a NUL
// goes as a byte array (wpa_supplicant writes it as the hex form of its
// octets); one that is valid UTF-8 stays a string.
func TestConnectNonUTF8SSID(t *testing.T) {
	t.Parallel()
	for _, ssid := range [][]byte{{0xff, 0xfe, 'a'}, []byte("la\x00b")} {
		b := newFakeBus()
		d, logs := startDriver(t, b, Options{})
		status, debug, _ := d.ConnectNetwork(t.Context(), ssid, []byte(testCredential))
		if status != statusSuccess {
			t.Errorf("ConnectNetwork(%q) = %d %q", ssid, status, debug)
		}
		if got, ok := addNetworkArgs(t, b)["ssid"].Value().([]byte); !ok || !bytes.Equal(got, ssid) {
			t.Errorf("AddNetwork ssid %v, want the bytes %q", addNetworkArgs(t, b)["ssid"], ssid)
		}
		if strings.Contains(logs.String(), testCredential) {
			t.Error("the credential leaked")
		}
	}
}

// TestConnectRawPSK: a credential of exactly 64 hex digits is the raw PSK
// and goes as its 32 bytes; a 63-character passphrase and a 64-character
// credential that is not hex stay strings.
func TestConnectRawPSK(t *testing.T) {
	t.Parallel()
	raw := strings.Repeat("0123456789abcdEF", 4)
	for _, tc := range []struct {
		cred  string
		bytes bool
	}{
		{raw, true},
		{strings.Repeat("p", 63), false},
		{strings.Repeat("g", 64), false},
		{raw[:62] + "zz", false},
	} {
		b := newFakeBus()
		d, logs := startDriver(t, b, Options{})
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(tc.cred)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q", status, debug)
		}
		args := addNetworkArgs(t, b)
		if args["ieee80211w"].Value() != int32(1) || args["key_mgmt"].Value() != "SAE WPA-PSK" {
			t.Errorf("AddNetwork key_mgmt %v, ieee80211w %v", args["key_mgmt"], args["ieee80211w"])
		}
		psk := args["psk"].Value()
		if tc.bytes {
			want, _ := hex.DecodeString(raw)
			if got, ok := psk.([]byte); !ok || !bytes.Equal(got, want) || len(got) != 32 {
				t.Errorf("psk %T, want the 32 raw bytes", psk)
			}
		} else if got, ok := psk.(string); !ok || got != tc.cred {
			t.Errorf("psk %T, want the string", psk)
		}
		if strings.Contains(strings.ToLower(logs.String()), strings.ToLower(tc.cred)) {
			t.Error("the credential leaked")
		}
	}
}

// TestConnectIgnoresStatesBeforeSelect: State changes from before the
// join's SelectNetwork — the network that was current, its removal, the
// driver's own Disconnect — do not decide the join.
func TestConnectIgnoresStatesBeforeSelect(t *testing.T) {
	t.Parallel()
	// A stale "associating" before Disconnect's "disconnected": the new
	// network then walks to completed.
	b := newFakeBus()
	b.props["State"] = dbus.MakeVariant(stateCompleted)
	b.onDisconnect = func(b *fakeBus) { b.setStateLocked("associating") }
	d, _ := startDriver(t, b, Options{})
	if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
		t.Errorf("ConnectNetwork = %d %q, want Success from the new network's walk", status, debug)
	}

	// A stale "associating, completed" pair while the new network never
	// associates: no Success.
	b = newFakeBus()
	b.props["State"] = dbus.MakeVariant(stateDisconnected)
	b.onDisconnect = func(b *fakeBus) {
		b.setStateLocked("associating")
		b.setStateLocked(stateCompleted)
		b.setStateLocked(stateDisconnected)
	}
	b.onSelect = func(*fakeBus, int) {}
	d, _ = startDriver(t, b, Options{ConnectTimeout: 50 * time.Millisecond})
	if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusNotFound || !strings.Contains(debug, "in time") {
		t.Errorf("ConnectNetwork = %d %q, want the timeout", status, debug)
	}
}

// TestConnectFailureRemovesNetwork: every join that does not end in
// Success removes the network it added — a failed select, a
// "disconnected" verdict, the timeout, the call's context, Close (over the
// bus, before Close releases it); a Success keeps it.
func TestConnectFailureRemovesNetwork(t *testing.T) {
	t.Parallel()
	disconnects := func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
	}
	stalls := func(*fakeBus, int) {}
	for _, tc := range []struct {
		name    string
		setup   func(b *fakeBus)
		opts    Options
		ctx     func(t *testing.T) context.Context
		status  uint8
		removes int
	}{
		{"success", func(*fakeBus) {}, Options{}, nil, statusSuccess, 0},
		{"select fails", func(b *fakeBus) {
			b.fail[ifaceInterface+".SelectNetwork"] = dbus.NewError("fi.w1.wpa_supplicant1.UnknownError", nil)
		}, Options{}, nil, statusUnknown, 1},
		{"disconnected", func(b *fakeBus) { b.onSelect = disconnects }, Options{}, nil, statusOtherFailure, 1},
		{"timeout", func(b *fakeBus) { b.onSelect = stalls }, Options{ConnectTimeout: 20 * time.Millisecond}, nil, statusNotFound, 1},
		{"context", func(b *fakeBus) { b.onSelect = stalls }, Options{ConnectTimeout: time.Hour}, func(t *testing.T) context.Context {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		}, statusNotFound, 1},
		{"cancelled", func(b *fakeBus) { b.onSelect = stalls }, Options{ConnectTimeout: time.Hour}, func(t *testing.T) context.Context {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(20*time.Millisecond, cancel)
			t.Cleanup(cancel)
			return ctx
		}, statusUnknown, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			tc.setup(b)
			d, _ := startDriver(t, b, tc.opts)
			ctx := t.Context()
			if tc.ctx != nil {
				ctx = tc.ctx(t)
			}
			if status, debug, _ := d.ConnectNetwork(ctx, []byte("lab"), []byte(testCredential)); status != tc.status {
				t.Fatalf("ConnectNetwork = %d %q", status, debug)
			}
			if n, _ := b.removed(); n != tc.removes {
				t.Errorf("%d removals of the added network, want %d", n, tc.removes)
			}
		})
	}

	t.Run("close", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.onSelect = stalls
		d, _ := startDriver(t, b, Options{ConnectTimeout: time.Hour})
		result := make(chan uint8, 1)
		go func() {
			status, _, _ := d.ConnectNetwork(context.Background(), []byte("lab"), []byte(testCredential))
			result <- status
		}()
		<-b.selected
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if s := <-result; s != statusUnknown {
			t.Errorf("status %d", s)
		}
		if n, afterClose := b.removed(); n != 1 || afterClose {
			t.Errorf("%d removals, after the bus closed: %v", n, afterClose)
		}
	})
}

// TestScanDoneFailure: a ScanDone that reports success false ends the
// scan as one that reports true — connectedhomeip reads the BSSs either
// way.
func TestScanDoneFailure(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.scanFailed = true
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{"/b/1"})
	b.bss["/b/1"] = bssProps("lab", bssid1, -50, 2437, nil, nil)
	d, _ := startDriver(t, b, Options{})
	if status, _, results := d.ScanNetworks(t.Context(), nil); status != statusSuccess || len(results) != 1 {
		t.Errorf("ScanNetworks = %d, %v", status, results)
	}
}

// TestCredentialNeverLeaves: across a success, an AddNetwork error whose
// text echoes the credential, a failed join and a refused credential, the
// credential reaches the bus in AddNetwork alone — never a log line, a
// debug text or another call.
func TestCredentialNeverLeaves(t *testing.T) {
	t.Parallel()
	texts := make([]string, 0, 4)
	check := func(b *fakeBus, logs *syncBuffer) {
		t.Helper()
		if s := logs.String(); strings.Contains(s, testCredential) {
			t.Errorf("the credential is in the log:\n%s", s)
		}
		for _, d := range texts {
			if strings.Contains(d, testCredential) {
				t.Errorf("the credential is in the debug text %q", d)
			}
		}
		for _, c := range b.callsCopy() {
			if c.method == ifaceInterface+".AddNetwork" {
				continue
			}
			for _, a := range c.args {
				if strings.Contains(dbus.MakeVariant(a).String(), testCredential) {
					t.Errorf("the credential is in %s %v", c.method, c.args)
				}
			}
		}
	}

	b := newFakeBus()
	d, logs := startDriver(t, b, Options{})
	_, text, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	texts = append(texts, text)
	check(b, logs)

	b = newFakeBus()
	b.fail[ifaceInterface+".AddNetwork"] = dbus.NewError("fi.w1.wpa_supplicant1.InvalidArgs", []any{"invalid psk " + testCredential})
	d, logs = startDriver(t, b, Options{})
	status, text, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	texts = append(texts, text)
	if status != statusUnknown || !strings.Contains(text, "fi.w1.wpa_supplicant1.InvalidArgs") {
		t.Errorf("failed AddNetwork = %d %q", status, text)
	}
	check(b, logs)

	b = newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
	}
	d, logs = startDriver(t, b, Options{})
	_, text, _ = d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	texts = append(texts, text)
	check(b, logs)

	b = newFakeBus()
	d, logs = startDriver(t, b, Options{})
	_, text, _ = d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential+"\xff"))
	texts = append(texts, text)
	check(b, logs)
}

// TestSignalsOfOtherObjects: a State change of another object or another
// D-Bus interface is not the join's.
func TestSignalsOfOtherObjects(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.sigs <- &dbus.Signal{Path: "/fi/w1/wpa_supplicant1/Interfaces/1", Name: sigPropsChanged, Body: []any{ifaceInterface, map[string]dbus.Variant{"State": dbus.MakeVariant(stateCompleted)}, []string{}}}
		b.sigs <- &dbus.Signal{Path: fakeIface, Name: sigPropsChanged, Body: []any{"fi.w1.wpa_supplicant1.Network", map[string]dbus.Variant{"State": dbus.MakeVariant(stateCompleted)}, []string{}}}
		b.sigs <- &dbus.Signal{Path: fakeIface, Name: ifaceInterface + ".PropertiesChanged", Body: []any{map[string]dbus.Variant{"State": dbus.MakeVariant(stateCompleted)}}}
	}
	d, _ := startDriver(t, b, Options{ConnectTimeout: 50 * time.Millisecond})
	if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), nil); status != statusOtherFailure {
		t.Errorf("status %d from a foreign signal", status)
	}
}

func TestErrName(t *testing.T) {
	t.Parallel()
	if got := errName(errors.New("secret")); got != "failed" {
		t.Errorf("errName = %q", got)
	}
}

// TestRefused: only wpa_supplicant's own error reply means AddNetwork was
// not carried out; the bus daemon's NoReply, a context error, a closed
// connection and an unreadable answer leave it open (R4-err-4351).
func TestRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{dbus.Error{Name: "fi.w1.wpa_supplicant1.InvalidArgs"}, true},
		{&dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError"}, true},
		{dbus.Error{Name: errNoReply}, false},
		{&dbus.Error{Name: errNoReply}, false},
		{context.DeadlineExceeded, false},
		{context.Canceled, false},
		{dbus.ErrClosed, false},
		{errors.New("dbus.Store: type mismatch"), false},
	} {
		if got := refused(tc.err); got != tc.want {
			t.Errorf("refused(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestUnknownProperty: only the unknown-property error name, as a value or
// a pointer, is the answer that wpa_supplicant serves no such property;
// another name, NoReply, a context error and a closed connection are not
// (decision 637).
func TestUnknownProperty(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}, true},
		{&dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}, true},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs"}, false},
		{&dbus.Error{Name: errNoReply}, false},
		{context.DeadlineExceeded, false},
		{dbus.ErrClosed, false},
		{nil, false},
	} {
		if got := unknownProperty(tc.err); got != tc.want {
			t.Errorf("unknownProperty(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestScanReadsAfterTheBound: the scan's bound covers the wait for
// ScanDone, not the reads after it — a ScanDone close to the bound still
// yields every BSS (run 43137917486: a scan while associated ended at
// 9.99 s of a 10 s bound).
func TestScanReadsAfterTheBound(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{"/b/1", "/b/2"})
	b.bss["/b/1"] = bssProps("lab", bssid1, -40, 2437, nil, []string{"wpa-psk"})
	b.bss["/b/2"] = bssProps("lab5", bssid1, -50, 5180, nil, []string{"wpa-psk"})
	const bound = 30 * time.Millisecond
	// Each read starts after the scan's bound has passed.
	b.beforeRead = func() { time.Sleep(2 * bound) }
	d, _ := startDriver(t, b, Options{ScanTimeout: bound})
	status, debug, results := d.ScanNetworks(t.Context(), nil)
	if status != statusSuccess || len(results) != 2 {
		t.Fatalf("ScanNetworks = %d %q, %d results; want Success with 2", status, debug, len(results))
	}
}

// TestScanIgnoresAStaleScanDone: a ScanDone sent before ScanNetworks was
// called ended an earlier scan; the scan keeps waiting (here until its
// bound) and reads no BSSs.
func TestScanIgnoresAStaleScanDone(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.noScanDone = true
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{})
	d, _ := startDriver(t, b, Options{ScanTimeout: 50 * time.Millisecond})
	b.sigs <- &dbus.Signal{Path: fakeIface, Name: sigScanDone, Body: []any{true}}
	if status, debug, _ := d.ScanNetworks(t.Context(), nil); status != statusUnknown || !strings.Contains(debug, "in time") {
		t.Fatalf("ScanNetworks after a stale ScanDone = %d %q, want the bound's UnknownError", status, debug)
	}
	if slices.Contains(b.called(), methodGet) {
		t.Error("the BSSs were read on the stale ScanDone")
	}
}

// TestScanEndsAtAnImmediateScanDone: a ScanDone queued right behind the
// Scan call's reply — before the driver could have armed a wait after the
// call — ends the scan at once, as chip's mock and a fast scan send it.
// The bound is an hour: a lost ScanDone fails the test at its deadline.
func TestScanEndsAtAnImmediateScanDone(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.immediateScanDone = true
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{"/b/1"})
	b.bss["/b/1"] = bssProps("lab", bssid1, -50, 2437, nil, nil)
	d, _ := startDriver(t, b, Options{ScanTimeout: time.Hour})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	status, debug, results := d.ScanNetworks(ctx, nil)
	if status != statusSuccess || len(results) != 1 {
		t.Fatalf("ScanNetworks with an immediate ScanDone = %d %q, %d results; want Success with 1", status, debug, len(results))
	}
}

// TestScanFailureLeavesNoWaiter: a Scan call that fails is UnknownError
// and disarms its wait; the next scan waits for its own ScanDone and
// succeeds.
func TestScanFailureLeavesNoWaiter(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.fail[ifaceInterface+".Scan"] = dbus.NewError("fi.w1.wpa_supplicant1.Interface.ScanError", []any{"busy"})
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{"/b/1"})
	b.bss["/b/1"] = bssProps("lab", bssid1, -50, 2437, nil, nil)
	d, _ := startDriver(t, b, Options{})
	if status, debug, _ := d.ScanNetworks(t.Context(), nil); status != statusUnknown || !strings.Contains(debug, "scan:") {
		t.Fatalf("failed Scan = %d %q", status, debug)
	}
	d.mu.Lock()
	armed, scanning := d.scan != nil, d.scanning
	d.mu.Unlock()
	if armed || scanning {
		t.Fatalf("after a failed Scan: armed %v, scanning %v", armed, scanning)
	}
	b.mu.Lock()
	delete(b.fail, ifaceInterface+".Scan")
	b.mu.Unlock()
	if status, debug, results := d.ScanNetworks(t.Context(), nil); status != statusSuccess || len(results) != 1 {
		t.Fatalf("scan after a failed one = %d %q, %v", status, debug, results)
	}
}

// TestCallsEndWhenTheBusConnectionDrops: the system-bus connection lost
// (godbus closes the signal channel) ends the run loop; a scan and a join
// started afterwards fail at once with UnknownError instead of blocking
// on the loop that is gone, and a second scan is not refused as "in
// progress" (review II, R2-P1-drv-02).
func TestCallsEndWhenTheBusConnectionDrops(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	d, _ := startDriver(t, b, Options{ScanTimeout: time.Hour, ConnectTimeout: time.Hour})
	close(b.sigs)
	deadline, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-d.loopDone:
	case <-deadline.Done():
		t.Fatal("the run loop did not end when its signal channel closed")
	}
	type result struct {
		status uint8
		debug  string
	}
	for i := range 2 {
		res := make(chan result, 1)
		go func() {
			status, debug, _ := d.ScanNetworks(deadline, nil)
			res <- result{status, debug}
		}()
		select {
		case r := <-res:
			if r.status != statusUnknown || !strings.Contains(r.debug, "bus connection") {
				t.Fatalf("scan %d after the bus dropped = %d %q, want UnknownError naming the bus connection", i, r.status, r.debug)
			}
		case <-deadline.Done():
			t.Fatalf("scan %d still blocked after the bus dropped", i)
		}
	}
	res := make(chan result, 1)
	go func() {
		status, debug, _ := d.ConnectNetwork(deadline, []byte("lab"), []byte(testCredential))
		res <- result{status, debug}
	}()
	select {
	case r := <-res:
		if r.status != statusUnknown || !strings.Contains(r.debug, "bus connection") {
			t.Fatalf("join after the bus dropped = %d %q, want UnknownError naming the bus connection", r.status, r.debug)
		}
	case <-deadline.Done():
		t.Fatal("join still blocked after the bus dropped")
	}
}

// TestScanEndsWithItsContextWhileTheLoopIsBusy: a scan whose hand-over to
// the run loop cannot complete — the loop is held handling a signal — ends
// with its context, and the driver scans again once the loop is free
// (review II, R2-P1-drv-02). The loop waits on nothing of the driver's
// since core2 item 4, so a logger that blocks on the loop's "interface
// state" record holds it.
func TestScanEndsWithItsContextWhileTheLoopIsBusy(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{})
	release, held := make(chan struct{}), make(chan struct{})
	logs := &syncBuffer{}
	var once sync.Once
	logger := slog.New(&holdingHandler{
		Handler: slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}),
		hold: func(r slog.Record) {
			if r.Message == "wpasupplicant: interface state" {
				once.Do(func() { close(held); <-release })
			}
		},
	})
	d, err := newDriver(t.Context(), b, Options{ScanTimeout: 50 * time.Millisecond, ConnectTimeout: 50 * time.Millisecond, Logger: logger})
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	b.mu.Lock()
	b.scanArmed = func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.scan != nil
	}
	b.mu.Unlock()
	t.Cleanup(func() { _ = d.Close() })
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, _, _ = d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
	}()
	<-held
	deadline, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res := make(chan string, 1)
	go func() {
		_, debug, _ := d.ScanNetworks(deadline, nil)
		res <- debug
	}()
	select {
	case debug := <-res:
		if !strings.Contains(debug, "in time") {
			t.Errorf("scan while the loop is busy = %q, want its bound's UnknownError", debug)
		}
	case <-deadline.Done():
		close(release)
		t.Fatal("scan still blocked after its context ended")
	}
	close(release)
	<-joined
	if status, debug, _ := d.ScanNetworks(deadline, nil); status != statusSuccess {
		t.Fatalf("scan once the loop is free = %d %q, want Success", status, debug)
	}
	d.mu.Lock()
	armed, scanning := d.scan != nil, d.scanning
	d.mu.Unlock()
	if armed || scanning {
		t.Fatalf("after the scans: armed %v, scanning %v", armed, scanning)
	}
}

// TestTheRunLoopKeepsReadingWhileAJoinIsInACall pins core2 item 4
// (R2-P1-drv-06): a join's State changes are queued for it without the
// run loop waiting on the join. Before, the loop handed each change over a
// 16-slot channel and blocked on the 17th while the join was in a bus call
// of its own (here the DisconnectReason read), so it read no signal and
// took no scan until the call returned — and on the system bus godbus
// handed every signal that found its channel full to a goroutine of its
// own, losing the order the join's "drain by length" relies on
// (default_handler.go:316-333 at v5.2.4).
func TestTheRunLoopKeepsReadingWhileAJoinIsInACall(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.props["BSSs"] = dbus.MakeVariant([]dbus.ObjectPath{})
	b.props["DisconnectReason"] = dbus.MakeVariant(int32(3))
	b.props["AssocStatusCode"] = dbus.MakeVariant(int32(0))
	inCall, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	b.onSelect = func(b *fakeBus, _ int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
		// The join's next property read is its DisconnectReason: it stays
		// in that call until release. Later reads (the scan's) pass.
		b.beforeRead = func() {
			if first.CompareAndSwap(false, true) {
				close(inCall)
				<-release
			}
		}
	}
	d, _ := startDriver(t, b, Options{})
	joined := make(chan uint8, 1)
	go func() {
		status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
		joined <- status
	}()
	<-inCall
	for range 40 {
		b.setState("scanning")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	status, debug, _ := d.ScanNetworks(ctx, nil)
	close(release)
	if status != statusSuccess {
		t.Errorf("a scan while the join is in a call = %d %q, want Success: the run loop waited on the join", status, debug)
	}
	if status := <-joined; status != statusAuthFailure {
		t.Errorf("the join = %d, want AuthFailure (disconnected, reason 3)", status)
	}
}

// holdingHandler runs hold on every record before its handler writes it.
type holdingHandler struct {
	slog.Handler
	hold func(slog.Record)
}

func (h *holdingHandler) Handle(ctx context.Context, r slog.Record) error {
	h.hold(r)
	return h.Handler.Handle(ctx, r)
}

// TestAHandedOverWaitIsNotInstalledAfterItsCallerGaveUp: the run loop takes
// a scan's waiter or a join's attempt, the caller's context ends before
// the loop installs it, and the loop installs it afterwards: neither is
// left registered (review II, R2-P1-drv-02). The test plays the run loop.
func TestAHandedOverWaitIsNotInstalledAfterItsCallerGaveUp(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	d := &Driver{
		bus: b, iface: fakeIface, scanTimeout: time.Hour, connectTimeout: time.Hour, log: slog.New(slog.DiscardHandler),
		register: make(chan *attempt), armScan: make(chan *scanWaiter),
		closed: make(chan struct{}), loopDone: make(chan struct{}),
	}
	deadline, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()

	ctx, cancel := context.WithCancel(deadline)
	scanned := make(chan string, 1)
	go func() {
		_, debug, _ := d.ScanNetworks(ctx, nil)
		scanned <- debug
	}()
	var w *scanWaiter
	select {
	case w = <-d.armScan:
	case <-deadline.Done():
		t.Fatal("the scan handed nothing over")
	}
	cancel()
	select {
	case debug := <-scanned:
		if !strings.Contains(debug, "in time") {
			t.Fatalf("scan given up during the hand-over = %q", debug)
		}
	case <-deadline.Done():
		t.Fatal("the scan did not end with its context")
	}
	d.installScan(w)
	d.mu.Lock()
	armed := d.scan != nil
	d.mu.Unlock()
	if armed {
		t.Fatal("the abandoned scan's waiter was installed")
	}

	ctx, cancel = context.WithCancel(deadline)
	listened := make(chan string, 1)
	go func() {
		_, debug := d.listen(ctx)
		listened <- debug
	}()
	var a *attempt
	select {
	case a = <-d.register:
	case <-deadline.Done():
		t.Fatal("the join handed nothing over")
	}
	cancel()
	select {
	case debug := <-listened:
		if !strings.Contains(debug, "in time") {
			t.Fatalf("join given up during the hand-over = %q", debug)
		}
	case <-deadline.Done():
		t.Fatal("the join did not end with its context")
	}
	d.installAttempt(a)
	d.mu.Lock()
	installed := d.connect != nil
	d.mu.Unlock()
	if installed {
		t.Fatal("the abandoned join's attempt was installed")
	}
}

// TestAFailedJoinKeepsTheNetworkItWasOn: a join that does not end in
// Success leaves wpa_supplicant on the network that was current before
// it — kept, not removed, while the join runs, and selected again after
// the network the join added is removed — and a join that succeeds
// removes the network that was current only then (review II,
// R2-P3-net-01).
func TestAFailedJoinKeepsTheNetworkItWasOn(t *testing.T) {
	t.Parallel()
	const working = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/7")
	newBus := func() *fakeBus {
		b := newFakeBus()
		b.props["State"] = dbus.MakeVariant(stateCompleted)
		b.props["CurrentNetwork"] = dbus.MakeVariant(working)
		b.props["DisconnectReason"] = dbus.MakeVariant(int32(15))
		b.props["AssocStatusCode"] = dbus.MakeVariant(int32(1))
		return b
	}
	// held is the networks wpa_supplicant holds after the calls the
	// driver made.
	held := func(b *fakeBus) map[dbus.ObjectPath]bool {
		out := map[dbus.ObjectPath]bool{working: true}
		for _, c := range b.callsCopy() {
			switch c.method {
			case ifaceInterface + ".AddNetwork":
				out[fakeNetwork] = true
			case ifaceInterface + ".RemoveNetwork":
				if p, ok := c.args[0].(dbus.ObjectPath); ok {
					delete(out, p)
				}
			}
		}
		return out
	}

	t.Run("failure", func(t *testing.T) {
		t.Parallel()
		b := newBus()
		b.onSelect = func(b *fakeBus, n int) {
			if n == 1 { // the join of the new network fails
				b.setStateLocked("associating")
				b.setStateLocked(stateDisconnected)
			}
		}
		d, _ := startDriver(t, b, Options{})
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("new"), []byte(testCredential)); status == statusSuccess {
			t.Fatalf("the join succeeded: %q", debug)
		}
		if h := held(b); len(h) != 1 || !h[working] {
			t.Fatalf("after the failed join wpa_supplicant holds %v, want only the network it was on (%s); calls: %v", h, working, b.called())
		}
		var selected []dbus.ObjectPath
		for _, c := range b.callsCopy() {
			if c.method == ifaceInterface+".SelectNetwork" {
				selected = append(selected, c.args[0].(dbus.ObjectPath))
			}
		}
		if !slices.Equal(selected, []dbus.ObjectPath{fakeNetwork, working}) {
			t.Errorf("SelectNetwork %v, want the new network and then the one it was on again", selected)
		}
	})

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		b := newBus()
		d, _ := startDriver(t, b, Options{})
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("new"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q", status, debug)
		}
		if h := held(b); len(h) != 1 || !h[fakeNetwork] {
			t.Errorf("after the join wpa_supplicant holds %v, want only the joined network; calls: %v", h, b.called())
		}
	})
}

// TestCurrentNetworkReportsTheNetworkTheRadioIsOn: CurrentNetwork is the
// SSID of the interface's CurrentNetwork, read from the network's
// Properties as connectedhomeip reads it — after a failed join, the
// network the driver selected again; none for "/"; not known when the
// SSID is not a quoted string or a read fails.
func TestCurrentNetworkReportsTheNetworkTheRadioIsOn(t *testing.T) {
	t.Parallel()
	const working = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/7")
	t.Run("after a failed join", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["State"] = dbus.MakeVariant(stateCompleted)
		b.props["CurrentNetwork"] = dbus.MakeVariant(working)
		b.networks[working] = map[string]dbus.Variant{"ssid": dbus.MakeVariant(`"home"`), "key_mgmt": dbus.MakeVariant("SAE WPA-PSK")}
		b.networks[fakeNetwork] = map[string]dbus.Variant{"ssid": dbus.MakeVariant(`"new"`)}
		b.onSelect = func(b *fakeBus, n int) {
			if n == 1 {
				b.setStateLocked("associating")
				b.setStateLocked(stateDisconnected)
			}
		}
		d, _ := startDriver(t, b, Options{})
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("new"), []byte(testCredential)); status == statusSuccess {
			t.Fatalf("the join succeeded: %q", debug)
		}
		if ssid, known := d.CurrentNetwork(t.Context()); !known || string(ssid) != "home" {
			t.Errorf("CurrentNetwork after the failed join = %q, %v; want home, known", ssid, known)
		}
	})
	for _, tc := range []struct {
		name      string
		current   dbus.ObjectPath
		props     map[string]dbus.Variant
		wantSSID  string
		wantKnown bool
	}{
		{"none selected", "/", nil, "", true},
		{"hex SSID", working, map[string]dbus.Variant{"ssid": dbus.MakeVariant("686f6d65")}, "", false},
		{"no Properties", working, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			b.props["CurrentNetwork"] = dbus.MakeVariant(tc.current)
			if tc.props != nil {
				b.networks[tc.current] = tc.props
			}
			d, _ := startDriver(t, b, Options{})
			ssid, known := d.CurrentNetwork(t.Context())
			if string(ssid) != tc.wantSSID || known != tc.wantKnown {
				t.Errorf("CurrentNetwork = %q, %v; want %q, %v", ssid, known, tc.wantSSID, tc.wantKnown)
			}
		})
	}
}

// TestAJoinEndsWhenTheBusConnectionDrops: a join that waits for the
// interface's State when the bus connection is lost ends at once with
// debugBusGone, not at its timeout (review II, R2-P6-fsm-2019).
func TestAJoinEndsWhenTheBusConnectionDrops(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, n int) { b.setStateLocked("associating") }
	d, _ := startDriver(t, b, Options{ConnectTimeout: time.Hour})
	type result struct {
		status uint8
		debug  string
	}
	res := make(chan result, 1)
	go func() {
		status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
		res <- result{status, debug}
	}()
	<-b.selected
	b.mu.Lock()
	close(b.sigs)
	b.mu.Unlock()
	select {
	case r := <-res:
		if r.status != statusUnknown || r.debug != debugBusGone {
			t.Fatalf("join = %d %q, want UnknownError %q", r.status, r.debug, debugBusGone)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the join still waits after the bus connection dropped")
	}
}

// TestTheDriverWatchesItsInterfaceOnly: the driver subscribes to its
// interface object's ScanDone and Interface PropertiesChanged once the
// interface is known, before any call on it — not to the service's whole
// namespace (review II, R2-P6-bound-2020).
func TestTheDriverWatchesItsInterfaceOnly(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	startDriver(t, b, Options{})
	b.mu.Lock()
	watched, at := slices.Clone(b.watched), slices.Clone(b.watchedAt)
	b.mu.Unlock()
	if !slices.Equal(watched, []dbus.ObjectPath{fakeIface}) || !slices.Equal(at, []int{1}) {
		t.Fatalf("watched %v after %v calls, want %s right after GetInterface", watched, at, fakeIface)
	}
	want := []string{
		"type='signal',sender='fi.w1.wpa_supplicant1',interface='fi.w1.wpa_supplicant1.Interface',member='ScanDone',path='" + string(fakeIface) + "'",
		"type='signal',sender='fi.w1.wpa_supplicant1',interface='org.freedesktop.DBus.Properties',member='PropertiesChanged',path='" + string(fakeIface) + "',arg0='fi.w1.wpa_supplicant1.Interface'",
	}
	if got := watchRules(fakeIface); !slices.Equal(got, want) {
		t.Fatalf("rules\n%q\nwant\n%q", got, want)
	}
	for _, rule := range watchRules(fakeIface) {
		if strings.Contains(rule, "path_namespace") {
			t.Fatalf("a namespace rule: %s", rule)
		}
	}
}

// TestNetworksLeftBehindAreRemoved: a network whose RemoveNetwork failed —
// after a failed join, or the one before a successful join — is removed
// before the next join and at Close while wpa_supplicant still lists it;
// and a successful join removes the earlier join's network also when it
// cannot read the CurrentNetwork (review II, R2-P6-store-2021).
func TestNetworksLeftBehindAreRemoved(t *testing.T) {
	t.Parallel()
	removes := func(b *fakeBus) []dbus.ObjectPath {
		var out []dbus.ObjectPath
		for _, c := range b.callsCopy() {
			if c.method == ifaceInterface+".RemoveNetwork" {
				out = append(out, c.args[0].(dbus.ObjectPath))
			}
		}
		return out
	}
	failJoin := func(b *fakeBus, n int) {
		b.setStateLocked("associating")
		b.setStateLocked(stateDisconnected)
	}

	t.Run("before the next join", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.onSelect = failJoin
		b.fail[ifaceInterface+".RemoveNetwork"] = dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status == statusSuccess {
			t.Fatal("the join succeeded")
		}
		b.mu.Lock()
		delete(b.fail, ifaceInterface+".RemoveNetwork")
		b.onSelect = nil
		b.mu.Unlock()
		before := len(b.callsCopy())
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q", status, debug)
		}
		var seq []string
		for _, c := range b.callsCopy()[before:] {
			if c.method == ifaceInterface+".RemoveNetwork" || c.method == ifaceInterface+".AddNetwork" {
				seq = append(seq, c.method[strings.LastIndex(c.method, ".")+1:])
			}
		}
		if len(seq) == 0 || seq[0] != "RemoveNetwork" {
			t.Fatalf("the second join's calls %v, want the network left behind removed before AddNetwork", seq)
		}
	})

	t.Run("at Close", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.onSelect = failJoin
		b.fail[ifaceInterface+".RemoveNetwork"] = dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status == statusSuccess {
			t.Fatal("the join succeeded")
		}
		b.mu.Lock()
		delete(b.fail, ifaceInterface+".RemoveNetwork")
		b.mu.Unlock()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if n, afterClose := b.removed(); n != 2 || afterClose {
			t.Fatalf("%d removals of the failed join's network (after the bus closed: %v), want the failed one and Close's", n, afterClose)
		}
		b.mu.Lock()
		listed, _ := b.props["Networks"].Value().([]dbus.ObjectPath)
		b.mu.Unlock()
		if len(listed) != 0 {
			t.Fatalf("wpa_supplicant still lists %v after Close", listed)
		}
	})

	t.Run("a path handed out again is not owed", func(t *testing.T) {
		t.Parallel()
		const reused = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/3")
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.nextNetworks = []dbus.ObjectPath{reused, reused}
		b.onSelect = failJoin
		b.fail[ifaceInterface+".RemoveNetwork"] = dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status == statusSuccess {
			t.Fatal("the join succeeded")
		}
		// The failed removal was carried out after all, and the next
		// sweep cannot read Networks: the path stays owed.
		b.mu.Lock()
		delete(b.fail, ifaceInterface+".RemoveNetwork")
		b.props["CurrentNetwork"] = dbus.MakeVariant(dbus.ObjectPath("/"))
		b.failReads = 1 // the sweep's read, the join's first Get
		b.onSelect = nil
		b.mu.Unlock()
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q", status, debug)
		}
		// wpa_supplicant numbered the joined network with the same path.
		b.mu.Lock()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{reused})
		b.mu.Unlock()
		before := len(b.callsCopy())
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		for _, c := range b.callsCopy()[before:] {
			if c.method == ifaceInterface+".RemoveNetwork" {
				t.Fatalf("Close removed %v, the joined network", c.args[0])
			}
		}
	})

	t.Run("the CurrentNetwork unreadable", func(t *testing.T) {
		t.Parallel()
		const first = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/1")
		const second = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/2")
		b := newFakeBus()
		b.nextNetworks = []dbus.ObjectPath{first, second}
		d, _ := startDriver(t, b, Options{})
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("one"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("first join = %d %q", status, debug)
		}
		b.mu.Lock()
		delete(b.props, "CurrentNetwork") // the read fails
		b.mu.Unlock()
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("two"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("second join = %d %q", status, debug)
		}
		if got := removes(b); !slices.Equal(got, []dbus.ObjectPath{first}) {
			t.Fatalf("RemoveNetwork %v, want the first join's network", got)
		}
	})
}

// TestAnAddNetworkNobodyAnsweredIsRemoved: an AddNetwork that ends without
// wpa_supplicant's answer — the join's context ended while the call was in
// flight, or the bus daemon gave up (NoReply) — may have been carried out.
// The network it added, with the credential, is removed before the join
// returns, and one whose removal fails stays owed until Close; an answered
// refusal added nothing, and a network another client added meanwhile is
// left alone (review II, R4-err-4351).
func TestAnAddNetworkNobodyAnsweredIsRemoved(t *testing.T) {
	t.Parallel()
	listed := func(b *fakeBus) []dbus.ObjectPath {
		b.mu.Lock()
		defer b.mu.Unlock()
		l, _ := b.props["Networks"].Value().([]dbus.ObjectPath)
		return slices.Clone(l)
	}
	owed := func(d *Driver) int {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.owed)
	}
	// joinCancelledInAdd runs a join whose context ends while AddNetwork is
	// in flight; that AddNetwork is carried out all the same.
	joinCancelledInAdd := func(t *testing.T, b *fakeBus, d *Driver) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			<-b.addEntered
			cancel()
		}()
		status, debug, _ := d.ConnectNetwork(ctx, []byte("lab"), []byte(testCredential))
		if status != statusUnknown || !strings.Contains(debug, "add network") {
			t.Fatalf("ConnectNetwork = %d %q, want UnknownError from AddNetwork", status, debug)
		}
	}
	lateBus := func() *fakeBus {
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.addLate = true
		b.addEntered = make(chan struct{})
		return b
	}

	t.Run("the join's context ended", func(t *testing.T) {
		t.Parallel()
		b := lateBus()
		d, _ := startDriver(t, b, Options{})
		joinCancelledInAdd(t, b, d)
		if n, _ := b.removed(); n != 1 {
			t.Errorf("%d removals of the network the unanswered AddNetwork added, want 1", n)
		}
		if l := listed(b); len(l) != 0 {
			t.Errorf("wpa_supplicant still lists %v after the join", l)
		}
		if n := owed(d); n != 0 {
			t.Errorf("%d networks owed after the removal", n)
		}
	})

	t.Run("the bus daemon gave up", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.onAdd = func(b *fakeBus) { b.addLocked() }
		b.fail[ifaceInterface+".AddNetwork"] = dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusUnknown {
			t.Fatalf("ConnectNetwork = %d, want UnknownError", status)
		}
		if l := listed(b); len(l) != 0 {
			t.Errorf("wpa_supplicant still lists %v after the join", l)
		}
	})

	t.Run("a removal that fails is swept at Close", func(t *testing.T) {
		t.Parallel()
		b := lateBus()
		b.fail[ifaceInterface+".RemoveNetwork"] = dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError"}
		d, _ := startDriver(t, b, Options{})
		joinCancelledInAdd(t, b, d)
		if n := owed(d); n != 1 {
			t.Fatalf("%d networks owed, want the one the unanswered AddNetwork added", n)
		}
		b.mu.Lock()
		delete(b.fail, ifaceInterface+".RemoveNetwork")
		b.mu.Unlock()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if l := listed(b); len(l) != 0 {
			t.Errorf("wpa_supplicant still lists %v after Close", l)
		}
	})

	// stalled is a wpa_supplicant that answers neither the AddNetwork nor
	// the Networks read after it, and carries the AddNetwork out later
	// (resume): the network appears with the path stale.
	const stale = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/5")
	stalled := func(t *testing.T) (*fakeBus, *Driver, func()) {
		t.Helper()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		b.onAdd = func(b *fakeBus) { b.failReads = 1 }
		b.fail[ifaceInterface+".AddNetwork"] = dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusUnknown {
			t.Fatalf("ConnectNetwork = %d, want UnknownError", status)
		}
		resume := func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.onAdd = nil
			delete(b.fail, ifaceInterface+".AddNetwork")
			b.nextNetworks = []dbus.ObjectPath{stale}
			b.addLocked()
		}
		return b, d, resume
	}

	t.Run("the read after a stalled call failed: settled at Close", func(t *testing.T) {
		t.Parallel()
		b, d, resume := stalled(t)
		resume()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if l := listed(b); len(l) != 0 {
			t.Errorf("wpa_supplicant still lists %v after Close", l)
		}
	})

	t.Run("the read after a stalled call failed: settled before the next join", func(t *testing.T) {
		t.Parallel()
		b, d, resume := stalled(t)
		resume()
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q, want Success", status, debug)
		}
		if l := listed(b); !slices.Equal(l, []dbus.ObjectPath{fakeNetwork}) {
			t.Errorf("wpa_supplicant lists %v after the next join, want only its network %v", l, fakeNetwork)
		}
	})

	t.Run("a join while the stalled call is unsettled keeps its network", func(t *testing.T) {
		t.Parallel()
		b, d, resume := stalled(t)
		resume()
		b.mu.Lock()
		b.failReads = 1 // the sweep before the join cannot read Networks
		b.mu.Unlock()
		if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
			t.Fatalf("ConnectNetwork = %d %q, want Success", status, debug)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if l := listed(b); !slices.Equal(l, []dbus.ObjectPath{fakeNetwork}) {
			t.Errorf("wpa_supplicant lists %v after Close, want only the joined network %v", l, fakeNetwork)
		}
	})

	t.Run("an answered refusal owes nothing", func(t *testing.T) {
		t.Parallel()
		const other = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/9")
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
		// Another client's network appears while the refused call runs.
		b.onAdd = func(b *fakeBus) { b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{other}) }
		b.fail[ifaceInterface+".AddNetwork"] = dbus.Error{Name: "fi.w1.wpa_supplicant1.InvalidArgs"}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusUnknown {
			t.Fatalf("ConnectNetwork = %d, want UnknownError", status)
		}
		if n := owed(d); n != 0 {
			t.Errorf("%d networks owed after an answered refusal", n)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		for _, c := range b.callsCopy() {
			if c.method == ifaceInterface+".RemoveNetwork" {
				t.Errorf("RemoveNetwork %v after an answered refusal", c.args[0])
			}
		}
		if l := listed(b); !slices.Equal(l, []dbus.ObjectPath{other}) {
			t.Errorf("wpa_supplicant lists %v, want the other client's network kept", l)
		}
	})
}

// TestAJoinWithTheNetworksUnreadableSendsNoCredential: when the
// interface's Networks cannot be read before AddNetwork, an AddNetwork
// that then went unanswered could not be settled, so the join fails before
// it — the credential is not sent (review II, R4-err-4351, decision 625).
// Nothing else of the join runs: no Disconnect, no SelectNetwork.
func TestAJoinWithTheNetworksUnreadableSendsNoCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(b *fakeBus)
	}{
		{"wpa_supplicant answers another error", func(b *fakeBus) { delete(b.props, "Networks") }},
		{"the bus daemon gave up", func(b *fakeBus) {
			b.fail[methodGet] = dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}
		}},
		{"the read timed out", func(b *fakeBus) { b.fail[methodGet] = context.DeadlineExceeded }},
		{"the bus is gone", func(b *fakeBus) { b.fail[methodGet] = dbus.ErrClosed }},
		{"a name that only starts like the unknown-property one", func(b *fakeBus) {
			delete(b.props, "Networks")
			b.unknownProperty = &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownPropertyX"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newFakeBus()
			b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{})
			d, _ := startDriver(t, b, Options{})
			b.mu.Lock()
			tc.setup(b)
			b.mu.Unlock()
			status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
			if status != statusUnknown || !strings.Contains(debug, "add network") {
				t.Fatalf("ConnectNetwork = %d %q, want UnknownError before AddNetwork", status, debug)
			}
			if strings.Contains(debug, testCredential) {
				t.Errorf("the debug text %q carries the credential", debug)
			}
			for _, c := range b.callsCopy() {
				switch c.method {
				case ifaceInterface + ".AddNetwork", ifaceInterface + ".Disconnect", ifaceInterface + ".SelectNetwork":
					t.Errorf("%s called although the Networks before it are unknown", c.method)
				}
			}
		})
	}
}

// TestAJoinWithoutANetworksPropertyAddsTheNetwork: a wpa_supplicant that
// answers the read of the interface's Networks with
// org.freedesktop.DBus.Error.UnknownProperty — chip's mock, measured in
// the CHIP harness image (decision 637) — serves no such property, so the
// join goes on without the list as before decision 625 and says so once at
// debug; only a stalled or erroring read refuses the join
// (TestAJoinWithTheNetworksUnreadableSendsNoCredential). Without the list
// an unanswered AddNetwork cannot be settled: nothing is owed.
func TestAJoinWithoutANetworksPropertyAddsTheNetwork(t *testing.T) {
	t.Parallel()
	noNetworks := func(b *fakeBus) {
		delete(b.props, "Networks")
		b.unknownProperty = &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty", Body: []any{"Unknown interface fi.w1.wpa_supplicant1.Interface or property Networks."}}
	}

	t.Run("the join succeeds", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		noNetworks(b)
		d, logs := startDriver(t, b, Options{})
		status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential))
		if status != statusSuccess || debug != "" {
			t.Fatalf("ConnectNetwork = %d %q, want Success", status, debug)
		}
		if !slices.Contains(b.called(), ifaceInterface+".AddNetwork") {
			t.Error("AddNetwork not called")
		}
		if n := strings.Count(logs.String(), "level=DEBUG msg=\"wpasupplicant: wpa_supplicant serves no Networks"); n != 1 {
			t.Errorf("%d debug lines on the missing Networks property, want 1:\n%s", n, logs)
		}
		if strings.Contains(logs.String(), testCredential) {
			t.Error("the log carries the credential")
		}
	})

	t.Run("an unanswered AddNetwork owes nothing", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		noNetworks(b)
		b.fail[ifaceInterface+".AddNetwork"] = dbus.Error{Name: errNoReply}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusUnknown {
			t.Fatalf("ConnectNetwork = %d, want UnknownError", status)
		}
		d.mu.Lock()
		owed, unsettled := len(d.owed), d.unsettled
		d.mu.Unlock()
		if owed != 0 {
			t.Errorf("%d networks owed without a Networks property", owed)
		}
		if unsettled != nil {
			t.Errorf("unsettled = %v without a Networks property, want nil", unsettled)
		}
	})
}
