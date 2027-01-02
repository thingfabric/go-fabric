// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

// A rejoin attempt of the committed network holds the driver alone: a
// fail-safe expiry does not release it, a command cancels it and takes
// its turn, and a disabled interface stops the rejoin.

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// heldDriver is a contract.WiFiDriver whose joins wait until the test
// releases them (Success) or their context ends (UnknownError, counted as
// cancelled). It records the most joins that ran at once.
type heldDriver struct {
	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	cancelled   int
	link        []byte
	started     chan string
	release     chan struct{}
}

func newHeldDriver() *heldDriver {
	return &heldDriver{started: make(chan string, 16), release: make(chan struct{})}
}

func (d *heldDriver) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", nil
}

func (d *heldDriver) ConnectNetwork(ctx context.Context, ssid, _ []byte) (status uint8, debugText string, errorValue int32) {
	d.mu.Lock()
	d.inFlight++
	d.maxInFlight = max(d.maxInFlight, d.inFlight)
	d.mu.Unlock()
	d.started <- string(ssid)
	ok := false
	select {
	case <-d.release:
		ok = true
	case <-ctx.Done():
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inFlight--
	if !ok {
		d.cancelled++
		return uint8(netcommdef.NetworkCommissioningStatusUnknownError), "the connect did not complete in time", 0
	}
	d.link = bytes.Clone(ssid)
	return 0, "", 0
}

func (d *heldDriver) stats() (maxInFlight, cancelled int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.maxInFlight, d.cancelled
}

// awaitStarted waits for the driver's next join to start, bounded by the
// test's deadline.
func awaitStarted(t *testing.T, d *heldDriver) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case ssid := <-d.started:
		return ssid
	case <-ctx.Done():
		t.Fatal("no join started")
		return ""
	}
}

// rejoinRunning commits "home" without joining it and lets the rejoin
// that CommissioningComplete starts reach the driver, where it waits.
// The returned channel closes once the clock's callback returned.
func rejoinRunning(t *testing.T, w *WiFiNetworkCommissioning, d *heldDriver, clk *clocktest.Fake, armed *atomic.Bool) <-chan struct{} {
	t.Helper()
	armed.Store(true)
	if _, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("home"), Credentials: []byte("secret12")}); err != nil {
		t.Fatal(err)
	}
	w.OnCommissioningComplete(t.Context(), 0)
	armed.Store(false)
	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		clk.Advance(0)
	}()
	if got := awaitStarted(t, d); got != "home" {
		t.Fatalf("the rejoin joined %q, want home", got)
	}
	return advanced
}

// awaitClosed waits for ch, bounded by the test's deadline.
func awaitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s did not happen", what)
	}
}

// panickingDriver is a heldDriver whose joins panic once released.
type panickingDriver struct{ *heldDriver }

func (d panickingDriver) ConnectNetwork(ctx context.Context, ssid, credentials []byte) (status uint8, debugText string, errorValue int32) {
	d.heldDriver.ConnectNetwork(ctx, ssid, credentials)
	panic("the radio's driver")
}

// TestARejoinWhoseDriverPanicsIsAFailedOne: the attempt ends, the next one
// is armed, and a command is not answered Busy.
func TestARejoinWhoseDriverPanicsIsAFailedOne(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	var armed atomic.Bool
	d := panickingDriver{newHeldDriver()}
	w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Clock: clk}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	advanced := rejoinRunning(t, w, d.heldDriver, clk, &armed)
	close(d.release)
	awaitClosed(t, advanced, "the end of the rejoin attempt")
	if got := clk.Armed(); len(got) != 1 || got[0] != wifiRejoinFirstDelay {
		t.Errorf("armed %v after the attempt, want the next one in %v", got, wifiRejoinFirstDelay)
	}
	armed.Store(true)
	r, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{})
	if err != nil || r.(netcommdef.ScanNetworksResponse).NetworkingStatus != netcommdef.NetworkCommissioningStatusSuccess {
		t.Fatalf("ScanNetworks after the attempt = %v, %v", r, err)
	}
}

