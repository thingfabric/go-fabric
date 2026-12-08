// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/internal/updates"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// The OTA provider on the controller's own identity: the provider
// endpoint of the controller's tree (serve.go), served to the nodes of the
// fabric as RootNodeID — matter.js's OtaSoftwareUpdateProviderServer on
// the controller's ServerNode, whose announced providerNodeId is the
// fabric's root node id and whose endpoint is one of the controller's own
// (OtaAnnouncements.ts:47-58, :272-278 at db021da0). matterjs-server adds
// that endpoint (packages/ws-controller/src/controller/ControllerNode.ts:140-141
// at 0bd06f2). Until phase 37 the provider ran
// on a second node of its own (`node/controllernode`, `OTAConfig.StartNode`);
// the migration below retires that node's record.

// otaProvider is the provider server with its BDX responder, mounted at
// [OTAProviderEndpoint].
type otaProvider struct {
	server  *mattercore.OTAProvider
	bdx     *BDXResponder
	restore func()
	// ctx bounds the transfers the responder serves; stop ends them.
	ctx  context.Context
	stop context.CancelFunc
	// receiveHook is a test seam (export_ota_test.go): when set, a BDX
	// exchange calls it on the flow's goroutine with every message it
	// hands the flow, before the flow takes it.
	receiveHook atomic.Pointer[func(context.Context, bdx.Message)]
}

// newOTAProvider composes node/'s OTA provider ([mattercore.NewOTAProvider])
// over the update manager's ports — image source, consent, the update
// manager and the apply delay — with the manager's scripted commands in front of it, as
// node/controllernode wrapped them for the own node.
func (c *Controller) newOTAProvider(ctx context.Context, mgr *updates.Manager, bdxDelay *time.Duration) (*otaProvider, error) {
	p := mgr.ProviderConfig()
	responder := bdx.NewResponder(c.log)
	responder.SetClock(c.clock)
	if bdxDelay != nil {
		responder.SetAdditionalMrpDelay(*bdxDelay)
	}
	ours := c.fabricIndex()
	srv, err := mattercore.NewOTAProvider(mattercore.OTAProviderConfig{
		ImageSource: p.ImageSource, Consent: p.Consent,
		// The manager owns the update attempts with its queue (decision
		// 292 (b)) and decides a scripted refusal; the apply delay is the
		// provider's (State.applyDelay).
		Manager:    p.Manager,
		ApplyDelay: p.ApplyDelay,
		BDX:        responder,
		NodeID: func(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool) {
			if fabricIndex != ours {
				return 0, false
			}
			return c.fabric.RootNodeID, true
		},
		Clock: c.clock, Logger: c.log,
	})
	if err != nil {
		return nil, err
	}
	o := &otaProvider{server: srv, bdx: responder}
	// The transfers outlive the constructor's context and end with
	// Close; the exchange manager's handler itself carries none.
	o.ctx, o.stop = context.WithCancel(context.WithoutCancel(ctx)) //nolint:contextcheck // bounded by the provider's lifetime, not the call's
	o.restore = wrapProviderCommands(srv, p.Commands)
	c.mgr.SetProtocolHandler(bdx.ProtocolID, serveBDX(o.ctx, responder, &o.receiveHook)) //nolint:contextcheck // the handler has no context of its own
	return o, nil
}

// serveBDX is the BDX protocol handler on the controller's exchange
// manager: a node that downloads an image opens a BDX exchange to the
// provider, and the responder serves it over that exchange — the device
// side's bridge.deliverRespondedBDX on the client stack's exchanges.
func serveBDX(ctx context.Context, r *BDXResponder, hook *atomic.Pointer[func(context.Context, bdx.Message)]) exchange.ProtocolHandler {
	return func(x *exchange.Exchange, first *exchange.Message) {
		sess := x.Session()
		peer := bdx.Peer{FabricIndex: sess.FabricIndex(), NodeID: sess.PeerNodeID(), SessionID: sess.ID()}
		msg := bdx.Message{ProtocolID: first.ProtocolID, Opcode: first.Opcode, Payload: first.Payload}
		ex := &bdxExchange{x: x, hook: hook}
		x.SetQueueNotifier(ex.queued)
		defer func() { _ = ex.Close() }()
		r.HandleExchange(ctx, peer, msg, ex)
	}
}

