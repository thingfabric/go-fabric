// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// A node keeps its sessions in two stacks: the bridge's, whose sessions the
// peers opened, and a client stack's, whose sessions the node opened itself.
// A peer sends a request on the session it heard from last, whichever stack
// keeps it, and a request is served the same way on both: the client stack
// hands it to [Bridge.ServeRequest], which runs it through the bridge's own
// Interaction Model entry. There is no second admission,
// no second list of gates and no second report path; what differs is only
// how a message goes out, and that is the [foreignRoute] standing where a
// peer's address or connection stands for a session of the bridge.
//
// Mirrors matter.js at effbe2151: one InteractionServer takes the request of
// every session (packages/node/src/node/server/InteractionServer.ts:240-268),
// and a subscription names its session and a way to open an exchange on it
// (packages/node/src/node/server/ServerSubscription.ts:118-124).

// Errors of the sessions of another stack.
var (
	// ErrForeignSessionSubject refuses a session that names no CASE
	// subject: a peer node on a fabric.
	ErrForeignSessionSubject = errors.New("bridge: foreign session: no CASE subject")
	// ErrForeignSessionID refuses a session whose id another session
	// has: the stacks do not share one id space.
	ErrForeignSessionID = errors.New("bridge: foreign session: the session id is another session's")
	// ErrForeignSessionIdentity refuses a session without an identity: a
	// command on it could not be told from one on another.
	ErrForeignSessionIdentity = errors.New("bridge: foreign session: no identity")
	// ErrForeignSessionUnknown is a request on a session that was not
	// added, or is closing.
	ErrForeignSessionUnknown = errors.New("bridge: foreign session: not known")
)

// ForeignSession is a CASE session of the node that another stack keeps —
// a client stack's, which the node opened — and that peers subscribe on
// ([Bridge.AddForeignSession]). Its id comes from the id space of the
// bridge's own sessions (secure/operational Manager.HoldStake), so it names
// this session only. The methods are called from several goroutines.
type ForeignSession interface {
	// ID is this node's id for the session.
	ID() datatype.SessionID
	// Descriptor is what the session says about its peer, in one read: the
	// identity CASE authenticated. The bridge builds the subject of the
	// peer's subscriptions from it, as from a session of its own.
	Descriptor() SessionDescriptor
	// Identity is a pointer that is this session's alone for as long as it
	// lives. A command names the session it came on by it
	// (core.WithInvokeSession): the CSR of a fail-safe binds to it, and
	// the node closes the session after the response of a command that ends
	// its fabric or replaces its identity.
	Identity() any
	// AttestationChallenge is the challenge of the session's key schedule,
	// over which the node signs its attestation and its CSR.
	AttestationChallenge() []byte
	// PeerAddr is the peer's address on the session, over a connection
	// the address of its other end: where the bridge sends a
	// subscription's first report after the subscription moved to a newer
	// session of the bridge the peer has sent nothing on yet.
	PeerAddr() net.Addr
	// LargeMessages reports whether the session carries Large Messages,
	// which it does over TCP.
	LargeMessages() bool
	// MaxPayload is the largest message payload the session sends; asked
	// only while LargeMessages.
	MaxPayload() int
	// Initiate opens an exchange of the Interaction Model on the session,
	// for one report. An exchange the peer leaves unanswered is a failed
	// report, never the peer's loss.
	Initiate() (ForeignExchange, error)
	// InitiateBDX opens an exchange of the Bulk Data Exchange protocol on
	// the session, for a transfer a command on it asked for
	// (core.WithInvokeBDX).
	InitiateBDX() (bdx.Exchange, error)
}

// ForeignExchange is one exchange of a [ForeignSession]: the one a
// SubscribeRequest came on, or one a report goes out on. Its stack does the
// reliable messaging. One goroutine uses it.
type ForeignExchange interface {
	// ID is the exchange id.
	ID() datatype.ExchangeID
	// Send sends one Interaction Model message and returns once the peer
	// acknowledged it, or with the reason it did not.
	Send(ctx context.Context, opcode uint8, payload []byte, opts ForeignSendOptions) error
	// Receive returns the peer's next message on the exchange. timeout
	// bounds the wait, 0 by the exchange's own rule; abort, once closed,
	// ends it with an error.
	Receive(ctx context.Context, timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error)
	// Close ends the exchange; an acknowledgement still owed goes out.
	Close()
}

