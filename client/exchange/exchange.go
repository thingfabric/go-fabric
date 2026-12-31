// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/protocol/MessageExchange.ts (matter.js) — pin lifts are followed function by function.

package exchange

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// Message is one message received on an exchange.
type Message struct {
	// Counter is the message counter of the packet header.
	Counter datatype.MessageCounter
	// ProtocolID and Opcode name the message.
	ProtocolID uint16
	Opcode     uint8
	// vendorID qualifies ProtocolID, 0 for the common protocols. A vendor's
	// protocol is another one, whatever its 16 bits: no handler takes it and
	// no exchange of a common protocol does ([Message.of]).
	vendorID uint16
	// ExchangeID is the exchange the message belongs to.
	ExchangeID datatype.ExchangeID
	// Initiator is the sender's I flag.
	Initiator bool
	// RequiresAck is the R flag; HasAck and AckCounter the piggybacked
	// acknowledgement.
	RequiresAck bool
	HasAck      bool
	AckCounter  datatype.MessageCounter
	// Payload is the application payload.
	Payload []byte
}

// of reports whether m is a message of the common protocol. Mirrors matter.js,
// whose protocol id is the vendor's and the protocol's in one number
// (packages/protocol/src/codec/MessageCodec.ts:468-469 at 2fc8945be).
func (m *Message) of(protocol uint16) bool { return m.vendorID == 0 && m.ProtocolID == protocol }

func (m *Message) isStandaloneAck() bool {
	return m.of(mrp.SecureChannelProtocolID) && mrp.SCOpcode(m.Opcode) == mrp.StandaloneAckOpcode
}

func (m *Message) isStatusReport() bool {
	return m.of(mrp.SecureChannelProtocolID) && mrp.SCOpcode(m.Opcode) == mrp.SCOpcodeStatusReport
}

// Options configures [Manager.Initiate] — matter.js
// MessageExchange.Options (MessageExchange.ts:1339-1374).
type Options struct {
	// SuppressPeerLoss waives the peer-loss report for this exchange —
	// matter.js MessageExchange.Options.suppressPeerLoss
	// (MessageExchange.ts:1372-1373).
	SuppressPeerLoss bool

	// OnSend is called before every transmission of a message on the
	// exchange with its retransmission number: 0 for a first
	// transmission (a standalone ack included), n for the n-th
	// retransmission — matter.js MessageExchange.Options.onSend
	// (MessageExchange.ts:1343 at 2fc8945be), a SendNotifier (:1389),
	// called at :825 and :1017. It runs on the sending
	// goroutine, for a first transmission with the exchange locked, so it
	// must not block for long or call back into the exchange.
	OnSend func(retransmission int)

	// AddressOverride sends the exchange's messages to this route instead
	// of the session's, leaving the session's route and its other
	// exchanges alone — matter.js MessageExchange.Options.addressOverride
	// (MessageExchange.ts:1370 at 2fc8945be; every transmission takes it,
	// MessageExchange.ts:531, MessageExchange.ts:828-831,
	// MessageExchange.ts:1027). The zero route sends to the session's route; so
	// does a route of another transport than the session's, and a session
	// bound to a channel always sends on it.
	AddressOverride route.Route

	// PeerAdditionalMrpDelay, when set, is the peer-medium MRP margin of
	// the exchange's sends, in place of the session's peer margins for the
	// exchange's protocol — matter.js MessageExchange.Options
	// peerAdditionalMrpDelay (MessageExchange.ts:1357-1364), which a
	// network profile supplies per interaction (PeerExchangeProvider.ts:87-89,
	// PeerConnection.ts:118-121). The margin applied is the larger of it
	// and the manager's [Config].LocalAdditionalMrpDelay
	// (MessageExchange.ts:1281-1284 at 2fc8945be).
	PeerAdditionalMrpDelay *time.Duration

	// OnReceive is called with every message the exchange takes, a
	// duplicate and a standalone ack included, and whether it is a
	// duplicate — matter.js MessageExchange.Options.onReceive
	// (MessageExchange.ts:1348 at 2fc8945be), a ReceiveNotifier (:1394),
	// stored at :342 and called at :512 after the protocol check with the
	// duplicate flag onMessageReceived takes (:488). It runs on the
	// receive goroutine before the acknowledgement bookkeeping, so it must
	// not block and must not call back into the exchange or the manager.
	// [Exchange.SetReceiveNotifier] installs one on an exchange the peer
	// opened.
	OnReceive func(msg *Message, duplicate bool)

	// OnClosing is called once, when the exchange starts to close — a
	// Close, an Abort or its final close, whichever comes first. A network
	// profile's slot is released there: matter.js releases it on the
	// exchange's closing or closed event, whichever fires first
	// (PeerExchangeProvider.ts:131-136). It must not block.
	OnClosing func()
}

// SendOptions configures [Exchange.Send] — matter.js ExchangeSendOptions
// (MessageExchange.ts:82-165).
type SendOptions struct {
	// ExpectAckOnly makes a reply that carries data in place of a
	// standalone ack an [ErrUnexpectedMessage].
	ExpectAckOnly bool
	// ExpectedProcessingTime is the peer's processing time for the final
	// wait after the last retransmission; 0 is
	// [DefaultExpectedProcessingTime].
	ExpectedProcessingTime time.Duration
	// SuppressAck sends without requesting an acknowledgement (a
	// CloseSession or Busy StatusReport).
	SuppressAck bool
	// DisableMRP sends once, without retransmission and without waiting
	// for the acknowledgement.
	DisableMRP bool
	// MaxRetransmissions caps the transmissions; 0 is [MaxTransmissions],
	// a negative value is unlimited.
	MaxRetransmissions int
	// MaxRetransmissionTime caps each backoff, never below the peer's idle
	// interval; 0 is no cap.
	MaxRetransmissionTime time.Duration
	// InitialRetransmissionTime is added to every backoff.
	InitialRetransmissionTime time.Duration
	// RetransmissionTimeLimit ends the retransmissions by time, counted
	// from the first transmission; 0 sets no such end. The first
	// [MaxTransmissions] go out regardless of it. What follows its end is
	// what follows MaxRetransmissions: the final wait, then the failure.
	// Mirrors matter.js ExchangeSendOptions.retransmissionTimeLimit
	// (MessageExchange.ts:148-154 at 2fc8945be, matter.js #4794).
	RetransmissionTimeLimit time.Duration
	// BackoffOffset is the transmission number the MRP backoff of this
	// send starts at, so a new exchange continues the schedule of one it
	// replaces; it does not count against MaxRetransmissions. Mirrors
	// ExchangeSendOptions.backoffOffset (MessageExchange.ts:156-161).
	BackoffOffset int
	// SuppressPeerLoss waives the peer-loss report for this send.
	SuppressPeerLoss bool
	// AckWaitAbort, once closed, makes Send return nil after one
	// transmission: it waits for no acknowledgement and retransmits no more.
	// That one transmission goes out even when AckWaitAbort was closed
	// before the call; only ctx, matter.js's abort, prevents it. The message stays
	// unacknowledged for [Exchange.Close]. Mirrors matter.js
	// ExchangeSendOptions.ackWaitAbort (MessageExchange.ts:125-130 at 2fc8945be).
	AckWaitAbort <-chan struct{}
	// OnTransmitted, when set, is called by Send itself between the
	// transmission and the wait for the acknowledgement: once for a message
	// that reached the channel, with or without MRP and whatever AckWaitAbort
	// says, and not at all when the channel refused it or ctx was done
	// before. A retransmission does not call it. Mirrors matter.js
	// ExchangeSendOptions.onTransmitted (MessageExchange.ts:132-137 at
	// 2fc8945be, called at MessageExchange.ts:830-833); the CASE
	// responder's Success completes its session's establishment with it.
	// The field makes SendOptions not comparable.
	OnTransmitted func()
}

