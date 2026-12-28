// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/bdx/BdxSession.ts (matter.js) — pin lifts are followed function by function.

package bdx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// Peer is the peer of a BDX exchange: its node on one of this node's
// fabrics (matter.js PeerAddress), and the secure session the exchange
// runs on.
type Peer struct {
	FabricIndex datatype.FabricIndex
	NodeID      datatype.NodeID
	// SessionID is this node's id of the secure session.
	SessionID datatype.SessionID
	// ExchangeID is the exchange the transfer runs on: with SessionID it tells
	// one transfer's messages from another's in a log. Enabling a scope for a
	// peer needs neither.
	ExchangeID datatype.ExchangeID
}

// key is the peer address without the session (PeerAddress.is compares
// fabric index and node id).
func (p Peer) key() peerKey { return peerKey{fabricIndex: p.FabricIndex, nodeID: p.NodeID} }

type peerKey struct {
	fabricIndex datatype.FabricIndex
	nodeID      datatype.NodeID
}

// Storage is the files of one storage scope a [Responder] serves: matter.js
// ScopedStorage (ScopedStorage.ts:16-34) with the blob driver behind it.
type Storage interface {
	// Open returns the named file for an outbound transfer; an error
	// wrapping fs.ErrNotExist is answered FileDesignatorUnknown. name is
	// the peer's: the second and last path element of its file designator,
	// of the characters A-Z a-z 0-9 . - _ only, never empty and without an
	// empty "."-separated part — so never "", "." or ".." (the responder
	// refuses those, BdxProtocol.ts:186-199 at 2fc8945be).
	Open(ctx context.Context, name string) (Blob, error)
}

// SinkStorage is the optional [Storage] capability a scope needs to accept
// files a peer sends (a SendInit), which the scope's
// [ScopeConfig].AllowedInitMessages must allow as well. The sink takes what
// the peer sends up to the Init's definite length, and never more than the
// scope's [ScopeConfig].MaxTransferSize. The sink is created only once the
// Init passed every check, before the SendAccept.
type SinkStorage interface {
	// Create returns the sink of the named file; name is as [Storage].Open
	// takes it.
	Create(ctx context.Context, name string) (Sink, error)
}

// ScopeConfig is how a [Responder] serves a peer's transfers in one scope:
// matter.js BdxProtocol.Config (BdxProtocol.ts:345-372 at 2fc8945be) — the
// session configuration, the messenger's message timeout, and which Init
// messages and files the peer may use.
type ScopeConfig struct {
	// AllowedInitMessages lists the messages by which the peer may open a
	// transfer. nil is a read-only scope, [MessageReceiveInit] alone; an
	// empty list that is not nil allows none (BdxProtocol.ts:355-362, default
	// :204).
	AllowedInitMessages []MessageType
	// FileDesignators, unless nil, is the list a requested file has to be on,
	// in the form of [FileDesignator.Text]; the answer to any other is
	// [StatusFileDesignatorUnknown] (BdxProtocol.ts:364-371, :214-219).
	FileDesignators []string
	// PreferredDriverModes are the modes accepted, in order of preference;
	// empty is matter.js's default [SenderDrive, ReceiverDrive].
	PreferredDriverModes []DriverMode
	// MaxBlockSize, when set, lowers the accepted block size.
	MaxBlockSize uint16
	// MessageTimeout is the messenger's wait for each message of the peer;
	// zero is [TransferIdleTimeout].
	MessageTimeout time.Duration
	// AdditionalMrpDelay, when set, is the MRP margin of the session's
	// exchange: BdxProtocol.Config.additionalMrpDelay (BdxProtocol.ts:346-353 at 2fc8945be),
	// applied as the exchange's peerAdditionalMrpDelay (:227-229). nil is
	// the responder's default ([Responder.SetAdditionalMrpDelay]).
	AdditionalMrpDelay *time.Duration
	// MaxTransferSize is the most bytes a peer sends under the scope (a
	// SendInit); zero is [DefaultMaxTransferSize]. An Init announcing a
	// longer definite length is refused with [StatusLengthTooLarge] before
	// the sink is created, and a transfer without one ends with that status
	// before a byte past it reaches the sink. Mirrors matter.js
	// BdxSessionConfiguration.Config.maxTransferSize, which
	// BdxProtocol.Config extends (BdxSessionConfiguration.ts:96-101,
	// BdxProtocol.ts:345, at 2fc8945be).
	MaxTransferSize uint64
}

