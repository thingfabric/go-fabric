// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp: the check of a credential's length.

// WiFiNetworkCommissioning is the NetworkCommissioning cluster (0x0031)
// with the Wi-Fi feature, driven by a host [contract.WiFiDriver]. The
// module's nodes are Ethernet-attached ([NetworkCommissioning]); this
// server exists so the commissioner's network steps can be run against
// the module's own node — the reference daemon's --wifi-sim, TESTING
// ONLY.
//
// The commands, their checks and statuses and the fail-safe are the core's,
// which the Thread server shares; here are the network list — the rules of
// connectedhomeip's Linux driver
// (src/platform/Linux/NetworkCommissioningWiFiDriver.cpp at 043d5633),
// generalized from its one network to MaxNetworks —, its store, and the
// rejoin of the committed network.
type WiFiNetworkCommissioning struct {
	netcommCore

	// switchMu serialises the changes of InterfaceEnabled: the driver's
	// switch runs outside mu, and the value it switched to is set before
	// the next change asks the driver ([WiFiNetworkCommissioning.switchInterface]).
	switchMu sync.Mutex

	driver contract.WiFiDriver
	// caps is what the driver can do beyond scanning and joining.
	caps wifiCaps
	// pairSink is the node's pairing recorder (internal/coreseam
	// ObserveWiFiConnect); nil records nothing.
	pairSink atomic.Pointer[pairsignal.Sink]
	// onConnected is WiFiNetworkCommissioningConfig.OnConnected.
	onConnected func(ctx context.Context)
	store       store.Settings
	// loadErr is the store's error reading the stored networks; while set, no list
	// is stored (save), and Start reads them again (reread). storeMu guards it.
	loadErr error
	logger  *slog.Logger
	// storeMu is held from choosing the list to store until the store has
	// it, so the store ends with the list chosen last. It is taken before
	// mu, and the store is called with mu free: a slow one delays the
	// commit, not the reads and the other commands.
	storeMu sync.Mutex

	// networks is the staged list, committed the list a CommissioningComplete
	// confirmed, restored when the failsafe expires (CommitConfiguration,
	// RevertConfiguration).
	networks  []wifiNetwork
	committed []wifiNetwork
	// stored is the list PrepareCommit wrote ahead of the fabric's
	// commit, which OnCommissioningComplete then commits in memory without
	// a second write; nil when none is outstanding.
	stored []wifiNetwork
	// link is the SSID the driver last joined; after a join that failed,
	// the network a [contract.WiFiLinkReporter] driver reports the radio on,
	// nil without one (the cluster cannot tell where the radio is then). A
	// network's connected flag is derived from it, as chip's Linux driver
	// reports the network the link is on (WiFiNetworkIterator::Next,
	// NetworkCommissioningWiFiDriver.cpp:288-325).
	link []byte
	// life is Start's context, the server's lifetime: the rejoin of the
	// committed network runs under it.
	life context.Context
	// rejoin is where the way back onto the committed network stands.
	rejoin wifiRejoin
}

// wifiRejoin is the state of the rejoin of the committed network, guarded by
// the server's mu: at most one retry armed and one attempt running.
type wifiRejoin struct {
	// retry is the armed retry, nil when none is.
	retry clock.Timer
	// delay is the backoff's current wait, 0 before the first failure.
	delay time.Duration
	// attempt is the running attempt, which holds the driver; nil when none
	// runs.
	attempt *wifiAttempt
	// leaveReverted: the fail-safe's revert left the radio on a network it
	// removed; a failed rejoin then takes the radio off it
	// (contract.WiFiDisconnector).
	leaveReverted bool
}

// wifiAttempt is one running join of the committed network.
type wifiAttempt struct {
	// cancel ends the join early; ended closes once it is over.
	cancel context.CancelFunc
	ended  chan struct{}
}

// disarm stops the armed retry.
func (r *wifiRejoin) disarm() {
	if r.retry != nil {
		r.retry.Stop()
		r.retry = nil
	}
}

// next is the wait after another failure: wifiRejoinFirstDelay, then the
// double each time, up to wifiRejoinMaxDelay.
func (r *wifiRejoin) next() time.Duration {
	if r.delay == 0 {
		r.delay = wifiRejoinFirstDelay
	} else {
		r.delay = min(2*r.delay, wifiRejoinMaxDelay)
	}
	return r.delay
}

// wifiCaps are the optional ports of a Wi-Fi driver, each nil for a driver
// without it. They are looked up once, at construction, so what a server can
// do is one value and does not depend on where it is asked.
type wifiCaps struct {
	// watcher reports the radio's own link changes.
	watcher contract.WiFiLinkWatcher
	// disconnector takes the radio off its network.
	disconnector contract.WiFiDisconnector
	// reporter names the network the radio is on.
	reporter contract.WiFiLinkReporter
	// switcher turns the interface on and off.
	switcher contract.WiFiInterfaceSwitcher
}

func wifiCapsOf(d contract.WiFiDriver) wifiCaps {
	var c wifiCaps
	c.watcher, _ = d.(contract.WiFiLinkWatcher)
	c.disconnector, _ = d.(contract.WiFiDisconnector)
	c.reporter, _ = d.(contract.WiFiLinkReporter)
	c.switcher, _ = d.(contract.WiFiInterfaceSwitcher)
	return c
}

type wifiNetwork struct {
	ssid, credentials []byte
	connected         bool
}

// WiFiNetworkCommissioningConfig drives [NewWiFiNetworkCommissioning].
type WiFiNetworkCommissioningConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Driver scans and connects. Required.
	Driver contract.WiFiDriver
	// MaxNetworks is the number of networks the list holds; 0 is 1, the
	// Linux driver's (src/platform/Linux/NetworkCommissioningDriver.h:88 at
	// 043d5633).
	MaxNetworks uint8
	// ScanMaxTimeSeconds and ConnectMaxTimeSeconds; 0 are the Linux
	// driver's 10 (NetworkCommissioningDriver.h:89) and 30,
	// kWiFiConnectNetworkTimeoutSeconds, which connectedhomeip advertises
	// as ConnectMaxTimeSeconds and enforces as the connect deadline
	// (src/platform/Linux/NetworkCommissioningDriver.h:60-61, NetworkCommissioningDriver.h:90 at
	// 043d5633; matter.js's NetworkCommissioningServer does not model it).
	ScanMaxTimeSeconds, ConnectMaxTimeSeconds uint8
	// Store keeps the committed networks — SSID and credentials — across
	// restarts, as chip's Linux driver keeps its network in the KVS
	// (CommitConfiguration, Init: src/platform/Linux/
	// NetworkCommissioningWiFiDriver.cpp:135-168, NetworkCommissioningWiFiDriver.cpp:77-128 at 043d5633);
	// nil keeps them in memory.
	Store store.Settings
	// Logger logs a store failure; nil is slog.Default().
	Logger *slog.Logger
	// Clock is the clock the rejoin of the committed network backs off on
	// and the driver's scan and connect are bounded on; nil is
	// [clock.System].
	Clock clock.Clock
	// OnConnected, when set, runs after each join Driver reports
	// successful — a ConnectNetwork command's and the rejoin of the
	// committed network at Start — on the joining goroutine, without the
	// server's lock, before the result is recorded. The node re-announces
	// its DNS-SD records from it. The server asks Driver itself for its
	// optional ports (contract.WiFiLinkWatcher, WiFiDisconnector,
	// WiFiLinkReporter, WiFiInterfaceSwitcher), so a host's driver goes
	// in unwrapped and keeps every one of them.
	OnConnected func(ctx context.Context)
}

