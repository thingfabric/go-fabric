// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

// Structure: parallel to packages/nodejs-ble/src/NobleBleClient.ts (matter.js) — pin lifts are followed function by function.

//go:build linux

package bluez

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/transport/btp"
)

// writeTimeout bounds one C1 WriteValue — the 30 s ble/esphome bounds each
// GATT operation by (bleTimeout); a variable for the test.
var writeTimeout = 30 * time.Second

// The bounds matter.js puts on noble's operations
// (packages/nodejs-ble/src/NobleBleChannel.ts at 2fc8945be).
const (
	// connectTimeout bounds Device1.Connect — the "BLE connect timeout"
	// of two minutes (NobleBleChannel.ts:203).
	connectTimeout = 2 * time.Minute
	// interviewTimeout bounds the wait for the resolved GATT database —
	// the "BLE interview timeout" of one minute (NobleBleChannel.ts:220).
	interviewTimeout = time.Minute
	// disconnectTimeout bounds StopNotify and Disconnect, which wait on a
	// peripheral that may have vanished. matter.js has the same bound,
	// BLE_DISCONNECT_TIMEOUT (NobleBleChannel.ts:38).
	disconnectTimeout = 5 * time.Second
)

// objectsTimeout bounds the construction's read of BlueZ's objects, a call
// the central makes on its own, as peripheralTimeout bounds the
// peripheral's (peripheral_linux.go).
const objectsTimeout = 5 * time.Second

// defaultLEATTMTU is the ATT_MTU of an LE link before an exchange,
// BT_ATT_DEFAULT_LE_MTU (src/shared/att-types.h:28 at BlueZ 5.88).
const defaultLEATTMTU = 23

// matterServiceDataLength is the length of the Matter service data a
// commissionable peripheral advertises; matter.js ignores any other
// (NobleBleClient.ts:189-195).
const matterServiceDataLength = 8

// NewCentral is the [Central] on the BlueZ adapter o.Adapter (hci0 when
// empty) over the system bus. It outlives the adapter, bluetoothd and the
// system bus: each of them going ends the open connections, and a scan that
// was running runs again once the adapter is back. ctx is checked before and after the connect to the
// system bus, which it does not interrupt, and bounds the signal
// subscriptions and the read of BlueZ's objects (which objectsTimeout
// bounds as well); it does not bound the central, which lives until its
// Close. A ctx found ended fails NewCentral with ctx's error. The system bus's policy
// decides who may call org.bluez: the one BlueZ installs admits every local
// user (src/bluetooth.conf, policy context "default", at 5.88), a
// distribution can narrow it. Where it refuses the caller the first call fails
// with org.freedesktop.DBus.Error.AccessDenied.
func NewCentral(ctx context.Context, o Options) (*Central, error) {
	path, log := o.resolve()
	b, err := openBus(ctx, busConfig{dial: dialer(path), adapter: path, log: log, await: o.AwaitRadio})
	if err != nil {
		return nil, err
	}
	c, err := newCentral(ctx, b, path, centralConfig{log: log, await: o.AwaitRadio})
	if err != nil {
		_ = b.Close()
		return nil, err
	}
	return &Central{c}, nil
}

