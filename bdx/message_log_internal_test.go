// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestLogMessageFields: the messages a download from this side does not have
// state their fields too; one that does not decode states its type.
func TestLogMessageFields(t *testing.T) {
	t.Parallel()
	encoded := func(b []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	length := uint64(10)
	for want, e := range map[string]MessageEvent{
		"type=SendInit version=0 drive=sender,receiver,async max_block_size=8 file_designator=f max_length=10 metadata_bytes=0": {
			ProtocolID: ProtocolID, Opcode: uint8(MessageSendInit),
			Payload: encoded(Init{TransferControl: TransferControl{SenderDrive: true, ReceiverDrive: true, AsynchronousTransfer: true}, MaxBlockSize: 8, MaxLength: &length, FileDesignator: []byte("f")}.Encode()),
		},
		"type=SendAccept version=0 drive=sender max_block_size=8 metadata_bytes=0": {
			ProtocolID: ProtocolID, Opcode: uint8(MessageSendAccept), Payload: encoded(SendAccept{TransferControl: TransferControl{SenderDrive: true}, MaxBlockSize: 8}.Encode()),
		},
		"type=ReceiveAccept version=0 drive=receiver max_block_size=8 length=10 metadata_bytes=0": {
			ProtocolID: ProtocolID, Opcode: uint8(MessageReceiveAccept),
			Payload: encoded(ReceiveAccept{TransferControl: TransferControl{ReceiverDrive: true}, MaxBlockSize: 8, Length: &length}.Encode()),
		},
		"type=BlockQueryWithSkip block_counter=3 skip_bytes=5": {
			ProtocolID: ProtocolID, Opcode: uint8(MessageBlockQueryWithSkip), Payload: BlockQueryWithSkip{BlockCounter: 3, BytesToSkip: 5}.Encode(),
		},
		"type=Block": {ProtocolID: ProtocolID, Opcode: uint8(MessageBlock), Payload: []byte{1}},
		"type=StatusReport general_code=1 protocol_code=31": {
			ProtocolID: SecureChannelProtocolID, Opcode: OpcodeStatusReport, Payload: statusReport(mrp.GeneralStatusFailure, StatusTransferFailedUnknownError).Encode(),
		},
		"type=StatusReport":       {ProtocolID: SecureChannelProtocolID, Opcode: OpcodeStatusReport},
		"protocol_id=1 opcode=64": {ProtocolID: 1, Opcode: OpcodeStatusReport},
	} {
		var log bytes.Buffer
		logMessage(context.Background(), slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})), Peer{}, e)
		if _, got, _ := strings.Cut(strings.TrimSpace(log.String()), "direction=received "); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	var log bytes.Buffer
	logMessage(context.Background(), slog.New(slog.NewTextHandler(&log, nil)), Peer{}, MessageEvent{ProtocolID: ProtocolID})
	if log.Len() != 0 {
		t.Errorf("a line at info: %q", log.String())
	}
}
