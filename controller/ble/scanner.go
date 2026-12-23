// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/common/BleScanner.ts (matter.js) — pin lifts are followed function by function.

package ble

import (
	"container/list"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/btp"
)

// Timing of the scanner. Mirrors matter.js
// packages/protocol/src/common/BleScanner.ts:93-115 (STALE_ENTRY_AGE,
// RECORD_MAX_AGE) and the default discovery timeout of
// findCommissionableDevices (:543-546) at effbe2151.
const (
	// StaleEntryAge separates two devices with the same service data from one
	// that changed its address: after this much silence the new address takes
	// the record. With a [ListeningClock] a record this old is also left out
	// of a discovery.
	StaleEntryAge = 60 * time.Second
	// RecordMaxAge bounds the memory of devices heard (§5.4.2.3).
	RecordMaxAge = 15 * time.Minute
	// DefaultDiscoveryTimeout is [Scanner.Find]'s timeout when none is given.
	DefaultDiscoveryTimeout = 10 * time.Second
	// ScanTransitionTimeout is how long a client's StartScanning or
	// StopScanning may take before it counts as failed with
	// [ErrScanTransitionTimeout]: a radio that powers off may never settle
	// the call. Mirrors matter.js
	// packages/protocol/src/common/BleScanner.ts:110-114
	// (SCAN_TRANSITION_TIMEOUT).
	ScanTransitionTimeout = 10 * time.Second
)

// maxScannerRecords is how many records a scanner holds; past it the
// record seen longest ago is forgotten. It follows the controller's
// DNS-SD cache bound on what unauthenticated senders make it hold
// (client/discovery/names.go, maxCachedRecords = 8192): any party in
// radio range advertises from as many addresses as it likes, and while a
// discovery runs no record ages out (ageOfLocked). matter.js has no bound
// (review II, R2-P3-ble-02).
const maxScannerRecords = 8192

// ErrScanTransitionTimeout is a client's scan start or stop that did not
// settle within [ScanTransitionTimeout] — matter.js's PromiseTimeoutError
// of withTimeout (common/BleScanner.ts:186-188, :662).
var ErrScanTransitionTimeout = errors.New("ble: scan transition timed out")

// ErrNoDevice is [Scanner.Device] without a usable record — matter.js's
// BleError of getDiscoveredDevice (common/BleScanner.ts:145-154).
var ErrNoDevice = errors.New("ble: no device")

// Device is a commissionable device a BLE advertisement describes —
// matter.js CommissionableDeviceData with its DiscoveredBleDevice
// (common/BleScanner.ts:66-75, built at :388-399).
type Device struct {
	// Peripheral is the advertising peripheral; its address is the
	// device identifier.
	Peripheral Peripheral
	// Discriminator is the 16-bit discriminator field, unmasked as
	// matter.js reads it (D).
	Discriminator uint16
	// VendorID and ProductID are the advertisement's (VP), 0 in an
	// extended announcement.
	VendorID  datatype.VendorID
	ProductID uint16
	// HasAdditionalAdvertisementData is the flag of C3 data.
	HasAdditionalAdvertisementData bool
}

// ShortDiscriminator is the discriminator's upper four bits (SD,
// common/BleScanner.ts:394).
func (d Device) ShortDiscriminator() uint8 { return uint8((d.Discriminator >> 8) & 0x0f) } //nolint:gosec // 4 bits

// Commissionable is the device as discovery describes one: the peripheral's
// address as instance id, D, VP, CM 1 (common/BleScanner.ts:391-397).
func (d Device) Commissionable() discovery.Device {
	vp := strconv.Itoa(int(d.VendorID)) + "+" + strconv.Itoa(int(d.ProductID))
	dd := discovery.Device{InstanceID: d.Peripheral.Address, D: d.Discriminator, CM: 1}
	dd.VP = &vp
	return dd
}

// record is a StoredDiscoveredBleDevice (common/BleScanner.ts:83-91).
type record struct {
	device         Device
	serviceDataHex string
	lastSeen       time.Time
	seenAt         time.Duration
	hasSeenAt      bool
	// place is the record's element in Scanner.seen.
	place *list.Element
	// epoch numbers the stay of its address in the records: a refresh
	// keeps it, an address stored after it was forgotten gets the next.
	// FindContinuously's bound tells a peripheral forgotten and seen again
	// by it.
	epoch uint64
}