// MrpDelayExchange is an [Exchange] whose MRP retransmissions take an
// additional delay: the margin joins the peer's base interval before the
// backoff amplifies it. Mirrors matter.js MessageExchange's
// peerAdditionalMrpDelay setter (MessageExchange.ts:390-392 at 2fc8945be).
// A [Responder] sets it on the exchange of every session it accepts when
// the session has a delay; an exchange without the method keeps its own.
type MrpDelayExchange interface {
	Exchange
	SetPeerAdditionalMrpDelay(d time.Duration)
}

// Responder serves the BDX exchanges peers open — the responder side of
// the protocol, matter.js BdxProtocol (packages/protocol/src/bdx/
// BdxProtocol.ts), registered with the exchange layer for the BDX protocol
// id: a peer is enabled for a storage scope, and a *Init whose file
// designator names that scope (`<scope>/<file>`) starts a session on its
// exchange. It is safe for concurrent use.
type Responder struct {
	logger *slog.Logger

	// mu guards clock, scopes and sessions.
	mu       sync.Mutex
	scopes   map[scopeKey]*Registration
	sessions map[*ServerSession]struct{}
	started  observe.ContextListeners[*ServerSession]
	clock    clock.Clock // a session's activity stamps; nil is clock.System
	// mrpDelay is the default MRP margin of an accepted session's exchange
	// (SetAdditionalMrpDelay); nil leaves the exchange's own.
	mrpDelay *time.Duration
}

type scopeKey struct {
	peer  peerKey
	scope string
}

// Registration is what [Responder.EnablePeerForScope] made: a peer's
// access to a scope with its storage and configuration
// (BdxProtocol.Registration, BdxProtocol.ts:334-343 at 2fc8945be).
type Registration struct {
	r       *Responder
	key     scopeKey
	storage Storage
	cfg     ScopeConfig
}

// Release closes the scope to the peer again. A transfer it interrupts ends
// with [StatusTransferFailedUnknownError]. The result is false for a
// registration something else has ended or replaced, and then nothing happens,
// so releasing late does no harm to a newer one.
// Mirrors matter.js packages/protocol/src/bdx/BdxProtocol.ts:121-131 at
// 2fc8945be.
func (g *Registration) Release() bool {
	r := g.r
	r.mu.Lock()
	if r.scopes[g.key] != g {
		r.mu.Unlock()
		return false
	}
	delete(r.scopes, g.key)
	active := r.activeForLocked(g.key)
	r.mu.Unlock()
	if active != nil {
		active.Cancel(newError(StatusTransferFailedUnknownError, "BDX registration released"))
	}
	return true
}

// NewResponder returns a responder with no scope enabled; nil logger is
// slog.Default().
func NewResponder(logger *slog.Logger) *Responder {
	if logger == nil {
		logger = slog.Default()
	}
	return &Responder{logger: logger, scopes: map[scopeKey]*Registration{}, sessions: map[*ServerSession]struct{}{}}
}

// SetClock sets the clock that stamps each session's last activity; nil
// is [clock.System].
func (r *Responder) SetClock(c clock.Clock) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = c
}

// SetAdditionalMrpDelay sets the MRP margin of the exchange of every
// session the responder accepts whose scope configuration names none
// ([ScopeConfig.AdditionalMrpDelay]); a negative d clears it. Mirrors
// matter.js's BDX margin of the node's network profile,
// LimitsConfig.bdxAdditionalMrpDelay (NetworkServer.ts:158-159 at
// 2fc8945be; NetworkProfile.ts:156-159, `bdx: limits.bdxAdditionalMrpDelay
// ?? additionalMrpDelay`), which MessageExchange #sendAdditionalDelay reads
// for a BDX exchange (MessageExchange.ts:1281-1284).
func (r *Responder) SetAdditionalMrpDelay(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d < 0 {
		r.mrpDelay = nil
		return
	}
	r.mrpDelay = &d
}