// wifiNetworksKey is the setting the committed networks are stored under.
const wifiNetworksKey store.SecretSetting = "netcomm.wifi.networks"

// storedWiFiNetwork is one committed network as stored: chip's KVS keeps
// the SSID and the credentials (kWiFiSSIDKeyName, kWiFiCredentialsKeyName);
// whether it is connected comes from the link, not the store.
type storedWiFiNetwork struct {
	SSID        []byte `json:"ssid"`
	Credentials []byte `json:"credentials"`
}

// wifiNetcommInst is the definition bound to the Wi-Fi feature.
var wifiNetcommInst = derived(netcommdef.Definition, specserver.Selection{Features: NetworkCommFeatureWiFi})

// Wi-Fi limits: kMaxWiFiSSIDLength
// (src/include/platform/internal/DeviceNetworkInfo.h:35), kMaxNetworkIDLen
// (src/include/platform/NetworkCommissioning.h:55) and the credential
// lengths of NetworkCommissioningCluster.cpp:82-89.
const (
	maxWiFiSSIDLength    = 32
	maxNetworkIDLength   = 32
	wifiCredOpen         = 0
	wifiCredWEP64        = 5
	wifiCredMinWPAPSK    = 8
	wifiCredMaxWPAPSK    = 63
	wifiCredWPAPSKHexLen = 64
)

// NewWiFiNetworkCommissioning returns the Wi-Fi NetworkCommissioning
// server: the committed networks the Store holds (none without one), not
// connected, the interface enabled, the last networking status, network
// id and connect error null (NetworkCommissioningCluster.cpp:200-214 at
// 043d5633). [WiFiNetworkCommissioning.Start] reconnects.
func NewWiFiNetworkCommissioning(cfg WiFiNetworkCommissioningConfig) (*WiFiNetworkCommissioning, error) {
	if err := versiondef.Check(cfg.Version, "core.WiFiNetworkCommissioningConfig"); err != nil {
		return nil, err
	}
	if cfg.Driver == nil {
		return nil, errors.New("core: Wi-Fi NetworkCommissioning needs a driver")
	}
	inst, err := wifiNetcommInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	w := &WiFiNetworkCommissioning{
		driver: cfg.Driver, caps: wifiCapsOf(cfg.Driver), onConnected: cfg.OnConnected,
		store: cfg.Store, logger: cfg.Logger,
		life: context.Background(),
	}
	w.kind, w.inst, w.backend = "Wi-Fi", inst, w
	w.hooks = netcommHooks{yieldLocked: w.yieldLocked, freedLocked: w.rejoinNowLocked, beforeConnect: w.enableForConnect}
	w.clk = clock.Or(cfg.Clock)
	w.enabled = true
	w.maxNetworks = cmp.Or(cfg.MaxNetworks, 1)
	w.scanMax, w.connectMax = cmp.Or(cfg.ScanMaxTimeSeconds, 10), cmp.Or(cfg.ConnectMaxTimeSeconds, 30)
	w.committed, w.loadErr = w.loadCommitted(context.Background()) //nolint:contextcheck // the constructor takes no context; it reads the store once
	if w.loadErr != nil {
		w.log().Error("netcomm.wifi.load_failed", slog.Any("err", w.loadErr))
	}
	w.networks = slices.Clone(w.committed)
	w.dataVersion.Bump()
	return w, nil
}

// wifiRereadSchedule is how long the server waits between two reads of the stored
// networks the store did not return.
var wifiRereadSchedule = clock.RetrySchedule{InitialInterval: time.Second, BackoffFactor: 2, MaximumInterval: wifiRejoinMaxDelay}

// reread reads the stored networks again when the store did not return them, and
// takes them as the committed ones, unless networks were staged without them: then
// it waits for the fail-safe to revert those. done: there is nothing to try again,
// also when the cause is no passing one.
func (w *WiFiNetworkCommissioning) reread(ctx context.Context) (done bool) {
	w.storeMu.Lock()
	defer w.storeMu.Unlock()
	if w.loadErr == nil || errors.Is(w.loadErr, store.ErrUnseal) || errors.Is(w.loadErr, store.ErrNoSealer) {
		return true
	}
	list, err := w.loadCommitted(ctx)
	if err != nil {
		w.loadErr = err
		return false
	}
	st := w.changes.Lock(&w.mu)
	defer st.Unlock()
	if len(w.networks) > 0 {
		return false
	}
	before := w.observedLocked()
	w.loadErr = nil
	w.committed, w.networks = list, slices.Clone(list)
	w.markConnectedLocked()
	st.NotifyValues(w.life, contract.OriginUnknown, w.countLocked(before))
	w.log().InfoContext(ctx, "netcomm.wifi.loaded_late", slog.Int("networks", len(list)))
	return true
}

// keepRereading is [WiFiNetworkCommissioning.reread] until it is done or life ends;
// the networks it got are joined then.
func (w *WiFiNetworkCommissioning) keepRereading(life context.Context) {
	waits := wifiRereadSchedule.Intervals(func() float64 { return 0 })
	for {
		wait, _ := waits.Next()
		if !clock.Sleep(w.clk, wait, life.Done()) {
			return
		}
		if w.reread(life) {
			w.mu.Lock()
			w.rejoinNowLocked()
			w.mu.Unlock()
			return
		}
	}
}

