// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/mdns/CommissionableMdnsScanner.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// Scanner constants. Mirrors matter.js 2fc8945be
// packages/protocol/src/mdns/CommissionableMdnsScanner.ts:68-74.
const (
	// speculativeTargetTTL is how long a PTR target that never got its
	// SRV/TXT is solicited before it is forgotten.
	speculativeTargetTTL = time.Hour
	// speculativeCleanupInterval is how often forgotten targets are pruned.
	speculativeCleanupInterval = 30 * time.Minute
	// speculativeTargetMax bounds the targets solicited at once.
	speculativeTargetMax = 50
	// CommissioningRetryInterval caps a scanner discovery's retry interval
	// so queries stay dense inside a commissioning window.
	CommissioningRetryInterval = 30 * time.Second
	// maxDiscriminator is the largest long discriminator (12 bits).
	maxDiscriminator = 0xFFF
	maxUint8         = 0xFF
)

// DNS-SD service names. Mirrors matter.js 2fc8945be
// packages/protocol/src/mdns/MdnsConsts.ts:11-12.
const (
	commissionableServiceQName = "_matterc._udp.local"
	commissionerServiceQName   = "_matterd._udp.local"
)

type identifierKind int

const (
	identifyAny identifierKind = iota
	identifyInstance
	identifyLongDiscriminator
	identifyShortDiscriminator
	identifyVendor
	identifyDeviceType
	identifyProduct
)

// Identifier selects the commissionable nodes a [Scanner] looks for,
// matter.js CommissionableDeviceIdentifiers
// (packages/protocol/src/common/Scanner.ts:246-274). The zero value is
// [AnyCommissionable]. Identifiers compare with ==, which is how
// [Scanner.Cancel] matches a running search.
type Identifier struct {
	kind       identifierKind
	instanceID string
	long       uint16
	short      uint8
	vendor     datatype.VendorID
	product    uint16
	hasProduct bool
	deviceType datatype.DeviceTypeID
}

// ByInstanceID selects the node with this instance name (the first label
// of its `_matterc._udp` name), in any case.
func ByInstanceID(id string) Identifier { return Identifier{kind: identifyInstance, instanceID: id} }

// ByLongDiscriminator selects nodes announcing this 12-bit discriminator.
func ByLongDiscriminator(d uint16) Identifier {
	return Identifier{kind: identifyLongDiscriminator, long: d}
}

// ByShortDiscriminator selects nodes whose discriminator's upper four bits
// are d.
func ByShortDiscriminator(d uint8) Identifier {
	return Identifier{kind: identifyShortDiscriminator, short: d}
}

// ByVendor selects nodes of this vendor.
func ByVendor(vendor datatype.VendorID) Identifier {
	return Identifier{kind: identifyVendor, vendor: vendor}
}

// ByVendorProduct selects nodes of this vendor and product.
func ByVendorProduct(vendor datatype.VendorID, product uint16) Identifier {
	return Identifier{kind: identifyVendor, vendor: vendor, product: product, hasProduct: true}
}

// ByDeviceType selects nodes announcing this device type.
func ByDeviceType(deviceType datatype.DeviceTypeID) Identifier {
	return Identifier{kind: identifyDeviceType, deviceType: deviceType}
}

// ByProduct selects nodes of this product, whatever the vendor.
func ByProduct(product uint16) Identifier {
	return Identifier{kind: identifyProduct, product: product}
}

// AnyCommissionable selects every node in commissioning mode 1 or 2.
func AnyCommissionable() Identifier { return Identifier{} }

// Criteria are what an [Identifier] selects by, in the shape of matter.js's
// CommissionableDeviceIdentifiers
// (packages/protocol/src/common/Scanner.ts:246-274 at 2fc8945be): one field
// is set, or VendorID with ProductID; none is [AnyCommissionable].
type Criteria struct {
	InstanceID         *string
	LongDiscriminator  *uint16
	ShortDiscriminator *uint8
	VendorID           *datatype.VendorID
	ProductID          *uint16
	DeviceType         *datatype.DeviceTypeID
}

