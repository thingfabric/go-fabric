// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/route"
)

// probeMaxRetransmissions caps a liveness probe's transmissions — matter.js
// PROBE_MAX_RETRANSMISSIONS (packages/protocol/src/peer/PeerAddressMonitor.ts:26-27
// at 2fc8945be).
const probeMaxRetransmissions = 2

// probeMaxReportChunks is how many reports the probe's read takes before
// it fails: a peer that keeps answering with more to come would otherwise
// hold the probe, and its network slot, for as long as it streams. A read
// without paths has nothing to report, so one report answers it; the
// bound is this module's own.
const probeMaxReportChunks = 4

// errProbeChunks is a probe read that reached probeMaxReportChunks reports
// with more still to come.
var errProbeChunks = errors.New("peer: probe read sent too many report chunks")

// Tags of ReportDataMessage the probe reads (Matter §10.7.3).
const (
	tagReportMoreChunked      = 3
	tagReportSuppressResponse = 4
)

// probe checks that s still reaches the peer with an empty read — matter.js
// ClientInteraction.probe (action/client/ClientInteraction.ts:378-430 at
// 2fc8945be): an IM exchange on the existing session, never a new
// connection (requireExistingSession, :391), to override instead of the
// session's address when it is set (addressOverride, :390); a
// ReadRequest without paths and not fabric-filtered
// (Read({fabricFilter: false}), :401) sent with suppressed peer loss and
// at most probeMaxRetransmissions transmissions (:402-404); then the
// reports as InteractionMessenger.readDataReports reads them
// (interaction/InteractionMessenger.ts:1038-1075) — a StatusResponse
// Success after a chunk with more to come, and after the last one unless
// it suppresses the response, the last one not awaited. It reports true
// on the final report and false on any error or the end of ctx
// (ClientInteraction.ts:406-425); the exchange is closed either way
// (:426-429).
//
// matter.js's probe drains readDataReports without a count
// (ClientInteraction.ts:406; InteractionMessenger.ts:1038-1075 at
// 2fc8945be: while (true), left only on the last chunk); the probe here
// fails at the probeMaxReportChunks-th report with more to come.
//
// With a network profile the probe takes a slot of it, released when the
// exchange closes, and pads the exchange with margin — the probe network
// PeerAddressMonitor passes (PeerAddressMonitor.ts:202-211 at 2fc8945be)
// and the medium margin PeerExchangeProvider.initiateExchange applies
// (PeerExchangeProvider.ts:85-90, :131-136 at 2fc8945be).
//
// Its log record matter.controller.peer.probe names the probed address in
// target — override, else the session's — beside the caller's address, so
// a walk of the alternates reads from the log (issue 488).
func probe(ctx context.Context, mgr *exchange.Manager, s *exchange.Session, override route.Route, log *slog.Logger, network *NetworkProfile, margin *time.Duration) bool {
	if ctx.Err() != nil || s == nil || s.IsClosed() || s.IsPeerLost() {
		return false
	}
	if dest := cmp.Or(override, s.Route()); dest.IsValid() {
		log = log.With(slog.String("target", dest.AddrPort().String()))
	}
	opts := exchange.Options{AddressOverride: override, PeerAdditionalMrpDelay: margin}
	if network != nil {
		slot, err := network.Semaphore.Obtain(ctx)
		if err != nil {
			return false
		}
		opts.OnClosing = slot.Close
	}
	x, err := mgr.Initiate(s, im.InteractionModelProtocolID, opts)
	if err != nil {
		if opts.OnClosing != nil {
			opts.OnClosing()
		}
		return false
	}
	err = readEmpty(ctx, x)
	if err != nil {
		if ctx.Err() == nil {
			log.InfoContext(ctx, "matter.controller.peer.probe", slog.String("result", "failed"), slog.Any("err", err))
		}
		x.Close()
		return false
	}
	log.InfoContext(ctx, "matter.controller.peer.probe", slog.String("result", "success"))
	return true
}

// errNotAReport is a probe reply that is not a ReportData.
var errNotAReport = errors.New("peer: probe reply is not a ReportData")

// readEmpty runs the probe's read on x and closes x once its last message
// is out.
func readEmpty(ctx context.Context, x *exchange.Exchange) error {
	enc := tlv.NewEncoder()
	im.ReadRequest{FabricFiltered: false}.MarshalTLV(enc, x.InteractionModelRevision())
	req, err := enc.Bytes()
	if err != nil {
		return err
	}
	if err := x.Send(ctx, im.OpcodeReadRequest, req, exchange.SendOptions{SuppressPeerLoss: true, MaxRetransmissions: probeMaxRetransmissions}); err != nil {
		return err
	}
	success := statusSuccess(x.InteractionModelRevision())
	for chunks := 1; ; chunks++ {
		msg, err := x.Next(ctx, exchange.ReceiveOptions{})
		if err != nil {
			return err
		}
		if msg.ProtocolID != im.InteractionModelProtocolID || msg.Opcode != im.OpcodeReportData {
			return errNotAReport
		}
		more, suppress, err := reportFlags(msg.Payload)
		if err != nil {
			return err
		}
		if more {
			if chunks >= probeMaxReportChunks {
				return errProbeChunks
			}
			if err := x.Send(ctx, im.OpcodeStatusResponse, success, exchange.SendOptions{}); err != nil {
				return err
			}
			continue
		}
		if suppress {
			x.Close()
			return nil
		}
		// The final StatusResponse is tracked, not awaited
		// (InteractionMessenger.ts:1056-1069 at 2fc8945be).
		go func() {
			_ = x.Send(context.WithoutCancel(ctx), im.OpcodeStatusResponse, success, exchange.SendOptions{})
			x.Close()
		}()
		return nil
	}
}

func statusSuccess(rev datatype.InteractionModelRevision) []byte {
	enc := tlv.NewEncoder()
	im.StatusResponse{Status: contract.StatusSuccess}.MarshalTLV(enc, rev)
	b, _ := enc.Bytes()
	return b
}

// reportFlags reads MoreChunkedMessages and SuppressResponse of a
// ReportDataMessage.
func reportFlags(payload []byte) (more, suppress bool, err error) {
	dec := tlv.NewDecoder(payload)
	top, err := dec.Next()
	if err != nil {
		return false, false, err
	}
	if !top.IsContainer || top.Type != tlv.TypeStructure {
		return false, false, errNotAReport
	}
	depth := 0
	for {
		el, err := dec.Next()
		if err != nil {
			return false, false, err
		}
		switch {
		case el.IsEndContainer && depth == 0:
			return more, suppress, nil
		case el.IsEndContainer:
			depth--
		case el.IsContainer:
			depth++
		case depth == 0 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == tagReportMoreChunked:
			more = el.Bool
		case depth == 0 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == tagReportSuppressResponse:
			suppress = el.Bool
		}
	}
}