// TestAFailSafeExpiryLeavesARunningRejoinTheDriver: a fail-safe that
// expires while a rejoin attempt runs does not hand the driver to a
// command — no two joins run at once.
func TestAFailSafeExpiryLeavesARunningRejoinTheDriver(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	var armed atomic.Bool
	d := newHeldDriver()
	w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Clock: clk}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	advanced := rejoinRunning(t, w, d, clk, &armed)

	armed.Store(true)
	w.OnFailSafeExpired(context.Background(), 0) // ArmFailSafe(0) while the attempt runs
	answered := make(chan error, 1)
	go func() {
		_, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: []byte("home")})
		answered <- err
	}()
	// The command either answers at once or reaches the driver; either way
	// the rejoin's join must have ended before the command's started.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-answered:
	case <-d.started:
	case <-ctx.Done():
		t.Fatal("the command neither answered nor reached the driver")
	}
	if most, _ := d.stats(); most > 1 {
		t.Fatalf("%d joins ran at once after the fail-safe expired during a rejoin attempt", most)
	}
	close(d.release)
	awaitClosed(t, advanced, "the end of the rejoin attempt")
}

// TestACommandCancelsARunningRejoinAndTakesItsTurn: a NetworkCommissioning
// command that arrives while a rejoin attempt runs — a commissioning's
// network step — is not answered Busy: it cancels the attempt and runs.
// The cancelled attempt records no networking status, and the next one is
// armed after the backoff's first wait, not at once.
func TestACommandCancelsARunningRejoinAndTakesItsTurn(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	var armed atomic.Bool
	d := newHeldDriver()
	w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Clock: clk}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	advanced := rejoinRunning(t, w, d, clk, &armed)
	_, _, errBefore := wifiLast(w)

	armed.Store(true) // the commissioner's PASE armed a fail-safe
	r, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{})
	if err != nil {
		t.Fatalf("ScanNetworks during a rejoin attempt = %v, want it run", err)
	}
	if got := r.(netcommdef.ScanNetworksResponse).NetworkingStatus; got != netcommdef.NetworkCommissioningStatusSuccess {
		t.Fatalf("ScanNetworks status %v", got)
	}
	awaitClosed(t, advanced, "the end of the cancelled attempt")
	if _, cancelled := d.stats(); cancelled != 1 {
		t.Errorf("%d joins cancelled, want the rejoin attempt's", cancelled)
	}
	if _, _, errAfter := wifiLast(w); errAfter != errBefore {
		t.Errorf("LastConnectErrorValue %v after the cancelled attempt, want %v unchanged", errAfter, errBefore)
	}
	if got := clk.Armed(); len(got) != 1 || got[0] != wifiRejoinFirstDelay {
		t.Errorf("armed %v after the cancelled attempt, want the next one in %v", got, wifiRejoinFirstDelay)
	}
	close(d.release)
}

// switchingLinkDriver is a linkDriver whose interface switches
// (contract.WiFiInterfaceSwitcher).
type switchingLinkDriver struct{ *linkDriver }

func (switchingLinkDriver) SetInterfaceEnabled(context.Context, bool) error { return nil }

// TestADisabledInterfaceStopsTheRejoin: while InterfaceEnabled is false
// no rejoin attempt is armed or runs — a fail-safe expiry arms none
// either — and writing it true again starts the rejoin at once.
func TestADisabledInterfaceStopsTheRejoin(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	st := memstore.New()
	var armed atomic.Bool
	d := newLinkDriver("home")
	seed, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Store: st}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	commissionHome(t, seed, d, &armed)
	d.mu.Lock()
	d.link = nil
	d.mu.Unlock()
	d.setReachable("home", false)

	w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: switchingLinkDriver{d}, Store: st, Clock: clk}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	life, stop := context.WithCancel(t.Context())
	defer stop()
	w.Start(t.Context(), life)
	awaitJoin(t, d)
	if got := clk.Armed(); len(got) != 1 {
		t.Fatalf("armed %v after the failed join at Start, want the next attempt", got)
	}

	if _, err := w.MatterWrite(contract.WithSubject(t.Context(), contract.InternalSubject()), netcommAttrInterfaceEnabled, false); err != nil {
		t.Fatal(err)
	}
	if got := clk.Armed(); len(got) != 0 {
		t.Fatalf("armed %v with the interface disabled, want no attempt", got)
	}
	w.OnFailSafeExpired(context.Background(), 0)
	before := d.joinCount()
	clk.Advance(time.Hour)
	if n := d.joinCount() - before; n != 0 {
		t.Fatalf("%d joins with the interface disabled", n)
	}

	d.setReachable("home", true)
	if _, err := w.MatterWrite(contract.WithSubject(t.Context(), contract.InternalSubject()), netcommAttrInterfaceEnabled, true); err != nil {
		t.Fatal(err)
	}
	clk.Advance(0)
	if got := awaitJoin(t, d); got != "home" {
		t.Fatalf("the rejoin after the interface was enabled joined %q, want home", got)
	}
	if d.on() != "home" {
		t.Errorf("the radio is on %q, want home", d.on())
	}
}