// bdxExchange is a client-stack exchange as the BDX responder's
// [bdx.Exchange]: a StatusReport travels on the Secure Channel protocol by
// the exchange's own rule (exchange.Send), every other message on BDX. It
// is a [bdx.ReceiveNotifier] through the exchange's queue notifier
// ([exchange.Exchange.SetQueueNotifier]), so the outbound flow finishes a
// transfer when its final BlockAckEof is queued, before the receive path
// decodes the requestor's ApplyUpdateRequest — and never on one the
// exchange's acknowledgement checks drop.
type bdxExchange struct {
	x *exchange.Exchange
	// notify is the flow's [bdx.ReceiveNotifier] callback.
	notify atomic.Pointer[func(bdx.Message)]
	// hook is the provider's receive seam ([otaProvider].receiveHook).
	hook *atomic.Pointer[func(context.Context, bdx.Message)]
}

// OnReceive implements [bdx.ReceiveNotifier].
func (e *bdxExchange) OnReceive(fn func(bdx.Message)) { e.notify.Store(&fn) }

// queued is the exchange's queue notifier, on the receive goroutine: it
// passes the flow each message the exchange queues for Receive.
func (e *bdxExchange) queued(m *exchange.Message) {
	if fn := e.notify.Load(); fn != nil {
		(*fn)(bdx.Message{ProtocolID: m.ProtocolID, Opcode: m.Opcode, Payload: m.Payload})
	}
}

func (e *bdxExchange) Send(ctx context.Context, _ uint16, opcode uint8, payload []byte) error {
	return e.x.Send(ctx, opcode, payload, exchange.SendOptions{})
}

func (e *bdxExchange) Receive(ctx context.Context) (bdx.Message, error) {
	m, err := e.x.Next(ctx, exchange.ReceiveOptions{Timeout: bdx.TransferIdleTimeout})
	if err != nil {
		return bdx.Message{}, err
	}
	msg := bdx.Message{ProtocolID: m.ProtocolID, Opcode: m.Opcode, Payload: m.Payload}
	if e.hook != nil {
		if fn := e.hook.Load(); fn != nil {
			(*fn)(ctx, msg)
		}
	}
	return msg, nil
}

func (e *bdxExchange) MaxPayloadSize() int { return e.x.Session().MaxPayloadSize() }

func (e *bdxExchange) Close() error {
	e.x.Close()
	return nil
}

var _ bdx.ReceiveNotifier = (*bdxExchange)(nil)

// wrapProviderCommands puts the manager's scripted commands
// (updates.ProviderCommands) in front of the provider's own
// handlers: a script answers for the requestor it is written for, the
// provider for every other. The returned function restores the handlers.
func wrapProviderCommands(p *mattercore.OTAProvider, cmds *updates.ProviderCommands) (restore func()) {
	if p == nil || cmds == nil {
		return func() {}
	}
	if cmds.QueryImage != nil {
		_ = p.Handle(provdef.CmdQueryImage, func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.QueryImageRequest](fields)
			if err != nil {
				return nil, err
			}
			own := func(ctx context.Context) (provdef.QueryImageResponse, error) { return p.QueryImage(ctx, req) }
			peer, ok := requestorOf(ctx)
			if !ok {
				return own(ctx)
			}
			return cmds.QueryImage(ctx, peer, req, own)
		})
	}
	if cmds.ApplyUpdate != nil {
		_ = p.Handle(provdef.CmdApplyUpdateRequest, func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.ApplyUpdateRequestRequest](fields)
			if err != nil {
				return nil, err
			}
			own := func(ctx context.Context) (provdef.ApplyUpdateResponse, error) { return p.ApplyUpdateRequest(ctx, req) }
			peer, ok := requestorOf(ctx)
			if !ok {
				return own(ctx)
			}
			return cmds.ApplyUpdate(ctx, peer, req, own)
		})
	}
	if cmds.NotifyUpdateApplied != nil {
		_ = p.Handle(provdef.CmdNotifyUpdateApplied, func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.NotifyUpdateAppliedRequest](fields)
			if err != nil {
				return nil, err
			}
			own := func(ctx context.Context) error { return p.NotifyUpdateApplied(ctx, req) }
			peer, ok := requestorOf(ctx)
			if !ok {
				return nil, own(ctx)
			}
			return nil, cmds.NotifyUpdateApplied(ctx, peer, req, own)
		})
	}
	return func() {
		for _, cmd := range []datatype.CommandID{provdef.CmdQueryImage, provdef.CmdApplyUpdateRequest, provdef.CmdNotifyUpdateApplied} {
			_ = p.Handle(cmd, nil)
		}
	}
}