// ForeignSendOptions is how a message of a [ForeignExchange] goes out.
type ForeignSendOptions struct {
	// Last marks the message the peer answers with an acknowledgement
	// only: a StatusResponse or a SubscribeResponse.
	Last bool
	// Once sends the message a single time and does not wait for its
	// acknowledgement: a report flushed while its session goes.
	Once bool
	// Abort, once closed, ends the wait for the acknowledgement.
	Abort <-chan struct{}
}

// foreignRoute is the route of a [ForeignSession]: it stands wherever
// the bridge names where a message goes, as a *net.UDPAddr or a [connRoute]
// does for a session of its own. The one a subscription keeps names the
// session; the one a request or a report runs on carries its exchange too.
type foreignRoute struct {
	session ForeignSession
	// added is the route the table holds for the session, on a route made
	// from it ([foreignRoute.over]).
	added *foreignRoute
	// exchange is nil on a route that only names the session.
	exchange *foreignLeg
}

// foreignLeg is the exchange of a [foreignRoute], its calls bound to
// the context of the request or report it carries.
type foreignLeg struct {
	send    func(opcode uint8, payload []byte, opts ForeignSendOptions) error
	receive func(timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error)
	// once is [ForeignSendOptions.Once] for every message of the leg.
	once bool
}

var _ net.Addr = (*foreignRoute)(nil)

// Network implements [net.Addr].
func (r *foreignRoute) Network() string { return "session" }

// String implements [net.Addr]: the peer's address, as a log line names it.
func (r *foreignRoute) String() string { return srcString(r.session.PeerAddr()) }

// over is r on the exchange x, whose waits end with ctx.
func (r *foreignRoute) over(ctx context.Context, x ForeignExchange, once bool) *foreignRoute {
	return &foreignRoute{session: r.session, added: r, exchange: &foreignLeg{
		send: func(opcode uint8, payload []byte, opts ForeignSendOptions) error {
			return x.Send(ctx, opcode, payload, opts)
		},
		receive: func(timeout time.Duration, abort <-chan struct{}) (uint8, []byte, error) {
			return x.Receive(ctx, timeout, abort)
		},
		once: once,
	}}
}

// limits are the chunk limits of a report on the session: the UDP ones of
// the bridge's own sessions, or over TCP the session's payload limit, taken
// as [Bridge.chunkLimitsFor] takes a connection's.
func (r *foreignRoute) limits() chunkLimits {
	if !r.session.LargeMessages() {
		return udpChunkLimits
	}
	return connChunkLimits(r.session.MaxPayload())
}

// reply sends an answer on the request's exchange; last says that the peer
// sends nothing more on it but the acknowledgement.
func (r *foreignRoute) reply(opcode uint8, payload []byte, last bool) error {
	if r.exchange == nil {
		return fmt.Errorf("%w: no exchange", ErrReplySend)
	}
	if err := r.exchange.send(opcode, payload, ForeignSendOptions{Last: last}); err != nil {
		return fmt.Errorf("%w: %w", ErrReplySend, err)
	}
	return nil
}

// reportRoute is the route a subscription made over src keeps for its
// reports: a [foreignRoute] without the request's exchange, src itself
// otherwise.
func reportRoute(src net.Addr) net.Addr {
	if r, ok := src.(*foreignRoute); ok {
		return &foreignRoute{session: r.session, added: r.added}
	}
	return src
}

// AddForeignSession makes s, a session another stack of the node keeps,
// one peers can subscribe on: [Bridge.ServeRequest] serves the requests
// that arrive on it, and the subscriptions of the sessions it supersedes may
// move onto it ([Bridge.SessionSuperseded]). The node calls it once the
// session is established, before it hands on a message of the peer.
//
// remove ends that, once: the session's subscriptions close, as a session's
// of the bridge do with it — closed, not terminated, so their stored records
// stay for the re-establishment. The node calls it when the session begins
// to close.
//
// A session that names no CASE subject is refused
// ([ErrForeignSessionSubject]): a PASE session of the client side, a
// commissionee's, serves no subscription. So is one whose id is another
// session's ([ErrForeignSessionID]), and one without an identity
// ([ErrForeignSessionIdentity]).
func (b *Bridge) AddForeignSession(s ForeignSession) (remove func(), err error) {
	d := s.Descriptor()
	if s.ID() == 0 || d.AuthMode != datatype.AuthModeCASE || !d.Fabric.IsValid() || d.PeerNodeID == 0 {
		return nil, ErrForeignSessionSubject
	}
	if id := reflect.ValueOf(s.Identity()); id.Kind() != reflect.Pointer || id.IsNil() {
		return nil, ErrForeignSessionIdentity
	}
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if sessions != nil {
		if _, own := sessions.Lookup(s.ID()); own {
			return nil, fmt.Errorf("%w: %d", ErrForeignSessionID, s.ID())
		}
	}
	r := &foreignRoute{session: s}
	if !b.routes.addForeign(s.ID(), r) {
		return nil, fmt.Errorf("%w: %d", ErrForeignSessionID, s.ID())
	}
	return func() {
		// Out of the table first: a request still under way finds no
		// subject from here on, and what it admitted before is closed
		// here or by its own failed send.
		if !b.routes.removeForeign(s.ID(), r) {
			return
		}
		if m := b.subscriptionManagerLocked(); m != nil {
			m.CloseSession(s.ID())
		}
	}, nil
}

