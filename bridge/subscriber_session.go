// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// A node keeps its sessions in two stacks: the bridge's, whose sessions the
// peers opened, and a client stack's, whose sessions the node opened itself.
// A peer sends a request on the session it heard from last, whichever stack
// keeps it, and a SubscribeRequest is served the same way on both: the
// client stack hands it to [Bridge.ServeSubscribe], which runs it through
// the bridge's own Interaction Model entry. There is no second admission,
// no second list of gates and no second report path; what differs is only
// how a message goes out, and that is the [subscriberRoute] standing where a
// peer's address or connection stands for a session of the bridge.
//
// Mirrors matter.js at effbe2151: one InteractionServer takes the request of
// every session (packages/node/src/node/server/InteractionServer.ts:240-268),
// and a subscription names its session and a way to open an exchange on it
// (packages/node/src/node/server/ServerSubscription.ts:118-124).

// Errors of the sessions of another stack.
var (
	// ErrSubscriberSessionSubject refuses a session that names no CASE
	// subject: a peer node on a fabric.
	ErrSubscriberSessionSubject = errors.New("bridge: subscriber session: no CASE subject")
	// ErrSubscriberSessionID refuses a session whose id another session
	// has: the stacks do not share one id space.
	ErrSubscriberSessionID = errors.New("bridge: subscriber session: the session id is another session's")
	// ErrSubscriberSessionUnknown is a request on a session that was not
	// added, or is closing.
	ErrSubscriberSessionUnknown = errors.New("bridge: subscriber session: not known")
)

// SubscriberSession is a CASE session of the node that another stack keeps —
// a client stack's, which the node opened — and that peers subscribe on
// ([Bridge.AddSubscriberSession]). Its id comes from the id space of the
// bridge's own sessions (secure/operational Manager.HoldStake), so it names
// this session only. The methods are called from several goroutines.
type SubscriberSession interface {
	// ID is this node's id for the session.
	ID() datatype.SessionID
	// Descriptor is what the session says about its peer, in one read: the
	// identity CASE authenticated. The bridge builds the subject of the
	// peer's subscriptions from it, as from a session of its own.
	Descriptor() SessionDescriptor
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
	Initiate() (SubscriberExchange, error)
}

// SubscriberExchange is one exchange of a [SubscriberSession]: the one a
// SubscribeRequest came on, or one a report goes out on. Its stack does the
// reliable messaging. One goroutine uses it.
type SubscriberExchange interface {
	// ID is the exchange id.
	ID() datatype.ExchangeID
	// Send sends one Interaction Model message and returns once the peer
	// acknowledged it, or with the reason it did not.
	Send(ctx context.Context, opcode uint8, payload []byte, opts SubscriberSendOptions) error
	// Receive returns the peer's next message on the exchange. timeout
	// bounds the wait, 0 by the exchange's own rule; abort, once closed,
	// ends it with an error.
	Receive(ctx context.Context, timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error)
	// Close ends the exchange; an acknowledgement still owed goes out.
	Close()
}

// SubscriberSendOptions is how a message of a [SubscriberExchange] goes out.
type SubscriberSendOptions struct {
	// Last marks the message the peer answers with an acknowledgement
	// only: a StatusResponse or a SubscribeResponse.
	Last bool
	// Once sends the message a single time and does not wait for its
	// acknowledgement: a report flushed while its session goes.
	Once bool
	// Abort, once closed, ends the wait for the acknowledgement.
	Abort <-chan struct{}
}

// subscriberRoute is the route of a [SubscriberSession]: it stands wherever
// the bridge names where a message goes, as a *net.UDPAddr or a [connRoute]
// does for a session of its own. The one a subscription keeps names the
// session; the one a request or a report runs on carries its exchange too.
type subscriberRoute struct {
	session SubscriberSession
	// added is the route the table holds for the session, on a route made
	// from it ([subscriberRoute.over]).
	added *subscriberRoute
	// exchange is nil on a route that only names the session.
	exchange *subscriberLeg
}

// subscriberLeg is the exchange of a [subscriberRoute], its calls bound to
// the context of the request or report it carries.
type subscriberLeg struct {
	send    func(opcode uint8, payload []byte, opts SubscriberSendOptions) error
	receive func(timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error)
	// once is [SubscriberSendOptions.Once] for every message of the leg.
	once bool
}

var _ net.Addr = (*subscriberRoute)(nil)

// Network implements [net.Addr].
func (r *subscriberRoute) Network() string { return "session" }

// String implements [net.Addr]: the peer's address, as a log line names it.
func (r *subscriberRoute) String() string { return srcString(r.session.PeerAddr()) }

