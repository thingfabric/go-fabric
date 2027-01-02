// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/transport"
	"thingfabric.dev/go-fabric/transport/btp"
)

// BLE commissioning: the bridge serves the Matter GATT service on the
// host's [contract.GATTPeripheral] as it serves TCP on its listener — each
// central's BTP session is one more connection of the transport-neutral
// receive path, its replies sent back on it without MRP — and advertises
// the commissionable payload on matter.js's schedule. Whoever announces the
// commissioning window decides when ([Bridge.StartBLE]; [Bridge.WithdrawBLE]
// at the window's end; [Bridge.StopBLE] once the node is commissioned); the
// node facade does so for an uncommissioned node only.

// The BLE advertisement's schedule — matter.js BleAdvertisement.run
// (packages/protocol/src/advertisement/ble/BleAdvertisement.ts:13-20,
// :43-71 at 2fc8945be) with BleAdvertiser.Configuration's defaults
// (BleAdvertiser.ts:100-108): the same payload at the early interval for
// 30 s, at the late interval until 15 minutes, then the extended
// announcement at the extended interval, until the advertisement's
// timeout (MAXIMUM_COMMISSIONING_TIMEOUT, 2 days,
// packages/types/src/commissioning/CommissioningConstants.ts:11).
const (
	bleEarlyInterval    = 20 * time.Millisecond
	bleLateInterval     = 150 * time.Millisecond
	bleExtendedInterval = 1285 * time.Millisecond

	bleEarlySleep    = 30 * time.Second
	bleLateSleep     = 15*time.Minute - bleEarlySleep
	bleExtendedSleep = 48*time.Hour - bleLateSleep

	bleAdvertisementTimeout = 48 * time.Hour
	// bleExtendedAfter is when an advertisement is an extended
	// announcement: STANDARD_COMMISSIONING_TIMEOUT
	// (CommissioningConstants.ts:10; Advertisement.ts:180-182).
	bleExtendedAfter = 15 * time.Minute
)

// The pauses between two tries of a radio that refused: the service's
// registration or a step of the advertisement's schedule. The values are this
// module's own: a Bluetooth service that restarts is back within seconds, and one
// that is away for good is asked once a minute.
const (
	bleRetryFirst = time.Second
	bleRetryMost  = time.Minute
)

// bleRetryNext is the pause after another refusal, d the one before (0: none).
func bleRetryNext(d time.Duration) time.Duration {
	return min(max(2*d, bleRetryFirst), bleRetryMost)
}

// errNoBLE is StartBLE on a bridge without a [Config].GATT.
var errNoBLE = errors.New("bridge: no BLE peripheral configured (Config.GATT)")

// bleRuntime is the bridge's BLE side while it is on the radio.
type bleRuntime struct {
	// mu guards every field below.
	mu sync.Mutex
	// running is set between Start and Stop: StartBLE refuses outside
	// it, so nothing StartBLE begins outlives Stop.
	running bool
	// serveCancel ends the GATT service's Serve, nil once asked to end;
	// serveDone closes when Serve returned and stays set until then, so
	// the next StartBLE waits for the old Serve rather than racing it.
	// Both are set while the service registers too: serveCancel then
	// ends the registration, and serveDone closes once a registration
	// that did not lead to a Serve ended.
	serveCancel context.CancelFunc
	serveDone   chan struct{}
	// registering is set while a StartBLE calls the host's
	// RegisterService, which runs without mu held; it closes when the
	// registration ended, and another StartBLE waits for it.
	registering chan struct{}
	// advCancel ends the advertisement's schedule, nil once asked to end;
	// advDone closes when it stopped advertising and stays set until
	// then. adv is what it advertises.
	advCancel context.CancelFunc
	advDone   chan struct{}
	adv       bleAdvert
	// want is the window a StartBLE asked to have on the radio, until
	// WithdrawBLE, StopBLE or the advertisement's own end; nil without one.
	want *bleWant
	// central is the one connected central, nil without one, and
	// centralGone its Disconnected; centralConn is its BTP connection once
	// the BTP handshake opened one.
	central     contract.BLEConnection
	centralGone <-chan struct{}
	centralConn transport.Conn
	// receivers holds the receiver of every BTP connection until its
	// handlers returned, so [Bridge.Stop] waits for them
	// (waitBLEHandlers) as it waits for the UDP and TCP listeners' ones.
	receivers map[*connReceiver]struct{}
}