// resolve is o's adapter path and logger with the defaults applied.
func (o Options) resolve() (dbus.ObjectPath, *slog.Logger) {
	if o.Adapter == "" {
		o.Adapter = DefaultAdapter
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return adapterPath(o.Adapter), o.Logger
}

// centralConfig is what newCentral takes beside the bus: the logger, and
// whether the adapter may be absent.
type centralConfig struct {
	log   *slog.Logger
	await bool
}

func adapterPath(adapter string) dbus.ObjectPath { return dbus.ObjectPath("/org/bluez/" + adapter) }

// central is the BlueZ Central.
type central struct {
	bus     bus
	adapter dbus.ObjectPath
	done    chan struct{}
	// dispatched is closed when the signal loop (dispatch) returned; Close
	// waits for it.
	dispatched chan struct{}
	// work counts the goroutines the signal loop starts for a connection —
	// a C2 delivery (deliver) and the Disconnect of a peripheral past
	// maxC2Queue (enqueue); Close waits for them once the loop returned,
	// so no subscriber runs after Close. Only the loop adds, so every Go
	// happens before Close's Wait.
	work sync.WaitGroup
	log  *slog.Logger
	// scanMu orders the calls that change the discovery: StartScanning,
	// StopScanning and resumeScan. Taken before mu.
	scanMu ctxMutex

	// mu guards the fields below.
	mu         sync.Mutex
	closed     bool
	scanning   bool
	callback   func(ble.Peripheral, []byte)
	discovered map[string][]byte          // address → the last Matter service data
	addresses  map[dbus.ObjectPath]string // device path → address
	devices    map[string]dbus.ObjectPath // address → device path
	conns      map[dbus.ObjectPath]*connection
	// connecting holds the device paths a Connect is in progress for.
	connecting map[dbus.ObjectPath]struct{}
	notifying  map[dbus.ObjectPath]*connection // C2 path → its connection
	watchers   map[dbus.ObjectPath]map[chan struct{}]struct{}
	// resuming is set while a goroutine starts the discovery again
	// (resumeScan); resumeGen counts the reasons to, so one that comes
	// during a start is not lost.
	resuming  bool
	resumeGen uint64
}

var (
	_ ble.Central     = (*central)(nil)
	_ ble.Connection  = (*connection)(nil)
	_ ble.MTUExchange = (*connection)(nil)
)

// newCentral is the central over b: the adapter must exist, unless
// cfg.await lets it come later; the devices
// BlueZ already knows give their addresses. ctx bounds the read of
// BlueZ's objects beside objectsTimeout.
func newCentral(ctx context.Context, b bus, adapter dbus.ObjectPath, cfg centralConfig) (*central, error) {
	if cfg.log == nil {
		cfg.log = slog.Default()
	}
	c := &central{
		bus: b, adapter: adapter, log: cfg.log, scanMu: newCtxMutex(), done: make(chan struct{}), dispatched: make(chan struct{}),
		discovered: map[string][]byte{}, addresses: map[dbus.ObjectPath]string{}, devices: map[string]dbus.ObjectPath{},
		conns: map[dbus.ObjectPath]*connection{}, connecting: map[dbus.ObjectPath]struct{}{}, notifying: map[dbus.ObjectPath]*connection{},
		watchers: map[dbus.ObjectPath]map[chan struct{}]struct{}{},
	}
	ctx, cancel := context.WithTimeout(ctx, objectsTimeout)
	defer cancel()
	objs, err := getManagedObjects(ctx, b)
	if err == nil {
		err = adapterIn(objs, adapter)
	}
	if err != nil && (!cfg.await || ctx.Err() != nil) {
		return nil, err
	}
	for path, ifaces := range objs {
		if props, ok := ifaces[ifaceDevice]; ok && c.under(path) {
			c.learnAddress(path, props)
		}
	}
	// The signal loop lives until Close, past the constructor's ctx.
	go c.dispatch() //nolint:contextcheck // the loop outlives NewCentral's ctx; each disconnect runs on a fresh bounded one
	return c, nil
}

// Close stops the central's connections and releases the bus, and
// returns once the signal loop returned and every C2 delivery and
// disconnect the loop started did: no scan callback and no C2 subscriber
// runs after it, and none starts. Both run under Close's wait, so neither
// may call Close. Before the bus goes, every connection
// and every device a Connect is in flight for gets Device1.Disconnect,
// concurrently, each bounded by disconnectTimeout and its error ignored:
// bluetoothd keeps a link when the bus name that connected it leaves (the
// #610 probe, BlueZ 5.72), and the peripheral would stay occupied (#610
// row 6).
func (c *central) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.dispatched
		c.work.Wait()
		return nil
	}
	c.closed = true
	conns := make([]*connection, 0, len(c.conns))
	paths := make([]dbus.ObjectPath, 0, len(c.conns)+len(c.connecting))
	for path, conn := range c.conns {
		conns = append(conns, conn)
		paths = append(paths, path)
	}
	for path := range c.connecting {
		if c.conns[path] == nil {
			paths = append(paths, path)
		}
	}
	c.mu.Unlock()
	for _, conn := range conns {
		conn.markGone()
	}
	var disconnects sync.WaitGroup
	for _, path := range paths {
		disconnects.Go(func() { c.disconnectDevice(context.Background(), path) })
	}
	disconnects.Wait()
	close(c.done)
	err := c.bus.Close()
	<-c.dispatched
	// The connections are gone (markGone cleared every subscriber), so a
	// delivery ends after the value in hand; a disconnect ends on the
	// closed bus.
	c.work.Wait()
	return err
}

// radioErr is [Central.RadioErr].
func (c *central) radioErr() error { return c.bus.RadioErr() }

func (c *central) under(path dbus.ObjectPath) bool {
	return strings.HasPrefix(string(path), string(c.adapter)+"/")
}

// learnAddress records a device's address from its Address property
// (org.bluez.Device.rst, Properties, "string Address"), else from its
// object path (dev_XX_XX_XX_XX_XX_XX).
func (c *central) learnAddress(path dbus.ObjectPath, props map[string]dbus.Variant) string {
	addr, ok := variantAs[string](props["Address"], hasKey(props, "Address"))
	if !ok {
		c.mu.Lock()
		addr, ok = c.addresses[path]
		c.mu.Unlock()
		if ok {
			return addr
		}
		last := string(path)[strings.LastIndex(string(path), "/")+1:]
		addr = strings.ReplaceAll(strings.TrimPrefix(last, "dev_"), "_", ":")
	}
	c.mu.Lock()
	c.addresses[path] = addr
	c.devices[addr] = path
	c.mu.Unlock()
	return addr
}