// mrpDelayFor is the margin of a session under cfg: the scope's, else the
// responder's default.
func (r *Responder) mrpDelayFor(cfg ScopeConfig) *time.Duration {
	if cfg.AdditionalMrpDelay != nil {
		return cfg.AdditionalMrpDelay
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mrpDelay
}

// sessionClock is the clock a session is built with, read under mu.
func (r *Responder) sessionClock() clock.Clock {
	r.mu.Lock()
	defer r.mu.Unlock()
	return clock.Or(r.clock)
}

// ErrActiveSession is a scope disabled without force while a transfer of
// it runs (BdxProtocol.ts:157-159 at 2fc8945be).
var ErrActiveSession = errors.New("bdx: active BDX sessions use this scope")

// EnablePeerForScope is called by a host that has something for the peer, an
// OTA provider with the image it offers for one. cfg says what the peer may do
// in the scope, by default read anything. Calling again replaces the storage
// and cfg, unless a transfer is running on others: then the result is nil and
// nothing changes. The peer is shut out again by the [Registration]'s release.
// Mirrors matter.js packages/protocol/src/bdx/BdxProtocol.ts:85-133 at
// 2fc8945be (enablePeerForScope).
func (r *Responder) EnablePeerForScope(peer Peer, scope string, storage Storage, cfg ScopeConfig) *Registration {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := scopeKey{peer: peer.key(), scope: scope}
	if existing, ok := r.scopes[key]; ok {
		if !sameStorage(existing.storage, storage) || !reflect.DeepEqual(existing.cfg, cfg) {
			if r.activeForLocked(key) != nil {
				r.logger.Warn("bdx.enable_refused", slog.String("scope", scope), slog.Uint64("node_id", uint64(peer.NodeID)),
					slog.String("reason", "a transfer runs with another storage or configuration"))
				return nil
			}
		}
	}
	cfg.AllowedInitMessages = slices.Clone(cfg.AllowedInitMessages)
	cfg.FileDesignators = slices.Clone(cfg.FileDesignators)
	g := &Registration{r: r, key: key, storage: storage, cfg: cfg}
	r.scopes[key] = g
	return g
}

// sameStorage is matter.js's identity test of two storages
// (`existingStorage !== storage`, BdxProtocol.ts:104 at 2fc8945be): the same comparable
// value, or the same map, slice, function or pointer behind an
// uncomparable one.
func sameStorage(a, b Storage) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb {
		return false
	}
	if ta == nil {
		return true
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	switch va.Kind() { //nolint:exhaustive // the reference kinds compare by identity, the rest by value
	case reflect.Map, reflect.Slice, reflect.Func, reflect.Pointer, reflect.Chan:
		return va.Pointer() == vb.Pointer()
	}
	if ta.Comparable() {
		return va.Equal(vb)
	}
	return false
}

// DisablePeerForScope withdraws peer's access to scope. A transfer of it
// that still runs is closed when force is set, else the call fails with
// [ErrActiveSession] and changes nothing. Mirrors
// BdxProtocol.disablePeerForScope (BdxProtocol.ts:149-164 at 2fc8945be).
func (r *Responder) DisablePeerForScope(peer Peer, scope string, force bool) error {
	r.mu.Lock()
	key := scopeKey{peer: peer.key(), scope: scope}
	active := r.activeForLocked(key)
	if active != nil && !force {
		r.mu.Unlock()
		return fmt.Errorf("%w: peer %d (scope: %s)", ErrActiveSession, peer.NodeID, scope)
	}
	delete(r.scopes, key)
	r.mu.Unlock()
	if active != nil {
		active.Close(ErrScopeDisabled)
	}
	return nil
}

// ErrScopeDisabled is the cause a session is closed with when its scope is
// disabled while it runs ([Responder.DisablePeerForScope] with force) —
// an OTA provider's ApplyUpdateRequest closing a transfer it does not know
// as completed. The transfer reports cancelled, as matter.js reports a
// closed flow (flow/Flow.ts:138-139 at 2fc8945be).
var ErrScopeDisabled = errors.New("bdx: BDX protocol scope disabled")

// SessionFor returns the running transfer of peer in scope, nil when none
// runs (BdxProtocol.ts:323-330 at 2fc8945be).
func (r *Responder) SessionFor(peer Peer, scope string) *ServerSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeForLocked(scopeKey{peer: peer.key(), scope: scope})
}