// waiter is one discovery waiting for an advertisement it selects
// (common/BleScanner.ts:76-81).
type waiter struct {
	id       discovery.Identifier
	wake     chan struct{}
	canceled bool
	err      error
}

// ScannerOptions are a [Scanner]'s clock and logger; the zero value is
// the system clock and no log.
type ScannerOptions struct {
	Clock  clock.Clock
	Logger *slog.Logger
}

// Scanner finds commissionable devices by their BLE advertisements — matter.js
// BleScanner (packages/protocol/src/common/BleScanner.ts:124-674) at
// effbe2151. Discoveries may overlap; the last one to end stops the radio. It
// is safe for concurrent use.
type Scanner struct {
	client Central
	clock  clock.Clock
	log    *slog.Logger

	// scans serializes the client's scan transitions in the order they were
	// queued, so no start and stop overlap (#enqueueScanTransition,
	// common/BleScanner.ts:160-172).
	scans scanQueue

	// mu guards activeDiscoveries, byData, closed, epochs, lastScanEndedAt,
	// records, scanning, seen and waiters. The client is never called with
	// it held: a client may answer from a lock it also holds while it
	// reports an advertisement.
	mu      sync.Mutex
	records map[string]*record
	// byData indexes records by their service data, and seen holds their
	// addresses in the order last seen ([maxScannerRecords]).
	byData            map[string]map[string]*record
	seen              *list.List
	waiters           map[*waiter]struct{}
	activeDiscoveries int
	scanning          bool
	closed            bool
	lastScanEndedAt   time.Time
	// epochs is the last record epoch given out.
	epochs uint64
}

// scanQueue runs scan transitions one after another in the order they were
// queued — #enqueueScanTransition's promise chain (common/BleScanner.ts:160-172),
// which a mutex would not order: a Close queued while a start is in flight
// must run before the stop a discovery queues once that start returned.
type scanQueue struct {
	// mu guards tail.
	mu   sync.Mutex
	tail chan struct{}
}

// enqueue waits for every transition queued before it and returns the
// function that ends this one.
func (q *scanQueue) enqueue() func() {
	q.mu.Lock()
	prev := q.tail
	next := make(chan struct{})
	q.tail = next
	q.mu.Unlock()
	if prev != nil {
		<-prev
	}
	return func() { close(next) }
}