// foreignGone reports whether sub, just admitted for a request that came
// over src, reports on a session of another stack that ended meanwhile. The
// session's end takes it out of the table before it closes the session's
// subscriptions ([Bridge.AddForeignSession]), so either that close finds
// sub or this look finds the table without the session. A session of the
// bridge needs none of it: its turn keeps its close behind the request. A
// subscription that moved to a newer session since is that session's.
func (b *Bridge) foreignGone(src net.Addr, sub *subscription.Subscription) bool {
	r, ok := src.(*foreignRoute)
	return ok && sub.CurrentSessionID() == r.session.ID() && !b.keeps(r)
}

// keeps reports whether the bridge still knows the session of r, a request's or
// a subscription's route: the very one, not another that has its id since.
func (b *Bridge) keeps(r *foreignRoute) bool {
	kept := b.routes.foreignSession(r.session.ID())
	return kept != nil && (kept == r || kept == r.added)
}

// ServeRequest serves a request a peer sent on a session of another stack
// ([Bridge.AddForeignSession]): opcode and payload are its message as it
// arrived on x, and x brings the messages that follow in the interaction,
// the chunks of a write, the write or invoke of a timed one. It is the
// bridge's own path from the Interaction Model entry
// on — the decode, the order of the refusals, the bounds, the access checks,
// the reports — with the session's own subject; every answer goes out on x.
// It returns once the interaction is over; the caller closes x, which sends
// the acknowledgement of a request answered with nothing.
//
// A request on a session the bridge was not told of is answered
// UNSUPPORTED_ACCESS: it has no subject.
func (b *Bridge) ServeRequest(ctx context.Context, sessionID datatype.SessionID, x ForeignExchange, opcode uint8, payload []byte) error {
	r := b.routes.foreignSession(sessionID)
	if r == nil {
		body, err := EncodeStatusResponse(im.StatusResponse{Status: contract.StatusUnsupportedAccess})
		if err == nil {
			err = x.Send(ctx, im.OpcodeStatusResponse, body, ForeignSendOptions{Last: true})
		}
		return errors.Join(fmt.Errorf("%w: %d", ErrForeignSessionUnknown, sessionID), err)
	}
	hdr := &message.Header{SessionID: sessionID}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     opcode,
		ExchangeID: x.ID(),
		ProtocolID: im.InteractionModelProtocolID,
	}
	route := r.over(ctx, x, false)
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: proto.ExchangeID, Initiator: !proto.Initiator}
	// The exchange ends with the call, and so does what the interaction
	// left open on it: on a session of the bridge the exchange's end is not
	// told, and a sweep collects it.
	defer b.endForeignExchange(key)
	for {
		if err := b.handleIMOpcode(ctx, route, hdr, proto, payload); err != nil || !b.expectsMore(key) {
			return err
		}
		var err error
		if proto.Opcode, payload, err = b.nextForeignMessage(ctx, x, key); err != nil {
			return fmt.Errorf("bridge: foreign session: the interaction's next message: %w", err)
		}
	}
}

// expectsMore reports whether the interaction on key's exchange has a
// message to come: a chunked write whose last chunk announced more, or a
// timed interaction whose write or invoke has not come.
func (b *Bridge) expectsMore(key mrp.ExchangeKey) bool {
	_, timed := b.routing.timedDeadlines.Load(timedKey{sessionID: key.SessionID, exchangeID: key.ExchangeID})
	return timed || b.writeContinues(key)
}