// forgetDeviceLocked drops what the central keeps of a device object
// BlueZ removed: its address and its last advertisement, which a later
// discovery callback is no longer handed. The caller holds c.mu.
func (c *central) forgetDeviceLocked(path dbus.ObjectPath) {
	addr, ok := c.addresses[path]
	if !ok {
		return
	}
	delete(c.addresses, path)
	if c.devices[addr] == path {
		delete(c.devices, addr)
		delete(c.discovered, addr)
	}
}

func hasKey(m map[string]dbus.Variant, k string) bool { _, ok := m[k]; return ok }

// SetDiscoveryCallback implements ble.Central: the peripherals discovered
// so far are reported to the new callback at once
// (NobleBleClient.ts:140-144).
func (c *central) SetDiscoveryCallback(f func(ble.Peripheral, []byte)) {
	c.mu.Lock()
	c.callback = f
	known := make(map[string][]byte, len(c.discovered))
	for a, d := range c.discovered {
		known[a] = d
	}
	c.mu.Unlock()
	if f == nil {
		return
	}
	for a, d := range known {
		f(ble.Peripheral{Address: a}, d)
	}
}

// StartScanning implements ble.Central: a discovery filter for LE with
// every advertisement reported, then the discovery (org.bluez.Adapter.rst,
// Methods, "void SetDiscoveryFilter(dict filter)" with Transport "le" and
// DuplicateData, and "void StartDiscovery()") — noble's
// startScanningAsync([SERVICE_UUID_SHORT], allowDuplicates true)
// (NobleBleClient.ts:84), with the service filter in serviceData. No UUIDs
// entry: BlueZ turns it into the kernel's service discovery, which passes
// only advertisements carrying the UUID in a UUID16/32/128 field, and a
// Matter advertisement carries Flags and Service Data only —
// connectedhomeip's Linux scanner sets Transport alone for that reason
// (src/platform/Linux/bluez/ChipDeviceScanner.cpp:228-237 at 043d5633);
// the ble-virtual job's run 39100460695 showed BlueZ issuing MGMT Start
// Service Discovery and reporting no device for the ADV_IND it received.
// Asked again while the discovery runs, it asks BlueZ again, so a
// discovery the adapter ended resumes; BlueZ's InProgress answer is the
// discovery already running.
func (c *central) StartScanning(ctx context.Context) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil // NobleBleClient.startScanning when closing (NobleBleClient.ts:148)
	}
	if err := c.scanMu.LockContext(ctx); err != nil {
		return err
	}
	defer c.scanMu.Unlock()
	if err := c.startDiscovery(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	c.scanning = true
	c.mu.Unlock()
	return nil
}

// startDiscovery sets the discovery filter and starts the discovery; the
// caller holds scanMu.
func (c *central) startDiscovery(ctx context.Context) error {
	filter := map[string]dbus.Variant{
		"Transport":     dbus.MakeVariant("le"),
		"DuplicateData": dbus.MakeVariant(true),
	}
	if _, err := call(ctx, c.bus, c.adapter, ifaceAdapter+".SetDiscoveryFilter", filter); err != nil {
		return err
	}
	if _, err := call(ctx, c.bus, c.adapter, ifaceAdapter+".StartDiscovery"); err != nil && dbusName(err) != "org.bluez.Error.InProgress" {
		return err
	}
	return nil
}

// resumeScan starts the discovery again when a scan is wanted: BlueZ's
// discovery ended with the adapter, and the scanner above starts one only
// when a search begins or ends. A start that fails is repeated with a growing
// pause until it holds, the scan is no longer wanted, or the central closes.
func (c *central) resumeScan() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resumeGen++
	if c.closed || !c.scanning || c.resuming {
		return
	}
	c.resuming = true
	c.work.Go(c.restartDiscovery)
}

func (c *central) restartDiscovery() {
	rl := retryLog{log: c.log, what: "the scan on the returned adapter", doing: "starting", done: "started"}
	wanted := func() (gen uint64, ok bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed || !c.scanning {
			c.resuming = false
		}
		return c.resumeGen, c.resuming
	}
	for pause := readvertiseFirst; ; pause = min(2*pause, readvertiseMax) {
		c.scanMu.Lock()
		gen, ok := wanted()
		if !ok {
			c.scanMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), objectsTimeout)
		err := c.startDiscovery(ctx)
		cancel()
		c.scanMu.Unlock()
		if err == nil {
			c.mu.Lock()
			again := c.resumeGen != gen
			c.resuming = again
			c.mu.Unlock()
			if !again {
				rl.held()
				return
			}
			continue
		}
		rl.failed(err, pause)
		wait := time.NewTimer(pause)
		select {
		case <-wait.C:
		case <-c.done:
			wait.Stop()
			return
		}
	}
}