// bleAdvert is what the BLE advertisement carries of a
// [CommissioningAdvertisement].
type bleAdvert struct {
	discriminator uint16
	vendorID      datatype.VendorID
	productID     uint16
}

// bleWant is one StartBLE's window, and how the bridge tries again while the
// radio does not take it. bleRuntime.mu guards it.
type bleWant struct {
	adv bleAdvert
	// ctx ends once the window is no longer wanted; the tries run under it.
	ctx context.Context //nolint:containedctx // the window's lifetime, which outlives the StartBLE that began it
	end context.CancelFunc
	// retry is the next try, nil when none is armed, and pause how long it
	// waits.
	retry clock.Timer
	pause time.Duration
	// served is when the service was last taken, lastErr the refusal logged
	// last.
	served  time.Time
	lastErr string
}

// wantBLELocked makes adv the window wanted on the radio, in place of the one
// before. b.ble.mu is held.
func (b *Bridge) wantBLELocked(ctx context.Context, adv bleAdvert) *bleWant {
	b.unwantBLELocked()
	w := &bleWant{adv: adv}
	w.ctx, w.end = context.WithCancel(context.WithoutCancel(ctx))
	b.ble.want = w
	return w
}

// unwantBLELocked ends the tries for the window wanted. b.ble.mu is held.
func (b *Bridge) unwantBLELocked() {
	w := b.ble.want
	if w == nil {
		return
	}
	b.ble.want = nil
	w.end()
	if w.retry != nil {
		w.retry.Stop()
	}
}

// retryBLELocked arms another try for w, which the radio refused with err; nothing
// once w is no longer wanted. The pause begins anew after a service that held
// longer than the longest one. b.ble.mu is held.
func (b *Bridge) retryBLELocked(w *bleWant, err error) {
	if b.ble.want != w || !b.ble.running {
		return
	}
	clk := b.clk()
	if !w.served.IsZero() && clock.Since(clk, w.served) > bleRetryMost {
		w.pause = 0
	}
	w.served = time.Time{}
	w.pause = bleRetryNext(w.pause)
	if text := err.Error(); text != w.lastErr {
		w.lastErr = text
		b.logger.WarnContext(w.ctx, "matter.ble.retry", slog.Any("err", err))
	}
	if w.retry != nil {
		w.retry.Stop()
	}
	w.retry = clk.AfterFunc(w.pause, func() {
		b.contain("ble_retry", func() {
			if err := b.serveAndAdvertise(w.ctx, w); err != nil {
				b.ble.mu.Lock()
				defer b.ble.mu.Unlock()
				b.retryBLELocked(w, err)
			}
		})
	})
}

// setBLERunning marks the bridge started (true) or stopping (false) for
// StartBLE.
func (b *Bridge) setBLERunning(on bool) {
	b.ble.mu.Lock()
	b.ble.running = on
	b.ble.mu.Unlock()
}