// loadCommitted reads the stored committed networks (Init, NetworkCommissioningWiFiDriver.cpp:77-128): none
// without a store, a stored value or one that decodes; at most
// MaxNetworks of them. A store that cannot read the setting — a sealed
// value that does not open (store.ErrUnseal), a store without the sealer
// (store.ErrNoSealer), an I/O error — is its error: the server then
// starts with no network in force, reads again while it runs
// ([WiFiNetworkCommissioning.Start]) and refuses to store a list until then
// ([WiFiNetworkCommissioning.PrepareCommit]), so the stored value is
// never overwritten with one built over a list it could not read. That refusal fails a commissioning closed
// only where PrepareCommit runs inside the fail-safe's durable commit ([FailSafeContext].FailSafeCommit, as
// the node plays it): without that wiring OnCommissioningComplete's own save refuses the same way, but its
// failure is only logged and the commissioning completes with the networks in force in memory alone.
func (w *WiFiNetworkCommissioning) loadCommitted(ctx context.Context) ([]wifiNetwork, error) {
	if w.store == nil {
		return nil, nil
	}
	raw, ok, err := w.store.GetSetting(ctx, wifiNetworksKey)
	if err != nil {
		return nil, fmt.Errorf("core: WiFiNetworkCommissioning: read the stored networks: %w", err)
	}
	if !ok {
		return nil, nil
	}
	var stored []storedWiFiNetwork
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		w.log().WarnContext(ctx, "netcomm.wifi.load_failed", slog.Any("err", err))
		return nil, nil
	}
	var list []wifiNetwork
	for _, n := range stored {
		if len(n.SSID) == 0 || len(n.SSID) > maxWiFiSSIDLength || len(list) == int(w.maxNetworks) {
			continue
		}
		list = append(list, wifiNetwork{ssid: n.SSID, credentials: n.Credentials})
	}
	return list, nil
}

// save writes list as the stored committed networks; nil without a store.
// The caller holds storeMu, not mu.
func (w *WiFiNetworkCommissioning) save(ctx context.Context, list []wifiNetwork) error {
	if w.store == nil {
		return nil
	}
	if w.loadErr != nil {
		// The stored list could not be read: writing would replace it
		// with one built without it (seal F5).
		return fmt.Errorf("core: WiFiNetworkCommissioning: the stored networks could not be read, not overwriting them: %w", w.loadErr)
	}
	stored := make([]storedWiFiNetwork, 0, len(list))
	for _, n := range list {
		stored = append(stored, storedWiFiNetwork{SSID: n.ssid, Credentials: n.credentials})
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("core: WiFiNetworkCommissioning: encode the networks: %w", err)
	}
	if err := w.store.SetSetting(ctx, wifiNetworksKey, string(raw)); err != nil {
		return fmt.Errorf("core: WiFiNetworkCommissioning: store the networks: %w", err)
	}
	return nil
}

// saveCommitted stores the committed networks as they are now. A failure is
// logged: they are in force in memory all the same. The caller holds
// storeMu, not mu.
func (w *WiFiNetworkCommissioning) saveCommitted(ctx context.Context) {
	w.mu.Lock()
	list := slices.Clone(w.committed)
	w.mu.Unlock()
	if err := w.save(ctx, list); err != nil {
		w.log().WarnContext(ctx, "netcomm.wifi.save_failed", slog.Any("err", err))
	}
}

// PrepareCommit writes the staged networks as the stored committed list,
// ahead of the fabric's commit: CommissioningComplete runs it inside its
// durable commit ([FailSafeContext].FailSafeCommit), before the
// commit of the fabric row, so a store that refuses the list fails
// CommissioningComplete with nothing committed, and the window that
// remains — a crash after this write and before the fabric's — leaves a
// node on its network whose fabric the next start rolls back, not a
// fabric on a node without a stored network (connectedhomeip commits the
// network after the fabric and ignores the result,
// NetworkCommissioningCluster.cpp:989-995 at 043d5633 — the order is this
// module's own). The list in force is not changed:
// OnCommissioningComplete commits it. undo writes the committed list
// back, for a commit that fails after this write; its own failure is
// logged.
//
// The cluster answers while the store writes. A network staged meanwhile is
// not part of the commit. After a fail-safe that expired meanwhile the store
// holds the staged list, and it is not taken as written ahead: undo or
// OnCommissioningComplete, whichever follows, stores the reverted one over it.
func (w *WiFiNetworkCommissioning) PrepareCommit(ctx context.Context) (undo func(ctx context.Context), err error) {
	w.storeMu.Lock()
	defer w.storeMu.Unlock()
	w.mu.Lock()
	staged, window := slices.Clone(w.networks), w.expiries
	w.mu.Unlock()
	if err := w.save(ctx, staged); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.expiries == window {
		w.stored = staged
	}
	return w.undoCommit, nil
}

// undoCommit takes back what PrepareCommit wrote ahead.
func (w *WiFiNetworkCommissioning) undoCommit(ctx context.Context) {
	w.storeMu.Lock()
	defer w.storeMu.Unlock()
	w.mu.Lock()
	w.stored = nil
	w.mu.Unlock()
	w.saveCommitted(ctx)
}

func (w *WiFiNetworkCommissioning) log() *slog.Logger {
	if w.logger != nil {
		return w.logger
	}
	return slog.Default()
}

// Rejoin backoff: the first retry after a failed join of the committed
// network waits wifiRejoinFirstDelay — connectedhomeip's
// CHIP_DEVICE_CONFIG_WIFI_STATION_RECONNECT_INTERVAL, 5000 ms
// (src/include/platform/CHIPDeviceConfig.h:406-414 at 043d5633); each further
// one doubles the wait, up to wifiRejoinMaxDelay (this module's number).
const (
	wifiRejoinFirstDelay = 5 * time.Second
	wifiRejoinMaxDelay   = 5 * time.Minute
)