// StopScanning implements ble.Central (org.bluez.Adapter.rst, Methods,
// "void StopDiscovery()"). Without a discovery of ours it does nothing; an
// adapter that is off (NotReady) has none to stop, nor has a lost
// connection to the system bus: BlueZ ends a client's discovery with it.
func (c *central) StopScanning(ctx context.Context) error {
	if err := c.scanMu.LockContext(ctx); err != nil {
		return err
	}
	defer c.scanMu.Unlock()
	c.mu.Lock()
	if c.closed || !c.scanning {
		c.mu.Unlock()
		return nil
	}
	c.scanning = false
	c.mu.Unlock()
	if _, err := call(ctx, c.bus, c.adapter, ifaceAdapter+".StopDiscovery"); err != nil && dbusName(err) != "org.bluez.Error.NotReady" && !busLost(err) {
		return err
	}
	return nil
}

// dispatch routes the bus's signals until the central closes.
func (c *central) dispatch() {
	defer close(c.dispatched)
	for {
		select {
		case <-c.done:
			return
		case sig, ok := <-c.bus.Signals():
			if !ok {
				c.adapterGone()
				return
			}
			c.handle(sig)
		}
	}
}

// adapterGone ends every connection and forgets every device: they went with
// the adapter, its bluetoothd or the connection to the system bus. A connect
// under way is woken, so it finds out instead of waiting for its bound.
func (c *central) adapterGone() {
	c.mu.Lock()
	conns := make([]*connection, 0, len(c.conns))
	for _, conn := range c.conns {
		conns = append(conns, conn)
	}
	clear(c.addresses)
	clear(c.devices)
	clear(c.discovered)
	for path := range c.watchers {
		c.wakeLocked(path)
	}
	c.mu.Unlock()
	for _, conn := range conns {
		conn.markGone()
	}
}

func (c *central) handle(sig *dbus.Signal) {
	switch sig.Name {
	case sigIfacesAdded:
		path, ifaces, ok := addedInterfaces(sig)
		if _, adapter := ifaces[ifaceAdapter]; ok && adapter && path == c.adapter {
			// A bluetoothd that died sent no removal; what was there
			// belonged to it.
			c.adapterGone()
			c.resumeScan()
			return
		}
		if !ok || !c.under(path) {
			return
		}
		if props, ok := ifaces[ifaceDevice]; ok {
			addr := c.learnAddress(path, props)
			c.serviceData(addr, props)
		}
	case sigIfacesRemoved:
		var path dbus.ObjectPath
		var ifaces []string
		if dbus.Store(sig.Body, &path, &ifaces) != nil {
			return
		}
		if path == c.adapter && slices.Contains(ifaces, ifaceAdapter) {
			c.adapterGone()
			return
		}
		for _, i := range ifaces {
			if i != ifaceDevice {
				continue
			}
			c.mu.Lock()
			conn := c.conns[path]
			c.forgetDeviceLocked(path)
			c.mu.Unlock()
			if conn != nil {
				conn.markGone()
			}
		}
	case sigPropsChanged:
		if len(sig.Body) < 2 {
			return
		}
		iface, _ := sig.Body[0].(string)
		changed, _ := sig.Body[1].(map[string]dbus.Variant)
		if sig.Path == c.adapter && iface == ifaceAdapter {
			if on, ok := variantAs[bool](changed["Powered"], hasKey(changed, "Powered")); ok && on {
				c.resumeScan()
			}
			return
		}
		if !c.under(sig.Path) {
			return
		}
		switch iface {
		case ifaceDevice:
			c.deviceChanged(sig.Path, changed)
		case ifaceGattChar:
			if v, ok := variantAs[[]byte](changed["Value"], hasKey(changed, "Value")); ok {
				c.mu.Lock()
				conn := c.notifying[sig.Path]
				c.mu.Unlock()
				if conn != nil {
					conn.enqueue(v)
				}
			}
			// The ATT_MTU exchange landed: BlueZ registers att_exchange for
			// every characteristic it exports and emits
			// PropertiesChanged("MTU") on its path when an exchange completes
			// (src/gatt-client.c:1806-1812 and src/gatt-client.c:1859-1862 at
			// 5.88, commit 3a6b5f5ec, since 5.62).
			if mtu, ok := variantAs[uint16](changed["MTU"], hasKey(changed, "MTU")); ok {
				if conn := c.connectionOfC1(sig.Path); conn != nil {
					conn.settleMTU(mtu)
				}
			}
		}
	}
}

// deviceChanged is a Device1 PropertiesChanged: new service data is an
// advertisement (with DuplicateData every one, org.bluez.Adapter.rst,
// SetDiscoveryFilter, "bool DuplicateData"); Connected false ends the
// connection (org.bluez.Device.rst, Properties, "boolean Connected"); every
// change wakes the device's watchers.
func (c *central) deviceChanged(path dbus.ObjectPath, changed map[string]dbus.Variant) {
	if hasKey(changed, "ServiceData") {
		c.serviceData(c.learnAddress(path, changed), changed)
	}
	if connected, ok := variantAs[bool](changed["Connected"], hasKey(changed, "Connected")); ok && !connected {
		c.mu.Lock()
		conn := c.conns[path]
		c.mu.Unlock()
		if conn != nil {
			conn.markGone()
		}
	}
	c.mu.Lock()
	c.wakeLocked(path)
	c.mu.Unlock()
}

