// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/icd/IcdClient.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/tlv"
)

// The IcdManagement ids the node's image watch reads.
const (
	icdmanagementClusterID         = icddef.ClusterID
	icdmanagementAttrOperatingMode = icddef.AttrOperatingMode
)

// MinLITSpecificationVersion is 1.4.0 as BasicInformation
// SpecificationVersion encodes it (0xMMmmpprr); a peer of an older revision
// is taken for a SIT device whatever it says of LIT. IcdClient.ts:961
// (MIN_LIT_SPECIFICATION_VERSION).
const MinLITSpecificationVersion uint32 = 0x0104_0000

// The ICD client's registration — matter.js IcdClient.State's nonvolatile
// fields (IcdClient.ts:1039-1087) — is two of the node's entries: the
// Check-In key and the pending key in the secret [entryICDKeys], the
// counters, the subject and the client type in [entryICD].
const (
	icdFieldKey              uint32 = 0
	icdFieldPendingKey       uint32 = 1
	icdFieldCounterStart     uint32 = 2
	icdFieldLastOffset       uint32 = 3
	icdFieldMonitoredSubject uint32 = 4
	icdFieldClientType       uint32 = 5
)

// ICDRegistration is what we hold of our entry on an ICD peer: Key encrypts
// its Check-Ins, PendingKey the later ones if the peer took a refresh whose
// answer we lack; CounterStart and LastOffset tell a new Check-In from an old
// one; MonitoredSubject and ClientType are as registered. IcdClient.State
// (IcdClient.ts:1039-1087).
type ICDRegistration struct {
	Key              []byte
	PendingKey       []byte
	CounterStart     uint32
	LastOffset       uint32
	MonitoredSubject uint64
	ClientType       icddef.ClientTypeEnum
}

func (r ICDRegistration) clone() ICDRegistration {
	r.Key, r.PendingKey = bytes.Clone(r.Key), bytes.Clone(r.PendingKey)
	return r
}

func (r *ICDRegistration) encode() (entryFields, error) {
	out := entryFields{icdFieldKey: nil, icdFieldPendingKey: nil, icdFieldCounterStart: nil, icdFieldLastOffset: nil, icdFieldMonitoredSubject: nil, icdFieldClientType: nil}
	if r == nil {
		return out, nil
	}
	put := func(id uint32, f func(e *tlv.Encoder)) error {
		e := tlv.NewEncoder()
		f(e)
		b, err := e.Bytes()
		out[id] = b
		return err
	}
	errs := []error{
		put(icdFieldKey, func(e *tlv.Encoder) { e.PutOctets(tlv.AnonymousTag(), r.Key) }),
		put(icdFieldCounterStart, func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), uint64(r.CounterStart)) }),
		put(icdFieldLastOffset, func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), uint64(r.LastOffset)) }),
		put(icdFieldMonitoredSubject, func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), r.MonitoredSubject) }),
		put(icdFieldClientType, func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), uint64(r.ClientType)) }),
	}
	if r.PendingKey != nil {
		errs = append(errs, put(icdFieldPendingKey, func(e *tlv.Encoder) { e.PutOctets(tlv.AnonymousTag(), r.PendingKey) }))
	}
	return out, errors.Join(errs...)
}

func decodeICDRegistration(values entryFields) (*ICDRegistration, error) {
	if values[icdFieldKey] == nil {
		return nil, nil
	}
	var r ICDRegistration
	for id, b := range values {
		if b == nil {
			continue
		}
		n, err := decodeValue(b)
		if err != nil {
			return nil, fmt.Errorf("icd field %d: %w", id, err)
		}
		switch id {
		case icdFieldKey:
			r.Key, err = spec.DecodeBytes(n)
		case icdFieldPendingKey:
			r.PendingKey, err = spec.DecodeBytes(n)
		case icdFieldCounterStart:
			r.CounterStart, err = spec.DecodeUint[uint32](32)(n)
		case icdFieldLastOffset:
			r.LastOffset, err = spec.DecodeUint[uint32](32)(n)
		case icdFieldMonitoredSubject:
			r.MonitoredSubject, err = spec.DecodeUint[uint64](64)(n)
		case icdFieldClientType:
			r.ClientType, err = spec.DecodeUint[icddef.ClientTypeEnum](8)(n)
		}
		if err != nil {
			return nil, fmt.Errorf("icd field %d: %w", id, err)
		}
	}
	return &r, nil
}

// ICDRegisterOptions configures [ICDClient.Register] (IcdClient.ts:994-999).
type ICDRegisterOptions struct {
	// MonitoredSubject is the subject the peer monitors for us, a node id or
	// a CASE Authenticated Tag; 0, which is neither, is our own operational
	// node id. connectedhomeip stores no registration with the subject 0
	// (src/app/icd/server/ICDMonitoringTable.cpp:266 at 043d5633).
	MonitoredSubject uint64
	// ClientType is Permanent (the zero value) or Ephemeral.
	ClientType icddef.ClientTypeEnum
	// AllowMultiAdmin registers despite other administrators.
	AllowMultiAdmin bool
	// IgnoredVendors are the administrators the single-admin guard does
	// not count; nil is [TrustedEcosystemVendors].
	IgnoredVendors []datatype.VendorID
}

// ICDCheckIn is an accepted Check-In (IcdClient.ts:1115-1117, checkedIn).
type ICDCheckIn struct {
	Counter             uint32
	ActiveModeThreshold uint16
}

// icdOpKind is an operation's kind (IcdClient.ts:980-991).
type icdOpKind uint8

const (
	icdRegistering icdOpKind = iota
	icdRefreshing
	icdUnregistering
	icdForgetting
)

func (k icdOpKind) String() string {
	return [...]string{"registering", "refreshing", "unregistering", "forgetting"}[k]
}

// takesOver reports whether a new operation of kind k ends the running one
// instead of being refused. A registration and a refresh end none; an
// Unregister ends either of them, and a Forget also an Unregister before its
// clear. Mirrors IcdClient.ts:947-952 (TAKES_OVER).
func (k icdOpKind) takesOver(running icdOpKind) bool {
	switch k {
	case icdUnregistering:
		return running == icdRegistering || running == icdRefreshing
	case icdForgetting:
		return running != icdForgetting
	case icdRegistering, icdRefreshing:
	}
	return false
}

// icdOperation is the one registration, refresh or teardown in flight.
type icdOperation struct {
	kind   icdOpKind
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	opts   *ICDRegisterOptions
	// The rest is guarded by the client's mu. committed is set where the
	// operation is let change the registration ([ICDClient.commit]).
	committed bool
	// Of an unregistration: callers are the calls that wait for it, and
	// awake is closed once one of them found the peer within reach.
	callers int
	awake   chan struct{}
	isAwake bool
}

// icdEnv is what the registry gives a node's ICD client.
type icdEnv struct {
	// table is the fabric's ICD peer table.
	table func(fabricIndex datatype.FabricIndex) *icd.PeerTable
	// ownNodeID is our node id on the fabric.
	ownNodeID func(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool)
}