// ReceiveOptions configures [Exchange.Next] — matter.js
// ExchangeReceiveOptions (MessageExchange.ts:167-181 at 2fc8945be).
type ReceiveOptions struct {
	// Timeout overrides the computed wait; 0 computes it from
	// [MaxPeerResponseTime].
	Timeout time.Duration
	// ExpectedProcessingTime enters the computed wait; 0 is
	// [DefaultExpectedProcessingTime].
	ExpectedProcessingTime time.Duration
	// SuppressPeerLoss waives the peer-loss report for this wait.
	SuppressPeerLoss bool
	// Abort, once closed, ends the wait with [ErrReceiveAborted]: the
	// receiving half of [SendOptions].AckWaitAbort. Nil never aborts.
	Abort <-chan struct{}
}

// pending is the reliable message an exchange waits to have acknowledged.
type pending struct {
	counter    datatype.MessageCounter
	datagram   []byte
	hasAck     bool
	ackCounter datatype.MessageCounter
	// event is the message's observer event, nil without an observer:
	// a retransmission reports it again (observe.go).
	event *exchangeseam.MessageEvent
	// span is the send's matter.mrp.send span, the zero Span untraced;
	// retransmissions counts what [Exchange.retransmit] sent again of it.
	// Both under the exchange's lock.
	span            tracing.Span
	retransmissions int
	// spanMu orders the span's calls into the tracer after the first
	// transmission — a retransmit event, the end — outside the exchange's
	// lock (tracer code never runs under it); spanEnded, under spanMu,
	// keeps a retransmit event from following the end.
	spanMu    sync.Mutex
	spanEnded bool
	started   time.Time
	done      chan sendResult
	resolved  bool
}

type sendResult struct {
	msg *Message
	err error
}

// resolve completes the send that waits on p, once.
func (p *pending) resolve(msg *Message, err error) {
	if p.resolved {
		return
	}
	p.resolved = true
	p.done <- sendResult{msg: msg, err: err}
}

// Exchange is one exchange this node initiated. Send and Next are not
// meant for concurrent use with each other on one exchange (an exchange
// is one conversation), but every method is safe to call from any
// goroutine.
type Exchange struct {
	m                *Manager
	session          *Session
	id               datatype.ExchangeID
	protocol         uint16
	suppressPeerLoss bool
	initiator        bool
	index            uint32
	done             chan struct{}
	// handshake marks the exchange a Sigma1 opened on an inbound unsecured
	// session; set before the session holds it, guarded by the session's
	// lock after.
	handshake bool

	// mu guards the exchange's state: every field below it except
	// addressOverride, which newExchange fixes and dest reads without it.
	// It covers the delivery queue, the acknowledgement and retransmission
	// state, the close state and the activity times.
	mu              sync.Mutex
	addressOverride route.Route
	// peerAdditional is [Options].PeerAdditionalMrpDelay.
	peerAdditional *time.Duration
	// onClosing is [Options].OnClosing, run once by notifyClosing.
	onClosing       func()
	onClosingOnce   sync.Once
	onSend          func(retransmission int)
	onReceive       func(msg *Message, duplicate bool)
	onQueued        func(msg *Message) // [Exchange.SetQueueNotifier]
	queue           []*Message
	signal          chan struct{}
	sentToAck       *pending
	receivedToAck   *Message
	ackTimer        clock.Timer
	retransTimer    clock.Timer
	retransInterval time.Duration
	retransGen      uint64   // the armed timer's number: one stopped too late finds another
	retransArmed    bool     // the retransmission timer runs (no transmission in flight)
	ackWaitEnded    *pending // the pending message whose ack wait AckWaitAbort ended
	retransCount    int
	lastTransmitAt  time.Time // the last transmission of a non-ack message
	// firstTransmitAt is the first transmission of the reliable message
	// sent last — matter.js #firstTransmissionAt (MessageExchange.ts:822-824
	// at 2fc8945be), which RetransmissionTimeLimit counts from.
	firstTransmitAt time.Time
	sendOpts        SendOptions
	used            bool
	// sentOpcode is the opcode of the last message sent, not an
	// acknowledgement; waitTimeout the timeout of the last wait for the
	// peer's next message ([Exchange.Next]). A Sigma1 refused for the
	// handshake this exchange runs reads both ([Manager.answerBusy]).
	sentOpcode  uint8
	waitTimeout time.Duration
	// busyWait is, on the exchange of a refused Sigma1, the minimum wait
	// time its Busy answer states ([Manager.sendBusy]); set before the
	// answer runs.
	busyWait      uint16
	closing       bool
	closed        bool
	evicted       bool // [Exchange.takePlace]
	closeCause    error
	closeTimer    clock.Timer
	receivedCount int
	lastActive    time.Time
	// registeredBefore is the manager's registration count when the
	// exchange was created: the peer loss it reports spares the sessions
	// registered since (ExchangeManager.ts:623 at 2fc8945be).
	registeredBefore uint64
	// queuedCounted are the queued messages counted as delivered work
	// (Manager.inflight), held the ones the reader took and has not yet
	// come back from: its next Next, Send, Close or Abort ends their
	// count, as the exchange's end ends every count.
	queuedCounted int
	held          int
}

// countQueuedLocked counts a message queued for the reader as work in
// hand. The caller holds x.mu.
func (x *Exchange) countQueuedLocked() {
	if x.closed {
		return
	}
	x.queuedCounted++
	x.m.inflight.Enter(inflight.ExchangeDelivered)
}

// takeCountedLocked moves one queued message's count to the reader. The
// caller holds x.mu.
func (x *Exchange) takeCountedLocked() {
	if x.queuedCounted > 0 {
		x.queuedCounted--
		x.held++
	}
}