// Start reconnects to the first committed network when the node starts,
// unless InterfaceEnabled is false: while it is, no rejoin runs.
// chip's Linux driver loads its network at Init
// (NetworkCommissioningWiFiDriver.cpp:77-128 at 043d5633) and the link,
// which the committed configuration brings back up (CommitConfig, NetworkCommissioningWiFiDriver.cpp:167),
// reports itself through OnNetworkingStatusChange
// (NetworkCommissioningCluster.cpp:283-307): the network id
// becomes LastNetworkID and the status LastNetworkingStatus. Here the
// driver's ConnectNetwork is re-issued, bounded by ConnectMaxTimeSeconds,
// and its result recorded the same way, the network marked connected on
// success. Without a committed network Start does nothing; no breadcrumb
// is written.
//
// Start waits for the first attempt, so a caller that goes on afterwards has
// the network when it is in reach, but no longer than ctx: the attempt goes on
// then, under life.
//
// life is the server's lifetime: a join that fails is tried again on the
// Clock with a backoff (wifiRejoinFirstDelay doubling to
// wifiRejoinMaxDelay) until one succeeds or life ends, each attempt
// recorded as the first — as is the rejoin a fail-safe expiry or a
// CommissioningComplete starts when the link is on no committed network.
// An attempt waits while a fail-safe is armed or a command runs, and holds
// the driver alone while it runs, the first at Start included: a command
// cancels it and runs once it ended ([WiFiNetworkCommissioning.MatterInvoke]),
// and a fail-safe expiry does not release it. chip
// leaves the reconnect to wpa_supplicant, which holds the network it
// saved (CommitConfig,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1265-1282); this
// module saves none there (BD-chip-WpaSupplicantDriver), so the retry is
// the cluster's.
//
// Stored networks the constructor could not read are read again, here and then with
// a growing pause until life ends, and joined once they are there.
func (w *WiFiNetworkCommissioning) Start(ctx, life context.Context) {
	if !w.reread(ctx) {
		go observe.Contain(nil, "matter.wifi.panic", "reread", func() { w.keepRereading(life) })
	}
	w.mu.Lock()
	w.life = life
	context.AfterFunc(life, w.stopRejoin)
	if w.caps.watcher != nil {
		// The radio's own link changes, for the node's lifetime.
		go observe.Contain(nil, "matter.wifi.panic", "watch_link", func() { w.caps.watcher.WatchLink(life, w.linkChanged) })
	}
	if len(w.committed) == 0 || !w.enabled {
		w.mu.Unlock()
		return
	}
	run := w.beginAttemptLocked() //nolint:contextcheck // it runs under w.life
	w.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		run()
	}()
	select {
	case <-ended:
	case <-ctx.Done():
	}
}

// beginAttemptLocked claims the driver for an attempt to join the first
// committed network, under the lifetime; run makes it and gives the driver
// back. A command cancels it through [wifiRejoin].attempt. w.mu is held, and
// not by run's caller.
func (w *WiFiNetworkCommissioning) beginAttemptLocked() (run func()) {
	ctx, cancel := context.WithCancel(w.life)
	attempt := &wifiAttempt{cancel: cancel, ended: make(chan struct{})}
	target := w.committed[0]
	w.busy = true
	w.busyGen++
	w.rejoin.attempt = attempt
	return func() {
		joined := false // a driver that panics did not join
		observe.Contain(nil, "matter.wifi.panic", "join", func() { joined = w.joinCommitted(ctx, target) })
		w.mu.Lock()
		defer w.mu.Unlock()
		cancelled := ctx.Err() != nil
		cancel()
		close(attempt.ended)
		w.busy, w.rejoin.attempt = false, nil
		w.attemptedLocked(joined, cancelled)
	}
}

// attemptedLocked decides what follows an attempt: a join that succeeded
// ends the backoff, one that failed arms the next attempt with it, and one a
// command cancelled arms the next after the backoff's current wait, at least
// wifiRejoinFirstDelay, so the command has its turn. w.mu is held.
func (w *WiFiNetworkCommissioning) attemptedLocked(joined, cancelled bool) {
	switch {
	case joined:
		w.rejoin.delay = 0
		w.rejoin.leaveReverted = false
	case cancelled:
		w.armRejoinLocked(max(w.rejoin.delay, wifiRejoinFirstDelay))
	default:
		if w.rejoin.leaveReverted && !w.onCommittedLocked() {
			// The committed network could not be rejoined: the radio
			// leaves the reverted one.
			w.rejoin.leaveReverted = false
			w.armDisconnectLocked()
		}
		w.armRejoinLocked(w.rejoin.next())
	}
}

// onCommittedLocked reports whether the link is on a committed network.
// w.mu is held.
func (w *WiFiNetworkCommissioning) onCommittedLocked() bool {
	return len(w.link) > 0 && slices.ContainsFunc(w.committed, func(n wifiNetwork) bool { return bytes.Equal(n.ssid, w.link) })
}

// linkChanged is a [contract.WiFiLinkWatcher] report: the link, the
// connected flags and the last networking status, network id and connect
// error follow the radio, and the change is reported. A loss starts no
// rejoin, since the radio comes back by itself, unless the driver says that it
// does not ([contract.WiFiLinkChange].NeedsJoin): then the committed network is
// joined as after a fail-safe's expiry, at once and with the backoff from its
// beginning, and a fail-safe or a command under way goes first
// ([WiFiNetworkCommissioning.retryRejoin]).
func (w *WiFiNetworkCommissioning) linkChanged(c contract.WiFiLinkChange) {
	st := w.changes.Lock(&w.mu)
	defer st.Unlock()
	before := w.observedLocked()
	switch {
	case c.Connected:
		w.link = bytes.Clone(c.SSID)
	case len(c.SSID) == 0 || bytes.Equal(c.SSID, w.link):
		w.link = nil
	}
	w.markConnectedLocked()
	if len(c.SSID) > 0 {
		w.lastNetworkID = bytes.Clone(c.SSID)
	}
	if c.ErrorValue != nil {
		v := *c.ErrorValue
		w.lastConnectErr = &v
	} else {
		w.lastConnectErr = nil
	}
	w.setStatusLocked(netcommdef.NetworkCommissioningStatusEnum(c.Status))
	// The radio's report runs under the lifetime's values (Start).
	st.NotifyValues(w.life, contract.OriginUnknown, w.countLocked(before))
	if c.NeedsJoin && !c.Connected {
		w.rejoinNowLocked()
	}
}

// armDisconnectLocked takes the radio off its network on the clock, with a
// [contract.WiFiDisconnector] driver; nothing without one or once the
// lifetime ended. w.mu is held.
func (w *WiFiNetworkCommissioning) armDisconnectLocked() {
	if w.caps.disconnector == nil || w.life.Err() != nil {
		return
	}
	w.clk.AfterFunc(0, observe.Contained(nil, "matter.wifi.panic", "disconnect", w.disconnect))
}

// disconnect calls the driver's DisconnectNetwork, bounded by
// ConnectMaxTimeSeconds, and records the radio as on no network once it
// left.
func (w *WiFiNetworkCommissioning) disconnect() {
	w.mu.Lock()
	life := w.life
	w.mu.Unlock()
	if life.Err() != nil {
		return
	}
	ctx, cancel := clock.WithTimeout(life, w.clk, time.Duration(w.connectMax)*time.Second)
	defer cancel()
	if err := w.caps.disconnector.DisconnectNetwork(ctx); err != nil {
		w.log().WarnContext(ctx, "matter.wifi.disconnect", slog.Any("err", err))
		return
	}
	st := w.changes.Lock(&w.mu)
	defer st.Unlock()
	before := w.observedLocked()
	w.link = nil
	w.markConnectedLocked()
	st.NotifyValues(life, contract.OriginUnknown, w.countLocked(before))
}