// activeForLocked is the running transfer of key: a session whose transfer
// ended — finished or cancelled — no longer counts, as matter.js's
// BdxSession closes in processTransfer's finally right after its flow
// emits the end (BdxSession.ts:189, :204-205 at 2fc8945be) and the close
// removes it from the active sessions (BdxProtocol.ts:288-294) before
// anything else is dispatched. A transfer finished at its BlockAckEof's
// arrival is thus not active for the ApplyUpdateRequest that follows.
func (r *Responder) activeForLocked(key scopeKey) *ServerSession {
	for s := range r.sessions {
		if s.ended.Load() {
			continue
		}
		if s.scope == key.scope && s.peer.key() == key.peer {
			return s
		}
	}
	return nil
}

// OnSessionStarted registers fn for every session that starts, before it
// negotiates, and returns the function that unregisters it
// (BdxProtocol.ts:63-71 at 2fc8945be, sessionStarted). fn runs on the
// session's goroutine and may register the session's own observers; the
// transfer waits for every fn. A fn that cancels the session
// ([ServerSession.Cancel]) ends it with the reason's StatusReport; one that
// closes it ([ServerSession.Close]) keeps the transfer from starting. ctx
// is HandleExchange's without its cancellation — the context every
// observer of the session gets ([ServerSession.OnProgress] and its
// siblings).
func (r *Responder) OnSessionStarted(fn func(ctx context.Context, s *ServerSession, scope string)) (off func()) {
	return r.started.Add(func(ctx context.Context, s *ServerSession) { fn(ctx, s, s.scope) })
}

// Close closes every running transfer (BdxProtocol.ts:315-321 at 2fc8945be).
func (r *Responder) Close() {
	r.mu.Lock()
	sessions := make([]*ServerSession, 0, len(r.sessions))
	for s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()
	for _, s := range sessions {
		s.Close(errors.New("bdx: BDX protocol handler closed"))
	}
}