// over is r on the exchange x, whose waits end with ctx.
func (r *subscriberRoute) over(ctx context.Context, x SubscriberExchange, once bool) *subscriberRoute {
	return &subscriberRoute{session: r.session, added: r, exchange: &subscriberLeg{
		send: func(opcode uint8, payload []byte, opts SubscriberSendOptions) error {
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
func (r *subscriberRoute) limits() chunkLimits {
	if !r.session.LargeMessages() {
		return udpChunkLimits
	}
	return connChunkLimits(r.session.MaxPayload())
}

// reply sends the one message that ends a SubscribeRequest's exchange.
func (r *subscriberRoute) reply(opcode uint8, payload []byte) error {
	if r.exchange == nil {
		return fmt.Errorf("%w: no exchange", ErrReplySend)
	}
	if err := r.exchange.send(opcode, payload, SubscriberSendOptions{Last: true}); err != nil {
		return fmt.Errorf("%w: %w", ErrReplySend, err)
	}
	return nil
}

// reportRoute is the route a subscription made over src keeps for its
// reports: a [subscriberRoute] without the request's exchange, src itself
// otherwise.
func reportRoute(src net.Addr) net.Addr {
	if r, ok := src.(*subscriberRoute); ok {
		return &subscriberRoute{session: r.session}
	}
	return src
}

// AddSubscriberSession makes s, a session another stack of the node keeps,
// one peers can subscribe on: [Bridge.ServeSubscribe] serves the requests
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
// ([ErrSubscriberSessionSubject]): a PASE session of the client side, a
// commissionee's, serves no subscription. So is one whose id is another
// session's ([ErrSubscriberSessionID]).
func (b *Bridge) AddSubscriberSession(s SubscriberSession) (remove func(), err error) {
	d := s.Descriptor()
	if s.ID() == 0 || d.AuthMode != datatype.AuthModeCASE || !d.Fabric.IsValid() || d.PeerNodeID == 0 {
		return nil, ErrSubscriberSessionSubject
	}
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if sessions != nil {
		if _, own := sessions.Lookup(s.ID()); own {
			return nil, fmt.Errorf("%w: %d", ErrSubscriberSessionID, s.ID())
		}
	}
	r := &subscriberRoute{session: s}
	if !b.routes.addSubscriber(s.ID(), r) {
		return nil, fmt.Errorf("%w: %d", ErrSubscriberSessionID, s.ID())
	}
	return func() {
		// Out of the table first: a request still under way finds no
		// subject from here on, and what it admitted before is closed
		// here or by its own failed send.
		if !b.routes.removeSubscriber(s.ID(), r) {
			return
		}
		if m := b.subscriptionManagerLocked(); m != nil {
			m.CloseSession(s.ID())
		}
	}, nil
}

// subscriberGone reports whether sub, just admitted for a request that came
// over src, reports on a session of another stack that ended meanwhile. The
// session's end takes it out of the table before it closes the session's
// subscriptions ([Bridge.AddSubscriberSession]), so either that close finds
// sub or this look finds the table without the session. A session of the
// bridge needs none of it: its turn keeps its close behind the request. A
// subscription that moved to a newer session since is that session's.
func (b *Bridge) subscriberGone(src net.Addr, sub *subscription.Subscription) bool {
	r, ok := src.(*subscriberRoute)
	return ok && sub.CurrentSessionID() == r.session.ID() && b.routes.subscriber(r.session.ID()) != r.added
}

// ServeSubscribe serves a SubscribeRequest a peer sent on a session of
// another stack ([Bridge.AddSubscriberSession]): payload is the request as
// it arrived on x. It is the bridge's own path from the Interaction Model
// entry on — the decode, the order of the refusals, the teardown of the
// peer's subscriptions, the quota, the access checks and the priming report
// — with the session's own subject; every answer goes out on x. It returns
// once the subscription is established and recorded, or refused; the caller
// closes x.
//
// A request on a session the bridge was not told of is answered
// UNSUPPORTED_ACCESS: it has no subject.
func (b *Bridge) ServeSubscribe(ctx context.Context, sessionID datatype.SessionID, x SubscriberExchange, payload []byte) error {
	r := b.routes.subscriber(sessionID)
	if r == nil {
		body, err := EncodeStatusResponse(im.StatusResponse{Status: contract.StatusUnsupportedAccess})
		if err == nil {
			err = x.Send(ctx, im.OpcodeStatusResponse, body, SubscriberSendOptions{Last: true})
		}
		return errors.Join(fmt.Errorf("%w: %d", ErrSubscriberSessionUnknown, sessionID), err)
	}
	hdr := &message.Header{SessionID: sessionID}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     im.OpcodeSubscribeRequest,
		ExchangeID: x.ID(),
		ProtocolID: im.InteractionModelProtocolID,
	}
	return b.handleIMOpcode(ctx, r.over(ctx, x, false), hdr, proto, payload)
}

// describeSubscriber is the descriptor of the session of another stack under
// sessionID, and whether there is one. known is false for one that is not
// CASE any more: no request on it has a subject.
func (b *Bridge) describeSubscriber(sessionID datatype.SessionID) (d SessionDescriptor, added, known bool) {
	r := b.routes.subscriber(sessionID)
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
	if r := b.routes.subscriber(sessionID); r != nil {
		return r
	}
	if r, ok := former.(*subscriberRoute); ok {
		former = r.session.PeerAddr()
	}
	return b.currentPeerAddr(sessionID, former)
}

// sendSubscriberReport is [Bridge.sendInitiatedReportArmed] for a
// subscription on a session of another stack: the exchange is that stack's.
// Every chunk's answer, the last one's too, has been waited for when it
// returns, so wait holds the outcome already.
//
//nolint:contextcheck // a report runs under the bridge's run, whose end target.abort carries; the report path hands no context down
func (b *Bridge) sendSubscriberReport(r *subscriberRoute, target subTarget, report im.ReportData, arm bool) (counters []datatype.MessageCounter, exchangeID datatype.ExchangeID, wait <-chan statusAnswer, err error) {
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

// sendSubscriberChunk is [Bridge.sendChunk] on the exchange of another
// stack: the chunk is sent, acknowledged there, and its answer read from the
// exchange. The outcomes are the same; the armed wait of a report's last
// chunk (chunkWaitCaller) is handed over settled — with the answer, or
// closed when none came.
func (b *Bridge) sendSubscriberChunk(r *subscriberRoute, leg chunkLeg, i int, body []byte, wait chunkWait) (chunkSent, error) {
	if r.exchange == nil {
		return chunkSent{}, ErrUnsolicitedSessionMissing
	}
	b.load.imSent.Add(1)
	b.countIMRun(contract.MetricIMSent, leg.sessionID, false)
	if err := r.exchange.send(im.OpcodeReportData, body, SubscriberSendOptions{Once: r.exchange.once, Abort: leg.abort}); err != nil {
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