// nextForeignMessage waits for the next message of the interaction on key's
// exchange: a write's next chunk as long as the bridge keeps the write open
// ([writeTxTTL]); a timed interaction's write or invoke for its window and,
// as one that comes late is answered TIMEOUT, the exchange's own wait after.
func (b *Bridge) nextForeignMessage(ctx context.Context, x ForeignExchange, key mrp.ExchangeKey) (opcode uint8, payload []byte, err error) {
	raw, timed := b.routing.timedDeadlines.Load(timedKey{sessionID: key.SessionID, exchangeID: key.ExchangeID})
	if !timed {
		return x.Receive(ctx, writeTxTTL, nil)
	}
	if deadline, ok := raw.(time.Time); ok {
		if window := deadline.Sub(b.clk().Now()); window > 0 {
			if opcode, payload, err = x.Receive(ctx, window, nil); err == nil {
				return opcode, payload, nil
			}
		}
	}
	return x.Receive(ctx, 0, nil)
}

// endForeignExchange gives back what an interaction left open on key's
// exchange: the holds of a chunked write that got no last chunk, a timed
// window nothing came in.
func (b *Bridge) endForeignExchange(key mrp.ExchangeKey) {
	b.routing.timedDeadlines.Delete(timedKey{sessionID: key.SessionID, exchangeID: key.ExchangeID})
	if _, open := b.routing.writeTxs.Load(key); open {
		b.endWriteInteraction(key)
	}
}

// withInvokeSession stamps what a command's server reads of the session the
// command came on: its id, its identity, its attestation challenge and how
// to open the exchange of a BDX transfer on it — for a session of the bridge
// from the registry, for one of another stack from the session itself. The
// ids are of one space, so the id names one session of the node whichever
// stack keeps it.
func (b *Bridge) withInvokeSession(ctx context.Context, src net.Addr, sessionID datatype.SessionID) context.Context {
	// The operational session id, so OperationalCredentials.handleAddNOC can
	// verify it matches the session that issued the CSRRequest (matter.js
	// OperationalCredentialsServer.ts session-ID binding guard).
	ctx = core.WithInvokeSessionID(ctx, sessionID)
	if r, ok := src.(*foreignRoute); ok {
		// Its stack hands the messages of one exchange on past a handler
		// that waits on another: there is no turn to leave.
		ctx = core.WithInvokeBDX(ctx, func(context.Context) (bdx.Exchange, error) { return r.session.InitiateBDX() })
		ctx = core.WithInvokeSession(ctx, r.session.Identity())
		if challenge := r.session.AttestationChallenge(); len(challenge) > 0 {
			ctx = core.WithInvokeAttestationChallenge(ctx, challenge)
		}
		return ctx
	}
	ctx = core.WithInvokeBDX(ctx, func(ctx context.Context) (bdx.Exchange, error) { return b.openSessionExchange(ctx, sessionID) })
	// And the session's identity, which no session of another stack shares:
	// the CSR of a fail-safe binds to it whichever stack holds the session
	// ([core.WithInvokeSession]; review II, Fable R2-1).
	if sess := b.lookupSession(sessionID); sess != nil {
		ctx = core.WithInvokeSession(ctx, sess)
	}
	if challenge, ok := b.sessionAttestationChallenge(sessionID); ok {
		ctx = core.WithInvokeAttestationChallenge(ctx, challenge)
	}
	return ctx
}

// describeForeign is the descriptor of the session of another stack under
// sessionID, and whether there is one. known is false for one that is not
// CASE any more: no request on it has a subject.
func (b *Bridge) describeForeign(sessionID datatype.SessionID) (d SessionDescriptor, added, known bool) {
	r := b.routes.foreignSession(sessionID)
	if r == nil {
		return SessionDescriptor{}, false, false
	}
	d = r.session.Descriptor()
	return d, true, d.AuthMode == datatype.AuthModeCASE
}

// logSharedSessionID reports a session id that names a session in both
// stacks. It cannot happen while they take their ids from one space; if it
// does, neither session has a subject.
func (b *Bridge) logSharedSessionID(sessionID datatype.SessionID) {
	if b.logger != nil {
		b.logger.Error("matter.session.id_of_two_sessions", slog.Int("session_id", int(sessionID)))
	}
}