// releaseHeldLocked ends the count of the messages the reader took: it
// is back on the exchange. The caller holds x.mu.
func (x *Exchange) releaseHeldLocked() {
	if x.held > 0 {
		x.m.inflight.Add(inflight.ExchangeDelivered, -int64(x.held))
		x.held = 0
	}
}

// newExchange builds an exchange we initiate (initiator) or one the peer
// opened; index is its key in the manager's table.
func newExchange(m *Manager, s *Session, id datatype.ExchangeID, protocol uint16, initiator bool, opts Options) *Exchange {
	index := uint32(id)
	if initiator {
		index |= initiatedExchangeFlag
	}
	return &Exchange{
		m:         m,
		session:   s,
		id:        id,
		protocol:  protocol,
		initiator: initiator,
		index:     index,
		// An exchange the peer opened is in use from its first message
		// (MessageExchange.ts:241).
		used:             !initiator,
		suppressPeerLoss: opts.SuppressPeerLoss,
		addressOverride:  opts.AddressOverride,
		peerAdditional:   opts.PeerAdditionalMrpDelay,
		onClosing:        opts.OnClosing,
		onSend:           opts.OnSend,
		onReceive:        opts.OnReceive,
		done:             make(chan struct{}),
		signal:           make(chan struct{}, 1),
		lastActive:       m.clock.Now(),
		registeredBefore: m.registrations.Load(),
	}
}

// ID is the exchange id.
func (x *Exchange) ID() datatype.ExchangeID { return x.id }

// SetQueueNotifier installs fn, called on the receive goroutine with every
// message the exchange queues for [Exchange.Next], just before it is
// queued: never a duplicate, a standalone acknowledgement or a message the
// acknowledgement checks drop (MessageExchange.ts:514-574 at 2fc8945be,
// the queue write at :575), so fn sees exactly the messages Next will
// return, before Next can return them. Unlike [Options].OnReceive, which matter.js calls for every
// message before those checks (:512), it is Go only: a protocol that acts
// on a message at its arrival — the BDX flow finishing a transfer at its
// final BlockAckEof — must not act on one the exchange then drops. fn must
// not block and must not call back into the exchange or the manager. A
// later call replaces fn; nil removes it.
func (x *Exchange) SetQueueNotifier(fn func(msg *Message)) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.onQueued = fn
}

// SetReceiveNotifier installs fn as the exchange's receive notifier when
// none is set — the [Options].OnReceive of an exchange obtained after its
// creation, such as one the peer opened, which the manager accepts
// without options. Mirrors matter.js MessageExchange's onReceive setter
// (MessageExchange.ts:398-402 at 2fc8945be): a notifier already in place
// stays. fn sees the messages that arrive after the call, with the same
// contract as [Options].OnReceive.
func (x *Exchange) SetReceiveNotifier(fn func(msg *Message, duplicate bool)) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.onReceive == nil {
		x.onReceive = fn
	}
}

// dest is where the exchange's messages go: the override, or the
// session's current route.
func (x *Exchange) dest() route.Route {
	r := x.session.Route()
	if x.addressOverride.IsValid() && x.addressOverride.Transport() == r.Transport() {
		return x.addressOverride
	}
	return r
}

// InteractionModelRevision is our own Interaction Model revision
// ([Manager.InteractionModelRevision]), for the messages sent on x.
func (x *Exchange) InteractionModelRevision() datatype.InteractionModelRevision {
	return x.m.InteractionModelRevision()
}

// Session is the session the exchange runs on.
func (x *Exchange) Session() *Session { return x.session }

// Done is closed once the exchange is closed and left the manager.
func (x *Exchange) Done() <-chan struct{} { return x.done }

// HasUnackedMessage reports whether a message we sent still waits for its
// acknowledgement — matter.js MessageExchange.ts:458-465. The exchange
// cannot send again in that state, so a handshake skips its best-effort
// error report.
func (x *Exchange) HasUnackedMessage() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.sentToAck != nil
}

// RetransmissionCount is the number of retransmissions of the message the
// exchange sent last, reset by a new send and by its acknowledgement —
// matter.js MessageExchange.ts:453-456 (retransmissionCount): the counter
// of :305, reset at :551 (ack), :654 (send) and :845 (first
// transmission), incremented at :963 and taken back at :981 when only the
// final wait remains.
func (x *Exchange) RetransmissionCount() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.retransCount
}

// RetransmissionRestartSaving compares this exchange's pace with a fresh
// one's, for a caller that may send again on another exchange: the interval
// of the retransmission timer armed last, less the interval a send without
// BackoffOffset and InitialRetransmissionTime starts with
// ([Exchange.baseBackoffLocked]). It is never negative, and 0 before the
// exchange armed a timer. Mirrors matter.js MessageExchange.ts:1321-1335
// (retransmissionRestartSaving) at 2fc8945be, which reads the last timer's
// interval whether or not it still runs.
func (x *Exchange) RetransmissionRestartSaving() time.Duration {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.retransTimer == nil {
		return 0
	}
	return max(0, x.retransInterval-x.baseBackoffLocked())
}

// considerClosed is matter.js MessageExchange.ts:419-421: closed, or —
// for an exchange we initiated — closing.
func (x *Exchange) considerClosed() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.considerClosedLocked()
}

// considerClosedLocked is [Exchange.considerClosed] with x.mu held.
func (x *Exchange) considerClosedLocked() bool {
	return x.closed || (x.initiator && x.closing)
}

// ended reports whether the exchange is closing or closed: its handler is
// done with it.
func (x *Exchange) ended() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.closing || x.closed
}

// ConsiderClosed reports whether the exchange counts as closed: closed,
// or — for an exchange we initiated — closing. It is matter.js
// MessageExchange.considerClosed (MessageExchange.ts:419-421), which a
// CASE responder reads before its error report (CaseServer.ts:84-88).
func (x *Exchange) ConsiderClosed() bool { return x.considerClosed() }

// takeFirst removes msg, the message that opened a peer-opened exchange,
// from the queue [Exchange.Next] reads: its handler receives it directly.
func (x *Exchange) takeFirst(msg *Message) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for i, q := range x.queue {
		if q == msg {
			x.queue = append(x.queue[:i], x.queue[i+1:]...)
			x.takeCountedLocked()
			return
		}
	}
}

// holdsPlace reports whether the exchange counts against
// [MaxConcurrentExchangesPerSession] — neither considered closed nor
// evicted — and when it was last active.
func (x *Exchange) holdsPlace() (lastActive time.Time, counts bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.lastActive, !x.evicted && !x.considerClosedLocked()
}