// Criteria reads back what id selects by, for a host that shows or records
// it.
func (id Identifier) Criteria() Criteria {
	var c Criteria
	switch id.kind {
	case identifyAny:
	case identifyInstance:
		c.InstanceID = &id.instanceID
	case identifyLongDiscriminator:
		c.LongDiscriminator = &id.long
	case identifyShortDiscriminator:
		c.ShortDiscriminator = &id.short
	case identifyVendor:
		c.VendorID = &id.vendor
		if id.hasProduct {
			c.ProductID = &id.product
		}
	case identifyProduct:
		c.ProductID = &id.product
	case identifyDeviceType:
		c.DeviceType = &id.deviceType
	}
	return c
}

// queryQNames are the names a search queries: always
// `_matterc._udp.local`, plus the instance name or the subtype the
// identifier selects by — `_CM` for a product and for "any". Mirrors
// matter.js 2fc8945be CommissionableMdnsScanner.ts:573-592 with the names of
// MdnsConsts.ts:38-45.
func queryQNames(id Identifier) []string {
	base := []string{commissionableServiceQName}
	sub := func(label string) string { return label + "._sub." + commissionableServiceQName }
	switch id.kind {
	case identifyInstance:
		return append(base, id.instanceID+"."+commissionableServiceQName)
	case identifyLongDiscriminator:
		return append(base, sub("_L"+strconv.Itoa(int(id.long))))
	case identifyShortDiscriminator:
		return append(base, sub("_S"+strconv.Itoa(int(id.short))))
	case identifyVendor:
		return append(base, sub("_V"+strconv.Itoa(int(id.vendor))))
	case identifyDeviceType:
		return append(base, sub("_T"+strconv.FormatUint(uint64(id.deviceType), 10)))
	case identifyAny, identifyProduct:
	}
	return append(base, sub("_CM"))
}

// CommissionedIdentity is by what a BLE and an mDNS sighting of one device are
// recognised as the same: the long discriminator and "<vendor>+<product>" or
// only "<vendor>". Mirrors matter.js CommissionableDeviceIdentity
// (packages/protocol/src/common/Scanner.ts:222-239 at 2fc8945be).
type CommissionedIdentity struct {
	D  uint16
	VP string
}

// Device is a commissionable node as the scanner reports it, matter.js
// CommissionableDevice (packages/protocol/src/common/Scanner.ts:212-220).
type Device struct {
	TXTData
	// InstanceID is the first label of the node's `_matterc._udp` name.
	InstanceID string
	// D is the long discriminator.
	D uint16
	// CM is the commissioning mode.
	CM uint8
	// Hostname is the node's SRV target without ".local"; "" without one, or
	// with several.
	Hostname string
	// Addresses are the node's addresses, most desirable first.
	Addresses []Address
}

// Identity is d's [CommissionedIdentity]; ok is false without a VP —
// matter.js derives one only from both D and VP
// (ControllerCommissioner.ts:353-356).
func (d Device) Identity() (id CommissionedIdentity, ok bool) {
	if d.VP == nil {
		return CommissionedIdentity{}, false
	}
	return CommissionedIdentity{D: d.D, VP: *d.VP}, true
}

func (d Device) clone() Device {
	d.Addresses = slices.Clone(d.Addresses)
	return d
}

// SupportedOverBLE reports whether a BLE scan can select by id: an
// instance id and a device type are not in a BLE advertisement. Mirrors
// matter.js 2fc8945be packages/protocol/src/common/BleScanner.ts:476-496
// (#buildCommissionableQueryIdentifier, undefined for both).
func (id Identifier) SupportedOverBLE() bool {
	return id.kind != identifyInstance && id.kind != identifyDeviceType
}

// MatchesBLE reports whether id selects d, a device a BLE advertisement
// describes (controller/ble): as [Identifier] does over DNS-SD, and
// never for an identifier [Identifier.SupportedOverBLE] refuses. Mirrors
// common/BleScanner.ts:497-541 (#getCommissionableDevices).
func (id Identifier) MatchesBLE(d *Device) bool {
	return id.SupportedOverBLE() && id.matches(d)
}