// HandleExchange serves the exchange peer opened with first, which it has
// already received: a SendInit or ReceiveInit whose designator names an
// enabled scope runs a session to its end; anything else is answered with
// a failure StatusReport. The exchange is closed when it returns. Mirrors
// BdxProtocol.onNewExchange (BdxProtocol.ts:166-270 at 2fc8945be) and
// #registerSession (:279-313).
func (r *Responder) HandleExchange(ctx context.Context, peer Peer, first Message, ex Exchange) {
	defer func() { _ = ex.Close() }()
	t := MessageType(first.Opcode)
	if first.ProtocolID != ProtocolID || (t != MessageSendInit && t != MessageReceiveInit) {
		// BdxProtocol.ts:263-268.
		r.logger.Warn("bdx.unexpected_new_exchange", slog.String("type", t.String()))
		_ = NewMessenger(ex, nil, 0).SendError(ctx, StatusUnexpectedMessage)
		return
	}
	logMessage(ctx, r.logger, peer, MessageEvent{ProtocolID: first.ProtocolID, Opcode: first.Opcode, Payload: first.Payload})
	init, err := DecodeInit(first.Payload)
	if err != nil {
		r.refuse(ctx, ex, err)
		return
	}
	entry, scope, file, creator, err := r.admit(peer, t, init)
	if err != nil {
		r.refuse(ctx, ex, err)
		return
	}
	sessCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	c := r.sessionClock()
	s := &ServerSession{logger: r.logger, values: context.WithoutCancel(ctx), peer: peer, scope: scope, file: file, initType: t, init: init, cancel: cancel, lastActivity: c.Now(), clock: c}
	m := NewMessenger(observedExchange{Exchange: ex, s: s}, c, entry.cfg.MessageTimeout)
	s.m = m
	// BdxProtocol.ts:220-226: one transfer per peer and scope — the check and the
	// session's registration are one step under mu, so two Inits cannot
	// both pass.
	if err := r.register(s, entry); err != nil {
		r.refuse(ctx, ex, err)
		return
	}
	defer r.unregister(s)
	// BdxProtocol.ts:227-229: the scope's additionalMrpDelay becomes the exchange's
	// peerAdditionalMrpDelay before the messenger takes it.
	if d := r.mrpDelayFor(entry.cfg); d != nil {
		if mx, ok := ex.(MrpDelayExchange); ok {
			mx.SetPeerAdditionalMrpDelay(*d)
		}
	}
	// BdxProtocol.ts:296-312: the sessionStarted listeners run before the transfer; a
	// session a listener closed does not start it.
	r.started.Emit(ctx, r.logger, observerPanic, "session_started", s)
	if sessCtx.Err() != nil {
		r.logger.Debug("bdx.closed_before_start", slog.String("scope", scope), slog.Uint64("node_id", uint64(peer.NodeID)))
		return
	}
	opts := ServeOptions{
		InitType: t, Init: init,
		// PersistedFileDesignator with a ScopedStorage names the file
		// `<scope>/<file>` (PersistedFileDesignator.ts:35-37), which the
		// Init must name exactly (bdx-session-initiator.ts:62-68).
		TransferFileDesignator: FileDesignator(scope + "/" + file),
		PreferredDriverModes:   entry.cfg.PreferredDriverModes,
		MaxBlockSize:           entry.cfg.MaxBlockSize,
		MaxTransferSize:        entry.cfg.MaxTransferSize,
		Open: func(ctx context.Context) (Blob, error) {
			return entry.storage.Open(ctx, file)
		},
		Progress:   s.progress,
		Finished:   s.finished,
		Cancelled:  s.cancelled,
		Negotiated: s.negotiated,
	}
	if creator != nil {
		opts.createSink = func(ctx context.Context) (Sink, error) { return creator.Create(ctx, file) }
	}

	_, err = Serve(sessCtx, m, opts)
	switch {
	case err == nil:
	case m.CancelReason() != nil && errors.Is(err, m.CancelReason()):
		r.logger.Info("bdx.transfer_cancelled", slog.String("scope", scope), slog.Uint64("node_id", uint64(peer.NodeID)), slog.Any("err", err))
	case isBdxFailure(err):
		// Debug: a peer could fill the log otherwise (BdxProtocol.ts:248-250).
		r.logger.Debug("bdx.transfer_failed", slog.String("scope", scope), slog.Uint64("node_id", uint64(peer.NodeID)), slog.Any("err", err))
	default:
		r.logger.Warn("bdx.transfer_failed", slog.String("scope", scope), slog.Uint64("node_id", uint64(peer.NodeID)), slog.Any("err", err))
	}
}

// admit resolves the Init's designator to the peer's registration and
// checks that the registration allows the Init and the file
// (BdxProtocol.ts:185-219 at 2fc8945be); creator is the storage a SendInit
// writes into.
func (r *Responder) admit(peer Peer, t MessageType, init Init) (entry *Registration, scope, file string, creator SinkStorage, err error) {
	fd := FileDesignator(init.FileDesignator)
	// Each part of the name becomes a storage context of its own, and there is
	// none for an empty part (BdxProtocol.ts:185-199).
	parts := strings.Split(fd.Text(), "/")
	scope = parts[0]
	r.mu.Lock()
	entry = r.scopes[scopeKey{peer: peer.key(), scope: scope}]
	r.mu.Unlock()
	if entry == nil || len(parts) != 2 || slices.Contains(strings.Split(parts[1], "."), "") {
		return nil, "", "", nil, newError(StatusFileDesignatorUnknown, "file designator %q names no enabled scope", fd.Text())
	}
	file = parts[1]
	// BdxProtocol.ts:201-219: the Init message and the file must be allowed.
	allowed := entry.cfg.AllowedInitMessages
	if allowed == nil {
		allowed = []MessageType{MessageReceiveInit}
	}
	if !slices.Contains(allowed, t) {
		return nil, "", "", nil, newError(StatusUnexpectedMessage, "%s for %q is not among the allowed init messages", t, fd.Text())
	}
	if entry.cfg.FileDesignators != nil && !slices.Contains(entry.cfg.FileDesignators, fd.Text()) {
		return nil, "", "", nil, newError(StatusFileDesignatorUnknown, "the peer may not transfer the file %q", fd.Text())
	}
	if t == MessageSendInit {
		var ok bool
		if creator, ok = entry.storage.(SinkStorage); !ok {
			return nil, "", "", nil, newError(StatusFileDesignatorUnknown, "file designator %q names no file of its scope", fd.Text())
		}
	}
	return entry, scope, file, creator, nil
}