// takePlace marks the exchange evicted; it reports false when it holds no
// place any longer.
func (x *Exchange) takePlace() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.evicted || x.considerClosedLocked() {
		return false
	}
	x.evicted = true
	return true
}

// evict ends an exchange whose place another one takes. One this node
// initiated closes as matter.js closes it ([Exchange.Close]). One the peer
// opened ends at once: a graceful close keeps an unacknowledged message, the
// send that waits for it and the handler's goroutine for the peer's whole
// retransmission schedule, whose intervals the peer states. Its message
// loses the retransmissions left; an acknowledgement still owed goes out.
func (x *Exchange) evict() {
	if x.initiator {
		x.Close()
		return
	}
	x.abort(nil)
}

// notifySentLocked records a transmission (MessageExchange.ts:428-431).
func (x *Exchange) notifySentLocked() {
	x.lastActive = x.m.clock.Now()
	x.session.notifyActivity(false)
}

// Send sends one message on the exchange and, when it travels reliably,
// returns once the peer acknowledged it. Mirrors matter.js
// MessageExchange.ts:648-880 (send, #send) at 2fc8945be:
//
//   - a closed exchange refuses; matter.js's refuses once it closed with a
//     cause (MessageExchange.ts:649-651);
//   - the message asks for an acknowledgement unless SuppressAck
//     (MessageExchange.ts:706); a StatusReport travels on the Secure Channel
//     protocol whatever the exchange's protocol (MessageExchange.ts:710-711);
//   - a send while the previous message is unacknowledged is an
//     [ErrFlow] (MessageExchange.ts:715-719);
//   - the acknowledgement owed for the last received message rides
//     along, and its standalone-ack timer stops (MessageExchange.ts:725-732);
//   - the message is retransmitted on the MRP schedule until
//     acknowledged; after the last transmission and the final wait the
//     send fails with a [*PeerUnresponsiveError] (MessageExchange.ts:798-820,
//     MessageExchange.ts:956-1040);
//   - a failure with nothing received on the exchange that shows the
//     peer gone reports it to the manager's PeerLost hook
//     (MessageExchange.ts:656-667, MessageExchange.ts:674-681).
//
// A ctx already done sends nothing; a ctx done while waiting for the
// acknowledgement stops the retransmissions and leaves the message
// unacknowledged (MessageExchange.ts:852-865). Both return ctx's error.
//
// [SendOptions.OnTransmitted] runs after the first transmission, before
// the acknowledgement wait.
//
// A reliable send with a tracer is a matter.mrp.send span, from the call
// to the acknowledgement or the give-up, a retransmit event per
// retransmission.
func (x *Exchange) Send(ctx context.Context, opcode uint8, payload []byte, opts SendOptions) (err error) {
	var sp tracing.Span
	var traced *pending
	if x.m.trace.Enabled() && !opts.SuppressAck && !opts.DisableMRP && x.session.UsesMRP() {
		ctx, sp = x.m.trace.Start(ctx, contract.SpanMRPSend, contract.SpanClient)
		defer func() { x.endSendSpan(sp, traced, err) }()
	}
	x.mu.Lock()
	x.releaseHeldLocked()
	if x.closed {
		cause := x.closeCause
		x.mu.Unlock()
		return closedError(cause)
	}
	if err := ctx.Err(); err != nil {
		x.mu.Unlock()
		return err
	}
	x.sendOpts = opts
	x.retransCount = 0
	p, err := x.transmitLocked(opcode, payload, nil)
	if p != nil && sp.Active() {
		p.span, traced = sp, p
	}
	if err == nil && p != nil && isClosed(opts.AckWaitAbort) {
		// The ack wait was ended before the transmission completed
		// (MessageExchange.ts:835-838).
		x.endAckWaitLocked(p)
		p = nil
	}
	x.mu.Unlock()
	if err == nil && opts.OnTransmitted != nil {
		opts.OnTransmitted()
	}
	if err == nil && p != nil {
		release := x.m.holdAckWait(x, p)
		err = x.awaitAck(ctx, p, opts.ExpectAckOnly, opts.AckWaitAbort)
		release()
	}
	if err != nil && x.reportsPeerLoss(opts.SuppressPeerLoss) && (errors.Is(err, ErrTransient) || errors.Is(err, ErrNetwork)) {
		x.m.exchangePeerLost(x, err)
	}
	return err
}

// endSendSpan ends the matter.mrp.send span sp of the send that left p
// pending (nil when nothing went out reliably): detached from p under the
// exchange's lock, then marked ended under p.spanMu, which a retransmit
// event takes too, so none follows; then its attributes, its failure —
// every error the send returns — and its end, outside the exchange's
// lock.
func (x *Exchange) endSendSpan(sp tracing.Span, p *pending, err error) {
	retransmissions := 0
	if p != nil {
		x.mu.Lock()
		retransmissions = p.retransmissions
		p.span = tracing.Span{}
		x.mu.Unlock()
		p.spanMu.Lock()
		defer p.spanMu.Unlock()
		p.spanEnded = true
	}
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TraceSessionID, int(x.session.ID())),
			slog.Int(contract.TraceExchangeID, int(x.id)),
			slog.Int(contract.TraceRetransmissions, retransmissions),
		)
		if p != nil {
			sp.SetAttributes(slog.Uint64(contract.TraceMessageCounter, uint64(p.counter)))
		}
	}
	sp.Fail(err)
	sp.End()
}

// closedError is the error of a call on a closed exchange.
func closedError(cause error) error {
	if cause == nil {
		return ErrExchangeClosed
	}
	return fmt.Errorf("%w: %w", ErrExchangeClosed, cause)
}

// reportsPeerLoss is matter.js MessageExchange.ts:674-681: only an
// exchange that never heard from the peer is evidence the peer is gone.
func (x *Exchange) reportsPeerLoss(suppressed bool) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return !x.suppressPeerLoss && !x.session.suppressPeerLoss && !suppressed && x.receivedCount == 0
}

// transmitAckLocked sends a standalone ack of counter, its result
// discarded as at every standalone ack of the exchange.
func (x *Exchange) transmitAckLocked(counter *datatype.MessageCounter) {
	_, _ = x.transmitLocked(uint8(mrp.StandaloneAckOpcode), nil, counter)
}