// matches reports whether d is selected by id. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:532-560.
func (id Identifier) matches(d *Device) bool {
	vp := func() (vendor, product string, ok bool) {
		if d.VP == nil {
			return "", "", false
		}
		parts := strings.Split(*d.VP, "+")
		if len(parts) > 1 {
			return parts[0], parts[1], true
		}
		return parts[0], "", true
	}
	switch id.kind {
	case identifyInstance:
		// A DNS label, matched without regard to case, as the cache keys
		// its names (Names.get) — ahead of matter.js, which compares it as
		// received (CommissionableMdnsScanner.ts:534 at 2fc8945be);
		// connectedhomeip resolves the instance name and compares DNS
		// names case-insensitively (src/lib/dnssd/wire/QName.cpp:141 at
		// 043d5633).
		return strings.EqualFold(d.InstanceID, id.instanceID)
	case identifyLongDiscriminator:
		return d.D == id.long
	case identifyShortDiscriminator:
		return (d.D>>8)&0x0F == uint16(id.short)
	case identifyVendor:
		v, p, ok := vp()
		if !ok {
			return false
		}
		match := v == strconv.Itoa(int(id.vendor))
		if id.hasProduct {
			return match && p == strconv.Itoa(int(id.product))
		}
		return match
	case identifyDeviceType:
		return d.DT != nil && *d.DT == id.deviceType
	case identifyProduct:
		_, p, ok := vp()
		return ok && p == strconv.Itoa(int(id.product))
	case identifyAny:
	}
	return d.CM == 1 || d.CM == 2
}

// buildDevice makes a device of an instance name once its TXT carries a
// valid D (≤ 0xFFF) and CM (≤ 255); T defaults to no TCP and ICD to 0.
// Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:469-495.
func buildDevice(nm *Name) (Device, bool) {
	p := nm.parameters()
	dv, _ := p.Get("D")
	cmv, _ := p.Get("CM")
	d, okD := ParseTxtDecimal(dv, maxDiscriminator)
	cm, okCM := ParseTxtDecimal(cmv, maxUint8)
	if !okD || !okCM {
		return Device{}, false
	}
	dd := ParseTXTData(p)
	if dd.T == nil {
		dd.T = &SupportedTransports{}
	}
	if dd.ICD == nil {
		var zero uint8
		dd.ICD = &zero
	}
	instance, _, _ := strings.Cut(nm.qname, ".")
	return Device{
		TXTData:    dd,
		InstanceID: instance,
		D:          narrow16(d),
		CM:         narrow8(cm),
		Hostname:   hostnameOf(nm),
	}, true
}