// connected runs the OnConnected hook after a successful join.
func (w *WiFiNetworkCommissioning) connected(ctx context.Context) {
	if w.onConnected != nil {
		w.onConnected(ctx)
	}
}

// joinCommitted joins target, bounded by ConnectMaxTimeSeconds, and
// records the result as Start does; it reports whether the join
// succeeded. After a failed join the link is where the driver reports the
// radio ([WiFiNetworkCommissioning.linkAfterFailure]). A join whose ctx
// ended — a command cancelled the attempt, or the lifetime ended —
// records the link only: nothing failed on the air.
func (w *WiFiNetworkCommissioning) joinCommitted(ctx context.Context, target wifiNetwork) bool {
	jctx, cancel := clock.WithTimeout(ctx, w.clk, time.Duration(w.connectMax)*time.Second)
	defer cancel()
	code, _, errValue := w.driver.ConnectNetwork(jctx, target.ssid, target.credentials)
	status := netcommdef.NetworkCommissioningStatusEnum(code)
	ok := statusOK(status)
	if ok {
		w.connected(ctx)
	}
	var link []byte
	if ok {
		link = bytes.Clone(target.ssid)
	} else {
		link = w.linkAfterFailure(ctx)
	}
	st := w.changes.Lock(&w.mu)
	defer st.Unlock()
	before := w.observedLocked()
	w.link = link
	w.markConnectedLocked()
	if !ok && ctx.Err() != nil {
		st.NotifyValues(ctx, contract.OriginUnknown, w.countLocked(before))
		return false
	}
	if ok {
		w.lastConnectErr = nil
	} else {
		v := errValue
		w.lastConnectErr = &v
	}
	w.lastNetworkID = bytes.Clone(target.ssid)
	w.setStatusLocked(status)
	st.NotifyValues(ctx, contract.OriginUnknown, w.countLocked(before))
	return ok
}

// linkAfterFailure is where the radio is after a join that did not
// succeed: the network a [contract.WiFiLinkReporter] driver reports —
// wifi/wpasupplicant puts the radio back on the network it was on — and
// nil, on no network as far as the cluster can tell, without one or when
// the driver cannot tell. It runs without w.mu; the driver bounds its
// own wait.
func (w *WiFiNetworkCommissioning) linkAfterFailure(ctx context.Context) []byte {
	if w.caps.reporter == nil {
		return nil
	}
	ssid, known := w.caps.reporter.CurrentNetwork(context.WithoutCancel(ctx))
	if !known || len(ssid) == 0 {
		return nil
	}
	return bytes.Clone(ssid)
}

// markConnectedLocked derives each network's connected flag from the
// link. w.mu is held.
func (w *WiFiNetworkCommissioning) markConnectedLocked() {
	for j := range w.networks {
		w.networks[j].connected = len(w.link) > 0 && bytes.Equal(w.networks[j].ssid, w.link)
	}
}

// offCommittedLocked reports whether there is a committed network and the
// link is on none of them. w.mu is held.
func (w *WiFiNetworkCommissioning) offCommittedLocked() bool {
	return len(w.committed) > 0 && !w.onCommittedLocked()
}

// rejoinNowLocked arms an attempt at once on the clock, the backoff from
// its beginning, when the link is on no committed network. w.mu is held.
func (w *WiFiNetworkCommissioning) rejoinNowLocked() {
	if !w.offCommittedLocked() || w.life.Err() != nil {
		return
	}
	w.rejoin.delay = 0
	w.armRejoinLocked(0)
}

// armRejoinLocked arms an attempt after d on the clock, replacing an
// armed one; none once the lifetime ended or while the interface is
// disabled. w.mu is held.
func (w *WiFiNetworkCommissioning) armRejoinLocked(d time.Duration) {
	if w.life.Err() != nil || !w.enabled {
		return
	}
	w.rejoin.disarm()
	w.rejoin.retry = w.clk.AfterFunc(d, observe.Contained(nil, "matter.wifi.panic", "rejoin", w.retryRejoin))
}

// stopRejoin disarms the retry once the lifetime ended.
func (w *WiFiNetworkCommissioning) stopRejoin() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rejoin.disarm()
}

// retryRejoin is the armed retry: one attempt to bring the link back onto
// the first committed network. There is none once the link is on a committed
// network, the lifetime ended or the interface is off, nor while another
// attempt runs. While a fail-safe is armed or a command runs, the retry is
// armed again after the same wait: the administrator's network change
// decides then, and its fail-safe's expiry starts a rejoin of its own.
func (w *WiFiNetworkCommissioning) retryRejoin() {
	armed := w.anyFailSafeArmed() // GeneralCommissioning's lock, not under w.mu
	w.mu.Lock()
	w.rejoin.retry = nil
	switch {
	case w.life.Err() != nil || !w.offCommittedLocked() || !w.enabled:
		w.rejoin.delay = 0
		w.mu.Unlock()
		return
	case w.rejoin.attempt != nil:
		// The running attempt arms the next one when it fails.
		w.mu.Unlock()
		return
	case armed || w.busy:
		w.armRejoinLocked(max(w.rejoin.delay, wifiRejoinFirstDelay))
		w.mu.Unlock()
		return
	}
	run := w.beginAttemptLocked()
	w.mu.Unlock()
	run()
}

// anyFailSafeArmed reports whether a fail-safe is armed, for any fabric.
func (w *WiFiNetworkCommissioning) anyFailSafeArmed() bool {
	w.mu.Lock()
	failSafe := w.failSafe
	w.mu.Unlock()
	if failSafe == nil {
		return false
	}
	_, armed := failSafe()
	return armed
}

var (
	_ contract.ClusterServer           = (*WiFiNetworkCommissioning)(nil)
	_ contract.ClusterDataVersion      = (*WiFiNetworkCommissioning)(nil)
	_ contract.AttributeChangeNotifier = (*WiFiNetworkCommissioning)(nil)
	_ netcommBackend                   = (*WiFiNetworkCommissioning)(nil)
)

// networksLocked implements netcommBackend.
func (w *WiFiNetworkCommissioning) networksLocked() spec.List[netcommdef.NetworkInfoStruct] {
	out := make(spec.List[netcommdef.NetworkInfoStruct], 0, len(w.networks))
	for _, n := range w.networks {
		out = append(out, netcommdef.NetworkInfoStruct{NetworkId: bytes.Clone(n.ssid), Connected: n.connected})
	}
	return out
}