// ICDClient handles a node that may sleep, an ICD: it makes the peer send
// Check-Ins to us and takes them, renews the key they are encrypted with, and
// tells the interactions and the default subscription of the node when a LIT
// peer can be reached. On a peer that runs as LIT it registers by itself once
// the subscription is up. A registry's node has one; it is safe for
// concurrent use.
//
// Mirrors matter.js packages/node/src/behavior/system/icd/IcdClient.ts:55-935
// (IcdClient). Where matter.js commits in a transaction per operation, one
// lock (commitMu) puts the commits in a row here, and an operation that lost
// the registration to another one commits nothing (IcdClient.ts:356-372).
type ICDClient struct {
	n   *Node
	env icdEnv
	log *slog.Logger

	// commitMu is matter.js's ICD state lock: every change of the stored
	// registration and of the receive path holds it, and adds its store
	// write under it, so what is stored, what is in memory and what the
	// fabric's table holds change in one order. It is never held across the
	// store, the network or a listener.
	commitMu sync.Mutex

	// mu guards the fields below. It is never held across the network, the
	// peer table, a wakefulness or a callback.
	mu              sync.Mutex
	reg             *ICDRegistration
	lastCheckInAt   time.Time
	available       bool
	op              *icdOperation
	autoRegistering bool
	autoPending     bool
	fed             *PeerAddress
	unwatch         []func()
	// hearing is set while heard has work that has not begun.
	hearing atomic.Bool
	// on are the client's observers (OnCheckIn …).
	on icdObservers
	// announce carries the registration events of the commits, added under
	// commitMu and told once it is released, those of two commits in the
	// order of the commits: a listener finds the state its event is about
	// (IcdClient.ts:100-101).
	announce outbox.Queue
	// closed is set by close before it cancels and waits: an operation or
	// an automatic registration starts only while it is unset, and adds to
	// work under mu, so close's Wait never races an Add and no work
	// outlives close. reopen clears it, with a new ctx.
	closed bool
	// deleted is set while the registry deletes the node, and after it.
	deleted bool
	ctx     context.Context
	cancel  context.CancelFunc
	work    sync.WaitGroup
}

// icdObservers are an ICD client's observers, one list per event.
type icdObservers struct {
	checkedIn                 observe.Listeners[event[ICDCheckIn]]
	registered, unregistered  observe.Listeners[event[struct{}]]
	keyRefreshed, checkInMiss observe.Listeners[event[struct{}]]
	availableChanged          observe.Listeners[event[bool]]
}

// icdListenerFailed is the log message of a panicking ICD observer.
const icdListenerFailed = "matter.controller.client.icd_listener_failed"

func newICDClient(n *Node, env icdEnv) *ICDClient {
	c := &ICDClient{n: n, env: env, log: n.log}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	return c
}

// peerFed is the sustained subscription's feed signal: the start of a
// peer's registration on our fabric of the peer (IcdClient.ts, the
// ClientNodeInteraction.ts:178 icdPeerFed).
func (c *ICDClient) peerFed(fn func(peerNodeID datatype.NodeID)) func() {
	addr, ok := c.n.PeerAddress()
	if !ok {
		return func() {}
	}
	t := c.env.table(addr.FabricIndex)
	if t == nil {
		return func() {}
	}
	return t.OnPeerFed(fn)
}

// hold holds an interaction ctx carries with a sleeping LIT peer until it
// wakes — matter.js ClientNodeInteraction.#holdUntilAwake
// (ClientNodeInteraction.ts:333-346): the default timeout the time to the
// peer's next Check-In, WithICDAwaitTimeout's override. This module's:
// none for the ICD client's own interactions.
func (c *ICDClient) hold(ctx context.Context) error {
	w := c.Wakefulness()
	a, _ := ctx.Value(icdAwaitKey{}).(icdAwait)
	if w == nil || a.skip {
		return nil
	}
	addr, _ := c.n.PeerAddress()
	return HoldUntilICDPeerAwake(ctx, w, addr, a.timeout, c.log)
}

// icdHold tells whether an interaction under ctx is held for the LIT peer of
// w, which is awaited, and for how long at most.
func icdHold(ctx context.Context, w *icd.PeerWakefulness) (timeout time.Duration, held bool) {
	a, _ := ctx.Value(icdAwaitKey{}).(icdAwait)
	if a.skip || w.Awake() {
		return 0, false
	}
	if a.timeout > 0 {
		return a.timeout, true
	}
	return w.NextCheckInWithin(), true
}

// ICD is the node's ICD client; nil for a node no [Registry] holds.
func (n *Node) ICD() *ICDClient { return n.icd }

// load restores the stored registration (IcdClient State, nonvolatile).
func (c *ICDClient) load(values entryFields) error {
	reg, err := decodeICDRegistration(values)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.reg = reg
	c.mu.Unlock()
	return nil
}

// Registration returns the stored registration; ok is false while the
// controller is not registered.
func (c *ICDClient) Registration() (ICDRegistration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reg == nil {
		return ICDRegistration{}, false
	}
	return c.reg.clone(), true
}

// Registered reports a stored registration (IcdClient.ts:63-65, isRegistered).
func (c *ICDClient) Registered() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reg != nil
}

// LastCheckInAt is the time the last accepted Check-In arrived; ok is
// false before one, and after the registration was cleared.
func (c *ICDClient) LastCheckInAt() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastCheckInAt, !c.lastCheckInAt.IsZero()
}

// Available reports whether the peer is within reach: always for a non-LIT
// peer, for a LIT one while we hold a subscription or are not past its
// Check-In deadline (IcdClient.ts:1095-1100).
func (c *ICDClient) Available() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.available
}

// PeerSupportsLIT is [Node.LITSupported] (IcdClient.ts:68-70).
func (c *ICDClient) PeerSupportsLIT() bool { return c.n.LITSupported() }

// Awake reports whether an interaction would go out at once; only a
// registered LIT peer can answer no (IcdClient.ts:75-77).
func (c *ICDClient) Awake() bool {
	if w := c.Wakefulness(); w != nil {
		return w.Awake()
	}
	return true
}

// NextExpectedCheckIn is when a registered LIT peer is overdue. ok is false
// when no Check-In is due from it, as under a subscription
// (IcdClient.ts:83-87).
func (c *ICDClient) NextExpectedCheckIn() (time.Time, bool) {
	if w := c.Wakefulness(); w != nil {
		return w.NextCheckInDue()
	}
	return time.Time{}, false
}

// Wakefulness follows the sleep of the peer we registered with; nil without a
// registration (IcdClient.ts:300-303).
func (c *ICDClient) Wakefulness() *icd.PeerWakefulness {
	c.mu.Lock()
	fed := c.fed
	c.mu.Unlock()
	if fed == nil {
		return nil
	}
	t := c.env.table(fed.FabricIndex)
	if t == nil {
		return nil
	}
	return t.WakefulnessFor(fed.NodeID)
}

// Observer registrations; each returns the function that removes it, and
// the observers of an event run in registration order, a panic in one
// logged and the others run (ADR 0025 principle 8). Each observer gets
// the node's handler base as ctx ([Node]'s observers): a Check-In and a
// missed one are incoming traffic, and a registration, an unregistration
// or a key refresh is announced after the operation that stored it
// committed, so no operation's cancellation reaches the observer.

// OnCheckIn registers fn for every accepted Check-In.
func (c *ICDClient) OnCheckIn(fn func(ctx context.Context, in ICDCheckIn)) (stop func()) {
	return own(&c.on.checkedIn, fn)
}

// OnRegistered registers fn for every stored registration.
func (c *ICDClient) OnRegistered(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&c.on.registered, fn)
}

// OnUnregistered registers fn for every cleared registration (Unregister,
// Forget, decommission).
func (c *ICDClient) OnUnregistered(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&c.on.unregistered, fn)
}

// OnKeyRefreshed registers fn for every stored key refresh.
func (c *ICDClient) OnKeyRefreshed(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&c.on.keyRefreshed, fn)
}

// OnCheckInMissed registers fn for every missed Check-In of a registered
// LIT peer (IcdClient.ts:812-814).
func (c *ICDClient) OnCheckInMissed(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&c.on.checkInMiss, fn)
}

// OnAvailableChanged registers fn for every change of Available.
func (c *ICDClient) OnAvailableChanged(fn func(ctx context.Context, available bool)) (stop func()) {
	return own(&c.on.availableChanged, fn)
}