// isBdxFailure reports a BDX [Error] or a peer's [StatusResponseError].
func isBdxFailure(err error) bool {
	if _, ok := AsError(err); ok {
		return true
	}
	var sre *StatusResponseError
	return errors.As(err, &sre)
}

// refuse is onNewExchange's catch (BdxProtocol.ts:255-261 at 2fc8945be): a BDX
// error is reported to the peer with its code and logged at info, not higher,
// since nothing keeps a peer from trying again; any other failure is logged at
// warn and the exchange closed without a report, as matter.js lets it reach
// the exchange manager's error handling (ExchangeManager.ts:487-488).
func (r *Responder) refuse(ctx context.Context, ex Exchange, err error) {
	if be, ok := AsError(err); ok {
		_ = NewMessenger(ex, nil, 0).SendError(ctx, be.Code)
		r.logger.Info("bdx.session_failed", slog.Any("err", err))
		return
	}
	r.logger.Warn("bdx.session_failed", slog.Any("err", err))
}

// register records s as running unless its peer runs a transfer in its
// scope already (#registerSession, BdxProtocol.ts:279-286 at 2fc8945be),
// or the registration admit read was released since: admit drops mu, so
// a Release or a forced DisablePeerForScope in between would otherwise
// let the transfer start under a released registration. matter.js has no
// such window — no await from the scope lookup to the session's
// registration (BdxProtocol.ts:185-226, :286 at 2fc8945be) — so the
// re-check under mu restores its atomicity and answers as an unknown
// scope (:197-199).
func (r *Responder) register(s *ServerSession, entry *Registration) error {
	key := scopeKey{peer: s.peer.key(), scope: s.scope}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.scopes[key] != entry {
		return newError(StatusFileDesignatorUnknown, "file designator %q names no enabled scope", FileDesignator(s.init.FileDesignator).Text())
	}
	if r.activeForLocked(key) != nil {
		return newError(StatusResponderBusy, "peer %d has a transfer in scope %q already", s.peer.NodeID, s.scope)
	}
	r.sessions[s] = struct{}{}
	return nil
}

func (r *Responder) unregister(s *ServerSession) {
	r.mu.Lock()
	delete(r.sessions, s)
	r.mu.Unlock()
	s.closed()
}

// ServerSession is one transfer a peer opened on a [Responder] — matter.js
// BdxSession as BdxProtocol announces it (BdxSession.ts): its peer, its
// scope and file, and the observers a listener of
// [Responder.OnSessionStarted] registers.
type ServerSession struct {
	// values is HandleExchange's ctx without its cancellation, the one
	// every observer of the session gets.
	values   context.Context //nolint:containedctx // the session's values for its observers
	peer     Peer
	scope    string
	file     string
	initType MessageType
	init     Init
	cancel   context.CancelCauseFunc
	// m is the session's messenger, which Cancel cancels.
	m *Messenger
	// ended is set once the transfer finished or was cancelled; the
	// session then no longer counts as running ([Responder.SessionFor]).
	ended atomic.Bool

	logger      *slog.Logger
	onProgress  observe.ContextListeners[transferProgress]
	onFinished  observe.ContextListeners[uint64]
	onCancelled observe.ContextListeners[struct{}]
	onClosed    observe.ContextListeners[struct{}]
	onMessage   observe.Listeners[MessageEvent]

	// mu guards the transfer's progress: every field below it.
	mu           sync.Mutex
	transferred  uint64
	total        *uint64
	result       *Result
	lastActivity time.Time
	clock        clock.Clock
	isClosed     bool
}

// transferProgress is what an OnProgress observer gets.
type transferProgress struct {
	transferred uint64
	total       *uint64
}

// observerPanic is the log message of a panic in an observer of a session.
const observerPanic = "bdx.observer_panic"

// MessageEvent is one message of a transfer, as its session sent or
// received it on the exchange: the line matter.js's exchange writes for
// every message (`Message « for: BDX/…`, `Message » for: …`), which the
// cert suite reads a transfer's counters and lengths from
// (support/chip-testing/test/cert/tc-bdx-support.ts:264-285 at 2fc8945be).
// Payload is the message's; [Decode] reads a BDX one.
type MessageEvent struct {
	// Sent is true for a message this side sent, false for one the peer
	// sent.
	Sent       bool
	ProtocolID uint16
	Opcode     uint8
	Payload    []byte
}