// routeOnSession is the route of the reports of a subscription that moved to
// sessionID from the route former: the session's own when another stack
// keeps it, else the address the peer last used on it — and while the peer
// has sent nothing on it yet, the address it had on the session before.
func (b *Bridge) routeOnSession(sessionID datatype.SessionID, former net.Addr) net.Addr {
	if r := b.routes.foreignSession(sessionID); r != nil {
		return r
	}
	if r, ok := former.(*foreignRoute); ok {
		former = r.session.PeerAddr()
	}
	return b.currentPeerAddr(sessionID, former)
}

// sendForeignReport is [Bridge.sendInitiatedReportArmed] for a
// subscription on a session of another stack: the exchange is that stack's.
// Every chunk's answer, the last one's too, has been waited for when it
// returns, so wait holds the outcome already.
//
//nolint:contextcheck // a report runs under the bridge's run, whose end target.abort carries; the report path hands no context down
func (b *Bridge) sendForeignReport(r *foreignRoute, target reportSend, report im.ReportData, arm bool) (counters []datatype.MessageCounter, exchangeID datatype.ExchangeID, wait <-chan statusAnswer, err error) {
	x, err := r.session.Initiate()
	if err != nil {
		return nil, 0, nil, err
	}
	defer x.Close()
	target.src = r.over(b.handlerContext(), x, target.flush)
	target.exchangeID, target.peerInitiator = x.ID(), false
	counters, wait, err = b.sendReportChunksNotify(target, report, arm)
	if err != nil {
		return nil, 0, nil, err
	}
	return counters, x.ID(), wait, nil
}

// sendForeignChunk is [Bridge.sendChunk] on the exchange of another
// stack: the chunk is sent, acknowledged there, and its answer read from the
// exchange. The outcomes are the same; the armed wait of a report's last
// chunk (chunkWaitCaller) is handed over settled — with the answer, or
// closed when none came.
func (b *Bridge) sendForeignChunk(r *foreignRoute, leg chunkLeg, i int, body []byte, wait chunkWait) (chunkSent, error) {
	if r.exchange == nil {
		return chunkSent{}, ErrUnsolicitedSessionMissing
	}
	b.load.imSent.Add(1)
	b.countIMRun(contract.MetricIMSent, leg.sessionID, false)
	// A chunk nobody waits for is answered with its acknowledgement only.
	if err := r.exchange.send(leg.opcode, body, ForeignSendOptions{Last: wait == chunkNoWait, Once: r.exchange.once, Abort: leg.abort}); err != nil {
		if leg.ended() {
			err = fmt.Errorf("%w: %w", errChunkWaitAborted, err)
		}
		return chunkSent{}, err
	}
	out := chunkSent{sent: true}
	if wait == chunkNoWait {
		return out, nil
	}
	opcode, payload, err := r.exchange.receive(leg.timeout, leg.abort)
	if err != nil && leg.ended() {
		return out, fmt.Errorf("%w: exchange %d chunk %d", errChunkWaitAborted, leg.exchangeID, i)
	}
	if err != nil {
		b.logger.Debug("matter.tx."+leg.op+".chunk_unanswered",
			slog.String("src", srcString(r)),
			slog.Int("chunk", i),
			slog.Int("exchange_id", int(leg.exchangeID)),
			slog.Any("err", err))
	}
	if wait == chunkWaitCaller {
		settled := make(chan statusAnswer, 1)
		if err == nil {
			settled <- statusAnswerOf(opcode, payload)
		} else {
			close(settled)
		}
		out.armed = settled
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("%w: exchange %d chunk %d: %w", errChunkUnanswered, leg.exchangeID, i, err)
	}
	switch answer := statusAnswerOf(opcode, payload); {
	case answer.undecodable:
		return out, fmt.Errorf("%w: exchange %d chunk %d", errChunkAnswerUndecodable, leg.exchangeID, i)
	case !answer.status.IsSuccess():
		return out, &chunkRejectedError{status: answer.status}
	}
	return out, nil
}

// statusAnswerOf reads the peer's answer to a chunk: a StatusResponse's
// status; anything else is an answer without one, as one that does not
// decode ([errChunkAnswerUndecodable]).
func statusAnswerOf(opcode uint8, payload []byte) statusAnswer {
	if opcode == im.OpcodeStatusResponse {
		if sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(payload)); err == nil {
			return statusAnswer{status: sr.Status}
		}
	}
	return statusAnswer{status: contract.StatusFailure, undecodable: true}
}

// ended reports whether the leg's work was stopped: its handler's context
// or its subscription's abort.
func (l chunkLeg) ended() bool {
	select {
	case <-l.done:
		return true
	case <-l.abort:
		return true
	default:
		return false
	}
}