// StartBLE puts the node on the Bluetooth radio of [Config].BLE for the
// commissioning window adv announces: it registers the Matter GATT service
// (once; C3 empty — matter.js serves additional data only when
// `commissioning.ble.aad` is set, BleAdvertisement.ts:35, :82), accepts one
// central at a time — a second one that connects meanwhile is
// disconnected, as matter.js's peripheral serves a single connection
// (BlenoBleServer.ts:144-145) — and serves each central's BTP session
// through the receive path in delivery order, without MRP (the session is
// reliable; matter.js Session.ts:368-370). A lost connection evicts the
// sessions bound to it (matter.js Ble.ts:25-30, BleChannelClosedError).
//
// The advertisement carries adv's discriminator, vendor and product id
// on matter.js's schedule (20 ms for 30 s, 150 ms until 15 minutes, then
// the extended announcement — no vendor and product id, the extended
// flag — at 1285 ms, for 2 days; BleAdvertisement.ts:13-85). A second call
// with the same discriminator, vendor and product id keeps the running
// schedule, as matter.js does not restart a broadcasting advertisement
// (Advertisement.ts:83-87); a different one, or a call after
// [Bridge.WithdrawBLE], starts it anew with the service left registered.
// BLE announces a basic window only: adv.CommissioningMode must be 1
// (matter.js BleAdvertiser.getAdvertisement, BleAdvertiser.ts:37-45).
//
// The service is registered before the advertisement starts: a service
// the platform refuses is StartBLE's error, and nothing is advertised
// ([contract.GATTPeripheral]; with the deprecated [Config].BLE the
// registration happens inside Serve, which reports a refusal on its own
// goroutine, logged as matter.ble.serve). A service the platform withdraws
// later ends the advertisement as well, and the next StartBLE registers
// the service again. The host's registration runs without the BLE side's
// lock held: a [Bridge.StopBLE] or [Bridge.Stop] meanwhile ends it
// (RegisterService's ctx ends) and StartBLE answers an error, and the
// host's registration may call back into the bridge.
//
// A service or advertisement still ending after a [Bridge.StopBLE] that
// gave up waiting is waited for first, until ctx ends. The bridge must be
// started; [Bridge.Stop] ends what StartBLE started.
//
// A radio that refuses is tried again, after bleRetryFirst and then with a
// pause that doubles up to bleRetryMost, until the window is off the radio by
// [Bridge.WithdrawBLE], [Bridge.StopBLE] or Stop: a Bluetooth service that is
// not up yet or restarts keeps no open window off the air. So an error that
// names the platform's refusal says that the node is not on the radio yet, not
// that it gave up; a service the platform withdraws later is registered again
// the same way, and a refused step of the schedule is repeated within it.
// Nothing is tried again for a caller whose ctx ended, a bridge without a radio
// or not started, and a window that is not a basic one.
func (b *Bridge) StartBLE(ctx context.Context, adv CommissioningAdvertisement) error {
	p := b.gattPeripheral()
	if p == nil {
		return errNoBLE
	}
	if adv.CommissioningMode != 1 {
		return fmt.Errorf("bridge: BLE advertises a basic commissioning window (CM=1), not CM=%d", adv.CommissioningMode)
	}
	b.ble.mu.Lock()
	if !b.ble.running {
		b.ble.mu.Unlock()
		return ErrNotStarted
	}
	w := b.wantBLELocked(ctx, bleAdvert{discriminator: adv.Discriminator, vendorID: adv.VendorID, productID: adv.ProductID})
	b.ble.mu.Unlock()
	err := b.serveAndAdvertise(ctx, w)
	if err == nil {
		return nil
	}
	b.ble.mu.Lock()
	defer b.ble.mu.Unlock()
	if ctx.Err() == nil {
		b.retryBLELocked(w, err)
	} else if b.ble.want == w {
		b.unwantBLELocked()
	}
	return err
}

// errBLEWithdrawn is the answer of a try whose window was taken off the radio, or
// replaced by another StartBLE's, before it was on it.
var errBLEWithdrawn = errors.New("bridge: BLE: the window was withdrawn or replaced while the radio took it")