// emitSignal tells the observers of a value-less event.
func (c *ICDClient) emitSignal(l *observe.Listeners[event[struct{}]], name string) {
	l.Emit(c.log, icdListenerFailed, name, event[struct{}]{ctx: c.n.values()})
}

// LITSupported is matter.js IcdClient.litSupported (IcdClient.ts:967-974):
// the peer's IcdManagement has LongIdleTimeSupport and its BasicInformation
// reports specification 1.4.0 or later.
func (n *Node) LITSupported() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.litSupportedLocked()
}

func (n *Node) litSupportedLocked() bool {
	ic := readyCluster(n.s.root, icddef.ClusterID)
	if ic == nil || ic.injected.featureMap&uint32(icddef.FeatureLongIdleTimeSupport) == 0 {
		return false
	}
	bi := readyCluster(n.s.root, basicinformation.ClusterID)
	if bi == nil {
		return false
	}
	v, ok := uintOf(bi, basicinformation.AttrSpecificationVersion)
	return ok && v >= uint64(MinLITSpecificationVersion)
}

// icdImage is the image's IcdManagement: present, its FeatureMap and the
// attributes the client reads.
type icdImage struct {
	present  bool
	features icddef.Feature
	mode     *uint64
	timings  icd.Timings
}

func (n *Node) icdImage() icdImage {
	n.mu.RLock()
	defer n.mu.RUnlock()
	ic := readyCluster(n.s.root, icddef.ClusterID)
	out := icdImage{timings: icd.DefaultTimings}
	if ic == nil {
		return out
	}
	out.present, out.features = true, icddef.Feature(ic.injected.featureMap)
	if v, ok := uintOf(ic, icddef.AttrOperatingMode); ok {
		out.mode = &v
	}
	// IcdClient.ts:768-783: the peer's timings, the schedule's defaults for
	// what the image lacks.
	// A value beyond the attribute's type is absent (uintWithin): the
	// schedule's default stands.
	if v, ok := uintWithin(ic, icddef.AttrActiveModeThreshold, math.MaxUint16); ok {
		out.timings.ActiveModeThreshold = time.Duration(v) * time.Millisecond //nolint:gosec // uintWithin bounds it to the attribute's uint16
	}
	if v, ok := uintWithin(ic, icddef.AttrActiveModeDuration, math.MaxUint32); ok {
		out.timings.ActiveModeDuration = time.Duration(v) * time.Millisecond //nolint:gosec // uintWithin bounds it to the attribute's uint32
	}
	if v, ok := uintWithin(ic, icddef.AttrIdleModeDuration, math.MaxUint32); ok {
		out.timings.IdleModeDuration = time.Duration(v) * time.Second //nolint:gosec // uintWithin bounds it to the attribute's uint32
	}
	return out
}

// litOperating is #peerIsLongIdleTimeOperating (IcdClient.ts:89-94).
func (c *ICDClient) litOperating() bool {
	img := c.n.icdImage()
	return c.n.LITSupported() && img.mode != nil && *img.mode == uint64(icddef.OperatingModeLit)
}

// fabricContext is our side of the peer's fabric (IcdClient.ts:715-724).
func (c *ICDClient) fabricContext() (addr PeerAddress, own datatype.NodeID, table *icd.PeerTable, err error) {
	addr, ok := c.n.commissionedAddress()
	if !ok {
		return addr, 0, nil, fmt.Errorf("%w: no ICD registration on a peer that is not commissioned", ErrICDOperation)
	}
	own, ok = c.env.ownNodeID(addr.FabricIndex)
	table = c.env.table(addr.FabricIndex)
	if !ok || table == nil {
		return addr, 0, nil, fmt.Errorf("%w: the peer's fabric is not ours", ErrICDOperation)
	}
	return addr, own, table, nil
}

// mayStartLocked asks takesOver about the operation that runs
// (IcdClient.ts:186-189).
func (c *ICDClient) mayStartLocked(kind icdOpKind) bool {
	return c.op == nil || kind.takesOver(c.op.kind)
}

// startLocked runs body as the operation of kind, on a goroutine of its own,
// and cancels the one it replaces (IcdClient.ts:312-331). The caller holds
// mu.
func (c *ICDClient) startLocked(kind icdOpKind, opts *ICDRegisterOptions, body func(op *icdOperation) error) (*icdOperation, error) {
	if c.closed {
		return nil, fmt.Errorf("%w: ICD client is closed", ErrICDAbandoned)
	}
	if cur := c.op; cur != nil {
		if !c.mayStartLocked(kind) {
			return nil, fmt.Errorf("%w: no %v while the ICD client is %v", ErrICDOperation, kind, cur.kind)
		}
		cur.cancel()
	}
	ctx, cancel := context.WithCancel(c.ctx)
	op := &icdOperation{kind: kind, ctx: ctx, cancel: cancel, done: make(chan struct{}), opts: opts, awake: make(chan struct{})}
	c.op = op
	c.work.Add(1)
	go func() {
		defer c.work.Done()
		err := body(op)
		c.mu.Lock()
		if c.op == op {
			c.op = nil
		}
		op.err = err
		c.mu.Unlock()
		cancel()
		close(op.done)
	}()
	return op, nil
}