// NewScanner returns a scanner over client and installs its discovery
// callback.
func NewScanner(client Central, opts ScannerOptions) *Scanner {
	if opts.Clock == nil {
		opts.Clock = clock.System{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Scanner{
		client: client, clock: opts.Clock, log: opts.Logger,
		records: map[string]*record{}, waiters: map[*waiter]struct{}{},
		byData: map[string]map[string]*record{}, seen: list.New(),
	}
	client.SetDiscoveryCallback(s.handleDiscovered)
	return s
}

func (s *Scanner) listeningTime() (time.Duration, bool) {
	if c, ok := s.client.(ListeningClock); ok {
		return c.ListeningTime(), true
	}
	return 0, false
}

func (s *Scanner) isReachable(address string) bool {
	if r, ok := s.client.(Reachability); ok {
		return r.IsPeripheralReachable(address)
	}
	return true
}

// handleDiscovered is #handleDiscoveredDevice (common/BleScanner.ts:384-440): the
// service data decoded, aged-out records forgotten, a record of another
// address with the same service data and silent past StaleEntryAge dropped
// (the device rotated its address), the record stored, and — when the
// peripheral is reachable — every discovery it answers woken.
func (s *Scanner) handleDiscovered(p Peripheral, serviceData []byte) {
	adv, err := btp.DecodeAdvertisementServiceData(serviceData)
	if err != nil {
		s.log.Debug("matter.ble.scan.not_matter", slog.String("address", p.Address), slog.Any("err", err))
		return
	}
	dev := Device{Peripheral: p, Discriminator: adv.Discriminator, VendorID: datatype.VendorID(adv.VendorID), ProductID: adv.ProductID, HasAdditionalAdvertisementData: adv.HasAdditionalAdvertisementData}
	listening, hasListening := s.listeningTime()
	reachable := s.isReachable(p.Address)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetAgedOutLocked(listening, hasListening)
	dataHex := hex.EncodeToString(serviceData)
	for addr, other := range s.byData[dataHex] {
		if addr == p.Address {
			continue
		}
		if s.silenceOfLocked(other, listening, hasListening) <= StaleEntryAge {
			continue
		}
		s.log.Debug("matter.ble.scan.rotated", slog.String("dropped", addr), slog.String("address", p.Address))
		s.forgetLocked(addr)
	}
	s.storeLocked(&record{device: dev, serviceDataHex: dataHex, lastSeen: s.clock.Now(), seenAt: listening, hasSeenAt: hasListening})
	if !reachable {
		return
	}
	dd := dev.Commissionable()
	for w := range s.waiters {
		if w.id.MatchesBLE(&dd) {
			s.finishLocked(w, nil)
		}
	}
}

// storeLocked stores r as its address's record and, past
// [maxScannerRecords], forgets the records seen longest ago.
func (s *Scanner) storeLocked(r *record) {
	addr := r.device.Peripheral.Address
	if old, ok := s.records[addr]; ok {
		r.epoch = old.epoch
	} else {
		s.epochs++
		r.epoch = s.epochs
	}
	s.forgetLocked(addr)
	s.records[addr] = r
	r.place = s.seen.PushBack(addr)
	same := s.byData[r.serviceDataHex]
	if same == nil {
		same = map[string]*record{}
		s.byData[r.serviceDataHex] = same
	}
	same[addr] = r
	dropped := 0
	for len(s.records) > maxScannerRecords {
		oldest, _ := s.seen.Front().Value.(string)
		s.forgetLocked(oldest)
		dropped++
	}
	if dropped > 0 {
		s.log.Debug("matter.ble.scan.records_evicted", slog.Int("dropped", dropped),
			slog.String("reason", "the scanner holds at most "+strconv.Itoa(maxScannerRecords)+" records"))
	}
}

// forgetLocked deletes the record of addr, if any.
func (s *Scanner) forgetLocked(addr string) {
	r, ok := s.records[addr]
	if !ok {
		return
	}
	delete(s.records, addr)
	s.seen.Remove(r.place)
	if same := s.byData[r.serviceDataHex]; same != nil {
		delete(same, addr)
		if len(same) == 0 {
			delete(s.byData, r.serviceDataHex)
		}
	}
}

// silenceOfLocked is #silenceOf (common/BleScanner.ts:253-258).
func (s *Scanner) silenceOfLocked(r *record, listening time.Duration, hasListening bool) time.Duration {
	if hasListening && r.hasSeenAt {
		return listening - r.seenAt
	}
	return s.clock.Now().Sub(r.lastSeen)
}

// isStaleLocked is #isStale (common/BleScanner.ts:260-269): only listening
// time can tell silence from nobody listening.
func (s *Scanner) isStaleLocked(r *record, listening time.Duration, hasListening bool) bool {
	if !hasListening || !r.hasSeenAt {
		return false
	}
	return s.silenceOfLocked(r, listening, hasListening) > StaleEntryAge
}

// ageOfLocked is #ageOf (common/BleScanner.ts:271-286).
func (s *Scanner) ageOfLocked(r *record, listening time.Duration, hasListening bool) time.Duration {
	if hasListening && r.hasSeenAt {
		return s.silenceOfLocked(r, listening, hasListening)
	}
	if s.activeDiscoveries > 0 {
		return 0
	}
	since := r.lastSeen
	if s.lastScanEndedAt.After(since) {
		since = s.lastScanEndedAt
	}
	return s.clock.Now().Sub(since)
}

// forgetAgedOutLocked is #forgetAgedOut (common/BleScanner.ts:288-296).
func (s *Scanner) forgetAgedOutLocked(listening time.Duration, hasListening bool) {
	if !hasListening && s.activeDiscoveries > 0 {
		// ageOfLocked is 0 for every record: nothing ages out, and the
		// walk is skipped (review II, R2-P3-ble-02).
		return
	}
	for addr, r := range s.records {
		if age := s.ageOfLocked(r, listening, hasListening); age > RecordMaxAge {
			s.log.Debug("matter.ble.scan.forget", slog.String("address", addr), slog.Duration("age", age))
			s.forgetLocked(addr)
		}
	}
}

// listenedTime is a reading of the client's listening clock, taken before
// the scanner's lock.
type listenedTime struct {
	at time.Duration
	ok bool
}

func (s *Scanner) listened() listenedTime {
	at, ok := s.listeningTime()
	return listenedTime{at, ok}
}

// devices is #getCommissionableDevices (common/BleScanner.ts:497-541): the
// records the identifier selects, newest first, without unreachable and stale
// ones.
func (s *Scanner) devices(id discovery.Identifier) []*record {
	now := s.listened()
	s.mu.Lock()
	rs := s.selectLocked(id, now, false)
	s.mu.Unlock()
	return s.reachable(rs)
}

// selectLocked is devices before the client is asked which of them it
// reaches ([Scanner.reachable], once mu is released); stale records only
// with includeStale. A record is not changed once stored, so the caller may
// read it without mu.
func (s *Scanner) selectLocked(id discovery.Identifier, now listenedTime, includeStale bool) []*record {
	s.forgetAgedOutLocked(now.at, now.ok)
	var out []*record
	for _, r := range s.records {
		if !includeStale && s.isStaleLocked(r, now.at, now.ok) {
			continue
		}
		dd := r.device.Commissionable()
		if id.MatchesBLE(&dd) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b *record) int { return b.lastSeen.Compare(a.lastSeen) })
	return out
}

// reachable are the records of rs the client can reach now.
func (s *Scanner) reachable(rs []*record) []*record {
	return slices.DeleteFunc(rs, func(r *record) bool { return !s.isReachable(r.device.Peripheral.Address) })
}

func devicesOf(rs []*record) []Device {
	out := make([]Device, len(rs))
	for i, r := range rs {
		out[i] = r.device
	}
	return out
}

// Discovered is getDiscoveredCommissionableDevices
// (common/BleScanner.ts:646-648): the stored devices the identifier selects,
// newest first.
func (s *Scanner) Discovered(id discovery.Identifier) []Device {
	return devicesOf(s.devices(id))
}

// Device is the stored record of a peripheral — getDiscoveredDevice
// (common/BleScanner.ts:145-154): an error when there is none or the client
// cannot reach the peripheral now.
func (s *Scanner) Device(address string) (Device, error) {
	s.mu.Lock()
	r, ok := s.records[address]
	s.mu.Unlock()
	if !ok {
		return Device{}, fmt.Errorf("%w: no device found for address %s", ErrNoDevice, address)
	}
	if !s.isReachable(address) {
		return Device{}, fmt.Errorf("%w: device %s is out of reach", ErrNoDevice, address)
	}
	return r.device, nil
}

// reconcileScan is #reconcileScan (common/BleScanner.ts:174-207): the client
// driven to the scan the discoveries need; a failed start fails every waiting
// discovery and is returned to a starting caller.
func (s *Scanner) reconcileScan(ctx context.Context, starting bool) error {
	defer s.scans.enqueue()()
	s.mu.Lock()
	wanted := s.activeDiscoveries > 0 && !s.closed
	scanning := s.scanning
	s.mu.Unlock()
	var err error
	switch {
	case wanted:
		err = s.transition(ctx, s.client.StartScanning)
	case scanning:
		err = s.transition(ctx, s.client.StopScanning)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.scanning = wanted
		return nil
	}
	// A failed call tells nothing about the radio, so it counts as scanning
	// and gets its stop (common/BleScanner.ts:192-193).
	s.scanning = true
	if wanted {
		for w := range s.waiters {
			s.finishLocked(w, err)
		}
	} else {
		s.log.WarnContext(ctx, "matter.ble.scan.stop_failed", slog.Any("err", err))
	}
	if starting {
		return err
	}
	return nil
}

// transition runs one client scan call, failing it with
// [ErrScanTransitionTimeout] when it has not settled within
// [ScanTransitionTimeout]; the call's context is canceled then. Mirrors
// matter.js packages/protocol/src/common/BleScanner.ts:186-188 and :662
// (withTimeout(SCAN_TRANSITION_TIMEOUT, …)).
func (s *Scanner) transition(ctx context.Context, call func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	expired := make(chan struct{})
	t := s.clock.AfterFunc(ScanTransitionTimeout, func() { close(expired) })
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-expired:
		return ErrScanTransitionTimeout
	}
}