// OnMessage registers fn for every message the session sends or receives
// after the Init that opened it ([ServerSession.Init] is that one). Go
// only: matter.js logs the messages and has no observer for them. fn runs
// on the session's goroutine, in the order the messages go out and come
// in, and must not block.
func (s *ServerSession) OnMessage(fn func(MessageEvent)) {
	s.onMessage.Add(fn)
}

func (s *ServerSession) message(e MessageEvent) {
	s.onMessage.Emit(s.logger, observerPanic, "message", e)
}

// observedExchange logs a session's messages at debug and reports them to its
// [ServerSession.OnMessage] observers.
type observedExchange struct {
	Exchange
	s *ServerSession
}

func (o observedExchange) Send(ctx context.Context, protocolID uint16, opcode uint8, payload []byte) error {
	err := o.Exchange.Send(ctx, protocolID, opcode, payload)
	if err == nil {
		logMessage(ctx, o.s.logger, o.s.peer, MessageEvent{Sent: true, ProtocolID: protocolID, Opcode: opcode, Payload: payload})
		o.s.message(MessageEvent{Sent: true, ProtocolID: protocolID, Opcode: opcode, Payload: slices.Clone(payload)})
	}
	return err
}

// OnReceive passes a [ReceiveNotifier] of the wrapped exchange through; on
// an exchange without one it installs nothing, and the flow finishes the
// transfer at the read.
func (o observedExchange) OnReceive(fn func(Message)) {
	if rn, ok := o.Exchange.(ReceiveNotifier); ok {
		rn.OnReceive(fn)
	}
}

func (o observedExchange) Receive(ctx context.Context) (Message, error) {
	m, err := o.Exchange.Receive(ctx)
	if err == nil {
		logMessage(ctx, o.s.logger, o.s.peer, MessageEvent{ProtocolID: m.ProtocolID, Opcode: m.Opcode, Payload: m.Payload})
		o.s.message(MessageEvent{ProtocolID: m.ProtocolID, Opcode: m.Opcode, Payload: slices.Clone(m.Payload)})
	}
	return m, err
}

// Peer is the transfer's peer, the secure session and the exchange it runs on
// (BdxSession.peerAddress, BdxSession.session).
func (s *ServerSession) Peer() Peer { return s.peer }

// Scope and File are the two parts of the designator the peer named.
func (s *ServerSession) Scope() string { return s.scope }

// File is the file in the scope.
func (s *ServerSession) File() string { return s.file }

// InitType is the message that opened the transfer.
func (s *ServerSession) InitType() MessageType { return s.initType }

// Init returns a copy of the *Init that opened the transfer
// (BdxSession.initMessage, BdxSession.ts:118-133).
func (s *ServerSession) Init() Init {
	in := s.init
	in.FileDesignator = slices.Clone(in.FileDesignator)
	in.MetaData = slices.Clone(in.MetaData)
	return in
}

// Negotiated returns what the transfer settled on, false until the *Accept
// went out (BdxSession.transferParameters, BdxSession.ts:141-143).
func (s *ServerSession) Negotiated() (Result, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		return Result{}, false
	}
	return *s.result, true
}

// Transferred is the bytes moved so far (BdxSession.transferredBytes).
func (s *ServerSession) Transferred() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transferred
}

// LastActivity is when the transfer last reported progress, the session's
// start before it did.
func (s *ServerSession) LastActivity() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActivity
}

// OnProgress registers fn for progressInfo (BdxSession.ts:94-96).
//
// fn may run on the exchange's receive goroutine: over an exchange that
// is a [ReceiveNotifier], the final progress of a sending transfer goes
// out as the peer's BlockAckEof arrives, on the receive path. fn must
// therefore not block — in particular not wait for a message or an
// acknowledgement of the same exchange manager, which that goroutine
// delivers — and must not call back into the exchange; work that waits
// belongs on a goroutine of fn's own.
//
// Every observer of a session gets the session's ctx: HandleExchange's
// without its cancellation. The observers of an event run in the order they
// were registered; a panic in one is logged and the others still run.
func (s *ServerSession) OnProgress(fn func(ctx context.Context, transferred uint64, total *uint64)) {
	s.onProgress.Add(func(ctx context.Context, p transferProgress) { fn(ctx, p.transferred, p.total) })
}