// transmitLocked frames and sends one message. ackFor is the counter a
// standalone ack acknowledges, nil for any other message. It returns the
// pending entry of a reliable message.
func (x *Exchange) transmitLocked(opcode uint8, payload []byte, ackFor *datatype.MessageCounter) (*pending, error) {
	isAck := ackFor != nil
	// Without MRP nothing asks for an acknowledgement and no standalone
	// ack is sent (MessageExchange.ts:706, :712-714).
	usesMRP := x.session.UsesMRP()
	if isAck && !usesMRP {
		return nil, nil
	}
	requiresAck := !x.sendOpts.SuppressAck && !isAck && usesMRP
	protocol := x.protocol
	if isAck || mrp.SCOpcode(opcode) == mrp.SCOpcodeStatusReport {
		protocol = mrp.SecureChannelProtocolID
	}
	if x.sentToAck != nil && !isAck {
		return nil, fmt.Errorf("%w: the previous message %d is not acknowledged yet", ErrFlow, x.sentToAck.counter)
	}
	x.used = true
	x.sentOpcode = opcode
	x.notifySentLocked()
	proto := message.ProtocolHeader{
		Initiator:  x.initiator,
		NeedsAck:   requiresAck,
		Opcode:     opcode,
		ExchangeID: x.id,
		ProtocolID: protocol,
	}
	switch {
	case isAck:
		proto.HasAck, proto.AckCounter = true, *ackFor
	case x.receivedToAck != nil && usesMRP:
		proto.HasAck, proto.AckCounter = true, x.receivedToAck.Counter
		x.stopAckTimerLocked()
		x.receivedToAck = nil
	}
	datagram, counter, err := x.m.seal(x.session, proto, payload, 0)
	if err != nil {
		return nil, err
	}
	if err := x.session.checkSize(datagram); err != nil {
		return nil, err
	}
	reliable := requiresAck && !x.sendOpts.DisableMRP
	if reliable {
		// The first transmission's time, taken before the send notifier
		// runs, as matter.js sets #firstTransmissionAt before #onSend
		// (MessageExchange.ts:822-825 at 2fc8945be): RetransmissionTimeLimit
		// counts from the moment the notifier reports, whatever happens on
		// the clock before the retransmission timer is armed.
		x.firstTransmitAt = x.m.clock.Now()
	}
	if x.onSend != nil {
		x.onSend(0)
	}
	var p *pending
	if reliable {
		p = &pending{
			counter:    counter,
			datagram:   datagram,
			hasAck:     proto.HasAck && !isAck,
			ackCounter: proto.AckCounter,
			started:    x.m.clock.Now(),
			done:       make(chan sendResult, 1),
		}
		x.sentToAck = p
	}
	if err := x.m.send(x.session, x.dest(), datagram); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNetwork, err)
	}
	if x.m.observing() {
		// Under x.mu: the observer only records (exchangeseam.ObserveMessages).
		ev := x.m.messageEvent(x.session, true, proto, counter, payload)
		x.m.emitMessage(ev)
		if p != nil {
			p.event = &ev
		}
	}
	if !isAck {
		x.lastTransmitAt = x.m.clock.Now() // MessageExchange.ts:840-842
	}
	if p != nil {
		x.retransCount = 0
		x.armRetransLocked(p, x.backoffLocked(0), x.expectedProcessingTimeLocked())
	}
	return p, nil
}

func (x *Exchange) expectedProcessingTimeLocked() time.Duration {
	if x.sendOpts.ExpectedProcessingTime > 0 {
		return x.sendOpts.ExpectedProcessingTime
	}
	return DefaultExpectedProcessingTime
}

// awaitAck waits for the pending message's outcome.
func (x *Exchange) awaitAck(ctx context.Context, p *pending, expectAckOnly bool, ackWait <-chan struct{}) error {
	select {
	case <-ackWait:
		// MessageExchange.ts:853-865: the wait ends, the retransmissions
		// stop, the send resolves.
		x.mu.Lock()
		x.endAckWaitLocked(p)
		x.mu.Unlock()
		return nil
	case r := <-p.done:
		if r.err != nil {
			return r.err
		}
		if expectAckOnly && r.msg != nil && !r.msg.isStandaloneAck() {
			return &UnexpectedMessageError{Message: r.msg}
		}
		return nil
	case <-ctx.Done():
		// The ack wait ends with the timer: a retransmission already past
		// its unlock does not re-arm after the caller gave up. Mirrors matter.js
		// MessageExchange.ts:853-859 at 2fc8945be (#endAckWait, then the timer
		// stopped; the message stays pending for close()).
		x.mu.Lock()
		x.endAckWaitLocked(p)
		x.mu.Unlock()
		return ctx.Err()
	}
}

// dropPending ends p's wait as an acknowledgement would, without one: it
// is retransmitted no more, no longer pending for Close, and its send
// returns nil ([Manager.holdAckWait]).
func (x *Exchange) dropPending(p *pending) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.sentToAck == p {
		x.stopRetransTimerLocked()
		x.retransCount = 0
		x.sentToAck = nil
	}
	p.resolve(nil, nil)
}

// endAckWaitLocked stops p's retransmissions for good while p remains the
// exchange's unacknowledged message, which Close still waits for. Mirrors matter.js MessageExchange.ts:1042-1052
// (#endAckWait, #retransmits).
func (x *Exchange) endAckWaitLocked(p *pending) {
	x.ackWaitEnded = p
	x.stopRetransTimerLocked()
}

// retransmitsLocked reports whether p is still retransmitted: pending and
// its ack wait not ended (MessageExchange.ts:1050-1052).
func (x *Exchange) retransmitsLocked(p *pending) bool {
	return x.sentToAck == p && x.ackWaitEnded != p
}

// isClosed reports whether c is closed; a nil channel never is.
func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// bdxProtocolID is the Bulk Data Exchange protocol id (Core Spec §11.22.3).
const bdxProtocolID uint16 = 0x0002

// bdxMaxRetransmissionInterval bounds the wait between two transmissions
// on a BDX exchange so that the last of [MaxTransmissions] arrives before
// connectedhomeip's OTA requestor, which gives a transfer 30 s without a
// message, ends it: 30 s over the waits between them, less 100 ms on the
// way. Mirrors matter.js MessageExchange.ts:63-77
// (BDX_MAX_RETRANSMISSION_INTERVAL).
const bdxMaxRetransmissionInterval = 30*time.Second/(MaxTransmissions-1) - 100*time.Millisecond

// sendPad is the pad of our sends: [Exchange.sendAdditionalDelay] and the
// manager's fixed backoff (MessageExchange.ts:1303-1309).
func (x *Exchange) sendPad() Pad {
	return Pad{Additional: x.sendAdditionalDelay(), Fixed: x.m.localFixed}
}

// sendAdditionalDelay is the margin the backoff multiplies with the rest
// of the interval, taken from the slower of the two networks: the manager's
// LocalAdditionalMrpDelay or the peer's, which the exchange's
// PeerAdditionalMrpDelay states and otherwise the session's margins for the
// exchange's protocol.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:1281-1284 at 2fc8945be
// (#sendAdditionalDelay).
func (x *Exchange) sendAdditionalDelay() time.Duration {
	if x.peerAdditional != nil {
		return max(x.m.localAdditional, *x.peerAdditional)
	}
	peer, _ := MarginFor(x.session.peerMarginsNow(), x.protocol)
	return max(x.m.localAdditional, peer)
}