// startDiscovering is #startDiscovering (common/BleScanner.ts:213-225). On a
// closed scanner the discovery counts but the scan is not wanted, so no client
// call is made (common/BleScanner.ts:181).
func (s *Scanner) startDiscovering(ctx context.Context) error {
	s.mu.Lock()
	s.activeDiscoveries++
	s.mu.Unlock()
	if err := s.reconcileScan(ctx, true); err != nil {
		s.mu.Lock()
		s.endDiscoveryLocked()
		last := s.activeDiscoveries == 0
		s.mu.Unlock()
		if last {
			_ = s.reconcileScan(ctx, false)
		}
		return err
	}
	return nil
}

// stopDiscovering is #stopDiscovering (common/BleScanner.ts:227-230).
func (s *Scanner) stopDiscovering(ctx context.Context) {
	s.mu.Lock()
	s.endDiscoveryLocked()
	s.mu.Unlock()
	_ = s.reconcileScan(context.WithoutCancel(ctx), false)
}

func (s *Scanner) endDiscoveryLocked() {
	s.activeDiscoveries--
	if s.activeDiscoveries == 0 {
		s.lastScanEndedAt = s.clock.Now()
	}
}

func (s *Scanner) addWaiterLocked(id discovery.Identifier) *waiter {
	w := &waiter{id: id, wake: make(chan struct{}, 1)}
	s.waiters[w] = struct{}{}
	return w
}