// wait waits for op and returns its error.
func (op *icdOperation) wait(ctx context.Context) error {
	select {
	case <-op.done:
		return op.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ownsLocked is false once op was replaced or cancelled
// (IcdClient.ts:334-336). The caller holds mu.
func (c *ICDClient) ownsLocked(op *icdOperation) bool { return c.op == op && op.ctx.Err() == nil }

// icdCommit is a change of the registration under way: it holds the client's
// state lock from [ICDClient.begin] or [ICDClient.commit] to its end.
type icdCommit struct {
	c *ICDClient
	w *storeWrite // of the last persist
}

// begin starts a change.
func (c *ICDClient) begin() *icdCommit {
	c.commitMu.Lock()
	return &icdCommit{c: c}
}

// commit starts a change of op, nil when op no longer owns the registration
// (IcdClient.ts:356-372).
func (c *ICDClient) commit(op *icdOperation) *icdCommit {
	t := c.begin()
	c.mu.Lock()
	owned := c.ownsLocked(op)
	op.committed = op.committed || owned
	c.mu.Unlock()
	if !owned {
		c.commitMu.Unlock()
		return nil
	}
	return t
}

// end releases the state lock, waits for the store write and tells the
// listeners. The error is the store's, or ctx's when it ended before.
func (t *icdCommit) end(ctx context.Context) error {
	t.c.commitMu.Unlock()
	err := t.w.wait(ctx)
	t.c.announce.Deliver(false)
	return err
}

// registration is the registration the change starts from; nil for none.
func (t *icdCommit) registration() *ICDRegistration {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	return t.c.reg
}

// follow persists reg with the keys and counters of the peer's entry in the
// fabric's table, which go on without the registration
// (#persistPeerEntry, IcdClient.ts:845-855).
func (t *icdCommit) follow(entry icd.Peer, reg *ICDRegistration) {
	t.persist(&ICDRegistration{
		Key: entry.Key, PendingKey: entry.PendingKey, CounterStart: entry.CounterStart, LastOffset: entry.LastOffset,
		MonitoredSubject: reg.MonitoredSubject, ClientType: reg.ClientType,
	})
}

// persist sets the registration in memory to reg, nil for none, and adds the
// store write; every change of it goes through here (IcdClient.ts:444-456).
// The registration in memory takes reg either way; a store error is logged — a
// commit that fails in its second phase, whose state stays committed in
// memory (IcdClientTest.ts:806-824 at 2fc8945be).
func (t *icdCommit) persist(reg *ICDRegistration) {
	c := t.c
	c.mu.Lock()
	before := c.reg
	if reg == nil {
		c.clearLocked()
	} else {
		r := reg.clone()
		c.reg = &r
	}
	c.mu.Unlock()
	t.w = c.n.saveICD(reg)
	// The key's change is announced after the commit (IcdClient.ts:142-150).
	switch {
	case before == nil && reg != nil:
		c.announce.Add(func() { c.emitSignal(&c.on.registered, "registered") })
	case before != nil && reg == nil:
		c.announce.Add(func() { c.emitSignal(&c.on.unregistered, "unregistered") })
	case before != nil && !bytes.Equal(before.Key, reg.Key):
		c.announce.Add(func() { c.emitSignal(&c.on.keyRefreshed, "key_refreshed") })
	}
}

// clearLocked ends the registration in memory. The caller holds mu.
func (c *ICDClient) clearLocked() {
	c.reg = nil
	c.lastCheckInAt = time.Time{}
	c.available = false
}

// saveICD adds the write of the ICD client's registration: the keys in the
// secret entry, the rest beside it, in one.
func (n *Node) saveICD(reg *ICDRegistration) *storeWrite {
	values, err := reg.encode()
	if err != nil {
		return notStored(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.erased {
		return nil
	}
	return n.entries.save(icdEntry, func(io context.Context) error {
		err := n.store.SaveEntries(io, n.cfg.ID, splitEntry(values, entryICD, entryICDKeys, icdFieldKey, icdFieldPendingKey))
		if err != nil {
			n.log.Warn("matter.controller.client.store_write_failed", slog.String("what", "icd registration"), slog.Any("err", err))
		}
		return err
	})
}

// Register makes the peer send us Check-Ins: it installs a random 16-byte key
// with RegisterClient, stores that with the counter the peer answered, and
// arms the receive path. Two calls with equal options share one registration.
//
// [ErrICDOperation] is the refusal of a second registration, of one with
// other options while the first runs or during its teardown, without an
// active subscription (whose image tells the peer's operating mode), of a
// peer that is offline or has no CheckInProtocolSupport. A peer with
// administrators of other vendors is [*ICDMultiAdminError]. [ErrICDAbandoned]
// means that an Unregister, a Forget, a decommission or Close ended it. When
// the store refuses the registration the call returns that error, and the
// registration holds in memory and on the peer. Mirrors matter.js
// IcdClient.ts:499-592 (register, #registerOnPeer; Core §9.16.7.1).
func (c *ICDClient) Register(ctx context.Context, opts ICDRegisterOptions) error {
	return c.register(ctx, opts, c.registerPreconditions)
}

// register is Register with its checks of the node, which run without mu.
func (c *ICDClient) register(ctx context.Context, opts ICDRegisterOptions, checks func() error) error {
	c.mu.Lock()
	join, err := c.admitRegisterLocked(&opts)
	c.mu.Unlock()
	if join != nil {
		return join.wait(ctx)
	}
	if err != nil {
		return err
	}
	if err := checks(); err != nil {
		return err
	}
	// The checks above ran without mu: a registration may have started, or
	// finished, meanwhile — the automatic one, or another call's. Admit
	// again under mu before starting, so such a call joins it or is
	// refused as the doc says.
	c.mu.Lock()
	if join, err = c.admitRegisterLocked(&opts); join != nil || err != nil {
		c.mu.Unlock()
		if join != nil {
			return join.wait(ctx)
		}
		return err
	}
	op, err := c.startLocked(icdRegistering, &opts, func(op *icdOperation) error { return c.registerOnPeer(op, opts) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return op.wait(ctx)
}

// admitRegisterLocked decides Register's admission under mu: the running
// registration with the same options to join, or the refusal; neither
// when a registration may start. The caller holds mu.
func (c *ICDClient) admitRegisterLocked(opts *ICDRegisterOptions) (*icdOperation, error) {
	if cur := c.op; cur != nil && cur.kind == icdRegistering {
		if !c.sameOptions(cur.opts, opts) {
			return nil, fmt.Errorf("%w: the ICD registration under way has other options", ErrICDOperation)
		}
		return cur, nil
	}
	if !c.mayStartLocked(icdRegistering) {
		return nil, fmt.Errorf("%w: no new ICD registration while the present one is %v", ErrICDOperation, c.op.kind)
	}
	if c.reg != nil {
		return nil, fmt.Errorf("%w: the ICD registration exists: end it with Unregister first; its key is renewed by itself", ErrICDOperation)
	}
	return nil, nil
}

// registerPreconditions are Register's checks of the node, run without
// mu (IcdClient.ts:499-592).
func (c *ICDClient) registerPreconditions() error {
	if !c.n.SubscriptionActive() {
		return fmt.Errorf("%w: the ICD registration needs an active subscription, which reports the peer's operating mode", ErrICDOperation)
	}
	if !c.n.online() {
		return fmt.Errorf("%w: the ICD registration needs the peer online", ErrICDOperation)
	}
	if img := c.n.icdImage(); img.features&icddef.FeatureCheckInProtocolSupport == 0 {
		return fmt.Errorf("%w: the peer has no CheckInProtocolSupport, which the ICD registration needs", ErrICDOperation)
	}
	return nil
}

// resolveOptions applies the defaults (IcdClient.ts:541-549).
func (c *ICDClient) resolveOptions(o *ICDRegisterOptions) ICDRegisterOptions {
	out := ICDRegisterOptions{}
	if o != nil {
		out = *o
	}
	if out.MonitoredSubject == 0 {
		if addr, ok := c.n.PeerAddress(); ok {
			if own, ok := c.env.ownNodeID(addr.FabricIndex); ok {
				out.MonitoredSubject = uint64(own)
			}
		}
	}
	if out.IgnoredVendors == nil {
		out.IgnoredVendors = TrustedEcosystemVendors
	}
	return out
}

// sameOptions compares with the defaults applied (IcdClient.ts:551-561).
func (c *ICDClient) sameOptions(a, b *ICDRegisterOptions) bool {
	l, r := c.resolveOptions(a), c.resolveOptions(b)
	if l.MonitoredSubject != r.MonitoredSubject || l.ClientType != r.ClientType || l.AllowMultiAdmin != r.AllowMultiAdmin || len(l.IgnoredVendors) != len(r.IgnoredVendors) {
		return false
	}
	for _, v := range l.IgnoredVendors {
		if !slices.Contains(r.IgnoredVendors, v) {
			return false
		}
	}
	return true
}

// logRegistration writes the debug line of a registration the peer took, new
// or with a refreshed key. The key and a pending key are in no line, in no form.
func (c *ICDClient) logRegistration(ctx context.Context, event string, addr PeerAddress, checkIn datatype.NodeID, reg *ICDRegistration) {
	c.log.LogAttrs(ctx, slog.LevelDebug, event, slog.Int("fabric_index", int(addr.FabricIndex)), slog.Uint64("node_id", uint64(addr.NodeID)),
		slog.Uint64("check_in_node_id", uint64(checkIn)), slog.Uint64("monitored_subject", reg.MonitoredSubject),
		slog.Int("client_type", int(reg.ClientType)), slog.Uint64("counter_start", uint64(reg.CounterStart)))
}

func (c *ICDClient) registerOnPeer(op *icdOperation, opts ICDRegisterOptions) error {
	addr, own, table, err := c.fabricContext()
	if err != nil {
		return err
	}
	o := c.resolveOptions(&opts)
	fabrics, err := c.readPeerFabrics(op.ctx)
	if err != nil {
		return c.abandoned(op, err)
	}
	vendors := make([]datatype.VendorID, 0, len(fabrics))
	for _, f := range fabrics {
		vendors = append(vendors, f.VendorID)
	}
	if err := AssertSingleAdmin(vendors, o.IgnoredVendors, o.AllowMultiAdmin); err != nil {
		return err
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	// The monitored subject is a subject — a node id or a CASE
	// Authenticated Tag — not a node id; it stays the raw 64-bit value.
	subject := o.MonitoredSubject
	if subject == 0 {
		subject = uint64(own)
	}
	counter, err := c.registerClient(op.ctx, icddef.RegisterClientRequest{CheckInNodeId: own, MonitoredSubject: subject, Key: key, ClientType: o.ClientType})
	if err != nil {
		return c.abandoned(op, err)
	}
	t := c.commit(op)
	if t == nil {
		return fmt.Errorf("%w: ICD registration was abandoned", ErrICDAbandoned)
	}
	reg := &ICDRegistration{Key: key, CounterStart: counter, MonitoredSubject: subject, ClientType: o.ClientType}
	t.persist(reg)
	// The peer just answered: it is reachable; seed its window.
	c.feed(table, addr, reg, true)
	stored := t.end(op.ctx)
	c.logRegistration(op.ctx, "matter.controller.client.icd_registered", addr, own, reg)
	// A store that refused the registration fails the call; the
	// registration stays committed in memory (matter.js: #commitIfOwned on
	// failure follows the committed registration again and rethrows, and
	// register awaits it, IcdClient.ts:356-372, :576-591 at 2fc8945be).
	return c.abandoned(op, stored)
}

// abandoned maps an error of an abandoned operation to ErrICDAbandoned.
func (c *ICDClient) abandoned(op *icdOperation, err error) error {
	if err != nil && op.ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ErrICDAbandoned, err)
	}
	return err
}

// registerClient invokes RegisterClient and returns the response's counter.
func (c *ICDClient) registerClient(ctx context.Context, req icddef.RegisterClientRequest) (uint32, error) {
	res, err := c.n.Invoke(withoutICDHold(ctx), 0, req, InvokeOptions{})
	if err != nil {
		return 0, err
	}
	if !res.HasFields {
		return 0, errors.New("client: RegisterClient answered without a response")
	}
	var resp icddef.RegisterClientResponse
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return 0, fmt.Errorf("client: RegisterClientResponse: %w", err)
	}
	c.noteActive()
	return resp.IcdCounter, nil
}

// readPeerFabrics reads the peer's Fabrics unfiltered (IcdClient.ts:726-732).
func (c *ICDClient) readPeerFabrics(ctx context.Context) ([]fabricDescriptor, error) {
	rep, err := c.n.Read(withoutICDHold(ctx), ReadRequest{
		Attributes:           []AttributePath{AttributeAt(0, opCredsCluster, opCredsAttrFabrics)},
		NoFabricFilter:       true,
		IncludeKnownVersions: true,
	})
	if err != nil {
		return nil, err
	}
	v, ok := rep.Value(0, opCredsCluster, opCredsAttrFabrics)
	if !ok || v.El.Type != tlv.TypeArray {
		return nil, nil
	}
	var out []fabricDescriptor
	for _, e := range v.Children {
		if f, err := decodeFabricDescriptor(e); err == nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// Unregister ends the registration here and on the peer. A LIT peer that
// sleeps is waited for first, as a request waits: [WithICDAwaitTimeout]
// honoured, and until ctx ends. When it does not wake the call is an
// [*ICDPeerAsleepError], and an [*ICDPeerNotAwaitedError] when the fabric's
// table gave it up. Once the peer is awake our side is cleared, and
// UnregisterClient goes out with the key that was in use; an error of it is
// returned, with our side clear all the same.
//
// After an error nothing of the call is left to happen later. Until the clear
// the registration stays, here and on the peer, and the peer's next Check-In
// ends nothing. When ctx ends after the clear, the request is given up, not
// repeated, and the call returns ctx's error once that is done; it may have
// reached the peer before, so whether the peer still has the entry is not
// known then. [ICDClient.Registered] tells the two apart. Two calls share one
// run and each has its own hold and ctx: one that gives up returns, and the
// run goes on for the other.
//
// A registration or key refresh that runs is ended. A store that refuses the
// clear is [ErrNotPersisted], once the peer was told: a restart before the
// clear is saved brings the registration back here. Without a registration it
// does nothing but save a clear that is not saved yet. It is [ErrICDOperation]
// beside a Forget, and [ErrICDAbandoned] when a Forget, a decommission or
// Close came before the clear. Mirrors matter.js IcdClient.ts:611-636 (Core
// §9.16.7.3), whose wait for the peer takes no limit and no abort of the
// caller's (BD-Matter-ICDClient-UnregisterCallersHold).
func (c *ICDClient) Unregister(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		cur := c.op
		switch {
		case cur != nil && cur.kind == icdUnregistering && cur.ctx.Err() == nil:
			cur.callers++
			c.mu.Unlock()
			return c.awaitUnregister(ctx, cur)
		case cur != nil && cur.kind == icdUnregistering:
			// It was given up and is ending.
			c.mu.Unlock()
			select {
			case <-cur.done:
			case <-ctx.Done():
			}
			continue
		case cur == nil && c.reg == nil:
			c.mu.Unlock()
			return c.clearSaved(ctx, c.n.entries.unsaved(icdEntry))
		}
		op, err := c.startLocked(icdUnregistering, nil, c.unregisterOnPeer)
		if err == nil {
			op.callers = 1
		}
		c.mu.Unlock()
		if err != nil {
			return err
		}
		return c.awaitUnregister(ctx, op)
	}
}

// awaitUnregister is one call's part in the unregistration op, which counts
// it: the hold for the peer, under the call's own context, and the wait for
// op's end.
func (c *ICDClient) awaitUnregister(ctx context.Context, op *icdOperation) error {
	held, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(op.ctx, stop)() //nolint:contextcheck // the operation's end ends the hold; the hold itself runs under ctx
	err := c.hold(held)
	if op.ctx.Err() != nil { // it ended, or something else ended it
		<-op.done
		return op.err
	}
	if err != nil && c.leaveHeld(op) {
		return err
	}
	// The peer is awake, or op's own clear ended the hold: op goes on.
	c.mu.Lock()
	if !op.isAwake {
		op.isAwake = true
		close(op.awake)
	}
	c.mu.Unlock()
	select {
	case <-op.done:
		return op.err
	case <-ctx.Done():
		if c.leaveHeld(op) {
			return ctx.Err()
		}
		return c.leaveCleared(op, ctx.Err())
	}
}

// leaveHeld ends a call's part in op, and op with the last one's: it no longer
// owns the registration, and its clear is refused. false, with nothing
// changed, once op is let clear the registration: what ends a hold says nothing
// of op then.
func (c *ICDClient) leaveHeld(op *icdOperation) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if op.committed {
		return false
	}
	op.callers--
	if op.callers == 0 {
		op.cancel()
		if c.op == op {
			c.op = nil
		}
	}
	return true
}

// leaveCleared ends a call's part in op for err, its context's, after op's
// clear. The last one's ends op, and waits until the request and what came
// with it ended.
func (c *ICDClient) leaveCleared(op *icdOperation, err error) error {
	c.mu.Lock()
	op.callers--
	last := op.callers == 0
	if last {
		op.cancel()
	}
	c.mu.Unlock()
	if !last {
		return err
	}
	<-op.done
	if op.err == nil {
		return nil // the peer's answer was first
	}
	return fmt.Errorf("client: ICD unregistration given up after the registration was cleared here; the peer may have kept its entry: %w", errors.Join(err, op.err))
}

func (c *ICDClient) unregisterOnPeer(op *icdOperation) error {
	_, own, _, err := c.fabricContext()
	if err != nil {
		return err
	}
	select {
	case <-op.awake:
	case <-op.ctx.Done():
		return c.abandoned(op, op.ctx.Err())
	}
	key, perr, ok := c.clearLocal(op)
	if !ok {
		return fmt.Errorf("%w: ICD unregistration was abandoned", ErrICDAbandoned)
	}
	_, err = c.n.Invoke(withoutICDHold(op.ctx), 0, icddef.UnregisterClientRequest{CheckInNodeId: own, VerificationKey: &key}, InvokeOptions{})
	return errors.Join(err, perr)
}

// Forget ends the registration on our side alone; the peer goes on sending
// Check-Ins nobody here reads, until a Register replaces its entry. It ends
// whatever other operation runs, an Unregister only up to its clear. Mirrors
// matter.js IcdClient.ts:651-677. Without a registration matter.js returns at
// once (state.key, :657-660); here a clear the store refused earlier is saved then. A store
// that refuses the clear is [ErrNotPersisted]. Both are the module's own.
func (c *ICDClient) Forget(ctx context.Context) error {
	c.mu.Lock()
	if cur := c.op; cur != nil && cur.kind == icdForgetting {
		c.mu.Unlock()
		return cur.wait(ctx)
	}
	if c.reg == nil && (c.op == nil || c.op.kind != icdRegistering) {
		c.mu.Unlock()
		return c.clearSaved(ctx, c.n.entries.unsaved(icdEntry))
	}
	op, err := c.startLocked(icdForgetting, nil, func(op *icdOperation) error { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		_, perr, ok := c.clearLocal(op)
		if !ok {
			return fmt.Errorf("%w: ICD forget was abandoned", ErrICDAbandoned)
		}
		c.log.Info("matter.controller.client.icd_forgotten", slog.String("reason", "no peer UnregisterClient; the peer retains a stale registration"))
		return perr
	})
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return op.wait(ctx)
}

// clearLocal is the commit of Unregister and Forget: no stored registration,
// no receive path. key is the key that was registered, err the store's
// ([ICDClient.clearSaved]); ok is false when op was replaced before
// (IcdClient.ts:683-691).
func (c *ICDClient) clearLocal(op *icdOperation) (key []byte, err error, ok bool) { //nolint:revive,staticcheck // ok says whether the other two are
	t := c.commit(op)
	if t == nil {
		return nil, nil, false
	}
	if reg := t.registration(); reg != nil {
		key = bytes.Clone(reg.Key)
	}
	t.persist(nil)
	c.dropReceivePath()
	return key, notCleared(c.n, t.end(op.ctx)), true
}

// clearSaved waits within ctx for w, the save of a cleared registration.
func (c *ICDClient) clearSaved(ctx context.Context, w *storeWrite) error {
	return notCleared(c.n, w.wait(ctx))
}

// notCleared is err, of the save of a cleared registration, as [ErrNotPersisted].
func notCleared(n *Node, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: cleared ICD registration of node %q: %w", ErrNotPersisted, n.cfg.ID, err)
}

// StayActive asks the peer to stay active for at least d and returns what
// it promised; the wakefulness keeps the peer awake that long. Mirrors
// matter.js IcdClient.ts:706-713 (Core §9.16.7.4).
func (c *ICDClient) StayActive(ctx context.Context, d time.Duration) (time.Duration, error) {
	res, err := c.n.Invoke(ctx, 0, icddef.StayActiveRequestRequest{StayActiveDuration: uint32(d.Milliseconds())}, InvokeOptions{}) //nolint:gosec // G115: a request's milliseconds
	if err != nil {
		return 0, err
	}
	var resp icddef.StayActiveResponse
	if !res.HasFields {
		return 0, errors.New("client: StayActiveRequest answered without a response")
	}
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return 0, fmt.Errorf("client: StayActiveResponse: %w", err)
	}
	promised := time.Duration(resp.PromisedActiveDuration) * time.Millisecond
	if w := c.Wakefulness(); w != nil {
		w.NoteStayActive(promised)
	}
	return promised, nil
}

// feed arms the receive path of reg: the peer in the fabric's table with
// our handler, the wakefulness's timings from the image, its RequiresAwait
// the peer's LIT operation, a seed of activity, and the availability and
// missed Check-Ins mirrored. The caller holds commitMu. Mirrors matter.js
// IcdClient.ts:747-806 (#feedFabricIcd).
func (c *ICDClient) feed(table *icd.PeerTable, addr PeerAddress, reg *ICDRegistration, seed bool) {
	c.mu.Lock()
	c.fed = &addr
	c.mu.Unlock()
	table.AddPeer(icd.Peer{PeerNodeID: addr.NodeID, Key: reg.Key, PendingKey: reg.PendingKey, CounterStart: reg.CounterStart, LastOffset: reg.LastOffset}, c.onCheckIn)
	w := table.WakefulnessFor(addr.NodeID)
	if w == nil {
		return
	}
	w.SetTimings(c.n.icdImage().timings)
	// The flip and the seed of activity in one step, as matter.js's two
	// synchronous statements.
	w.SetOperatingMode(c.litOperating(), seed)
	c.unwatchAll()
	unAvail := w.OnAvailableChanged(c.onAvailableChanged)
	unMissed := w.OnCheckInMissed(func() { c.emitSignal(&c.on.checkInMiss, "check_in_missed") })
	c.mu.Lock()
	c.unwatch = []func(){unAvail, unMissed}
	c.available = w.Available()
	c.mu.Unlock()
	if p := c.n.peer(); p != nil {
		p.SetICDAwait(func() bool {
			if w := c.Wakefulness(); w != nil {
				return w.RequiresAwait()
			}
			return false
		})
	}
}

func (c *ICDClient) onAvailableChanged(v bool) {
	c.mu.Lock()
	changed := c.available != v
	c.available = v
	c.mu.Unlock()
	if changed {
		c.on.availableChanged.Emit(c.log, icdListenerFailed, "available_changed", event[bool]{ctx: c.n.values(), v: v})
	}
}

func (c *ICDClient) unwatchAll() {
	c.mu.Lock()
	fns := c.unwatch
	c.unwatch = nil
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// dropReceivePath takes our handler out of the fabric's table; fed stays, for
// onDecommissioned to remove the peer whole (IcdClient.ts:459-464).
func (c *ICDClient) dropReceivePath() {
	c.unwatchAll()
	c.mu.Lock()
	fed := c.fed
	c.mu.Unlock()
	if fed == nil {
		return
	}
	if t := c.env.table(fed.FabricIndex); t != nil {
		t.DeletePeer(fed.NodeID)
	}
}

// restoreReceivePath re-arms the receive path of the stored registration
// after a controller restart, without noting the peer active (its
// reachability is unknown). Mirrors IcdClient.ts:413-420.
func (c *ICDClient) restoreReceivePath() {
	c.commitMu.Lock()
	defer c.commitMu.Unlock()
	c.mu.Lock()
	reg := c.reg
	c.mu.Unlock()
	if reg == nil {
		return
	}
	addr, _, table, err := c.fabricContext()
	if err != nil {
		return
	}
	c.feed(table, addr, reg, false)
}

// onCheckIn handles an accepted Check-In: it stores the counters, notes the
// time, starts a key refresh when the counter is due for one, and tells the
// listeners at the end, by when an Unregister of theirs finds the refresh to
// end. Mirrors IcdClient.ts:816-839.
func (c *ICDClient) onCheckIn(in icd.ReceivedCheckIn) {
	t := c.begin()
	c.takeCheckIn(t, in)
	_ = t.end(c.lifetime()) // logged
}

// takeCheckIn is onCheckIn's change.
func (c *ICDClient) takeCheckIn(t *icdCommit, in icd.ReceivedCheckIn) {
	c.mu.Lock()
	reg := c.reg
	fed := c.fed
	closed := c.closed
	c.mu.Unlock()
	// A closed client takes no Check-In: it starts nothing.
	if closed || reg == nil || fed == nil {
		return
	}
	table := c.env.table(fed.FabricIndex)
	if table == nil {
		return
	}
	// A connection process that has been trying since before the peer slept
	// may not send again for minutes, and the peer listens for seconds.
	if p := c.n.peer(); p != nil {
		p.KickAwake()
	}
	if entry, ok := table.PeerFor(fed.NodeID); ok {
		t.follow(entry, reg)
	}
	c.mu.Lock()
	c.lastCheckInAt = c.n.clock.Now()
	if c.mayStartLocked(icdRefreshing) && table.RefreshNeeded(fed.NodeID) {
		_, _ = c.startLocked(icdRefreshing, nil, c.refreshKey)
	}
	c.mu.Unlock()
	c.announce.Add(func() {
		c.on.checkedIn.Emit(c.log, icdListenerFailed, "checked_in", event[ICDCheckIn]{ctx: c.n.values(), v: ICDCheckIn{Counter: in.Counter, ActiveModeThreshold: in.ActiveModeThreshold}})
	})
}

// refreshKey logs a refresh that failed: another one starts with a later
// Check-In (IcdClient.ts:858-871).
func (c *ICDClient) refreshKey(op *icdOperation) error {
	err := c.offerKey(op)
	log := c.log
	if addr, ok := c.n.commissionedAddress(); ok {
		log = log.With(slog.Int("fabric_index", int(addr.FabricIndex)), slog.Uint64("node_id", uint64(addr.NodeID)))
	}
	switch {
	case err == nil:
	case op.ctx.Err() != nil || errors.Is(err, ErrICDAbandoned) || notAwaited(err):
		log.Debug("matter.controller.client.icd_refresh_abandoned")
	case errors.Is(err, ErrICDOperation):
		log.Error("matter.controller.client.icd_refresh_failed", slog.Any("err", err))
	default:
		log.Warn("matter.controller.client.icd_refresh_retry", slog.Any("err", err), slog.String("hint", "a later Check-In starts another one"))
	}
	return nil
}

// offerKey changes the key of the registration before its counter has run
// 2^31 past the start. The new key is stored first, as pending: if the peer's
// answer is lost, the peer may have either key, and both are accepted until a
// Check-In or an answer settles it. The current key goes along as the
// verification key. Mirrors IcdClient.ts:882-914 (Core §4.22.3.4.1,
// §4.22.4.2, §9.16.7.1).
func (c *ICDClient) offerKey(op *icdOperation) error {
	addr, own, table, err := c.fabricContext()
	if err != nil {
		return err
	}
	t := c.commit(op)
	if t == nil {
		return fmt.Errorf("%w: ICD key refresh was abandoned", ErrICDAbandoned)
	}
	req, failure := t.pendKey(table, addr, own)
	stored := t.end(op.ctx)
	if failure != nil || req == nil {
		return failure
	}
	// A pending key the store refused is not offered: the refresh
	// fails, the key stays pending in memory and the next Check-In
	// retries (IcdClient.ts:882-901, :860-869 at 2fc8945be; the commit
	// that persists it rejects).
	if stored != nil {
		return c.abandoned(op, fmt.Errorf("client: storing the offered ICD key: %w", stored))
	}
	// The refresh waits for a sleeping peer as every interaction does.
	if err := HoldUntilICDPeerAwake(op.ctx, c.Wakefulness(), addr, 0, c.log); err != nil {
		return c.abandoned(op, err)
	}
	counter, err := c.registerClient(op.ctx, *req)
	if err != nil {
		return c.abandoned(op, err)
	}
	if t := c.commit(op); t != nil {
		confirmed, _ := table.ConfirmKey(addr.NodeID, req.Key, counter)
		if !confirmed {
			c.log.Warn("matter.controller.client.icd_refresh_unknown_key", slog.String("peer", peerAddressString(addr)))
		}
		if entry, ok := table.PeerFor(addr.NodeID); ok {
			if reg := t.registration(); reg != nil {
				t.follow(entry, reg)
			}
		}
		_ = t.end(op.ctx) // logged
		if reg, ok := c.Registration(); ok && confirmed {
			c.logRegistration(op.ctx, "matter.controller.client.icd_key_refreshed", addr, own, &reg)
		}
	}
	return nil
}

// pendKey stores the key a refresh offers the peer, the one already pending or
// a new one, and returns the request that offers it; nil without an error when
// the pending key was settled since the refresh started, and is the key.
func (t *icdCommit) pendKey(table *icd.PeerTable, addr PeerAddress, own datatype.NodeID) (*icddef.RegisterClientRequest, error) {
	reg := t.registration()
	if reg == nil {
		return nil, fmt.Errorf("%w: no ICD registration whose key to refresh", ErrICDOperation)
	}
	entry, ok := table.PeerFor(addr.NodeID)
	if !ok {
		return nil, fmt.Errorf("%w: the ICD key refresh finds no receive path for the peer's Check-Ins", ErrICDOperation)
	}
	if reg.PendingKey != nil && entry.PendingKey == nil && bytes.Equal(entry.Key, reg.PendingKey) {
		return nil, nil
	}
	key := reg.PendingKey
	if key == nil {
		key = make([]byte, 16)
		_, _ = rand.Read(key)
	}
	_ = table.SetPendingKey(addr.NodeID, key)
	entry.PendingKey = key
	t.follow(entry, reg)
	verification := bytes.Clone(reg.Key)
	return &icddef.RegisterClientRequest{CheckInNodeId: own, MonitoredSubject: reg.MonitoredSubject, Key: key, ClientType: reg.ClientType, VerificationKey: &verification}, nil
}

// noteActive restarts the peer's awake time: it has just answered or reported
// (IcdClient.ts:156-158; NodeSession.ts:374-379).
func (c *ICDClient) noteActive() {
	if w := c.Wakefulness(); w != nil {
		w.NoteActive()
	}
}

// heard is noteActive for a message of the peer or a session it took part in
// making, whatever it was about: it wakes whoever waits for the peer. The
// callers are on the receive path, where no observer of the wakefulness may
// run, so it is work of the registry's; a message that comes before that work
// began is the same news.
func (c *ICDClient) heard() {
	w := c.Wakefulness()
	r := c.n.owner
	if w == nil || r == nil || !w.RequiresAwait() || !c.hearing.CompareAndSwap(false, true) {
		return
	}
	r.goWork(func() {
		c.hearing.Store(false)
		w.NoteActive()
	})
}

// onSubscriptionActive is #onSubscriptionStatusChanged (IcdClient.ts:160-164).
func (c *ICDClient) onSubscriptionActive(active bool) {
	if active {
		c.ensureLITRegistration()
	}
}

// onOperatingModeChanged follows a peer's SIT⇄LIT flip: the wakefulness's
// RequiresAwait, a live flip into LIT noted as activity, then the
// automatic registration. The flip and the activity are one step
// (SetOperatingMode): matter.js runs them with no await between, so a
// sustained subscription's recreate, woken by the flip, finds the peer
// awake and keeps the subscription live. Mirrors matter.js packages/node/src/behavior/system/icd/IcdClient.ts:166-178
// at 2fc8945be (#onOperatingModeChanged).
func (c *ICDClient) onOperatingModeChanged() {
	if w := c.Wakefulness(); w != nil {
		lit := c.litOperating()
		w.SetOperatingMode(lit, lit && c.n.online())
		// The peer's timings may have arrived with the same report.
		w.SetTimings(c.n.icdImage().timings)
	}
	c.ensureLITRegistration()
}

// ensureLITRegistration registers on a LIT-capable peer with an active
// subscription when nothing is stored or running; a trigger during an
// attempt re-runs it once (IcdClient.ts:195-215).
func (c *ICDClient) ensureLITRegistration() {
	if c.lifetime().Err() != nil || !c.n.LITSupported() || !c.n.SubscriptionActive() {
		return
	}
	c.mu.Lock()
	if !c.mayStartLocked(icdRegistering) || c.reg != nil {
		c.mu.Unlock()
		return
	}
	if c.autoRegistering {
		c.autoPending = true
		c.mu.Unlock()
		return
	}
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.autoRegistering = true
	c.work.Add(1)
	c.mu.Unlock()
	go func() {
		defer c.work.Done()
		c.autoRegister()
	}()
}

// autoRegister asks the peer for its operating mode and registers when that
// is LIT, or when a DSLS peer in SIT has a client registered already
// (IcdClient.ts:217-272).
func (c *ICDClient) autoRegister() {
	defer func() {
		c.mu.Lock()
		c.autoRegistering = false
		again := c.autoPending
		c.autoPending = false
		c.mu.Unlock()
		if again {
			c.ensureLITRegistration()
		}
	}()
	ctx := c.lifetime()
	idle := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.op == nil && c.reg == nil
	}
	if !idle() || !c.n.online() || !c.n.LITSupported() {
		return
	}
	mode, err := c.readOperatingMode(ctx)
	if err != nil {
		c.logAutoFailure(err)
		return
	}
	if mode != uint64(icddef.OperatingModeLit) {
		has, err := c.dslsPeerHasRegistrations(ctx)
		if err != nil {
			c.logAutoFailure(err)
			return
		}
		if !has {
			return
		}
	}
	if !idle() {
		return
	}
	if err := c.Register(ctx, ICDRegisterOptions{AllowMultiAdmin: true}); err != nil {
		c.logAutoFailure(err)
	}
}

func (c *ICDClient) logAutoFailure(err error) {
	if c.lifetime().Err() != nil || errors.Is(err, ErrICDAbandoned) || errors.Is(err, context.Canceled) {
		c.log.Debug("matter.controller.client.icd_auto_register_abandoned", slog.Any("err", err))
		return
	}
	c.log.Warn("matter.controller.client.icd_auto_register_failed", slog.Any("err", err))
}

// readOperatingMode reads OperatingMode fresh from the peer.
func (c *ICDClient) readOperatingMode(ctx context.Context) (uint64, error) {
	rep, err := c.n.Read(withoutICDHold(ctx), ReadRequest{
		Attributes:           []AttributePath{AttributeAt(0, icddef.ClusterID, icddef.AttrOperatingMode)},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return 0, err
	}
	v, ok := rep.Value(0, icddef.ClusterID, icddef.AttrOperatingMode)
	if !ok {
		return 0, errors.New("client: the peer reported no OperatingMode")
	}
	return v.El.Uint, nil
}

// dslsPeerHasRegistrations: RegisteredClients of a DSLS peer has an entry of
// any fabric (IcdClient.ts:278-287).
func (c *ICDClient) dslsPeerHasRegistrations(ctx context.Context) (bool, error) {
	if c.n.icdImage().features&icddef.FeatureDynamicSitLitSupport == 0 {
		return false, nil
	}
	rep, err := c.n.Read(withoutICDHold(ctx), ReadRequest{
		Attributes:           []AttributePath{AttributeAt(0, icddef.ClusterID, icddef.AttrRegisteredClients)},
		NoFabricFilter:       true,
		IncludeKnownVersions: true,
	})
	if err != nil {
		return false, err
	}
	v, ok := rep.Value(0, icddef.ClusterID, icddef.AttrRegisteredClients)
	return ok && len(v.Children) > 0, nil
}

// onDecommissioned clears the registration locally — the peer removed our
// fabric, so no UnregisterClient is possible — and removes the peer with
// its wakefulness. Mirrors IcdClient.ts:426-438. The error is the store's,
// which keeps the registration then, or ctx's when it ended first.
func (c *ICDClient) onDecommissioned(ctx context.Context) error {
	c.mu.Lock()
	if c.op != nil {
		c.op.cancel()
	}
	c.mu.Unlock()
	// The state lock first, then the registration and the fed peer, the
	// lock order of onCheckIn: a commit already past its ownership check
	// stores and feeds under commitMu, so what it fed is read here and
	// removed below.
	t := c.begin()
	if t.registration() != nil {
		t.persist(nil)
	}
	fed := c.takeFed()
	err := t.end(ctx)
	c.removePeer(fed)
	return err
}

// takeFed ends the watch of the peer's wakefulness and returns the peer the
// client fed to the fabric's table, no longer fed; nil for none. The caller
// holds commitMu.
func (c *ICDClient) takeFed() *PeerAddress {
	c.mu.Lock()
	fed := c.fed
	c.fed = nil
	c.mu.Unlock()
	c.unwatchAll()
	return fed
}

// removePeer takes the peer a client fed, nil for none, out of the fabric's
// table with its wakefulness, and lets its interactions wait for it no longer.
func (c *ICDClient) removePeer(fed *PeerAddress) {
	if fed != nil {
		if t := c.env.table(fed.FabricIndex); t != nil {
			t.RemovePeer(fed.NodeID)
		}
	}
	if p := c.n.peer(); p != nil {
		p.SetICDAwait(nil)
	}
}

// onDeleted is onDecommissioned for a node the registry deletes without
// a decommission (Forget, Erase, the cull): the operation is abandoned,
// the receive path dropped, the peer removed from the fabric's ICD table
// and the registration cleared in memory — the store is the registry's to
// erase, so nothing is written and nothing announced. It returns what
// [ICDClient.reopen] puts back when the delete fails. Close at shutdown
// keeps the stored registration (close). A module rule: matter.js removes
// the peer on decommission only
// (packages/node/src/behavior/system/icd/IcdClient.ts:104, :426-437 at
// 2fc8945be), and its dispose removes nothing (:930-934).
func (c *ICDClient) onDeleted() (was icdReception) {
	c.mu.Lock()
	// Closed at once: until close runs inside the node's Close — after its
	// stop, which can wait — no operation may start and feed the table
	// again (an automatic registration, a host's Register).
	was.open = !c.closed
	c.closed, c.deleted = true, true
	if c.op != nil {
		c.op.cancel()
	}
	c.mu.Unlock()
	c.commitMu.Lock()
	c.mu.Lock()
	was.reg, was.lastCheckInAt = c.reg, c.lastCheckInAt
	c.clearLocked()
	c.mu.Unlock()
	was.fed = c.takeFed()
	c.commitMu.Unlock()
	c.removePeer(was.fed)
	return was
}

// isDeleted reports a node the registry deletes or has deleted.
func (c *ICDClient) isDeleted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleted
}

// icdReception is what an ICD client took Check-Ins with.
type icdReception struct {
	open          bool
	reg           *ICDRegistration
	fed           *PeerAddress
	lastCheckInAt time.Time
}

// reopen undoes onDeleted for a node whose delete failed before the node
// was erased: the registry still holds it with its record, so the client
// takes its peer's Check-Ins again under the registration it had. A client
// that was closed before stays so.
func (c *ICDClient) reopen(was icdReception) {
	if !was.open {
		return
	}
	c.commitMu.Lock()
	defer c.commitMu.Unlock()
	c.mu.Lock()
	c.closed, c.deleted = false, false
	if c.ctx.Err() != nil { // the node's Close ran
		c.ctx, c.cancel = context.WithCancel(context.Background())
	}
	c.reg, c.lastCheckInAt = was.reg, was.lastCheckInAt
	c.mu.Unlock()
	if was.reg == nil || was.fed == nil {
		return
	}
	if t := c.env.table(was.fed.FabricIndex); t != nil {
		c.feed(t, *was.fed, was.reg, false)
	}
}

// lifetime ends with the client.
func (c *ICDClient) lifetime() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ctx
}

// close abandons the operations and waits for them; the stored
// registration stays (IcdClient.ts:138-140, :930-934).
func (c *ICDClient) close() {
	c.mu.Lock()
	c.closed = true
	cancel := c.cancel
	c.mu.Unlock()
	cancel()
	c.work.Wait()
	c.unwatchAll()
}