// backoffLocked is the scheduled wait after transmission n: the MRP
// interval for the peer's state, plus InitialRetransmissionTime, capped
// at max(MaxRetransmissionTime, peer idle interval), and on a BDX exchange
// at [bdxMaxRetransmissionInterval] even below the idle interval — matter.js
// MessageExchange.ts:1296-1319 (#backOffFor) at 2fc8945be, the offset
// added to n.
func (x *Exchange) backoffLocked(n int) time.Duration {
	return x.backoffForLocked(n+x.sendOpts.BackoffOffset, x.sendOpts.InitialRetransmissionTime)
}

// baseBackoffLocked is what [Exchange.backoffLocked] gives transmission 0 of
// a send whose options change nothing — matter.js #baseBackOff
// (MessageExchange.ts:1266-1271 at 2fc8945be).
func (x *Exchange) baseBackoffLocked() time.Duration { return x.backoffForLocked(0, 0) }

// budgetSpentLocked reports whether the send ends before transmission
// number n: at MaxRetransmissions (negative sets no bound), or at
// RetransmissionTimeLimit from number [MaxTransmissions] on.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:938-949 at 2fc8945be
// (#isTransmissionBudgetSpent).
func (x *Exchange) budgetSpentLocked(n int) bool {
	if limit := x.sendOpts.MaxRetransmissions; limit >= 0 && n >= cmp.Or(limit, MaxTransmissions) {
		return true
	}
	limit := x.sendOpts.RetransmissionTimeLimit
	return limit > 0 && n >= MaxTransmissions && !x.firstTransmitAt.IsZero() && x.m.clock.Now().Sub(x.firstTransmitAt) >= limit
}

// backoffForLocked is #backOffFor (MessageExchange.ts:1296-1322 at
// 2fc8945be): the backoff of transmission n plus initial.
func (x *Exchange) backoffForLocked(n int, initial time.Duration) time.Duration {
	iv, active := x.session.timing()
	d := RetransmissionInterval(n, iv, active, x.m.rand(), x.sendPad())
	// Saturating: d is MaxInt64 once the unbounded fallback's backoff
	// saturated; matter.js MessageExchange.ts:1310-1312 at 2fc8945be.
	d = satAdd(d, initial)
	if x.sendOpts.MaxRetransmissionTime > 0 {
		d = min(d, max(x.sendOpts.MaxRetransmissionTime, iv.Idle))
	}
	if x.protocol == bdxProtocolID {
		d = min(d, bdxMaxRetransmissionInterval)
	}
	return d
}

func (x *Exchange) armRetransLocked(p *pending, d, expectedProcessingTime time.Duration) {
	x.retransInterval = d
	x.retransArmed = true
	x.retransGen++
	gen := x.retransGen
	x.retransTimer = x.m.clock.AfterFunc(d, func() { x.retransmit(p, expectedProcessingTime, gen) })
}

func (x *Exchange) stopRetransTimerLocked() {
	x.retransArmed = false
	x.retransGen++
	if x.retransTimer != nil {
		x.retransTimer.Stop()
	}
}

func (x *Exchange) stopAckTimerLocked() {
	if x.ackTimer != nil {
		x.ackTimer.Stop()
		x.ackTimer = nil
	}
}

// retransmit transmits the pending message again, or — once its
// transmissions are spent — waits a final MaxPeerResponseTime less the
// last backoff for the peer's own retransmissions, then fails the send.
// Mirrors matter.js MessageExchange.ts:956-1064 (#retransmitMessage,
// #initializeResubmission). expectedProcessingTime 0 is the final wait's
// expiry. gen is retransGen as the caller knows it: a timer that fired while
// another transmission stopped it does nothing. It reports whether it transmitted (MessageExchange.ts:951-955, :1039).
func (x *Exchange) retransmit(p *pending, expectedProcessingTime time.Duration, gen uint64) bool {
	x.mu.Lock()
	if gen != x.retransGen || !x.retransmitsLocked(p) {
		x.mu.Unlock()
		return false
	}
	x.retransArmed = false
	x.retransCount++
	// Mirrors matter.js MessageExchange.ts:965 with considerClosed
	// (:419-421) at 2fc8945be: closed, or an initiator closing — a
	// responder exchange keeps retransmitting within its close wait.
	closing := x.closed || (x.initiator && x.closing)
	if closing || x.budgetSpentLocked(x.retransCount) {
		if expectedProcessingTime > 0 && !closing {
			final := MaxPeerResponseTime(nil, false, IntervalsOf(x.m.local), expectedProcessingTime, x.sendPad()) - x.retransInterval
			if final > 0 {
				x.retransCount--
				x.armRetransLocked(p, final, 0)
				x.mu.Unlock()
				return false
			}
		}
		x.receivedToAck = nil
		p.resolve(nil, &PeerUnresponsiveError{Waited: x.m.clock.Now().Sub(p.started)})
		closeNow := x.closeTimer != nil
		x.mu.Unlock()
		if closeNow {
			x.finalClose(nil)
		}
		return false
	}
	x.notifySentLocked()
	x.lastTransmitAt = x.m.clock.Now()
	backoff := x.backoffLocked(x.retransCount)
	count := x.retransCount
	onSend := x.onSend
	sp := p.span
	if sp.Active() {
		p.retransmissions++
	}
	x.mu.Unlock()
	if sp.Active() {
		// The event, outside the exchange's lock, under the span's own
		// ([Exchange.endSendSpan] ends it under spanMu too).
		p.spanMu.Lock()
		if !p.spanEnded && sp.Recording() {
			sp.AddEvent(contract.SpanEventRetransmit, slog.Int(contract.TraceRetransmissions, count))
		}
		p.spanMu.Unlock()
	}
	if onSend != nil {
		onSend(count)
	}
	if x.m.retransmitted != nil {
		x.m.retransmitted(x.session)
	}
	x.session.retransmitted()
	if err := x.m.send(x.session, x.dest(), p.datagram); err != nil {
		x.m.log.Debug("matter.controller.retransmit_failed", slog.Int("exchange_id", int(x.id)), slog.Any("err", err))
	}
	if ev := p.event; ev != nil {
		again := *ev
		again.At, again.Retransmission = x.m.clock.Now(), count
		x.m.emitMessage(again)
	}
	x.m.log.Debug("matter.controller.retransmit", slog.Int("exchange_id", int(x.id)), slog.Int("retransmission", count), slog.Duration("backoff", backoff))
	x.mu.Lock()
	if x.retransmitsLocked(p) {
		x.armRetransLocked(p, backoff, expectedProcessingTime)
	}
	x.mu.Unlock()
	return true
}