// finishLocked is #finishWaiter (common/BleScanner.ts:351-365): the waiter
// removed and woken, with err when the scan failed.
func (s *Scanner) finishLocked(w *waiter, err error) {
	if _, ok := s.waiters[w]; !ok {
		return
	}
	delete(s.waiters, w)
	w.err = err
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// expiry arms the discovery timeout before its waiter becomes visible: a nil
// channel for no timeout, else one closed when timeout elapses on the
// scanner's clock. The lock that covers the waiter's registration covers this
// too. A test that sees the waiter and advances a fake clock
// (TestBleScannerTimeoutEndsOneDiscovery) then finds the timer armed; armed
// inside wait, after the waiter was counted, the timeout could be set on a
// clock already advanced and never fire.
func (s *Scanner) expiry(timeout time.Duration) (expired <-chan struct{}, stop func()) {
	if timeout <= 0 {
		return nil, func() {}
	}
	ch := make(chan struct{})
	t := s.clock.AfterFunc(timeout, func() { close(ch) })
	return ch, func() { t.Stop() }
}

// wait blocks until w is woken, ctx ends or timeout (0: none) elapses. A
// timeout and ctx end the waiter alone (common/BleScanner.ts:329-335).
func (s *Scanner) wait(ctx context.Context, w *waiter, expired <-chan struct{}) error {
	select {
	case <-w.wake:
		s.mu.Lock()
		defer s.mu.Unlock()
		return w.err
	case <-expired:
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.finishLocked(w, nil)
	s.mu.Unlock()
	return nil
}

// Find is findCommissionableDevices (common/BleScanner.ts:543-574): the stored
// devices the identifier selects, else a scan until the first advertisement
// that selects one or timeout (0 is [DefaultDiscoveryTimeout]). ignoreExisting
// forgets the matching records first, for a fresh result. An identifier BLE
// cannot select by returns none.
func (s *Scanner) Find(ctx context.Context, id discovery.Identifier, timeout time.Duration, ignoreExisting bool) ([]Device, error) {
	if !id.SupportedOverBLE() {
		return nil, nil
	}
	if timeout == 0 {
		timeout = DefaultDiscoveryTimeout
	}
	if ignoreExisting {
		now := s.listened()
		s.mu.Lock()
		for _, r := range s.selectLocked(id, now, true) {
			s.forgetLocked(r.device.Peripheral.Address)
		}
		s.mu.Unlock()
	} else if found := s.devices(id); len(found) > 0 {
		return devicesOf(found), nil
	}
	if err := s.startDiscovering(ctx); err != nil {
		return nil, err
	}
	defer s.stopDiscovering(ctx)
	// The records are read again: the start of the scan took time, and an
	// advertisement in it found no waiter (common/BleScanner.ts:563-564). The
	// waiter is registered in the section that reads them, so one that arrives
	// after it wakes the wait.
	now := s.listened()
	s.mu.Lock()
	stored := s.selectLocked(id, now, false)
	if s.closed {
		s.mu.Unlock()
		return devicesOf(s.reachable(stored)), nil
	}
	expired, stop := s.expiry(timeout)
	defer stop()
	w := s.addWaiterLocked(id)
	s.mu.Unlock()
	if found := s.reachable(stored); len(found) > 0 {
		s.mu.Lock()
		s.finishLocked(w, nil)
		s.mu.Unlock()
		return devicesOf(found), nil
	}
	if err := s.wait(ctx, w, expired); err != nil {
		return nil, err
	}
	return devicesOf(s.devices(id)), nil
}

// FindContinuously is findCommissionableDevicesContinuously
// (common/BleScanner.ts:576-644): callback receives every device the identifier
// selects, once per peripheral (address) for the discovery — as matter.js,
// which reports each deviceIdentifier once (common/BleScanner.ts:617-621), the
// address (common/BleScanner.ts:392) — until timeout (0: none), ctx ends,
// [Scanner.Cancel] or [Scanner.Close]; it returns the devices then stored. The
// peripherals already reported are bounded as the records are: past
// [maxScannerRecords] of them, those whose record the scanner forgot are
// dropped, and such a peripheral advertising again is reported again — also
// when it advertised again before the drop: the record's epoch tells it from
// the one reported (review II, R2-P6-bound-2029). callback gets ctx without
// its cancellation: a notification, which the search's own ctx keeps
// governing.
func (s *Scanner) FindContinuously(ctx context.Context, id discovery.Identifier, callback func(ctx context.Context, d Device), timeout time.Duration) ([]Device, error) {
	if !id.SupportedOverBLE() {
		return nil, nil
	}
	var end time.Time
	if timeout > 0 {
		end = s.clock.Now().Add(timeout)
	}
	if err := s.startDiscovering(ctx); err != nil {
		return nil, err
	}
	defer s.stopDiscovering(ctx)
	cctx := context.WithoutCancel(ctx)
	seen := map[string]uint64{} // address -> epoch of the record reported
	for {
		news, w, expired, stop := s.nextRound(ctx, id, end)
		for _, c := range news {
			if _, ok := seen[c.device.Peripheral.Address]; !ok {
				seen[c.device.Peripheral.Address] = c.epoch
				callback(cctx, c.device)
			}
		}
		if len(seen) > maxScannerRecords {
			// A record forgotten since it was reported is dropped, and so
			// is one forgotten and stored anew: news may hold the new one,
			// passed over above, which is reported now; a store after
			// news was read woke w and the next round reports it.
			renewed := map[string]uint64{}
			s.mu.Lock()
			for addr, epoch := range seen {
				r, held := s.records[addr]
				if held && r.epoch == epoch {
					continue
				}
				delete(seen, addr)
				if held {
					renewed[addr] = r.epoch
				}
			}
			s.mu.Unlock()
			for _, c := range news {
				addr := c.device.Peripheral.Address
				if epoch, ok := renewed[addr]; ok && epoch == c.epoch {
					seen[addr] = c.epoch
					callback(cctx, c.device)
				}
			}
		}
		if w == nil {
			break
		}
		err := s.wait(ctx, w, expired)
		stop()
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		canceled := w.canceled
		s.mu.Unlock()
		if canceled {
			break
		}
	}
	return devicesOf(s.devices(id)), nil
}

// nextRound is one turn of the discovery loop of FindContinuously up to its
// await (common/BleScanner.ts:615-637): the devices stored now and, unless the
// discovery is over — the scanner closed, ctx done, end reached — the waiter
// for the next advertisement. The waiter is registered in the critical section
// of the closed check, before the callbacks run: in matter.js that turn is one
// synchronous step, so a close or cancel finds the discovery either waiting or
// before its next check. Here the callbacks run between the two, and a waiter
// registered after them missed a Close that ran meanwhile and waited forever
// (#306, TestBleScannerCloseDuringContinuousCallback). A nil waiter ends the
// discovery once the callbacks for news ran; closed and ctx end it before
// them, as the loop's condition does (common/BleScanner.ts:615).
func (s *Scanner) nextRound(ctx context.Context, id discovery.Identifier, end time.Time) (news []*record, w *waiter, expired <-chan struct{}, stop func()) {
	now := s.listened()
	defer func() { news = s.reachable(news) }() // once mu is released
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ctx.Err() != nil {
		return nil, nil, nil, nil
	}
	news = s.selectLocked(id, now, false)
	var remaining time.Duration
	if !end.IsZero() {
		if remaining = end.Sub(s.clock.Now()); remaining <= 0 {
			return news, nil, nil, nil
		}
	}
	expired, stop = s.expiry(remaining)
	return news, s.addWaiterLocked(id), expired, stop
}

// ForgetCommissioned forgets the records of a device after its commissioning,
// whose window it advertised and which is over. peripheralAddresses are the
// BLE addresses it was reached at (a device commissioned over another
// transport has none); with an identity, all records with its discriminator
// and vendor go as well, or with its discriminator, vendor and product if it
// has a product. The next advertisement of such a device brings its record
// back. Mirrors matter.js packages/protocol/src/common/BleScanner.ts:298-320
// (forgetCommissionedDevice) and common/BleScanner.ts:116-122
// (matchesVendorProduct).
func (s *Scanner) ForgetCommissioned(peripheralAddresses []string, identity *discovery.CommissionedIdentity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, addr := range peripheralAddresses {
		if _, ok := s.records[addr]; ok {
			s.log.Debug("matter.ble.scan.forget_commissioned", slog.String("address", addr))
			s.forgetLocked(addr)
		}
	}
	if identity == nil {
		return
	}
	for addr, r := range s.records {
		d := r.device
		vp := strconv.Itoa(int(d.VendorID)) + "+" + strconv.Itoa(int(d.ProductID))
		matches := vp == identity.VP
		if !strings.Contains(identity.VP, "+") {
			matches = strconv.Itoa(int(d.VendorID)) == identity.VP
		}
		if d.Discriminator != identity.D || !matches {
			continue
		}
		s.log.Debug("matter.ble.scan.forget_identity", slog.String("address", addr))
		s.forgetLocked(addr)
	}
}

// Cancel ends every discovery waiting for the identifier
// (cancelCommissionableDeviceDiscovery, common/BleScanner.ts:374-382).
func (s *Scanner) Cancel(id discovery.Identifier) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for w := range s.waiters {
		if w.id == id {
			w.canceled = true
			s.finishLocked(w, nil)
		}
	}
}

// Close stops the scan and ends every discovery (close,
// common/BleScanner.ts:654-673): the stop queues behind a transition still
// running and fails with [ErrScanTransitionTimeout] when it does not settle in
// time.
func (s *Scanner) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	release := s.scans.enqueue()
	err := s.transition(ctx, s.client.StopScanning)
	// No stop is sent after close: the flag is reset inside the transition,
	// before a queued one can read it (common/BleScanner.ts:663-666).
	s.mu.Lock()
	s.scanning = false
	s.mu.Unlock()
	release()
	s.mu.Lock()
	for w := range s.waiters {
		w.canceled = true
		s.finishLocked(w, nil)
	}
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("ble: stop scanning: %w", err)
	}
	return nil
}
