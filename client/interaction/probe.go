// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/ClientInteraction.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/route"
)

// ProbeOptions configure [Interaction.Probe] — matter.js
// ClientProbeOptions (packages/protocol/src/action/client/ClientInteraction.ts:1396-1411
// at 2fc8945be). The abort is the ctx Probe takes.
type ProbeOptions struct {
	// Network names the network profile whose throttle the probe takes a
	// slot of; "" is the interaction's [Config].Network, then the peer's
	// medium profile (`options?.network ?? this.#network`,
	// ClientInteraction.ts:388; [peer.ExchangeOptions].Network).
	Network string
	// AddressOverride is where the probe goes, the session's address when it
	// is the zero route. The session keeps its address, and so do its other
	// exchanges (ClientRequest.ts:34-40).
	AddressOverride route.Route
	// SuppressPeerLoss waives the peer-loss report of a failed probe, so
	// the session stays alive.
	SuppressPeerLoss bool
	// MaxRetransmissions caps the probe's MRP transmissions; 0 is
	// [exchange.MaxTransmissions] ([exchange.SendOptions].MaxRetransmissions).
	MaxRetransmissions int
}

// probeMaxReportChunks is how many reports a probe takes before it fails, as
// the probe of client/peer has it: a read without paths has nothing to report,
// and a peer that keeps answering with more to come would hold the probe and
// its network slot for as long as it streams (BD-Matter-PeerProbe-ChunkBound).
const probeMaxReportChunks = 4

// errProbeChunks is a probe read that reached probeMaxReportChunks reports
// with more still to come.
var errProbeChunks = errors.New("interaction: probe read sent too many report chunks")

// Probe checks that the peer answers on an existing session with an empty
// read and reports whether it did. Mirrors matter.js ClientInteraction.probe
// (packages/protocol/src/action/client/ClientInteraction.ts:378-430 at
// 2fc8945be): a closed interaction probes nothing (:379-381); the exchange
// requires an existing session — never a new connection — and goes to
// opts.AddressOverride when set (:387-392), a provider without a session
// failing the probe (:393-396); the read has no paths and no fabric filter
// (Read({fabricFilter: false}), :401), sent with opts.SuppressPeerLoss and
// opts.MaxRetransmissions (:402-405); its reports are drained as
// readDataReports reads them (:406), here at most probeMaxReportChunks of
// them; any error, and the end of ctx, is false (:415-425, probe); the exchange is
// closed either way (:426-429, probe).
//
// The reports are read by this package's readDataReports, the reader of
// every other read: client/peer's own probe (the address monitor's) sits
// below this package and cannot share it.
//
// The probe does not run through [Interaction.Read], so with a tracer it
// is a matter.im.read client span of its own: no paths, not
// fabric-filtered, failed with the error behind every false.
func (c *Interaction) Probe(ctx context.Context, opts ProbeOptions) bool {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMRead, contract.SpanClient)
	var failure error
	defer func() { endClient(sp, failure) }()
	if sp.Recording() {
		sp.SetAttributes(slog.Int(contract.TracePaths, 0), slog.Bool(contract.TraceFabricFiltered, false))
	}
	if err := ctx.Err(); err != nil {
		failure = err
		return false
	}
	m, ictx, err := c.begin(ctx, peer.ExchangeOptions{
		RequireExistingSession: true, AddressOverride: opts.AddressOverride, Network: opts.Network,
	})
	if err != nil {
		failure = err
		return false
	}
	defer m.close()
	traceExchange(sp, m.x)
	req, err := encodeReadingRequest(m.x.InteractionModelRevision(), im.ReadRequest{FabricFiltered: false})
	if err != nil {
		failure = err
		return false
	}
	if err := m.x.Send(ictx, im.OpcodeReadRequest, req, exchange.SendOptions{
		SuppressPeerLoss: opts.SuppressPeerLoss, MaxRetransmissions: opts.MaxRetransmissions,
	}); err != nil {
		c.probeFailed(ictx, err)
		failure = err
		return false
	}
	chunks := 0
	if err := readDataReports(ictx, c.log, m, nil, nil, func(rd *im.ReportData) error {
		chunks++
		if rd.MoreChunkedMessages && chunks >= probeMaxReportChunks {
			return errProbeChunks
		}
		return nil
	}); err != nil {
		c.probeFailed(ictx, err)
		failure = err
		return false
	}
	c.log.InfoContext(ictx, "matter.controller.interaction.probe", slog.String("result", "success"))
	return true
}

// probeFailed logs a failed probe unless it was aborted
// (ClientInteraction.ts:416-424).
func (c *Interaction) probeFailed(ctx context.Context, err error) {
	if ctx.Err() == nil {
		c.log.InfoContext(ctx, "matter.controller.interaction.probe", slog.String("result", "failed"), slog.Any("err", err))
	}
}