// wakeLocked wakes the watchers of path; the caller holds c.mu.
func (c *central) wakeLocked(path dbus.ObjectPath) {
	for w := range c.watchers[path] {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// serviceData reports the Matter service data in a device's ServiceData
// (org.bluez.Device.rst, Properties, "dict ServiceData": UUID → bytes) —
// NobleBleClient.handleDiscoveredDevice (NobleBleClient.ts:164-201), which ignores data of
// any length but eight.
func (c *central) serviceData(addr string, props map[string]dbus.Variant) {
	sd, ok := variantAs[map[string]dbus.Variant](props["ServiceData"], hasKey(props, "ServiceData"))
	if !ok {
		return
	}
	var data []byte
	found := false
	for uuid, v := range sd {
		if strings.EqualFold(uuid, btp.ServiceUUID) {
			data, found = variantAs[[]byte](v, true)
			break
		}
	}
	if !found || len(data) != matterServiceDataLength {
		return
	}
	data = append([]byte(nil), data...)
	c.mu.Lock()
	c.discovered[addr] = data
	cb := c.callback
	c.mu.Unlock()
	if cb != nil {
		cb(ble.Peripheral{Address: addr}, data)
	}
}

// watch returns a channel woken on every Device1 change of path, and its
// release.
func (c *central) watch(path dbus.ObjectPath) (woken <-chan struct{}, release func()) {
	w := make(chan struct{}, 1)
	c.mu.Lock()
	if c.watchers[path] == nil {
		c.watchers[path] = map[chan struct{}]struct{}{}
	}
	c.watchers[path][w] = struct{}{}
	c.mu.Unlock()
	return w, func() {
		c.mu.Lock()
		delete(c.watchers[path], w)
		if len(c.watchers[path]) == 0 {
			delete(c.watchers, path)
		}
		c.mu.Unlock()
	}
}

// devicePath is the peripheral's object path: the one BlueZ reported, else
// the adapter's dev_XX_XX_XX_XX_XX_XX child.
func (c *central) devicePath(address string) dbus.ObjectPath {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.devices[address]; ok {
		return p
	}
	return c.adapter + dbus.ObjectPath("/dev_"+strings.ReplaceAll(strings.ToUpper(address), ":", "_"))
}

// Connect implements ble.Central — the connection and interview of
// NobleBleCentralInterface #openChannel (NobleBleChannel.ts:299-441):
// Device1.Connect within two minutes (org.bluez.Device.rst, Methods,
// "void Connect()"), the GATT database resolved within one minute
// (Properties, "boolean ServicesResolved"), then the Matter service and
// its C1, C2 and C3 characteristics (org.bluez.GattService.rst and
// org.bluez.GattCharacteristic.rst, Properties "UUID", "Device",
// "Service"). A service without C1 or C2 is passed over (:381-386); none
// left is [ErrNoMatterService] and the connection is dropped.
func (c *central) Connect(ctx context.Context, p ble.Peripheral) (ble.Connection, error) {
	path := c.devicePath(p.Address)
	// The path is reserved before the bus call, so a second Connect for
	// the same peripheral is refused while the first one connects.
	c.mu.Lock()
	closed := c.closed
	_, connecting := c.connecting[path]
	open := c.conns[path] != nil || connecting
	if !closed && !open {
		c.connecting[path] = struct{}{}
	}
	c.mu.Unlock()
	if closed {
		return nil, ble.NotRetried(errors.New("bluez: central closed"))
	}
	if open {
		return nil, ble.NotRetried(fmt.Errorf("bluez: %s: a connection is already open", p.Address))
	}
	defer func() {
		c.mu.Lock()
		delete(c.connecting, path)
		c.mu.Unlock()
	}()
	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	_, err := call(cctx, c.bus, path, ifaceDevice+".Connect")
	timedOut := cctx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil && dbusName(err) != "org.bluez.Error.AlreadyConnected" {
		// A Connect that ended without BlueZ's answer — the timeout, the
		// caller's context, the bus daemon giving up — may still be
		// carried out: the device is dropped as after a failed interview. A
		// refusal BlueZ answered connected nothing.
		if name := dbusName(err); name == "" || name == "org.freedesktop.DBus.Error.NoReply" {
			c.disconnectDevice(ctx, path)
		}
		if timedOut {
			return nil, ble.NotRetried(err)
		}
		return nil, err
	}
	conn, err := c.interview(ctx, path)
	if err != nil {
		c.disconnectDevice(ctx, path)
		if errors.Is(err, ErrNoMatterService) || errors.Is(err, context.DeadlineExceeded) {
			return nil, ble.NotRetried(err)
		}
		return nil, err
	}
	return conn, nil
}

// disconnectDevice is Device1.Disconnect on a fresh context bounded by
// disconnectTimeout, its error ignored: the teardown of a Connect that
// did not produce a connection.
func (c *central) disconnectDevice(ctx context.Context, path dbus.ObjectPath) {
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), disconnectTimeout)
	defer dcancel()
	_, _ = call(dctx, c.bus, path, ifaceDevice+".Disconnect")
}