// readOwnLocked implements netcommBackend.
func (w *WiFiNetworkCommissioning) readOwnLocked(attrID datatype.AttributeID) (any, bool) {
	if attrID == netcommdef.AttrSupportedWiFiBands {
		return spec.List[spec.Value[netcommdef.WiFiBandEnum]]{spec.Uint(netcommdef.WiFiBandV2G4)}, true
	}
	return nil, false
}

// MatterWrite handles InterfaceEnabled:
// [WiFiNetworkCommissioning.setInterfaceEnabled], changed when it moved
// InterfaceEnabled — the comparison that advances the server's own
// version.
func (w *WiFiNetworkCommissioning) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := w.writtenInterfaceEnabled(attrID, value)
	if err != nil {
		return nil, err
	}
	changed, err := w.setInterfaceEnabled(ctx, v)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// SetAttributes implements [specserver.AttributeSetter] for InterfaceEnabled,
// as [NetworkCommissioning.SetAttributes]: the node restores a
// controller's write of it through this after a restart. The value is
// set as a write's is ([WiFiNetworkCommissioning.setInterfaceEnabled]): a
// stored false a driver without a [contract.WiFiInterfaceSwitcher] cannot
// carry out — one an earlier version took without switching anything —
// leaves InterfaceEnabled true, the interface's state, and is returned as
// the error.
//
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the driver bounds its own wait (contract.WiFiInterfaceSwitcher), and the
// driver and the listeners see the entered context.
func (w *WiFiNetworkCommissioning) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	enabled, set, err := netcommInterfaceEnabledOf(w.inst, values)
	if err != nil || !set {
		return err
	}
	_, err = w.setInterfaceEnabled(hostcall.Enter(ctx), enabled)
	return err
}

// setInterfaceEnabled is a write of InterfaceEnabled: the switch
// ([WiFiNetworkCommissioning.switchInterface]) and, once the interface is on
// again, the rejoin at once when the link is on no committed network.
func (w *WiFiNetworkCommissioning) setInterfaceEnabled(ctx context.Context, v bool) (changed bool, err error) {
	st, err := w.switchInterface(ctx, v, false)
	if st == nil {
		return false, err
	}
	st.Unlock()
	if v {
		w.mu.Lock()
		w.rejoinNowLocked()
		w.mu.Unlock()
	}
	return true, nil
}

// switchInterface sets InterfaceEnabled to v through the driver's
// [contract.WiFiInterfaceSwitcher]: a value already held reaches the
// driver no more, a change switches the interface first and is set only
// once the driver switched it. A driver without the switch, or one whose
// error wraps errors.ErrUnsupported, answers INVALID_ACTION and leaves
// the value; any other error of the driver answers with that error.
// Mirrors connectedhomeip
// src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:1125-1137
// at 043d5633 (WriteAttribute: SetInterfaceEnabled is the driver's
// SetEnabled, NetworkCommissioningCluster.h:134;
// CHIP_ERROR_UNSUPPORTED_CHIP_FEATURE answers InvalidAction per spec
// 11.9.6.5, any other error the write's status) and
// src/include/platform/NetworkCommissioning.h:225-234 (a driver without
// the feature: SetEnabled unsupported, GetEnabled true). Unlike chip, a
// write of the value held does not call the driver, and a write of true
// to a driver without the switch succeeds: the interface is on.
//
// Only a change advances the DataVersion. No rejoin runs while the interface
// is off: switching it off disarms the retry and cancels a running attempt.
// Starting one when it comes on is the caller's.
//
// The hold it returns, whose locks are free, is of the change, and the
// caller ends it; nil when the value stands. With tell it tells the change:
// one that is no controller's write, which the bridge reports itself.
func (w *WiFiNetworkCommissioning) switchInterface(ctx context.Context, v, tell bool) (*cluster.Storing, error) {
	w.switchMu.Lock()
	defer w.switchMu.Unlock()
	w.mu.Lock()
	held := w.enabled
	w.mu.Unlock()
	if held == v {
		return nil, nil
	}
	if err := w.driverSwitch(ctx, v); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	st := w.changes.Locked(&w.mu)
	w.enabled = v
	w.dataVersion.Bump()
	if tell {
		st.NotifyValues(ctx, contract.OriginUnknown, []contract.AttributeValue{{ID: netcommAttrInterfaceEnabled, New: v, Old: held, HasOld: true}})
	}
	if !v {
		w.rejoin.disarm()
		w.rejoin.delay = 0
		if w.rejoin.attempt != nil {
			w.rejoin.attempt.cancel()
		}
	}
	return st, nil
}

// driverSwitch has the driver switch its interface to v: InvalidAction
// for a driver without the switch, the driver's error otherwise.
func (w *WiFiNetworkCommissioning) driverSwitch(ctx context.Context, v bool) error {
	err := errors.ErrUnsupported
	if w.caps.switcher != nil {
		err = w.caps.switcher.SetInterfaceEnabled(ctx, v)
	}
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return netcommStatus(contract.StatusInvalidAction, "core: InterfaceEnabled %t: the Wi-Fi driver cannot switch its interface: %v", v, err)
	case err != nil:
		return fmt.Errorf("core: InterfaceEnabled %t: the Wi-Fi driver did not switch its interface: %w", v, err)
	}
	return nil
}

// enableForConnect switches a disabled interface on for ConnectNetwork,
// whatever the network id, before the join — as connectedhomeip's Thread
// driver resets InterfaceEnabled to its default true at the start of its
// ConnectNetwork, the one chip driver that models the switch
// (src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.cpp:205-213
// at 043d5633); matter.js has no server logic here (NetworkCommissioningServer.ts:18 at
// 2fc8945be). The DataVersion advances with the attribute and the change is reported through
// OnAttributeChange, so a persister stores it; the rejoin of the committed network is not started,
// the command's own join being the join. A driver that does not switch on
// fails the command, as a write of true does (judgement: chip's driver
// returns without an answer there,
// GenericNetworkCommissioningThreadDriver.cpp:212).
func (w *WiFiNetworkCommissioning) enableForConnect(ctx context.Context) error {
	// Told, not only counted, and outside switchMu (a listener may write the
	// attribute): the switch-on is no controller's write, and
	// OnAttributeChange is the route a persister stores such a change by —
	// without it the earlier write's false is what a restart restores.
	st, err := w.switchInterface(ctx, true, true)
	endHold(st)
	return err
}

