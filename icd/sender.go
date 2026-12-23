// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/icd/IcdCheckInSender.ts (matter.js) — pin lifts are followed function by function.

package icd

import (
	"context"
	"log/slog"
	"net"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd/checkin"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// SenderContext is what the Check-In sender needs from its device: the
// address of a registered client and an unsecured send. Mirrors matter.js
// IcdCheckInSender.ts:14-20 (IcdCheckInSenderContext); the crypto port is
// the codec's own.
type SenderContext struct {
	// ResolveAddress returns a client's operational address, nil when it
	// is unknown; best effort.
	ResolveAddress func(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (*net.UDPAddr, error)
	// SendUnsecured sends a message for which there is no session, once. The
	// result is whether it left the host.
	SendUnsecured func(ctx context.Context, addr *net.UDPAddr, opcode mrp.SCOpcode, payload []byte) (bool, error)
	// Logger receives the debug lines of a failed delivery; nil is
	// slog.Default.
	Logger *slog.Logger
}

// CheckInRequest is one Check-In to send. Mirrors matter.js
// IcdCheckInSender.ts:22-29 (IcdCheckInRequest).
type CheckInRequest struct {
	FabricIndex datatype.FabricIndex
	PeerNodeID  datatype.NodeID
	Key         []byte
	Counter     uint32
	// ActiveModeThreshold is the device's threshold in milliseconds.
	ActiveModeThreshold uint16
}

// Sender turns a registration into a Check-In on the wire. false without an
// error is an ordinary loss, no address or no network, and the next wake makes
// up for it. An error points at a defect: the payload could not be built.
//
// Mirrors matter.js protocol/src/icd/IcdCheckInSender.ts:38-70
// (IcdCheckInSender).
type Sender struct {
	ctx SenderContext
}

// NewSender returns a sender over its context.
func NewSender(c SenderContext) *Sender {
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return &Sender{ctx: c}
}

// Send sends one Check-In and reports whether it went out (IcdCheckInSender.ts:45-69).
func (s *Sender) Send(ctx context.Context, req CheckInRequest) (bool, error) {
	addr, err := s.ctx.ResolveAddress(ctx, req.FabricIndex, req.PeerNodeID)
	if err != nil {
		s.ctx.Logger.Debug("icd.checkin.resolve_failed",
			slog.Uint64("fabric_index", uint64(req.FabricIndex)),
			slog.Uint64("node_id", uint64(req.PeerNodeID)), slog.Any("err", err))
		return false, nil
	}
	if addr == nil {
		return false, nil
	}
	payload, err := checkin.EncodeICD(req.Key, req.Counter, req.ActiveModeThreshold)
	if err != nil {
		return false, err
	}
	ok, err := s.ctx.SendUnsecured(ctx, addr, mrp.SCOpcodeIcdCheckIn, payload)
	if err != nil {
		s.ctx.Logger.Debug("icd.checkin.send_failed",
			slog.Uint64("fabric_index", uint64(req.FabricIndex)),
			slog.Uint64("node_id", uint64(req.PeerNodeID)), slog.Any("err", err))
		return false, nil
	}
	return ok, nil
}