// kickLocked decides whether dup, received again after x answered it, shows
// a peer that is awake and never got the answer, so the pending message is
// retransmitted now instead of on its schedule; it returns the message
// to retransmit with its timer stopped, or nil — the verdict is
// [mrp.ShouldKickForLiveness] on the exchange's state. retransArmed is
// false while a transmission is in flight ([Exchange.retransmit] clears it
// before the send and arms after it), and during the final wait the
// counter is put back, so the next transmission is past the budget there.
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:593-646 at 2fc8945be
// (#kickRetransmissionForLiveness; the doc :578-592).
func (x *Exchange) kickLocked(dup *Message) *pending {
	p := x.sentToAck
	k := mrp.LivenessKick{
		BDX:              x.protocol == bdxProtocolID,
		Closed:           x.closed || (x.initiator && x.closing),
		Armed:            p != nil && x.retransArmed,
		DuplicateCounter: dup.Counter,
		NextBudgetSpent:  x.budgetSpentLocked(x.retransCount + 1),
		Transmitted:      !x.lastTransmitAt.IsZero(),
		Interval:         x.retransInterval,
	}
	if p != nil {
		k.PendingAcks, k.PendingAckCounter = p.hasAck, p.ackCounter
	}
	if k.Transmitted {
		k.Elapsed = x.m.clock.Now().Sub(x.lastTransmitAt)
	}
	if k.BDX && !k.Closed && k.Armed {
		iv, _ := x.session.timing()
		k.ActiveInterval, k.ActiveThreshold = iv.Active, iv.ActiveThreshold
		k.AdditionalDelay = x.sendAdditionalDelay()
	}
	if !mrp.ShouldKickForLiveness(k) {
		return nil
	}
	x.stopRetransTimerLocked()
	return p
}

// onMessageReceived takes a message routed to the exchange. Mirrors
// matter.js MessageExchange.ts:488-576: a message of a foreign protocol
// (other than a standalone ack or a StatusReport) is dropped; a duplicate
// is only acknowledged; a retransmission of the message our pending one
// acknowledges makes us resend it; a message that fails to acknowledge
// our pending one is dropped; the acknowledgement of our pending message
// completes its send; a standalone ack ends there; a reliable message is
// owed an acknowledgement — an earlier one still owed goes out at once —
// and is queued for [Exchange.Next].
func (x *Exchange) onMessageReceived(msg *Message, duplicate bool) {
	x.mu.Lock()
	x.receivedCount++
	standalone := msg.isStandaloneAck()
	if !msg.of(x.protocol) && !standalone && !msg.isStatusReport() {
		x.mu.Unlock()
		x.m.log.Debug("matter.controller.drop", slog.String("reason", "unexpected protocol"), slog.Int("exchange_id", int(x.id)))
		return
	}
	x.lastActive = x.m.clock.Now()
	if onReceive := x.onReceive; onReceive != nil {
		x.mu.Unlock()
		onReceive(msg, duplicate)
		x.mu.Lock()
	}
	if duplicate {
		x.onDuplicateLocked(msg)
		return
	}
	if p := x.sentToAck; p != nil && p.hasAck && msg.Counter == p.ackCounter {
		// A transmission for the liveness kick, and no more than that:
		// MessageExchange.ts:529-530.
		x.lastTransmitAt = x.m.clock.Now()
		datagram := p.datagram
		x.mu.Unlock()
		_ = x.m.send(x.session, x.dest(), datagram)
		return
	}
	if p := x.sentToAck; p != nil {
		switch {
		case !msg.HasAck:
			x.mu.Unlock()
			x.m.log.Debug("matter.controller.drop", slog.String("reason", ErrFlow.Error()+": previous message ack is missing"), slog.Int("exchange_id", int(x.id)))
			return
		case msg.AckCounter != p.counter:
			if !standalone {
				x.mu.Unlock()
				x.m.log.Debug("matter.controller.drop", slog.String("reason", ErrFlow.Error()+": incorrect ack"), slog.Int("exchange_id", int(x.id)))
				return
			}
		default:
			x.stopRetransTimerLocked()
			x.retransCount = 0
			p.resolve(msg, nil)
			x.sentToAck = nil
			if standalone && x.closeTimer != nil {
				x.mu.Unlock()
				x.finalClose(nil)
				return
			}
		}
	}
	if standalone {
		x.mu.Unlock()
		return
	}
	if msg.RequiresAck {
		if old := x.receivedToAck; old != nil {
			x.stopAckTimerLocked()
			x.receivedToAck = nil
			x.transmitAckLocked(&old.Counter)
		}
		x.receivedToAck = msg
		x.ackTimer = x.m.clock.AfterFunc(mrp.DefaultStandaloneAckDelay, func() { x.ackTimeout(msg) })
	}
	x.enqueueLocked(msg)
}

// maxQueuedMessages is how many of the peer's messages an exchange holds
// for a reader that has not taken them with [Exchange.Next]. Every
// protocol the controller speaks alternates on an exchange — a message,
// then the other side's answer — so a reader has one message in hand and
// a peer that keeps to the protocol at most one beyond it; the number
// leaves a slow reader room and bounds what a peer that ignores the
// alternation makes the controller hold at this many times the message
// size limit. Past it the exchange is aborted with [ErrFlow]: dropping
// the message would leave its acknowledgement and the peer's view of the
// exchange apart. The module's own bound, ahead of matter.js, whose
// exchange queue has none.
const maxQueuedMessages = 16

// enqueueLocked queues msg for [Exchange.Next] with x.mu held and releases
// it: the queue notifier ([Exchange.SetQueueNotifier]) hears of msg first,
// so it has run before Next can return msg. A queue at
// [maxQueuedMessages] takes no further message: the queue is dropped and
// the exchange aborted with [ErrFlow], msg's acknowledgement sent.
func (x *Exchange) enqueueLocked(msg *Message) {
	if len(x.queue) >= maxQueuedMessages {
		x.queue = nil
		x.mu.Unlock()
		x.m.log.Warn("matter.controller.exchange_queue_full", slog.Int("exchange_id", int(x.id)), slog.Int("queued", maxQueuedMessages),
			slog.String("reason", "the peer sent more messages than the reader took"))
		x.abort(fmt.Errorf("%w: %d messages wait for the reader", ErrFlow, maxQueuedMessages))
		return
	}
	if onQueued := x.onQueued; onQueued != nil {
		x.mu.Unlock()
		onQueued(msg)
		x.mu.Lock()
	}
	x.queue = append(x.queue, msg)
	x.countQueuedLocked()
	select {
	case x.signal <- struct{}{}:
	default:
	}
	x.mu.Unlock()
}