// yieldLocked is the core's hook for a command that finds the driver taken:
// a running rejoin of the committed network is cancelled, and the command
// takes its turn once it ended. Neither reference's commissioner tries a
// network step again, so a Busy from the node's own retry would fail the
// commissioning: matter.js's flow ends it on a refused command
// (packages/protocol/src/peer/ControllerCommissioningFlow.ts:468-492 at
// 2fc8945be), connectedhomeip's goes to its cleanup on any error
// (src/controller/AutoCommissioner.cpp:477-480 at 043d5633). Caller holds mu.
func (w *WiFiNetworkCommissioning) yieldLocked() (ended <-chan struct{}) {
	if w.rejoin.attempt == nil {
		return nil
	}
	w.rejoin.attempt.cancel()
	return w.rejoin.attempt.ended
}

func (w *WiFiNetworkCommissioning) indexLocked(id []byte) int {
	return slices.IndexFunc(w.networks, func(n wifiNetwork) bool { return bytes.Equal(n.ssid, id) })
}

// maxNetworksInScanResponse bounds the results of a ScanNetworksResponse:
// connectedhomeip's kMaxNetworksInScanResponse
// (src/app/clusters/network-commissioning/constants.h:26-28 at 043d5633:
// a result takes about 60 bytes), at which WifiScanResponseToTLV::EncodeTo stops
// (WifiScanResponse.cpp:65-69), so the response fits its message whatever
// the number of access points in range.
const maxNetworksInScanResponse = 15

// scan implements netcommBackend: HandleScanNetworks (NetworkCommissioningCluster.cpp:309-371) and OnFinished (NetworkCommissioningCluster.cpp:935-966):
// an SSID longer than 32 bytes is a ConstraintError (and UnknownError the
// last status); an empty one is a scan of every network; a directed scan
// without results is NetworkNotFound; the status is the last networking
// status; success commits the breadcrumb. The response carries at most
// maxNetworksInScanResponse results, the strongest, those without a known
// RSSI last — as chip's Linux driver hands them to the response, strongest
// first (ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1727-1731
// at 043d5633), and its Thread response keeps them
// (ThreadScanResponse.cpp:49-88).
func (w *WiFiNetworkCommissioning) scan(ctx context.Context, req netcommdef.ScanNetworksRequest) (any, error) {
	var ssid []byte
	if req.Ssid != nil && !req.Ssid.Null {
		ssid = req.Ssid.Value
	}
	if len(ssid) > maxWiFiSSIDLength {
		w.scanned(netcommdef.NetworkCommissioningStatusUnknownError, nil)
		return nil, netcommStatus(contract.StatusConstraintError, "core: ScanNetworks SSID of %d bytes", len(ssid))
	}
	// The driver's scan is bounded by the ScanMaxTimeSeconds the server
	// advertises.
	sctx, cancel := clock.WithTimeout(ctx, w.clk, time.Duration(w.scanMax)*time.Second)
	code, text, results := w.driver.ScanNetworks(sctx, ssid)
	cancel()
	status := netcommdef.NetworkCommissioningStatusEnum(code)
	if statusOK(status) && len(ssid) > 0 && len(results) == 0 {
		status = netcommdef.NetworkCommissioningStatusNetworkNotFound
	}
	w.scanned(status, req.Breadcrumb)
	resp := netcommdef.ScanNetworksResponse{NetworkingStatus: status, DebugText: debugText(text)}
	if len(results) > maxNetworksInScanResponse {
		results = slices.Clone(results)
		slices.SortStableFunc(results, func(a, b contract.WiFiScanResult) int {
			switch {
			case a.HasRSSI != b.HasRSSI:
				if a.HasRSSI {
					return -1
				}
				return 1
			case !a.HasRSSI:
				return 0
			}
			return int(b.RSSI) - int(a.RSSI)
		})
		results = results[:maxNetworksInScanResponse]
	}
	list := make([]netcommdef.WiFiInterfaceScanResultStruct, 0, len(results))
	for _, r := range results {
		e := netcommdef.WiFiInterfaceScanResultStruct{Security: netcommdef.WiFiSecurityBitmap(r.Security), Ssid: bytes.Clone(r.SSID), Bssid: bytes.Clone(r.BSSID), Channel: r.Channel}
		if r.HasBand {
			b := netcommdef.WiFiBandEnum(r.Band)
			e.WiFiBand = &b
		}
		if r.HasRSSI {
			v := r.RSSI
			e.Rssi = &v
		}
		list = append(list, e)
	}
	resp.WiFiScanResults = &list
	return resp, nil
}

// validCredentials is the credential length rule of
// NetworkCommissioningCluster.cpp:400-431.
func validCredentials(c []byte) bool {
	switch n := len(c); {
	case n == wifiCredOpen, n == wifiCredWEP64, n >= wifiCredMinWPAPSK && n <= wifiCredMaxWPAPSK:
		return true
	case n == wifiCredWPAPSKHexLen:
		for _, b := range c {
			if (b < '0' || b > '9') && (b < 'a' || b > 'f') && (b < 'A' || b > 'F') {
				return false
			}
		}
		return true
	}
	return false
}

// add implements netcommBackend: AddOrUpdateWiFiNetwork.
func (w *WiFiNetworkCommissioning) add(ctx context.Context, cmdID datatype.CommandID, fields any) (resp any, handled bool, err error) {
	if cmdID != netcommdef.CmdAddOrUpdateWiFiNetwork {
		return nil, false, nil
	}
	resp, err = netcommRequest(ctx, "AddOrUpdateWiFiNetwork", fields, w.addOrUpdate)
	return resp, true, err
}