// OnFinished registers fn for progressFinished (BdxSession.ts:145-147).
//
// fn may run on the exchange's receive goroutine, as the peer's final
// BlockAckEof arrives over a [ReceiveNotifier] exchange, under the same
// constraint as a [ServerSession.OnProgress] observer: it must not block
// or call back into the exchange.
func (s *ServerSession) OnFinished(fn func(ctx context.Context, total uint64)) {
	s.onFinished.Add(fn)
}

// OnCancelled registers fn for progressCancelled (BdxSession.ts:149-151).
func (s *ServerSession) OnCancelled(fn func(ctx context.Context)) {
	s.onCancelled.Add(func(ctx context.Context, _ struct{}) { fn(ctx) })
}

// OnClosed registers fn for the session's end, success or not
// (BdxSession.closed, BdxSession.ts:242-244).
func (s *ServerSession) OnClosed(fn func(ctx context.Context)) {
	s.onClosed.Add(func(ctx context.Context, _ struct{}) { fn(ctx) })
}

// Close ends the transfer with cause, without a message to the peer
// (BdxSession.close, BdxSession.ts:279-286 at 2fc8945be): its context is
// cancelled, the flow stops at its next wait.
func (s *ServerSession) Close(cause error) {
	s.cancel(cause)
}

// Cancel ends the transfer with reason and returns at once; only the first
// call counts. A wait for a message ends at once; a send under way
// finishes first; once this side sent the BlockEof it does nothing, as the
// peer has all data; otherwise the transfer ends with a StatusReport
// carrying reason's code — also when Cancel runs before the transfer
// started (an [Responder.OnSessionStarted] listener), then before the file
// is opened. Mirrors matter.js
// packages/protocol/src/bdx/BdxSession.ts:257-273 (at 2fc8945be) (cancel).
func (s *ServerSession) Cancel(reason *Error) {
	s.m.Cancel(reason)
}

func (s *ServerSession) negotiated(_ context.Context, res Result) {
	s.mu.Lock()
	s.result = &res
	s.lastActivity = s.clock.Now()
	s.mu.Unlock()
}

func (s *ServerSession) progress(ctx context.Context, transferred uint64, total *uint64) {
	s.mu.Lock()
	s.transferred = transferred
	s.total = total
	s.lastActivity = s.clock.Now()
	s.mu.Unlock()
	s.onProgress.Emit(ctx, s.logger, observerPanic, "progress", transferProgress{transferred, total})
}

// finished marks the session ended, then tells its observers. matter.js
// emits progressFinished while its session is still active and drops the
// session only in processTransfer's finally (BdxSession.ts:189, :204-205
// at 2fc8945be); here the session ends first, so an ApplyUpdateRequest
// served on another goroutine as the observers run already finds it
// ended. No observer in this module reads SessionFor inside the finished
// hook, so the order is ours to choose.
func (s *ServerSession) finished(ctx context.Context, total uint64) {
	s.ended.Store(true)
	s.onFinished.Emit(ctx, s.logger, observerPanic, "finished", total)
}

// cancelled tells the observers of a cancelled transfer, then marks the
// session ended — matter.js's order (BdxSession.ts:187, :204-205 at
// 2fc8945be), kept here because an observer reads SessionFor inside this
// hook: the controller's update manager, on the Cancelled status, looks
// for the peer's running transfer before it triggers the next update
// (controller/softwareupdate triggerQueuedUpdate). No ApplyUpdateRequest
// races a cancelled transfer: the provider forces its close.
func (s *ServerSession) cancelled(ctx context.Context) {
	s.onCancelled.Emit(ctx, s.logger, observerPanic, "cancelled", struct{}{})
	s.ended.Store(true)
}

func (s *ServerSession) closed() {
	s.mu.Lock()
	if s.isClosed {
		s.mu.Unlock()
		return
	}
	s.isClosed = true
	s.mu.Unlock()
	s.onClosed.Emit(s.values, s.logger, observerPanic, "closed", struct{}{})
}