// hostnameOf is what [CommissionableNode].Hostname is filled with. Mirrors
// matter.js CommissionableMdnsScanner.ts:507-515 at 2fc8945be.
func hostnameOf(nm *Name) string {
	var hosts []string
	for _, r := range nm.records.values() {
		if r.Type != mdns.DNSTypeSRV {
			continue
		}
		h, _, _ := strings.Cut(r.SRV.Target, ".")
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 1 {
		return hosts[0]
	}
	return ""
}

// instance is one commissionable instance the scanner knows of. It is asked for,
// followed, or both; one that is neither leaves the scanner's table
// ([Scanner.dropUnused]).
type instance struct {
	key  string
	name *Name
	// service and following follow the name once it has records; nil before.
	service   *Service
	following *nameHold
	// device is what the records describe, nil until a TXT makes them one.
	device *Device
	// stopWaiting ends the wait for the device's first address; nil without
	// one.
	stopWaiting func()
}

// question is the query, begun at since, for the records a PTR's target lacked.
// held keeps the name in the cache meanwhile, which has no record of it yet.
type question struct {
	query *discovery
	held  *nameHold
	since time.Time
}

type waiter struct {
	identifier Identifier
	seen       *instanceSet
	push       func(Device)
	cancel     func()
}

// notify delivers a device the waiter has not seen and selects. Mirrors
// matter.js 2fc8945be CommissionableMdnsScanner.ts:187-193.
func (w *waiter) notify(d *Device) {
	if w.identifier.matches(d) && w.seen.add(d.InstanceID) {
		w.push(d.clone())
	}
}

// maxSeenInstances is how many instance ids a search keeps to deliver
// each device once. Past it the id seen longest ago is forgotten, so a
// search a sender feeds ever-new matching instances does not grow for its
// length; a forgotten device announced again is delivered again. The
// cache holds no more records than this (maxCachedRecords), and a device
// takes several, so every device the cache can hold at one time stays
// remembered. This module's own bound.
const maxSeenInstances = maxCachedRecords

// instanceSet is the instance ids a search has delivered, at most
// maxSeenInstances, the oldest forgotten first.
type instanceSet struct {
	ids   map[string]struct{}
	order []string // a ring of the ids in the order added once full
	next  int      // the ring's oldest entry once full
}

func newInstanceSet() *instanceSet { return &instanceSet{ids: map[string]struct{}{}} }

// add records id and reports whether it was not recorded yet.
func (s *instanceSet) add(id string) bool {
	if _, ok := s.ids[id]; ok {
		return false
	}
	if len(s.order) < maxSeenInstances {
		s.order = append(s.order, id)
	} else {
		delete(s.ids, s.order[s.next])
		s.order[s.next] = id
		s.next = (s.next + 1) % maxSeenInstances
	}
	s.ids[id] = struct{}{}
	return true
}

func (s *instanceSet) len() int { return len(s.ids) }

// Scanner finds commissionable nodes by DNS-SD, matter.js
// CommissionableMdnsScanner
// (packages/protocol/src/mdns/CommissionableMdnsScanner.ts). It admits the
// `_matterc._udp` and `_matterd._udp` records to the cache, follows PTRs
// to instance names, builds a [Device] once an instance's TXT carries a
// valid D and CM, and reports it once it has an address.
type Scanner struct {
	names *Names

	filter   *ingressFilter
	unlisten func()
	// instances are those followed or asked for, by lower-cased name: the
	// devices in the order they became one. asked are the ones asked for.
	instances    *omap[string, *instance]
	asked        map[*instance]question
	waiters      []*waiter
	cleanupTimer *timer
	closed       bool
}

// NewScanner returns a scanner on names. Close it when done.
func NewScanner(names *Names) *Scanner {
	s := &Scanner{names: names, instances: newOmap[string, *instance](), asked: map[*instance]question{}}
	names.turn(s.start)
	return s
}

// start. Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:91-114.
func (s *Scanner) start() {
	s.filter = s.names.addFilter(isCommissionableRecord)
	s.unlisten = s.names.discovered.Add(s.onDiscovered)
	s.armCleanup()
}

// isCommissionableRecord is the scanner's ingress filter: the
// `_matterc._udp.local` and `_matterd._udp.local` service names and every
// name under them. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:94-102.
func isCommissionableRecord(r *Record) bool {
	return isCommissionableName(r.Name)
}

func isCommissionableName(name string) bool {
	lower := strings.ToLower(name)
	return lower == commissionableServiceQName || strings.HasSuffix(lower, "."+commissionableServiceQName) ||
		lower == commissionerServiceQName || strings.HasSuffix(lower, "."+commissionerServiceQName)
}

func (s *Scanner) armCleanup() {
	s.cleanupTimer = s.names.after(speculativeCleanupInterval, func() {
		s.pruneAsked()
		s.armCleanup()
	})
}

// maxQueuedDeliveries is how many devices a search's delivery queue holds
// while its found has not taken them — found may wait, for a Prepare slot
// of a discovery session, while the cache keeps delivering. Past it the
// oldest queued device is dropped and the drop logged. It equals
// maxSeenInstances: a device is queued as the waiter records its instance,
// so a full queue holds the last maxSeenInstances instances recorded, the
// device an overflow drops is the one the waiter forgets at the same push,
// and its next announcement is delivered again. This module's own bound.
const maxQueuedDeliveries = maxSeenInstances

// deliveryQueue hands devices from the cache's turns to a search's goroutine.
type deliveryQueue struct {
	// mu guards items and dropped; it is taken with the cache's lock held
	// and holds nothing else.
	mu    sync.Mutex
	items []Device
	// dropped counts the devices the bound dropped since the last drain.
	dropped int
	signal  chan struct{}
	// logger receives the drops; nil logs nothing.
	logger *slog.Logger
}

func (q *deliveryQueue) push(d Device) {
	q.mu.Lock()
	if len(q.items) >= maxQueuedDeliveries {
		q.items[0] = Device{}
		q.items = q.items[1:]
		q.dropped++
	}
	q.items = append(q.items, d)
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

func (q *deliveryQueue) drain() []Device {
	q.mu.Lock()
	out, dropped := q.items, q.dropped
	q.items, q.dropped = nil, 0
	q.mu.Unlock()
	if dropped > 0 && q.logger != nil {
		q.logger.Warn("matter.discovery.deliveries_dropped", slog.Int("dropped", dropped),
			slog.String("reason", "a search queues at most "+strconv.Itoa(maxQueuedDeliveries)+" devices its callback has not taken; the oldest were dropped"))
	}
	return out
}

// FindCommissionable searches for the nodes id selects until ctx ends or
// [Scanner.Cancel] cancels the search, calling found (when not nil) for
// each node once, and returns every node it found. It first reports the
// cached matches that have an address; if found cancels the search there,
// no query is sent. Then it queries the network — `_matterc._udp.local`
// and the identifier's subtype or instance name, retrying at most every
// [CommissioningRetryInterval]. found runs on the caller's goroutine. The
// error is [ErrClosed] when the cache closes, nil otherwise. Mirrors
// matter.js 2fc8945be CommissionableMdnsScanner.ts:164-255
// (findCommissionableDevicesContinuously). found gets ctx without its
// cancellation: a notification, which the search's own ctx keeps
// governing.
func (s *Scanner) FindCommissionable(ctx context.Context, id Identifier, found func(ctx context.Context, d Device)) ([]Device, error) {
	if found == nil {
		return s.find(ctx, id, nil, true)
	}
	fctx := context.WithoutCancel(ctx)
	return s.find(ctx, id, func(d Device) { found(fctx, d) }, true)
}

// find is [Scanner.FindCommissionable]; with keep false it returns no
// device, keeping none of those it delivers to found — the search of
// [IPTransport], which runs until it is stopped and needs only found.
func (s *Scanner) find(ctx context.Context, id Identifier, found func(Device), keep bool) ([]Device, error) {
	q := &deliveryQueue{signal: make(chan struct{}, 1), logger: s.names.logger}
	cancelled := make(chan struct{})
	var once sync.Once
	w := &waiter{identifier: id, seen: newInstanceSet(), push: q.push, cancel: func() { once.Do(func() { close(cancelled) }) }}
	result := []Device{}
	deliver := func() {
		items := q.drain()
		for i := range items {
			if keep {
				result = append(result, items[i])
			}
			if found != nil {
				found(items[i])
			}
		}
	}
	removeWaiter := func() { s.names.turn(func() { s.removeWaiter(w) }) }

	invokedCached := false
	//nolint:contextcheck // a turn is ctx-free; a status resolution it may start runs on the cache's own context
	if !s.names.turn(func() { invokedCached = s.register(w) }) {
		return result, ErrClosed
	}
	deliver()
	if invokedCached {
		select {
		case <-cancelled:
			removeWaiter()
			return result, nil
		case <-ctx.Done():
			removeWaiter()
			return result, nil
		default:
		}
	}

	var stop func()
	if !s.names.turn(func() { stop = s.startDiscovery(id) }) {
		return result, ErrClosed
	}
	var err error
wait:
	for {
		select {
		case <-q.signal:
			deliver()
		case <-ctx.Done():
			break wait
		case <-cancelled:
			break wait
		case <-s.names.done:
			err = ErrClosed
			break wait
		}
	}
	s.names.turn(func() {
		stop()
		s.removeWaiter(w)
	})
	deliver()
	return result, err
}

// Discovered returns the cached nodes id selects that have an address,
// without querying; none on a closed cache. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:257-261.
func (s *Scanner) Discovered(id Identifier) []Device {
	if !s.names.open() {
		return nil
	}
	defer s.names.mu.Unlock()
	var out []Device
	for _, in := range s.devices() {
		d := in.refresh()
		if id.matches(d) && len(d.Addresses) > 0 {
			out = append(out, d.clone())
		}
	}
	return out
}

// Cancel ends every running search for id; each returns what it found.
// Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:263-269.
func (s *Scanner) Cancel(id Identifier) {
	s.names.turn(func() {
		for _, w := range s.waiters {
			if w.identifier == id {
				w.cancel()
			}
		}
	})
}

// Close ends every search, stops the speculative queries, withdraws the
// scanner's ingress filter and releases its services. Mirrors matter.js
// 2fc8945be CommissionableMdnsScanner.ts:116-137.
func (s *Scanner) Close() { s.names.turn(s.close) }

// The functions below run in a turn: the caller holds [Names]'s mu.

// register adds the waiter after picking up the names discovered before
// the scanner subscribed, and reports the cached matches; it reports
// whether any was delivered. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:170-215.
func (s *Scanner) register(w *waiter) bool {
	for _, nm := range s.names.discoveredNames() {
		s.onDiscovered(nm)
	}
	s.waiters = append(s.waiters, w)
	invoked := false
	for _, in := range s.devices() {
		d := in.refresh()
		if !w.identifier.matches(d) {
			continue
		}
		if len(d.Addresses) > 0 {
			w.seen.add(d.InstanceID)
			w.push(d.clone())
			invoked = true
		} else {
			// The cached A/AAAA expired since the node's last
			// announcement: ask again and deliver when they come.
			s.solicitAndArmAddresses(in)
		}
	}
	return invoked
}

func (s *Scanner) removeWaiter(w *waiter) {
	s.waiters = slices.DeleteFunc(s.waiters, func(x *waiter) bool { return x == w })
}

// startDiscovery queries the identifier's names for PTRs with the
// commissioning retry cap and returns the function that stops it. Mirrors
// matter.js 2fc8945be CommissionableMdnsScanner.ts:453-466.
func (s *Scanner) startDiscovery(id Identifier) func() {
	qnames := queryQNames(id)
	running := make([]*discovery, 0, len(qnames))
	for _, qname := range qnames {
		running = append(running, s.names.solicitor.discover(
			&solicitation{name: s.names.get(qname), types: []mdns.DNSType{mdns.DNSTypePTR}},
			fabricclock.RetrySchedule{MaximumInterval: CommissioningRetryInterval},
		))
	}
	return func() {
		for _, d := range running {
			d.leave()
		}
	}
}

func (s *Scanner) close() {
	s.closed = true
	for _, w := range s.waiters {
		w.cancel()
	}
	s.cleanupTimer.stop()
	s.names.deleteFilter(s.filter)
	s.unlisten()
	for _, in := range s.instances.values() {
		s.endAsking(in)
		s.unfollow(in)
	}
}

// devices are the instances that are a device.
func (s *Scanner) devices() []*instance {
	return slices.DeleteFunc(s.instances.values(), func(in *instance) bool { return in.device == nil })
}

// instance is the one of nm, a new one when the scanner has none.
func (s *Scanner) instance(nm *Name) *instance {
	key := strings.ToLower(nm.qname)
	in, ok := s.instances.get(key)
	if !ok {
		in = &instance{key: key, name: nm}
		s.instances.set(key, in)
	}
	return in
}

// dropUnused takes an instance that is neither asked for nor followed out of
// the table.
func (s *Scanner) dropUnused(in *instance) {
	if _, asked := s.asked[in]; !asked && in.service == nil {
		s.instances.del(in.key)
	}
}

// ask queries for types of an instance until endAsking.
func (s *Scanner) ask(in *instance, types []mdns.DNSType) {
	s.asked[in] = question{
		held: in.name.keep(),
		query: s.names.solicitor.discover(
			&solicitation{name: in.name, types: types},
			fabricclock.RetrySchedule{MaximumInterval: CommissioningRetryInterval},
		),
		since: s.names.clock.Now(),
	}
}

func (s *Scanner) endAsking(in *instance) {
	q, asked := s.asked[in]
	if !asked {
		return
	}
	q.query.leave()
	q.held.release()
	delete(s.asked, in)
	s.dropUnused(in)
}

// unfollow ends the following of an instance and forgets its device.
func (s *Scanner) unfollow(in *instance) {
	if in.service == nil {
		return
	}
	in.following.release()
	if in.stopWaiting != nil {
		in.stopWaiting()
	}
	in.service.close()
	in.service, in.following, in.device, in.stopWaiting = nil, nil, nil, nil
	s.dropUnused(in)
}

// pruneAsked ends the questions that have run for an hour. Mirrors matter.js
// 2fc8945be CommissionableMdnsScanner.ts:139-152.
func (s *Scanner) pruneAsked() {
	cutoff := s.names.clock.Now().Add(-speculativeTargetTTL)
	for _, in := range s.instances.values() {
		if q, asked := s.asked[in]; asked && !q.since.After(cutoff) {
			s.endAsking(in)
		}
	}
}

// onDiscovered follows a service-type name's PTRs to instance names,
// soliciting a target's missing SRV/TXT, and starts tracking an instance
// name. Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:271-376.
func (s *Scanner) onDiscovered(nm *Name) {
	if s.closed || !isCommissionableName(nm.qname) {
		return
	}
	lower := strings.ToLower(nm.qname)
	if strings.HasPrefix(lower, "_") {
		s.followPointers(nm)
		return
	}

	in := s.instance(nm)
	s.follow(in) // before the question ends: an instance has one or the other
	s.endAsking(in)
}

// follow follows an instance whose name has records, and is done for one it
// follows already. matter.js (CommissionableMdnsScanner.ts:344-376) opens a
// further view and observer of one that still waits for its TXT with every
// search (:172-174) and never releases the earlier ones once the TXT arrives —
// see notes/parity/by_design.md BD-Matter-ScannerPendingObserverOnce.
func (s *Scanner) follow(in *instance) {
	if in.service != nil {
		return
	}
	// The view first: it hears of a change before the instance does, which
	// reads the addresses from it.
	in.service = newService(s.names, in.name.qname, false)
	in.following = in.name.observe(func(ch Changes) { s.changed(in, ch) })
	if s.becomeDevice(in) {
		return
	}
	// Ask for what is missing now rather than at the next PTR retry.
	types := []mdns.DNSType{mdns.DNSTypeSRV, mdns.DNSTypeTXT}
	for _, r := range in.name.records.values() {
		if r.Type == mdns.DNSTypeSRV {
			types = []mdns.DNSType{mdns.DNSTypeTXT}
			break
		}
	}
	s.names.solicitor.solicit(&solicitation{name: in.name, types: types})
}

// changed is a change of a followed instance's records: its last one gone, the
// TXT a device waited for, or another TXT than the device's.
func (s *Scanner) changed(in *instance, ch Changes) {
	switch {
	case in.service == nil:
	case !in.name.isDiscovered():
		s.unfollow(in)
	case in.device == nil:
		s.becomeDevice(in)
	case touchesTXT(ch):
		s.followTXT(in)
	}
}

// followPointers solicits the SRV/TXT a PTR target lacks, at most
// speculativeTargetMax targets at a time. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:280-338.
//
// A target not yet in the cache is created only once it is solicited:
// a name created and then skipped at the bound would hold no record, no
// observer and no solicitation, and nothing would delete it, so a flood
// of PTRs to fresh instance names would grow the cache's names outside
// maxCachedRecords.
func (s *Scanner) followPointers(nm *Name) {
	for _, r := range nm.records.values() {
		if r.Type != mdns.DNSTypePTR || strings.HasPrefix(r.PTR, "_") {
			continue
		}
		target := s.names.maybeGet(r.PTR)
		hasSRV, hasTXT := false, false
		if target != nil {
			for _, tr := range target.records.values() {
				switch tr.Type {
				case mdns.DNSTypeSRV:
					hasSRV = true
				case mdns.DNSTypeTXT:
					hasTXT = true
				default:
				}
			}
		}
		var types []mdns.DNSType
		if !hasSRV {
			types = append(types, mdns.DNSTypeSRV)
		}
		if !hasTXT {
			types = append(types, mdns.DNSTypeTXT)
		}
		if len(types) == 0 {
			continue
		}
		key := strings.ToLower(r.PTR)
		in, _ := s.instances.get(key)
		if _, asked := s.asked[in]; asked || len(s.asked) >= speculativeTargetMax {
			continue
		}
		if target == nil {
			target = s.names.get(r.PTR)
		}
		s.ask(s.instance(target), types)
	}
}

// becomeDevice builds the device of a followed instance, if its records make
// one, and delivers it once it has an address. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:378-404.
func (s *Scanner) becomeDevice(in *instance) bool {
	d, ok := buildDevice(in.name)
	if !ok {
		return false
	}
	in.device = &d
	// At the table's end: a search meets the devices in the order they became
	// one.
	s.instances.del(in.key)
	s.instances.set(in.key, in)
	if !s.deliverIfResolved(in) {
		s.solicitAndArmAddresses(in)
	}
	return true
}

// touchesTXT reports whether a change installed or removed a TXT record.
func touchesTXT(ch Changes) bool {
	for _, rs := range [][]*Record{ch.Updated, ch.Deleted} {
		for _, r := range rs {
			if r.Type == mdns.DNSTypeTXT {
				return true
			}
		}
	}
	return false
}

// followTXT rebuilds a cached device whose TXT record changed and, when
// its parameters moved, replaces the cached device and delivers it to the
// waiters it now matches; each waiter still gets an instance once
// ([waiter.notify]), so a search that already received the instance is
// not handed the updated device. A TXT that no longer yields a
// commissionable device leaves the cached device as it was. The addresses
// and the hostname are re-read at delivery, as before ([instance.refresh]).
//
// Ahead of matter.js: its scanner returns for a cached instance
// (CommissionableMdnsScanner.ts:343-345 at 2fc8945be), builds the device
// only until it is first cached (:351, :369), and restamps only the addresses and the hostname
// (:524-530), so a cached device keeps the D and CM it was first seen
// with. A node that keeps its instance name across commissioning windows
// — go-fabric's node through v0.32.0, by design
// (notes/parity/by_design.md BD-Matter-mDNS-InstanceIDReuse) — must still
// be found by the discriminator of its new window (go-fabric#669,
// notes/parity/by_design.md BD-Matter-ScannerFollowsTXT).
func (s *Scanner) followTXT(in *instance) {
	d, ok := buildDevice(in.name)
	if !ok || sameTXT(in.device, &d) {
		return
	}
	in.device = &d
	if !s.deliverIfResolved(in) {
		s.solicitAndArmAddresses(in)
	}
}

// sameTXT reports whether two devices of one instance carry the same TXT
// parameters.
func sameTXT(a, b *Device) bool {
	return a.D == b.D && a.CM == b.CM && reflect.DeepEqual(a.TXTData, b.TXTData)
}

// AddressChanges streams the addresses of the cached device with instanceID,
// as [Service.AddressChanges] does, and asks for the A and AAAA records of its
// hosts on [DefaultRetries] until ctx ends: a device is handed out with its
// first address, and the others may still be missing. The channel is closed at
// once for a device the scanner does not have.
//
// Ahead of matter.js, which hands a device out once, with the addresses it
// has then (CommissionableMdnsScanner.ts:442-451, the waiter's seen
// :187-193, at 2fc8945be); see
// notes/parity/by_design.md BD-Matter-Commissioner-LateAddresses.
func (s *Scanner) AddressChanges(ctx context.Context, instanceID string) <-chan AddressChange {
	var service *Service
	var asking []*discovery
	s.names.turn(func() {
		for _, in := range s.devices() {
			if !strings.EqualFold(in.device.InstanceID, instanceID) {
				continue
			}
			service = in.service
			hosts := service.targetNames()
			for _, host := range hosts[:min(len(hosts), maxHostDiscoveries)] {
				asking = append(asking, s.names.solicitor.discover(
					&solicitation{name: host, types: []mdns.DNSType{mdns.DNSTypeA, mdns.DNSTypeAAAA}}, fabricclock.RetrySchedule{}))
			}
			return
		}
	})
	if service == nil {
		none := make(chan AddressChange)
		close(none)
		return none
	}
	context.AfterFunc(ctx, func() {
		s.names.turn(func() {
			for _, d := range asking {
				d.leave()
			}
		})
	})
	return service.AddressChanges(ctx)
}

// solicitAndArmAddresses asks for the A/AAAA of every SRV target and
// delivers the device once an address arrives; arming is idempotent.
// Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:413-440.
func (s *Scanner) solicitAndArmAddresses(in *instance) {
	for _, r := range in.name.records.values() {
		if r.Type != mdns.DNSTypeSRV {
			continue
		}
		s.names.solicitor.solicit(&solicitation{name: s.names.get(r.SRV.Target), types: []mdns.DNSType{mdns.DNSTypeA, mdns.DNSTypeAAAA}})
	}
	if in.stopWaiting != nil {
		return
	}
	in.stopWaiting = in.service.onChanged(func() {
		if s.deliverIfResolved(in) {
			in.stopWaiting()
			in.stopWaiting = nil
		}
	})
}

// deliverIfResolved hands the device to every waiter once it has an
// address. Mirrors matter.js 2fc8945be CommissionableMdnsScanner.ts:442-451.
func (s *Scanner) deliverIfResolved(in *instance) bool {
	d := in.refresh()
	if len(d.Addresses) == 0 {
		return false
	}
	for _, w := range slices.Clone(s.waiters) {
		w.notify(d)
	}
	return true
}

// refresh re-reads the addresses and the hostname, which may change after
// the device was cached. Mirrors matter.js 2fc8945be
// CommissionableMdnsScanner.ts:524-530.
func (in *instance) refresh() *Device {
	in.device.Addresses = in.service.orderedAddresses()
	in.device.Hostname = hostnameOf(in.name)
	return in.device
}