// addOrUpdate stages a network: an empty or overlong SSID and credentials
// of a length no security has are a ConstraintError, a NetworkIdentity is an
// InvalidCommand; a network of the list
// gets the new credentials, a new one is appended while there is room, else
// BoundsExceeded.
func (w *WiFiNetworkCommissioning) addOrUpdate(ctx context.Context, req netcommdef.AddOrUpdateWiFiNetworkRequest) (any, error) {
	const cmd = "AddOrUpdateWiFiNetwork"
	if p := w.pairSink.Load(); p != nil && len(req.Credentials) > 0 {
		// Before the handling logs anything: the pairing recorder's
		// capture scrubs the credentials from every line.
		(*p)(pairsignal.Event{At: w.clk.Now(), Kind: pairsignal.Secret, Secret: req.Credentials})
	}
	window, err := w.admit(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if len(req.Ssid) == 0 || len(req.Ssid) > maxWiFiSSIDLength {
		return nil, netcommStatus(contract.StatusConstraintError, "core: AddOrUpdateWiFiNetwork ssid")
	}
	if req.NetworkIdentity != nil {
		// A NetworkIdentity asks for a network with per-device credentials,
		// which this server does not have. Staged without them it would be
		// joined with the request's Credentials, an open network where they
		// are empty. ClientIdentifier and PossessionNonce alone ask for
		// nothing. Mirrors connectedhomeip HandleAddOrUpdateWiFiNetwork
		// (NetworkCommissioningCluster.cpp:388-398 at 043d5633).
		return nil, netcommStatus(contract.StatusInvalidCommand, "core: AddOrUpdateWiFiNetwork with a NetworkIdentity: per-device credentials are not supported")
	}
	if !validCredentials(req.Credentials) {
		return nil, netcommStatus(contract.StatusConstraintError, "core: AddOrUpdateWiFiNetwork credentials of %d bytes", len(req.Credentials))
	}
	return w.change(cmd, window, req.Breadcrumb, func() (int, netcommdef.NetworkCommissioningStatusEnum) {
		i := w.indexLocked(req.Ssid)
		switch {
		case i >= 0:
			w.networks[i].credentials = bytes.Clone(req.Credentials)
		case len(w.networks) >= int(w.maxNetworks):
			return i, netcommdef.NetworkCommissioningStatusBoundsExceeded
		default:
			w.networks = append(w.networks, wifiNetwork{ssid: bytes.Clone(req.Ssid), credentials: bytes.Clone(req.Credentials)})
			i = len(w.networks) - 1
		}
		return i, netcommdef.NetworkCommissioningStatusSuccess
	})
}

// removeLocked implements netcommBackend.
func (w *WiFiNetworkCommissioning) removeLocked(id []byte) (int, netcommdef.NetworkCommissioningStatusEnum) {
	i := w.indexLocked(id)
	if i < 0 {
		return i, netcommdef.NetworkCommissioningStatusNetworkIdNotFound
	}
	w.networks = slices.Delete(w.networks, i, i+1)
	return i, netcommdef.NetworkCommissioningStatusSuccess
}

// reorderLocked implements netcommBackend; an index past the list is
// OutOfRange.
func (w *WiFiNetworkCommissioning) reorderLocked(id []byte, index int) netcommdef.NetworkCommissioningStatusEnum {
	i := w.indexLocked(id)
	switch {
	case i < 0:
		return netcommdef.NetworkCommissioningStatusNetworkIdNotFound
	case index >= len(w.networks):
		return netcommdef.NetworkCommissioningStatusOutOfRange
	}
	n := w.networks[i]
	w.networks = slices.Insert(slices.Delete(w.networks, i, i+1), index, n)
	w.dataVersion.Bump()
	return netcommdef.NetworkCommissioningStatusSuccess
}

// connectLocked implements netcommBackend. After a join the link is on the
// network, after a failed one where the driver reports the radio
// ([WiFiNetworkCommissioning.linkAfterFailure]).
func (w *WiFiNetworkCommissioning) connectLocked(id []byte) netcommJoin {
	i := w.indexLocked(id)
	if i < 0 {
		return nil
	}
	target := w.networks[i]
	return func(ctx, bounded context.Context) netcommJoined {
		began := w.clk.Now()
		code, text, errValue := w.driver.ConnectNetwork(bounded, target.ssid, target.credentials)
		if p := w.pairSink.Load(); p != nil {
			(*p)(pairsignal.Event{At: w.clk.Now(), Kind: pairsignal.WiFiConnect, ClusterCode: &code, ErrorValue: &errValue, DebugText: text, Duration: w.clk.Now().Sub(began)})
		}
		status := netcommdef.NetworkCommissioningStatusEnum(code)
		link := bytes.Clone(target.ssid)
		if statusOK(status) {
			w.connected(ctx)
		} else {
			link = w.linkAfterFailure(ctx)
		}
		return netcommJoined{status: status, debugText: text, errorValue: errValue, settleLocked: func() {
			w.link = link
			w.markConnectedLocked()
		}}
	}
}

// OnCommissioningComplete keeps the staged networks and stores them
// (CommitConfiguration, NetworkCommissioningCluster.cpp:989-995; the Linux
// driver's KVS put, NetworkCommissioningWiFiDriver.cpp:135-168). ctx is the
// CommissioningComplete request's context; the store write runs under it.
//
// When PrepareCommit wrote the list ahead of the fabric's commit, the
// stored list is committed in memory and not written again.
//
// A link on none of the committed networks starts their rejoin
// ([WiFiNetworkCommissioning.Start]).
func (w *WiFiNetworkCommissioning) OnCommissioningComplete(ctx context.Context, _ datatype.FabricIndex) {
	w.storeMu.Lock()
	defer w.storeMu.Unlock()
	w.mu.Lock()
	ahead := w.stored != nil
	if ahead {
		w.committed, w.stored = w.stored, nil
	} else {
		w.committed = slices.Clone(w.networks)
	}
	w.mu.Unlock()
	if !ahead {
		w.saveCommitted(ctx)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rejoinNowLocked()
}

// revertLocked implements netcommBackend: the staged list is the committed
// one again, each network connected when the link is on it.
//
// The radio follows. When the link is on none of the committed networks — a
// join under the fail-safe failed, or joined a network the revert removed —
// the first of them is rejoined at once and, while that fails, with the
// backoff of [WiFiNetworkCommissioning.Start]; connectedhomeip's Linux
// driver connects to its saved network again too, once a join was tried
// (RevertConfiguration,
// src/platform/Linux/NetworkCommissioningWiFiDriver.cpp:170-184 at
// 043d5633). A [contract.WiFiDisconnector] driver leaves a network the
// revert removed when no committed one is left, and when the rejoin failed.
//
// The rejoin waits for its turn: an abandoned ConnectNetwork holds the
// driver until it returned, so two joins never run at once. A scan's turn
// is freed for it.
func (w *WiFiNetworkCommissioning) revertLocked(connecting bool) (settle func(ctx context.Context) (applyLocked func())) {
	w.stored = nil
	w.networks = slices.Clone(w.committed)
	w.markConnectedLocked()
	if !connecting && w.rejoin.attempt == nil {
		w.busy = false
	}
	switch {
	case len(w.committed) == 0:
		w.armDisconnectLocked()
	case len(w.link) > 0 && !w.onCommittedLocked():
		w.rejoin.leaveReverted = true
	}
	w.rejoinNowLocked()
	return nil
}

var _ specserver.AttributeSetter = (*WiFiNetworkCommissioning)(nil)