// requestorOf is the requestor a provider command came from: the
// session's fabric and subject, which a CASE session carries.
func requestorOf(ctx context.Context) (mattercore.OTAPeer, bool) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	nodeID := contract.SubjectOf(ctx).NodeID
	if fabric == 0 || nodeID == 0 || contract.SubjectOf(ctx).IsPASE() {
		return mattercore.OTAPeer{}, false
	}
	return mattercore.OTAPeer{FabricIndex: fabric, NodeID: nodeID}, true
}

func fieldsAs[T any](fields any) (T, error) {
	switch f := fields.(type) {
	case *T:
		if f != nil {
			return *f, nil
		}
	case T:
		return f, nil
	}
	var zero T
	return zero, invalidCommand(fmt.Sprintf("controller: command fields %T", fields))
}

type invalidCommand string

func (e invalidCommand) Error() string { return string(e) }

func (invalidCommand) MatterStatusCode() im.StatusCode { return im.StatusInvalidCommand }

// ownNodeKey is the settings key the own node of releases before phase 37
// was kept under: its passcode, discriminator, salt and node id.
const ownNodeKey = "controller.ownnode"

// retireOwnNode is the migration of a database that ran the OTA provider
// on an own node, run at every start with or without OTA: the node's
// record goes, and the registry forgets the node, which no longer exists
// — the controller is the provider now, and the next announcement round
// rewrites every node's DefaultOTAProviders
// (softwareupdate/announcements.go announceDefaultProvider, which writes
// our record unless the node holds the same one).
func (c *Controller) retireOwnNode(ctx context.Context, st *store.Store, log *slog.Logger) error {
	v, ok, err := st.GetSetting(ctx, store.Setting(ownNodeKey))
	if err != nil || !ok {
		return err
	}
	var rec struct {
		NodeID datatype.NodeID `json:"nodeId"`
	}
	if err := json.Unmarshal([]byte(v), &rec); err != nil {
		return fmt.Errorf("%s: %w", ownNodeKey, err)
	}
	if rec.NodeID != 0 {
		addr := c.fabric.AddressOf(rec.NodeID)
		if n := c.reg.GetByAddress(addr); n != nil {
			if err := c.reg.Forget(ctx, n); err != nil {
				// The record stays, so the next start retires the node
				// again; the start goes on unless ctx ended (review II).
				log.Warn("controller.ota.own_node.forget", slog.Any("err", err))
				return ctx.Err()
			}
		}
	}
	if err := st.DeleteSettings(ctx, store.Setting(ownNodeKey)); err != nil {
		return err
	}
	// The record held the own node's passcode, discriminator and salt in
	// clear — it is no sealed setting — and on a sealed database the
	// opening scrub ran before this delete: scrub again, so its bytes do
	// not stay in free pages until a later one (review II,
	// R2-P6-store-2316). A scrub a reader blocks is logged; the passcode
	// opens nothing once the node is gone.
	if c.sealed {
		if err := store.Scrub(ctx, c.db); err != nil {
			log.Warn("controller.ota.own_node.scrub", slog.Any("err", err))
		}
	}
	log.Info("controller.ota.own_node.retired", slog.String("node", fmt.Sprintf("%016X", rec.NodeID)))
	return nil
}