// onDuplicateLocked takes a duplicate with x.mu held and releases it. The
// peer sent it again for want of an acknowledgement: the pending message,
// which carries one, goes out again when [Exchange.kickLocked] says so; a
// standalone ack does when it did not reach the channel, or otherwise (MessageExchange.ts:514-524 at 2fc8945be).
func (x *Exchange) onDuplicateLocked(msg *Message) {
	if msg.RequiresAck {
		if p := x.kickLocked(msg); p != nil {
			ept, gen := x.expectedProcessingTimeLocked(), x.retransGen
			x.mu.Unlock()
			if x.retransmit(p, ept, gen) {
				return
			}
			x.mu.Lock()
		}
		x.transmitAckLocked(&msg.Counter)
	}
	x.mu.Unlock()
}

// ackTimeout sends the standalone ack for msg when no outbound message
// carried it within [mrp.DefaultStandaloneAckDelay] (MessageExchange.ts:274-283 at 2fc8945be).
func (x *Exchange) ackTimeout(msg *Message) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.receivedToAck != msg {
		return
	}
	x.receivedToAck = nil
	x.ackTimer = nil
	x.transmitAckLocked(&msg.Counter)
}

// sendStandaloneAckFor acknowledges msg when it asks for it
// (MessageExchange.ts:922-932).
func (x *Exchange) sendStandaloneAckFor(msg *Message) {
	if !msg.RequiresAck {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.transmitAckLocked(&msg.Counter)
}

// Next waits for the peer's next message on the exchange — matter.js
// MessageExchange.ts:882-920. The wait is opts.Timeout, or
// [MaxPeerResponseTime] of our own intervals and the expected processing
// time; on expiry it is a [*PeerMessageMissingError], which reports the
// peer lost when nothing was received on the exchange. On a closed
// session the wait is unbounded but for ctx.
func (x *Exchange) Next(ctx context.Context, opts ReceiveOptions) (*Message, error) {
	timeout := opts.Timeout
	if timeout == 0 && !x.session.IsClosed() {
		ept := opts.ExpectedProcessingTime
		if ept == 0 {
			ept = DefaultExpectedProcessingTime
		}
		if x.session.UsesMRP() {
			timeout = MaxPeerResponseTime(nil, false, IntervalsOf(x.m.local), ept, x.sendPad())
		} else {
			timeout = ReliableMaxPeerResponseTime(ept)
		}
	}
	var expired chan struct{}
	if timeout > 0 {
		expired = make(chan struct{})
		t := x.m.clock.AfterFunc(timeout, func() { close(expired) })
		defer t.Stop()
	}
	x.mu.Lock()
	x.releaseHeldLocked()
	x.waitTimeout = timeout
	x.mu.Unlock()
	for {
		x.mu.Lock()
		if len(x.queue) > 0 {
			msg := x.queue[0]
			x.queue = x.queue[1:]
			x.takeCountedLocked()
			x.mu.Unlock()
			return msg, nil
		}
		if x.closed {
			cause := x.closeCause
			x.mu.Unlock()
			return nil, closedError(cause)
		}
		x.mu.Unlock()
		select {
		case <-x.signal:
		case <-x.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-opts.Abort:
			return nil, ErrReceiveAborted
		case <-expired:
			err := &PeerMessageMissingError{Timeout: timeout}
			if x.reportsPeerLoss(opts.SuppressPeerLoss) {
				x.m.exchangePeerLost(x, err)
			}
			return nil, err
		}
	}
}

// Close ends the exchange gracefully — matter.js MessageExchange.ts:1139-1216
// (close without a cause): an acknowledgement still owed goes out at
// once; with no message of ours unacknowledged the exchange closes now,
// otherwise it stays open for the maximum time our remaining
// transmissions can take, so a late acknowledgement is still taken, and
// closes then. An exchange that never sent closes at once. Close returns
// without waiting; [Exchange.Done] reports the end. It is idempotent.
func (x *Exchange) Close() {
	x.notifyClosing()
	x.mu.Lock()
	x.releaseHeldLocked()
	if x.closed || x.closeTimer != nil {
		x.mu.Unlock()
		return
	}
	if !x.used {
		x.mu.Unlock()
		x.finalClose(nil)
		return
	}
	x.closing = true
	if old := x.receivedToAck; old != nil {
		x.stopAckTimerLocked()
		x.receivedToAck = nil
		x.transmitAckLocked(&old.Counter)
	}
	if x.sentToAck == nil {
		x.mu.Unlock()
		x.finalClose(nil)
		return
	}
	iv, active := x.session.timing()
	var wait time.Duration
	pad := x.sendPad()
	for i := x.retransCount; i <= MaxTransmissions; i++ {
		wait += RetransmissionInterval(i, iv, active, 1, pad)
	}
	x.closeTimer = x.m.clock.AfterFunc(wait, func() { x.finalClose(nil) })
	x.mu.Unlock()
}

// notifyClosing runs [Options].OnClosing once.
func (x *Exchange) notifyClosing() {
	x.onClosingOnce.Do(func() {
		if x.onClosing != nil {
			x.onClosing()
		}
	})
}

// Abort closes the exchange at once with cause: an acknowledgement still
// owed goes out, nothing is waited for, and further calls fail with
// cause — matter.js MessageExchange.ts:1139-1191 (close with a cause).
func (x *Exchange) Abort(cause error) {
	x.abort(cause)
}

func (x *Exchange) abort(cause error) {
	x.notifyClosing()
	x.mu.Lock()
	x.releaseHeldLocked()
	if x.closed {
		x.mu.Unlock()
		return
	}
	x.closing = true
	if old := x.receivedToAck; old != nil && x.used {
		x.stopAckTimerLocked()
		x.receivedToAck = nil
		x.transmitAckLocked(&old.Counter)
	}
	x.mu.Unlock()
	x.finalClose(cause)
}

// finalClose stops every timer, completes a waiting send (matter.js
// resolves it, MessageExchange.ts:1231), ends Next with the close cause
// and removes the exchange (MessageExchange.ts:1218-1241,
// ExchangeManager.ts:562-567).
func (x *Exchange) finalClose(cause error) {
	x.notifyClosing()
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return
	}
	if x.closeCause == nil {
		x.closeCause = cause
	}
	x.stopRetransTimerLocked()
	x.stopAckTimerLocked()
	if x.closeTimer != nil {
		x.closeTimer.Stop()
	}
	if p := x.sentToAck; p != nil {
		p.resolve(nil, nil)
	}
	x.releaseHeldLocked()
	if x.queuedCounted > 0 {
		x.m.inflight.Add(inflight.ExchangeDelivered, -int64(x.queuedCounted))
		x.queuedCounted = 0
	}
	x.closed = true
	close(x.done)
	x.mu.Unlock()
	x.m.removeExchange(x)
}