// serveAndAdvertise is one try to put w on the radio: the service, unless it is
// served already, then the advertisement.
func (b *Bridge) serveAndAdvertise(ctx context.Context, w *bleWant) error {
	p, want := b.gattPeripheral(), w.adv
	for {
		b.ble.mu.Lock()
		if !b.ble.running {
			b.ble.mu.Unlock()
			return ErrNotStarted
		}
		ending := b.ble.serveDone
		if reg := b.ble.registering; reg != nil {
			ending = reg
		} else if b.ble.serveCancel != nil || ending == nil {
			break // locked
		}
		b.ble.mu.Unlock()
		select {
		case <-ending:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if b.ble.serveCancel == nil {
		// The service first: a refusal is this call's error, and no
		// advertisement announces a service that is not there.
		if err := b.registerBLELocked(ctx, p); err != nil {
			return err
		}
	}
	if b.ble.want != w {
		b.ble.mu.Unlock()
		return errBLEWithdrawn
	}
	w.served = b.clk().Now()
	if b.ble.advCancel != nil && b.ble.adv == want {
		b.ble.mu.Unlock()
		return nil
	}
	prevCancel, prevDone := b.ble.advCancel, b.ble.advDone
	advCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	b.ble.advCancel, b.ble.advDone, b.ble.adv = cancel, done, want
	b.ble.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	go func() {
		defer close(done)
		defer func() {
			b.ble.mu.Lock()
			if b.ble.advDone == done {
				b.ble.advCancel, b.ble.advDone, b.ble.adv = nil, nil, bleAdvert{}
			}
			b.ble.mu.Unlock()
		}()
		if prevDone != nil {
			// The advertisement it replaces stops first, so its stop
			// cannot end this one.
			select {
			case <-prevDone:
			case <-advCtx.Done():
				return
			}
		}
		b.contain("ble_advertise", func() { b.advertiseBLE(advCtx, p, want) })
		if advCtx.Err() == nil {
			// The schedule ran to its end: nothing is wanted on the radio.
			b.ble.mu.Lock()
			if b.ble.advDone == done {
				b.unwantBLELocked()
			}
			b.ble.mu.Unlock()
		}
	}()
	return nil
}

// errBLEStoppedWhileRegistering is StartBLE's answer when StopBLE ended
// the BLE side while the host registered the Matter GATT service.
var errBLEStoppedWhileRegistering = errors.New("bridge: BLE: stopped while the Matter GATT service registered")

// registerBLELocked registers the Matter GATT service on p and starts
// serving it. It is called with b.ble.mu held and no service, and calls
// the host's RegisterService without the lock: the registration is marked
// in progress (registering, with serveCancel and serveDone set), so
// [Bridge.StopBLE] and [Bridge.Stop] end it — its ctx ends with ctx or
// with their cancel — instead of waiting for the lock, the advertisement's
// cleanup is not held up, another StartBLE waits for it to end, and a
// host whose RegisterService calls back into the bridge's BLE surface
// does not deadlock (a StopBLE from inside it waits for the registration
// it runs in, until its own ctx ends). A service registered after StopBLE
// or Stop took the BLE side is served on its ended context, which
// unregisters it ([contract.GATTService.Serve]), and StartBLE answers
// [ErrNotStarted] or errBLEStoppedWhileRegistering. On success it returns
// with the lock held; on an error, released.
func (b *Bridge) registerBLELocked(ctx context.Context, p contract.GATTPeripheral) error {
	serveCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	registered := make(chan struct{})
	b.ble.serveCancel, b.ble.serveDone, b.ble.registering = cancel, done, registered
	b.ble.mu.Unlock()

	regCtx, endReg := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(serveCtx, endReg)
	svc, err := p.RegisterService(regCtx, nil)
	stopWatch()
	endReg()

	b.ble.mu.Lock()
	b.ble.registering = nil
	close(registered)
	running := b.ble.running
	if err != nil {
		if b.ble.serveDone == done {
			b.ble.serveCancel, b.ble.serveDone = nil, nil
		}
		b.ble.mu.Unlock()
		cancel()
		close(done)
		return fmt.Errorf("bridge: BLE: register the Matter GATT service: %w", err)
	}
	if serveCtx.Err() != nil || !running {
		// Registered after the BLE side was taken down: Serve on the
		// ended context unregisters the service and closes done.
		if b.ble.serveDone == done {
			b.ble.serveCancel = nil
		}
		b.ble.mu.Unlock()
		cancel()
		go b.serveBLE(serveCtx, cancel, done, svc)
		if !running {
			return ErrNotStarted
		}
		return errBLEStoppedWhileRegistering
	}
	go b.serveBLE(serveCtx, cancel, done, svc)
	b.logger.InfoContext(ctx, "matter.ble.serving")
	return nil
}

// serveBLE runs the GATT service of one StartBLE until it ends, then
// closes done.
func (b *Bridge) serveBLE(serveCtx context.Context, cancel context.CancelFunc, done chan struct{}, svc contract.GATTService) {
	defer close(done)
	err := errors.New("bridge: BLE: the GATT service panicked")
	b.contain("ble_serve", func() { err = svc.Serve(serveCtx, b.acceptBLE) })
	if err != nil {
		b.logger.Warn("matter.ble.serve", slog.Any("err", err))
	}
	// The service ended — asked to, or on its own (refused, withdrawn):
	// the next StartBLE registers it again, or the next try while a window
	// is wanted on the radio. A service that failed on its
	// own also ends the advertisement: the node does not announce itself
	// as commissionable over BLE with no service behind it.
	var advCancel context.CancelFunc
	b.ble.mu.Lock()
	if b.ble.serveDone == done {
		b.ble.serveCancel, b.ble.serveDone = nil, nil
		if err != nil && serveCtx.Err() == nil {
			advCancel = b.ble.advCancel
			b.ble.advCancel = nil
			if b.ble.want != nil {
				b.retryBLELocked(b.ble.want, err)
			}
		}
	}
	b.ble.mu.Unlock()
	if advCancel != nil {
		advCancel()
	}
	cancel()
}

// WithdrawBLE ends the BLE advertisement and leaves the GATT service and a
// commissioning central alone — matter.js's end of a commissioning window,
// which stops the BLE advertisement (BleAdvertisement.ts:69-71 at 2fc8945be)
// while the BLE transport stays until the node is commissioned
// (ServerNetworkRuntime.ts:294-308). A connected central with no secure
// session bound to its connection — one that never completed PASE — is
// disconnected, as connectedhomeip closes every BLE connection when the window
// closes while it still listens for PASE
// (src/app/server/CommissioningWindowManager.cpp:475-481 at 043d5633):
// nothing else would end its hold on the one BLE slot. It waits for the
// advertisement to stop until ctx ends; without one it does nothing more.
func (b *Bridge) WithdrawBLE(ctx context.Context) error {
	b.ble.mu.Lock()
	b.unwantBLELocked()
	cancel, done := b.ble.advCancel, b.ble.advDone
	b.ble.advCancel = nil
	central, conn := b.ble.central, b.ble.centralConn
	b.ble.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if central != nil && !b.connHasSecureSession(conn) {
		b.logger.InfoContext(ctx, "matter.ble.central_dropped", slog.String("peer", central.Remote()),
			slog.String("reason", "the commissioning window ended before PASE completed"))
		_ = central.Disconnect(ctx)
	}
	return waitBLE(ctx, done)
}

// watchBLEPASE bounds how long central c holds the one BLE place on its
// BTP connection conn without PASE: btp.ConnRspTimeout after the BTP
// handshake — the bound btp.Accept gives that handshake from the accept —
// and every btp.ConnRspTimeout after, a connection with neither a secure
// session bound nor a PASE handshake in flight is disconnected. A window
// need not be open: a central that connects after one ended, or idles
// once its PASE attempt failed, gives the place up the same way. The
// watch ends with the first secure session or the disconnect.
func (b *Bridge) watchBLEPASE(c contract.BLEConnection, conn *btp.Conn) {
	clk := b.clk()
	var mu sync.Mutex
	var timer clock.Timer
	var check func()
	check = func() {
		select {
		case <-c.Disconnected():
			return
		default:
		}
		session, pase := b.connPASEState(conn)
		switch {
		case session:
			return
		case pase:
			mu.Lock()
			timer = clk.AfterFunc(btp.ConnRspTimeout, check)
			mu.Unlock()
			return
		}
		b.logger.Info("matter.ble.central_dropped", slog.String("peer", c.Remote()),
			slog.String("reason", "no PASE within the handshake bound"))
		_ = c.Disconnect(b.runValues())
	}
	mu.Lock()
	timer = clk.AfterFunc(btp.ConnRspTimeout, check)
	mu.Unlock()
	go func() {
		<-c.Disconnected()
		mu.Lock()
		timer.Stop()
		mu.Unlock()
	}()
}

// connPASEState reports whether a secure session is bound to c and
// whether a PASE handshake is in flight on it (nil: neither). A PASE hold
// older than [pasePairingTimeout] is not in flight: its handshake was
// abandoned, as the single-active-PASE claim it took has expired
// ([connRoute.liveHandshakesLocked]).
func (b *Bridge) connPASEState(c transport.Conn) (session, pase bool) {
	if c == nil {
		return false, false
	}
	return b.routes.connPASEState(c, b.clk().Now())
}

// connHasSecureSession reports whether a secure session is bound to c
// (nil: none).
func (b *Bridge) connHasSecureSession(c transport.Conn) bool {
	if c == nil {
		return false
	}
	return b.routes.connHasSecureSession(c)
}

// StopBLE takes the node off the radio: the advertisement stops, the
// connected central is disconnected and the GATT service unregistered
// (matter.js ServerNetworkRuntime.endUncommissionedMode,
// ServerNetworkRuntime.ts:294-308, deletes the BLE advertiser and closes
// the transport). It waits for the radio until ctx ends; without a running
// BLE side it does nothing.
func (b *Bridge) StopBLE(ctx context.Context) error {
	b.ble.mu.Lock()
	b.unwantBLELocked()
	advCancel, advDone := b.ble.advCancel, b.ble.advDone
	serveCancel, serveDone := b.ble.serveCancel, b.ble.serveDone
	b.ble.advCancel, b.ble.serveCancel = nil, nil
	b.ble.mu.Unlock()
	if advDone == nil && serveDone == nil {
		return nil
	}
	if advCancel != nil {
		advCancel()
	}
	if serveCancel != nil {
		serveCancel()
	}
	if err := waitBLE(ctx, advDone); err != nil {
		return err
	}
	if err := waitBLE(ctx, serveDone); err != nil {
		return err
	}
	b.logger.InfoContext(ctx, "matter.ble.stopped")
	return nil
}

// waitBLE waits for done (nil: nothing to wait for) until ctx ends.
func waitBLE(ctx context.Context, done chan struct{}) error {
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// advertiseBLE runs the advertisement's schedule until ctx ends or the
// timeout passed, then stops advertising — matter.js BleAdvertisement.run
// (BleAdvertisement.ts:29-72).
func (b *Bridge) advertiseBLE(ctx context.Context, p contract.GATTPeripheral, adv bleAdvert) {
	clk := b.clk()
	start := clk.Now()
	defer b.stopAdvertisingBLE(p) //nolint:contextcheck // the schedule's own context has ended; stopping runs on a fresh bounded one
	steps := []struct {
		sleep, interval time.Duration
	}{
		{bleEarlySleep, bleEarlyInterval},
		{bleLateSleep, bleLateInterval},
		{bleExtendedSleep, bleExtendedInterval},
	}
	timeout := bleAdvertisementTimeout
	extended := false
	data := btp.EncodeAdvertisementData(adv.discriminator, uint16(adv.vendorID), adv.productID, false, false)
	for _, step := range steps {
		// The extended announcement re-encodes the payload: no vendor and
		// product id, the extended flag (BleAdvertisement.ts:51-56, :74-85).
		if !extended && clock.Since(clk, start) >= bleExtendedAfter {
			extended = true
			data = btp.EncodeAdvertisementData(adv.discriminator, 0, 0, false, true)
		}
		left, ok := b.advertiseStep(ctx, p, contract.BLEAdvertisement{Data: data, Interval: step.interval}, min(timeout, step.sleep))
		if !ok {
			return
		}
		if !clock.Sleep(clk, left, ctx.Done()) {
			return
		}
		timeout -= step.sleep
		if timeout <= 0 {
			return
		}
	}
}

// advertiseStep has the radio advertise adv for a step of the schedule that takes
// step, and returns what is left of it. A radio that refuses is asked again with a
// growing pause, the step over when none of it is left; the next one asks anew. ok
// is false once ctx ended.
func (b *Bridge) advertiseStep(ctx context.Context, p contract.GATTPeripheral, adv contract.BLEAdvertisement, step time.Duration) (left time.Duration, ok bool) {
	var last string
	var pause time.Duration
	for left = step; ; left -= pause {
		err := p.Advertise(ctx, adv)
		if ctx.Err() != nil {
			return 0, false
		}
		if err == nil {
			b.logger.DebugContext(ctx, "matter.ble.advertising", slog.Duration("interval", adv.Interval))
			return left, true
		}
		if text := err.Error(); text != last {
			last = text
			b.logger.WarnContext(ctx, "matter.ble.advertise", slog.Any("err", err))
		}
		if left <= 0 {
			return 0, true
		}
		pause = min(bleRetryNext(pause), left)
		if !clock.Sleep(b.clk(), pause, ctx.Done()) {
			return 0, false
		}
	}
}

// stopAdvertisingBLE ends the advertisement, bounded by
// [Config].AdvertiseTimeout — matter.js's `finally` of
// BleAdvertisement.run (BleAdvertisement.ts:69-71).
func (b *Bridge) stopAdvertisingBLE(p contract.GATTPeripheral) {
	stopCtx, cancel := clock.WithTimeout(b.runValues(), b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	if err := p.StopAdvertising(stopCtx); err != nil {
		b.logger.Debug("matter.ble.stop_advertising", slog.Any("err", err))
	}
}

// stopBLEForShutdown is [Bridge.Stop]'s StopBLE: StartBLE refuses from
// here on, so nothing it would begin outlives Stop.
func (b *Bridge) stopBLEForShutdown(ctx context.Context) {
	b.setBLERunning(false)
	if err := b.StopBLE(ctx); err != nil {
		b.logger.WarnContext(ctx, "matter.ble.stop", slog.Any("err", err))
	}
}

// trackBLEReceiver records r until its handlers returned.
func (b *Bridge) trackBLEReceiver(r *connReceiver) {
	b.ble.mu.Lock()
	defer b.ble.mu.Unlock()
	if b.ble.receivers == nil {
		b.ble.receivers = make(map[*connReceiver]struct{})
	}
	b.ble.receivers[r] = struct{}{}
}

// untrackBLEReceiver forgets r once its handlers returned.
func (b *Bridge) untrackBLEReceiver(r *connReceiver) {
	b.ble.mu.Lock()
	delete(b.ble.receivers, r)
	b.ble.mu.Unlock()
}

// waitBLEHandlers is [Bridge.Stop]'s wait for the handlers of messages
// delivered over BLE, bounded by ctx: every receiver stops delivering and
// its handlers in flight are waited for, so none of them writes into a
// store the host closes or erases after Stop. Stop calls it after the
// handler context was cancelled, so a handler that honours it ends
// promptly. It returns an error when ctx ended first.
func (b *Bridge) waitBLEHandlers(ctx context.Context) error {
	b.ble.mu.Lock()
	rs := make([]*connReceiver, 0, len(b.ble.receivers))
	for r := range b.ble.receivers {
		rs = append(rs, r)
	}
	b.ble.mu.Unlock()
	if len(rs) == 0 {
		return nil
	}
	done := make(chan struct{})
	go func() { //nolint:contextcheck // a connection's teardown records its eviction under the run's values, not Stop's deadline
		defer close(done)
		for _, r := range rs {
			r.close() // no delivery after this, so wait cannot race an Add
			r.wait()
		}
	}()
	if closedBefore(ctx, done) {
		return nil
	}
	b.logger.WarnContext(ctx, "matter.bridge.stop.ble_handlers_timeout", slog.Any("err", ctx.Err()))
	return fmt.Errorf("bridge: BLE handlers: %w", ctx.Err())
}

// centralHeldLocked reports whether a connected central holds the BLE
// place. One that disconnected holds it no longer, whether or not
// acceptBLE's watch has noticed. b.ble.mu is held.
func (r *bleRuntime) centralHeldLocked() bool {
	if r.central == nil {
		return false
	}
	select {
	case <-r.centralGone:
		return false
	default:
		return true
	}
}

// acceptBLE is the GATT service's accept: one central at a time, its BTP
// session served through the receive path.
func (b *Bridge) acceptBLE(c contract.BLEConnection) {
	gone := c.Disconnected()
	b.ble.mu.Lock()
	if b.ble.centralHeldLocked() {
		b.ble.mu.Unlock()
		b.logger.Info("matter.ble.central_refused", slog.String("peer", c.Remote()))
		_ = c.Disconnect(b.runValues())
		return
	}
	b.ble.central, b.ble.centralGone, b.ble.centralConn = c, gone, nil
	b.ble.mu.Unlock()
	b.logger.Info("matter.ble.central_connected", slog.String("peer", c.Remote()))
	go func() {
		<-gone
		b.ble.mu.Lock()
		if b.ble.central == c {
			b.ble.central, b.ble.centralGone, b.ble.centralConn = nil, nil, nil
		}
		b.ble.mu.Unlock()
		b.logger.Info("matter.ble.central_disconnected", slog.String("peer", c.Remote()))
	}()
	err := btp.Accept(c, func(conn *btp.Conn) func([]byte) {
		b.watchBLEPASE(c, conn)
		b.ble.mu.Lock()
		if b.ble.central == c {
			b.ble.centralConn = conn
		}
		b.ble.mu.Unlock()
		r := b.newConnReceiver(conn)
		b.trackBLEReceiver(r)
		go func() {
			select {
			case <-conn.Closed():
			case <-c.Disconnected():
			}
			r.close()
			r.wait()
			b.untrackBLEReceiver(r)
		}()
		return r.deliver
	}, btp.Options{TimeSource: b.clk(), Logger: b.logger, Observer: btpObserver{b}})
	if err != nil {
		b.logger.Warn("matter.ble.accept", slog.Any("err", err))
		_ = c.Disconnect(b.runValues())
	}
}

// connReceiver delivers the Matter messages of one connection of a
// transport without a listener of the bridge's own (BTP) to the receive
// path: in delivery order, each once its predecessor returned or released
// its turn — the contract of transport/tcp's ordered handler, so a handler
// that waits for the peer's answer on the same connection lets that
// answer through.
type connReceiver struct {
	b    *Bridge
	conn transport.Conn

	// inFlight holds one slot per message that is delivered and not yet
	// finished ([connReceiverMaxInFlight]).
	inFlight chan struct{}
	// stopped closes with the receiver, ending a delivery that waits for
	// a slot.
	stopped chan struct{}

	// mu guards prev and done.
	mu   sync.Mutex
	prev chan struct{}
	done bool
	wg   sync.WaitGroup
	// evictOnce evicts the connection's sessions once ([connReceiver.wait]).
	evictOnce sync.Once
}

// connReceiverMaxInFlight bounds the messages of one connection that are
// delivered but not yet finished: beyond it deliver waits, so the
// transport takes no further message from the peer — for BTP the central's
// next write is not consumed — until a handler returns or the connection
// closes. It is transport/tcp's bound on the same queue, by the same means
// (maxInFlightPerConn: the reader stops reading). Without it every message
// a peer sent while a handler held the connection's turn was one more
// goroutine and one more copy.
const connReceiverMaxInFlight = 64

func (b *Bridge) newConnReceiver(conn transport.Conn) *connReceiver {
	first := make(chan struct{})
	close(first)
	return &connReceiver{
		b: b, conn: conn, prev: first,
		inFlight: make(chan struct{}, connReceiverMaxInFlight),
		stopped:  make(chan struct{}),
	}
}

// deliver hands one complete Matter message to the bridge; it does not
// wait for the handler, only — with [connReceiverMaxInFlight] messages in
// flight — for one of them to finish.
func (r *connReceiver) deliver(msg []byte) {
	select {
	case r.inFlight <- struct{}{}:
	case <-r.stopped:
		return
	}
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		<-r.inFlight
		return
	}
	prev := r.prev
	turn := make(chan struct{})
	r.prev = turn
	r.wg.Add(1)
	r.mu.Unlock()
	msg = append([]byte(nil), msg...)
	// Counted from the delivery on: a test site's clock does not run to the
	// peer's timeout while the handler — a PASE step, say — still computes.
	work := inflight.Of(r.b.clk())
	work.Enter(inflight.ConnMessages)
	go func() {
		defer r.wg.Done()
		defer work.Leave(inflight.ConnMessages)
		defer func() { <-r.inFlight }()
		var once sync.Once
		release := func() { once.Do(func() { close(turn) }) }
		defer release()
		defer r.recoverHandler(len(msg))
		<-prev
		// A message queued behind one in dispatch when the connection
		// closed is not handled: its route would outlive the eviction.
		r.mu.Lock()
		closed := r.done
		r.mu.Unlock()
		if closed {
			return
		}
		// As handleTCPMessage: the dispatch context carries the release of
		// the connection's turn.
		ctx := sessionturn.With(r.b.handlerContext(), release)
		_ = r.b.receive(ctx, msg, r.conn)
	}()
}

// recoverHandler recovers a panic of a delivered message's handler, so a
// message over BLE cannot end the process: logged and counted as the UDP
// listener's safeDispatch and the TCP connection's safeHandle do.
// deliver's other defers give back the turn and the place in flight.
func (r *connReceiver) recoverHandler(msgLen int) {
	p := recover()
	if p == nil {
		return
	}
	r.b.panicRecovered()
	r.b.logger.Error("matter.ble.dispatch_panic",
		slog.Any("panic", p),
		slog.String("peer", r.conn.Remote().String()),
		slog.Int("message_bytes", msgLen),
		slog.String("stack", string(debug.Stack())))
}

// close stops delivering: a delivery waiting for a slot ends, and a message
// queued behind the one in dispatch is not handled. The connection's
// sessions are evicted by [connReceiver.wait], once the handlers that were
// running have returned.
func (r *connReceiver) close() {
	r.mu.Lock()
	if !r.done {
		r.done = true
		close(r.stopped)
	}
	r.mu.Unlock()
}

// wait waits for every delivered message's handler to return and then, once
// the receiver is closed, evicts every session bound to the connection, as
// a dropped TCP connection does: a handler that ran on past the eviction
// would bind a route of the dead connection that nothing removes. Every
// close is followed by a wait.
func (r *connReceiver) wait() {
	r.wg.Wait()
	r.mu.Lock()
	closed := r.done
	r.mu.Unlock()
	if closed {
		r.evictOnce.Do(func() { r.b.evictConn(r.conn) })
	}
}

// gattPeripheral is the host's peripheral: [Config].GATT, nil without it.
func (b *Bridge) gattPeripheral() contract.GATTPeripheral {
	return b.cfg.GATT
}