// scanHeldDriver is a heldDriver whose scans wait until the test releases
// them.
type scanHeldDriver struct {
	*heldDriver
	scanStarted chan struct{}
	scanRelease chan struct{}
}

func (d *scanHeldDriver) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	d.scanStarted <- struct{}{}
	<-d.scanRelease
	return 0, "", nil
}

// TestAScanEndingLeavesARejoinStartedMeanwhileTheDriver: a rejoin attempt
// that a fail-safe expiry started while a ScanNetworks ran keeps the
// driver when the scan ends — a command that follows cancels the attempt
// and waits for it, no two joins run at once.
func TestAScanEndingLeavesARejoinStartedMeanwhileTheDriver(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	var armed atomic.Bool
	d := &scanHeldDriver{heldDriver: newHeldDriver(), scanStarted: make(chan struct{}, 1), scanRelease: make(chan struct{})}
	w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Clock: clk}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	// "home" committed and not joined; its rejoin armed, not yet run.
	armed.Store(true)
	if _, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("home"), Credentials: []byte("secret12")}); err != nil {
		t.Fatal(err)
	}
	w.OnCommissioningComplete(t.Context(), 0)
	armed.Store(false)

	scanned := make(chan error, 1)
	go func() {
		_, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{})
		scanned <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-d.scanStarted:
	case <-ctx.Done():
		t.Fatal("the scan did not reach the driver")
	}

	w.OnFailSafeExpired(context.Background(), 0) // a fail-safe expires while the scan runs
	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		clk.Advance(0)
	}()
	if got := awaitStarted(t, d.heldDriver); got != "home" {
		t.Fatalf("the rejoin joined %q, want home", got)
	}
	close(d.scanRelease)
	select {
	case err := <-scanned:
		if err != nil {
			t.Fatalf("ScanNetworks: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the scan did not end")
	}

	armed.Store(true) // a commissioner's fail-safe
	answered := make(chan error, 1)
	go func() {
		_, err := w.MatterInvoke(contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE}), netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: []byte("home")})
		answered <- err
	}()
	if got := awaitStarted(t, d.heldDriver); got != "home" {
		t.Fatalf("the command joined %q, want home", got)
	}
	if most, cancelled := d.stats(); most > 1 || cancelled != 1 {
		t.Fatalf("%d joins ran at once, %d cancelled; want the rejoin attempt cancelled before the command's join", most, cancelled)
	}
	close(d.release)
	awaitClosed(t, advanced, "the end of the rejoin attempt")
	select {
	case <-answered:
	case <-ctx.Done():
		t.Fatal("the command was not answered")
	}
}

// TestStartWaitsNoLongerThanItsContext: the join at Start holds Start while
// its context lasts; the join itself goes on under the server's lifetime.
func TestStartWaitsNoLongerThanItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := memstore.New()
		var armed atomic.Bool
		before := newLinkDriver("home")
		seed, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: before, Store: st}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
		if err != nil {
			t.Fatal(err)
		}
		commissionHome(t, seed, before, &armed)

		d := newHeldDriver()
		w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Store: st}, func() (datatype.FabricIndex, bool) { return 0, armed.Load() }, nil)
		if err != nil {
			t.Fatal(err)
		}
		changed := netcommChanged(w)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		begun := time.Now()
		w.Start(ctx, t.Context())
		if took := time.Since(begun); took != 3*time.Second {
			t.Errorf("Start held for %v with a context of 3s", took)
		}
		if _, cancelled := d.stats(); cancelled != 0 {
			t.Error("the end of Start's context cancelled the join")
		}
		close(d.release)
		awaitConnected(t, w, changed, "home")
	})
}