// interview waits for the resolved GATT database and finds the Matter
// characteristics.
func (c *central) interview(ctx context.Context, path dbus.ObjectPath) (*connection, error) {
	ictx, cancel := context.WithTimeout(ctx, interviewTimeout)
	defer cancel()
	woken, release := c.watch(path)
	defer release()
	for {
		v, err := getProperty(ictx, c.bus, path, ifaceDevice, "Connected")
		if err != nil {
			return nil, err
		}
		if connected, _ := variantAs[bool](v, true); !connected {
			return nil, fmt.Errorf("bluez: %s: %w", path, btp.ErrDisconnected)
		}
		v, err = getProperty(ictx, c.bus, path, ifaceDevice, "ServicesResolved")
		if err != nil {
			return nil, err
		}
		if resolved, _ := variantAs[bool](v, true); resolved {
			break
		}
		select {
		case <-woken:
		case <-ictx.Done():
			return nil, fmt.Errorf("bluez: %s: services not resolved: %w", path, ictx.Err())
		}
	}
	objs, err := getManagedObjects(ictx, c.bus)
	if err != nil {
		return nil, err
	}
	conn := c.matterService(path, objs)
	if conn == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoMatterService, path)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ble.NotRetried(errors.New("bluez: central closed"))
	}
	c.conns[path] = conn
	c.mu.Unlock()
	// An exchange that landed between the object read and the
	// registration: its PropertiesChanged found no connection.
	if !conn.mtuSettled() {
		if v, err := getProperty(ictx, c.bus, conn.c1, ifaceGattChar, "MTU"); err == nil {
			if mtu, ok := variantAs[uint16](v, true); ok && mtu > defaultLEATTMTU {
				conn.settleMTU(mtu)
			}
		}
	}
	// A disconnect between the property read and the registration.
	if v, err := getProperty(ictx, c.bus, path, ifaceDevice, "Connected"); err == nil {
		if connected, _ := variantAs[bool](v, true); !connected {
			conn.markGone()
		}
	}
	return conn, nil
}

// connectionOfC1 is the connection whose C1 is at path; nil when none is.
func (c *central) connectionOfC1(path dbus.ObjectPath) *connection {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		if conn.c1 == path {
			return conn
		}
	}
	return nil
}

// matterService is the connection over the first Matter service of the
// device that has C1 and C2; nil when none has.
func (c *central) matterService(dev dbus.ObjectPath, objs managedObjects) *connection {
	for svc, ifaces := range objs {
		props, ok := ifaces[ifaceGattService]
		if !ok {
			continue
		}
		owner, _ := variantAs[dbus.ObjectPath](props["Device"], hasKey(props, "Device"))
		uuid, _ := variantAs[string](props["UUID"], hasKey(props, "UUID"))
		if owner != dev || !strings.EqualFold(uuid, btp.ServiceUUID) {
			continue
		}
		conn := &connection{c: c, dev: dev, gone: make(chan struct{}), mtuExchanged: make(chan struct{})}
		for ch, ifaces := range objs {
			cp, ok := ifaces[ifaceGattChar]
			if !ok {
				continue
			}
			if s, _ := variantAs[dbus.ObjectPath](cp["Service"], hasKey(cp, "Service")); s != svc {
				continue
			}
			u, _ := variantAs[string](cp["UUID"], hasKey(cp, "UUID"))
			switch {
			case strings.EqualFold(u, btp.C1CharacteristicUUID):
				conn.c1 = ch
				conn.takeMTU(cp)
			case strings.EqualFold(u, btp.C2CharacteristicUUID):
				conn.c2 = ch
			case strings.EqualFold(u, btp.C3CharacteristicUUID):
				conn.c3 = ch
			}
		}
		if conn.c1 != "" && conn.c2 != "" {
			return conn
		}
	}
	return nil
}

// connection is a GATT connection to one peripheral's Matter service.
type connection struct {
	c          *central
	dev        dbus.ObjectPath
	c1, c2, c3 dbus.ObjectPath
	gone       chan struct{}
	goneOnce   sync.Once
	// mtu is the ATT_MTU once known, 0 before; mtuExchanged closes (once,
	// by mtuOnce) when it is settled.
	mtu          atomic.Int32
	mtuExchanged chan struct{}
	mtuOnce      sync.Once
	// mu guards delivering, on, queue and unsubscribe.
	mu          sync.Mutex
	on          func([]byte)
	queue       [][]byte
	delivering  bool
	unsubscribe bool
}

