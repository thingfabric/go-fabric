// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"context"
	"log/slog"
	"strings"

	"thingfabric.dev/go-fabric/internal/logattrs"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// logMessage writes the debug line of one message of a transfer a peer opened:
// who sent it, its type, the peer with the session and the exchange, and the
// fields that say where the transfer stands. Of a block and of metadata it
// states the length only.
func logMessage(ctx context.Context, logger *slog.Logger, peer Peer, e MessageEvent) {
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	direction := "received"
	if e.Sent {
		direction = "sent"
	}
	attrs := append([]slog.Attr{slog.String("direction", direction)}, messageAttrs(e)...)
	x := logattrs.Exchange{FabricIndex: peer.FabricIndex, NodeID: peer.NodeID, SessionID: peer.SessionID, ExchangeID: peer.ExchangeID}
	logger.LogAttrs(ctx, slog.LevelDebug, "bdx.message", x.Attrs(attrs...)...)
}

// messageAttrs are the type and the fields of a message; one that does not
// decode has its type only.
func messageAttrs(e MessageEvent) []slog.Attr {
	if e.ProtocolID == SecureChannelProtocolID && e.Opcode == OpcodeStatusReport {
		attrs := []slog.Attr{slog.String("type", "StatusReport")}
		if r, ok := mrp.DecodeStatusReport(e.Payload); ok {
			attrs = append(attrs, slog.Int("general_code", int(r.General)), slog.Int("protocol_code", int(r.Protocol)))
		}
		return attrs
	}
	if e.ProtocolID != ProtocolID {
		return []slog.Attr{slog.Int("protocol_id", int(e.ProtocolID)), slog.Int("opcode", int(e.Opcode))}
	}
	t := MessageType(e.Opcode)
	attrs := []slog.Attr{slog.String("type", t.String())}
	body, err := Decode(t, e.Payload)
	if err != nil {
		return attrs
	}
	switch m := body.(type) {
	case Init:
		attrs = append(attrs, transferAttrs(m.TransferControl, m.MaxBlockSize)...)
		attrs = append(attrs, slog.String("file_designator", FileDesignator(m.FileDesignator).Text()))
		if m.StartOffset != nil {
			attrs = append(attrs, slog.Uint64("start_offset", *m.StartOffset))
		}
		if m.MaxLength != nil {
			attrs = append(attrs, slog.Uint64("max_length", *m.MaxLength))
		}
		attrs = append(attrs, slog.Int("metadata_bytes", len(m.MetaData)))
	case SendAccept:
		attrs = append(attrs, transferAttrs(m.TransferControl, m.MaxBlockSize)...)
		attrs = append(attrs, slog.Int("metadata_bytes", len(m.MetaData)))
	case ReceiveAccept:
		attrs = append(attrs, transferAttrs(m.TransferControl, m.MaxBlockSize)...)
		if m.Length != nil {
			attrs = append(attrs, slog.Uint64("length", *m.Length))
		}
		attrs = append(attrs, slog.Int("metadata_bytes", len(m.MetaData)))
	case Block:
		attrs = append(attrs, slog.Uint64("block_counter", uint64(m.BlockCounter)), slog.Int("bytes", len(m.Data)))
	case CounterOnly:
		attrs = append(attrs, slog.Uint64("block_counter", uint64(m.BlockCounter)))
	case BlockQueryWithSkip:
		attrs = append(attrs, slog.Uint64("block_counter", uint64(m.BlockCounter)), slog.Uint64("skip_bytes", m.BytesToSkip))
	}
	return attrs
}

// transferAttrs are the fields an Init and an Accept share: the version, the
// driver modes the message names and the block size.
func transferAttrs(c TransferControl, maxBlockSize uint16) []slog.Attr {
	var modes []string
	if c.SenderDrive {
		modes = append(modes, "sender")
	}
	if c.ReceiverDrive {
		modes = append(modes, "receiver")
	}
	if c.AsynchronousTransfer {
		modes = append(modes, "async")
	}
	return []slog.Attr{
		slog.Int("version", int(c.Version)), slog.String("drive", strings.Join(modes, ",")), slog.Int("max_block_size", int(maxBlockSize)),
	}
}