// takeMTU reads C1's MTU property at discovery
// (org.bluez.GattCharacteristic.rst:399-403, Properties, "uint16 MTU
// [read-only]", at 5.88; since 5.62, commits 1abf1400f and aaa0c4996). The
// property is the link's current ATT_MTU (characteristic_get_mtu,
// bt_att_get_mtu, src/gatt-client.c:909-923 at 5.88), so it reads 23,
// BT_ATT_DEFAULT_LE_MTU, until an exchange completes. BlueZ exchanges before
// it discovers the services, and the characteristic objects exist only after
// discovery (gatt_client_init, src/shared/gatt-client.c:2154-2163, and
// exchange_mtu_cb, src/shared/gatt-client.c:1616-1655, at 5.88), so a value
// above 23 is the exchange's result and settles at once. A 23 is ambiguous —
// no exchange yet (BlueZ skips its own when its configured MTU is the default,
// src/shared/gatt-client.c:2154-2157; a peripheral's may still come) or the
// peer's true maximum — so it waits for the exchange signal (handle) or the 2
// s settle timeout, where the minimum is right anyway, as matter.js waits for
// noble's "mtu" event (attMtuOf, NobleBleChannel.ts:528-569 at 2fc8945be). No
// property, a BlueZ before 5.62, reports no exchange ever: settled at 0, the
// BTP minimum.
func (k *connection) takeMTU(props map[string]dbus.Variant) {
	mtu, ok := variantAs[uint16](props["MTU"], hasKey(props, "MTU"))
	switch {
	case !ok:
		k.settleMTU(0)
	case mtu > defaultLEATTMTU:
		k.settleMTU(mtu)
	}
}

// settleMTU records the ATT_MTU (0: none will come) and closes
// ATTMTUExchanged; the first settlement wins.
func (k *connection) settleMTU(mtu uint16) {
	k.mtuOnce.Do(func() {
		k.mtu.Store(int32(mtu))
		close(k.mtuExchanged)
	})
}

// mtuSettled reports whether the ATT_MTU is settled.
func (k *connection) mtuSettled() bool {
	select {
	case <-k.mtuExchanged:
		return true
	default:
		return false
	}
}

// ATTMTU implements ble.Connection: C1's MTU property once settled, 0
// before and where BlueZ has none — 0 with the exchange pending makes
// controller/ble wait for ATTMTUExchanged, 0 settled selects the BTP
// minimum (NobleBleChannel.ts:681-683 at 2fc8945be).
func (k *connection) ATTMTU() int { return int(k.mtu.Load()) }

// ATTMTUExchanged implements ble.MTUExchange: closed once the ATT_MTU is
// settled — known at discovery, reported by BlueZ's exchange signal, no
// property to wait on, or the connection gone.
func (k *connection) ATTMTUExchanged() <-chan struct{} { return k.mtuExchanged }

// WriteC1 implements ble.Connection: a write with response
// (org.bluez.GattCharacteristic.rst, Methods, "void WriteValue(array{byte}
// value, dict options)", option type "request"). A write to a peripheral
// that is gone wraps btp.ErrDisconnected (NobleBleChannel.ts:780-788).
//
// The write is bounded by writeTimeout, as ble/esphome bounds its GATT
// operations: the BTP session writes under a context that is never
// cancelled (controller/ble/channel.go), so a WriteValue BlueZ never
// answers would block its send path for good. An overrun is a lost link:
// it wraps btp.ErrDisconnected and the session closes.
func (k *connection) WriteC1(ctx context.Context, data []byte) error {
	if k.isGone() {
		return fmt.Errorf("bluez: write C1: %w", btp.ErrDisconnected)
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	_, err := call(wctx, k.c.bus, k.c1, ifaceGattChar+".WriteValue", data, map[string]dbus.Variant{"type": dbus.MakeVariant("request")})
	if err != nil && ctx.Err() == nil && errors.Is(wctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("bluez: write C1 unanswered after %v: %w: %w", writeTimeout, btp.ErrDisconnected, err)
	}
	if err != nil && (k.isGone() || dbusName(err) == "org.bluez.Error.NotConnected") {
		return fmt.Errorf("%w: %w", btp.ErrDisconnected, err)
	}
	return err
}

// SubscribeC2 implements ble.Connection: C2's values arrive as
// PropertiesChanged of its Value after StartNotify
// (org.bluez.GattCharacteristic.rst, Methods, "void StartNotify()";
// Properties, "array{byte} Value"); on receives each, in order, on the
// connection's own goroutine.
func (k *connection) SubscribeC2(ctx context.Context, on func(data []byte)) error {
	if k.isGone() {
		return fmt.Errorf("bluez: subscribe C2: %w", btp.ErrDisconnected)
	}
	k.mu.Lock()
	k.on = on
	k.unsubscribe = false
	k.mu.Unlock()
	k.c.mu.Lock()
	k.c.notifying[k.c2] = k
	k.c.mu.Unlock()
	if _, err := call(ctx, k.c.bus, k.c2, ifaceGattChar+".StartNotify"); err != nil {
		k.c.mu.Lock()
		delete(k.c.notifying, k.c2)
		k.c.mu.Unlock()
		return err
	}
	return nil
}

// UnsubscribeC2 implements ble.Connection (org.bluez.GattCharacteristic.rst,
// Methods, "void StopNotify()"), bounded as matter.js bounds it
// (NobleBleChannel.ts:575-590, BLE_DISCONNECT_TIMEOUT).
func (k *connection) UnsubscribeC2(ctx context.Context) error {
	k.stopNotify()
	if k.isGone() {
		return nil
	}
	uctx, cancel := context.WithTimeout(ctx, disconnectTimeout)
	defer cancel()
	_, err := call(uctx, k.c.bus, k.c2, ifaceGattChar+".StopNotify")
	return err
}

func (k *connection) stopNotify() {
	k.c.mu.Lock()
	if k.c.notifying[k.c2] == k {
		delete(k.c.notifying, k.c2)
	}
	k.c.mu.Unlock()
	k.mu.Lock()
	k.on = nil
	k.queue = nil
	k.unsubscribe = true
	k.mu.Unlock()
}

// ReadC3 implements ble.Connection (org.bluez.GattCharacteristic.rst,
// Methods, "array{byte} ReadValue(dict options)").
func (k *connection) ReadC3(ctx context.Context) ([]byte, error) {
	if k.c3 == "" {
		return nil, errors.New("bluez: the peripheral has no C3")
	}
	body, err := call(ctx, k.c.bus, k.c3, ifaceGattChar+".ReadValue", map[string]dbus.Variant{})
	if err != nil {
		return nil, err
	}
	var v []byte
	if err := dbus.Store(body, &v); err != nil {
		return nil, wrap(ifaceGattChar+".ReadValue", k.c3, err)
	}
	return v, nil
}

// Disconnect implements ble.Connection (org.bluez.Device.rst, Methods,
// "void Disconnect()"), bounded by BLE_DISCONNECT_TIMEOUT
// (NobleBleChannel.ts:267). The connection is gone afterwards either way.
func (k *connection) Disconnect() error {
	if k.isGone() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), disconnectTimeout)
	defer cancel()
	_, err := call(ctx, k.c.bus, k.dev, ifaceDevice+".Disconnect")
	k.markGone()
	if dbusName(err) == "org.bluez.Error.NotConnected" {
		return nil
	}
	return err
}

// Disconnected implements ble.Connection.
func (k *connection) Disconnected() <-chan struct{} { return k.gone }

func (k *connection) isGone() bool {
	select {
	case <-k.gone:
		return true
	default:
		return false
	}
}

// markGone ends the connection: Disconnected closes, notifications stop,
// the central forgets it.
func (k *connection) markGone() {
	k.goneOnce.Do(func() {
		k.stopNotify()
		k.c.mu.Lock()
		if k.c.conns[k.dev] == k {
			delete(k.c.conns, k.dev)
		}
		k.c.mu.Unlock()
		close(k.gone)
		k.settleMTU(0) // no exchange will come; a settled MTU stays
	})
}

// maxC2Queue bounds the C2 values queued for a subscriber: a peripheral
// keeps at most the receive window the session announced unacknowledged,
// and no window is larger than btp.MaximumWindowSize, so a queue past it
// is a peripheral that ignores the window.
const maxC2Queue = btp.MaximumWindowSize

// enqueue hands a C2 value to the delivery goroutine, starting it. A
// value past maxC2Queue ends the connection: notifications stop at once,
// and BlueZ is asked to drop the link on a goroutine of its own, off the
// signal loop that calls enqueue. Both goroutines are counted in the
// central's work, which Close waits for.
func (k *connection) enqueue(v []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.on == nil || k.unsubscribe {
		return
	}
	if len(k.queue) >= maxC2Queue {
		k.on, k.queue, k.unsubscribe = nil, nil, true
		k.c.work.Go(func() { _ = k.Disconnect() })
		return
	}
	k.queue = append(k.queue, append([]byte(nil), v...))
	if !k.delivering {
		k.delivering = true
		k.c.work.Go(k.deliver)
	}
}

// deliver hands the queued C2 values to the subscriber, in order, until
// the queue is empty.
func (k *connection) deliver() {
	for {
		k.mu.Lock()
		if len(k.queue) == 0 || k.on == nil {
			k.queue = nil
			k.delivering = false
			k.mu.Unlock()
			return
		}
		v, on := k.queue[0], k.on
		k.queue = k.queue[1:]
		k.mu.Unlock()
		on(v)
	}
}
