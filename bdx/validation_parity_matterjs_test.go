// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
)

// The inbound validation of a transfer: matter.js
// packages/protocol/test/bdx/BdxTest.ts "Peer input validation" (at
// effbe2151), ported by meaning onto runBdxTransfer. A case named after a
// matter.js case carries its name.

// lastStatus fails unless the last message of recs is a failure
// StatusReport with code.
func lastStatus(t *testing.T, side string, recs []bdxRec, code bdx.StatusCode) {
	t.Helper()
	if len(recs) == 0 || recs[len(recs)-1].text != wantStatus(code) {
		t.Fatalf("%s sent %v, want it to end with %s", side, recs, wantStatus(code))
	}
}

// expectOwnError fails unless err is this side's BDX error with code.
func expectOwnError(t *testing.T, err error, code bdx.StatusCode) *bdx.Error {
	t.Helper()
	be, ok := bdx.AsError(err)
	if !ok || be.Code != code {
		t.Fatalf("client error %v, want a BDX %s", err, code)
	}
	return be
}

// onType rewrites the payload of every message of type kind.
func onType(kind bdx.MessageType, fn func([]byte) []byte) func(uint8, []byte) (uint8, []byte) {
	return func(opcode uint8, payload []byte) (uint8, []byte) {
		if bdx.MessageType(opcode) != kind {
			return opcode, payload
		}
		return opcode, fn(payload)
	}
}

// withReceiveAcceptLength sets the ReceiveAccept's length (nil: none).
func withReceiveAcceptLength(t *testing.T, length *uint64) func(uint8, []byte) (uint8, []byte) {
	t.Helper()
	return onType(bdx.MessageReceiveAccept, func(p []byte) []byte {
		acc, err := bdx.DecodeReceiveAccept(p)
		if err != nil {
			t.Error(err)
			return p
		}
		acc.Length = length
		out, err := acc.Encode()
		if err != nil {
			t.Error(err)
		}
		return out
	})
}

// receiveFromManipulatedPeer is an OTA requestor's download, 2048 bytes with
// Receiver Drive, from a responder with altered messages.
func receiveFromManipulatedPeer(t *testing.T, maxBlockSize uint16, maxTransferSize uint64, manipulate func(uint8, []byte) (uint8, []byte)) bdxRun {
	t.Helper()
	data := bdxRandom(2048)
	return runBdxTransfer(t, bdxCase{
		data: data, clientModes: receiverDriveOnly, maxBlockSize: maxBlockSize, clientMaxTransferSize: maxTransferSize,
		serverBlobs: map[string][]byte{"data": data}, serverManipulate: manipulate,
	})
}

func TestBdxPeerInputValidation_TransferLength(t *testing.T) {
	t.Parallel()

	t.Run("rejects a Block that overruns the definite length before writing it", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 0, 0, withReceiveAcceptLength(t, u64(1000)))
		be := expectOwnError(t, r.clientErr, bdx.StatusLengthMismatch)
		lastStatus(t, "client", r.client, bdx.StatusLengthMismatch)
		// 966 bytes are below the limit of 1000, two blocks of them above it.
		if be.BytesTransferred != 966 || r.clientSink.buf.Len() != 966 || r.clientSink.committed {
			t.Fatalf("transferred %d, sink %d (committed %v), want 966 and no commit", be.BytesTransferred, r.clientSink.buf.Len(), r.clientSink.committed)
		}
	})

	t.Run("rejects a BlockEof that ends before the definite length", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 0, 0, withReceiveAcceptLength(t, u64(3000)))
		be := expectOwnError(t, r.clientErr, bdx.StatusLengthMismatch)
		lastStatus(t, "client", r.client, bdx.StatusLengthMismatch)
		if be.BytesTransferred != 2*966 || r.clientSink.committed {
			t.Fatalf("transferred %d (committed %v), want the two Blocks before the BlockEof", be.BytesTransferred, r.clientSink.committed)
		}
	})

	t.Run("treats a wide-range ReceiveAccept length of 0 as no definite length", func(t *testing.T) {
		t.Parallel()
		data := bdxRandom(2048)
		r := runBdxTransfer(t, bdxCase{
			data: data, clientModes: receiverDriveOnly, serverBlobs: map[string][]byte{"data": data},
			serverManipulate: onType(bdx.MessageReceiveAccept, func(p []byte) []byte {
				// Transfer control, range control with DEFLEN and
				// WIDERANGE, the block size, and a 64-bit length of 0.
				out := []byte{p[0], 0x11, p[2], p[3]}
				return binary.LittleEndian.AppendUint64(out, 0)
			}),
		})
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectReceived(t, r.clientSink, data)
	})

	t.Run("treats a wide-range SendInit length of 0 as no definite length", func(t *testing.T) {
		t.Parallel()
		data := bdxRandom(2048)
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: data,
			clientManipulate: onType(bdx.MessageSendInit, func(p []byte) []byte {
				init, err := bdx.DecodeInit(p)
				if err != nil {
					t.Error(err)
					return p
				}
				// Transfer control, range control with DEFLEN and
				// WIDERANGE, the block size, a 64-bit length of 0, the
				// designator.
				out := []byte{p[0], 0x11, p[2], p[3]}
				out = binary.LittleEndian.AppendUint64(out, 0)
				out = binary.LittleEndian.AppendUint16(out, uint16(len(init.FileDesignator))) //nolint:gosec // a short designator
				return append(out, init.FileDesignator...)
			}),
		})
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectStored(t, r.serverStore, "data", data)
	})

	t.Run("rejects a ReceiveAccept whose definite length exceeds the maximum transfer size", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 0, 2047, withReceiveAcceptLength(t, u64(2048)))
		expectOwnError(t, r.clientErr, bdx.StatusLengthTooLarge)
		lastStatus(t, "client", r.client, bdx.StatusLengthTooLarge)
		if len(r.client) != 2 || r.clientSink.buf.Len() != 0 {
			t.Fatalf("client sent %v and took %d bytes; want the ReceiveInit and the status before any block", r.client, r.clientSink.buf.Len())
		}
	})

	t.Run("ends a transfer without definite length that exceeds the maximum transfer size", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 0, 1500, withReceiveAcceptLength(t, nil))
		be := expectOwnError(t, r.clientErr, bdx.StatusLengthTooLarge)
		lastStatus(t, "client", r.client, bdx.StatusLengthTooLarge)
		if be.BytesTransferred != 966 || r.clientSink.buf.Len() != 966 {
			t.Fatalf("transferred %d, sink %d; want the first block only", be.BytesTransferred, r.clientSink.buf.Len())
		}
	})

	t.Run("completes a transfer without definite length of exactly the maximum transfer size", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 0, 2048, withReceiveAcceptLength(t, nil))
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		if !r.clientSink.committed || r.clientSink.buf.Len() != 2048 {
			t.Fatalf("committed %v with %d bytes", r.clientSink.committed, r.clientSink.buf.Len())
		}
	})

	t.Run("logs at debug when the peer ends a transfer with a status", func(t *testing.T) {
		t.Parallel()
		logs := &levelLog{}
		data := bdxRandom(2048)
		// The client refuses the announced length, so the responder's
		// transfer ends on the client's StatusReport.
		r := runBdxTransfer(t, bdxCase{
			data: data, clientModes: receiverDriveOnly, clientMaxTransferSize: 1000,
			serverBlobs: map[string][]byte{"data": data}, logger: slog.New(logs),
		})
		expectOwnError(t, r.clientErr, bdx.StatusLengthTooLarge)
		logs.expect(t, "bdx.transfer_failed", slog.LevelDebug)
	})

	t.Run("holds an upload to the definite length of the SendInit and logs the failure at debug", func(t *testing.T) {
		t.Parallel()
		logs := &levelLog{}
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048), logger: slog.New(logs),
			clientManipulate: rewriteInit(t, sendInit, func(in *bdx.Init) { in.MaxLength = u64(1000) }),
		})
		expectPeerStatus(t, r.clientErr, bdx.StatusLengthMismatch)
		lastStatus(t, "server", r.server, bdx.StatusLengthMismatch)
		if _, ok := r.serverStore.get("data"); ok {
			t.Fatal("the server stored the upload")
		}
		logs.expect(t, "bdx.transfer_failed", slog.LevelDebug)
	})

	t.Run("refuses a SendInit whose definite length exceeds the maximum transfer size", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048),
			scope: &bdx.ScopeConfig{AllowedInitMessages: []bdx.MessageType{bdx.MessageSendInit}, MaxTransferSize: 2047},
		})
		expectPeerStatus(t, r.clientErr, bdx.StatusLengthTooLarge)
		expectRecords(t, "server", r.server, []string{wantStatus(bdx.StatusLengthTooLarge)})
	})
}

func TestBdxPeerInputValidation_BlockSize(t *testing.T) {
	t.Parallel()
	for _, kind := range []bdx.MessageType{bdx.MessageBlock, bdx.MessageBlockEOF} {
		t.Run("rejects a "+kind.String()+" longer than the negotiated max block size", func(t *testing.T) {
			t.Parallel()
			r := receiveFromManipulatedPeer(t, 500, 0, onType(kind, func(p []byte) []byte {
				blk, err := bdx.DecodeBlock(p)
				if err != nil {
					t.Error(err)
					return p
				}
				blk.Data = append(blk.Data, make([]byte, 501-len(blk.Data))...)
				return blk.Encode()
			}))
			be := expectOwnError(t, r.clientErr, bdx.StatusBadMessageContent)
			lastStatus(t, "client", r.client, bdx.StatusBadMessageContent)
			// The sink has the four Blocks, 500 bytes each, and not the
			// BlockEof's data.
			want := uint64(0)
			if kind == bdx.MessageBlockEOF {
				want = 2000
			}
			if be.BytesTransferred != want || r.clientSink.committed {
				t.Fatalf("transferred %d (committed %v), want %d", be.BytesTransferred, r.clientSink.committed, want)
			}
		})
	}

	t.Run("rejects a Block without data", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 500, 0, onType(bdx.MessageBlock, func(p []byte) []byte {
			blk, err := bdx.DecodeBlock(p)
			if err != nil {
				t.Error(err)
				return p
			}
			blk.Data = nil
			return blk.Encode()
		}))
		expectOwnError(t, r.clientErr, bdx.StatusBadMessageContent)
		lastStatus(t, "client", r.client, bdx.StatusBadMessageContent)
	})

	t.Run("accepts a Block of the negotiated max block size", func(t *testing.T) {
		t.Parallel()
		r := receiveFromManipulatedPeer(t, 512, 0, nil)
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		if b, ok := r.server[1].msg.(bdx.Block); !ok || len(b.Data) != 512 {
			t.Fatalf("server[1] = %s, want a Block of 512", r.server[1].text)
		}
		if !r.clientSink.committed || r.clientSink.buf.Len() != 2048 {
			t.Fatalf("committed %v with %d bytes", r.clientSink.committed, r.clientSink.buf.Len())
		}
	})
}

// rawAccept rewrites a SendAccept or ReceiveAccept into raw bytes: its
// transfer control byte replaced by tc, its max block size by size (0:
// kept), the rest kept — so a test can send what the encoder refuses.
func rawAccept(kind bdx.MessageType, tc byte, size uint16) func(uint8, []byte) (uint8, []byte) {
	return onType(kind, func(p []byte) []byte {
		out := bytes.Clone(p)
		out[0] = tc
		at := 1 // SendAccept: TC, MaxBlockSize
		if kind == bdx.MessageReceiveAccept {
			at = 2 // ReceiveAccept: TC, RC, MaxBlockSize
		}
		if size != 0 {
			binary.LittleEndian.PutUint16(out[at:], size)
		}
		return out
	})
}

// The transfer control bits of an *Accept (BdxInitMessagesSchema.ts).
const (
	tcSenderDrive   = 1 << 4
	tcReceiverDrive = 1 << 5
	tcAsync         = 1 << 6
)

func TestBdxPeerInputValidation_Accept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		sender      bool
		clientModes []bdx.DriverMode
		manipulate  func(uint8, []byte) (uint8, []byte)
		code        bdx.StatusCode
	}{
		{"rejects a SendAccept that sets two transfer modes", true, nil, rawAccept(bdx.MessageSendAccept, tcSenderDrive|tcReceiverDrive, 0), bdx.StatusBadMessageContent},
		{"rejects a SendAccept that sets no transfer mode", true, nil, rawAccept(bdx.MessageSendAccept, 0, 0), bdx.StatusBadMessageContent},
		{"rejects a SendAccept with Receiver-Drive when only Sender-Drive was proposed", true, senderDriveOnly, rawAccept(bdx.MessageSendAccept, tcReceiverDrive, 0), bdx.StatusTransferMethodNotSupported},
		{"rejects a ReceiveAccept with asynchronous transfer, which was not proposed", false, nil, rawAccept(bdx.MessageReceiveAccept, tcAsync, 0), bdx.StatusTransferMethodNotSupported},
		{"rejects a ReceiveAccept with a transfer mode that was not proposed", false, receiverDriveOnly, rawAccept(bdx.MessageReceiveAccept, tcSenderDrive, 0), bdx.StatusTransferMethodNotSupported},
		{"rejects a SendAccept whose max block size exceeds the proposed one", true, nil, rawAccept(bdx.MessageSendAccept, tcSenderDrive, 4096), bdx.StatusBadMessageContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := bdxRandom(2048)
			r := runBdxTransfer(t, bdxCase{
				sender: tc.sender, data: data, clientModes: tc.clientModes,
				serverBlobs: map[string][]byte{"data": data}, serverManipulate: tc.manipulate,
			})
			expectOwnError(t, r.clientErr, tc.code)
			if len(r.client) != 2 {
				t.Fatalf("client sent %v, want the Init and the status", r.client)
			}
			lastStatus(t, "client", r.client, tc.code)
		})
	}
}

func TestBdxPeerInputValidation_MalformedAndUnexpected(t *testing.T) {
	t.Parallel()
	t.Run("answers a truncated BlockAck with BAD_MESSAGE_CONTENTS", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048), clientModes: senderDriveOnly,
			serverManipulate: onType(bdx.MessageBlockAck, func(p []byte) []byte { return p[:2] }),
		})
		expectOwnError(t, r.clientErr, bdx.StatusBadMessageContent)
		lastStatus(t, "client", r.client, bdx.StatusBadMessageContent)
	})

	t.Run("answers a BlockQuery with an unexpected block counter with BAD_BLOCK_COUNTER", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048), clientModes: receiverDriveOnly,
			serverManipulate: onType(bdx.MessageBlockQuery, func([]byte) []byte { return bdx.CounterOnly{BlockCounter: 7}.Encode() }),
		})
		expectOwnError(t, r.clientErr, bdx.StatusBadBlockCounter)
		lastStatus(t, "client", r.client, bdx.StatusBadBlockCounter)
	})

	t.Run("answers a message of an unexpected type with UNEXPECTED_MESSAGE", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048), clientModes: senderDriveOnly,
			serverManipulate: func(opcode uint8, payload []byte) (uint8, []byte) {
				if bdx.MessageType(opcode) == bdx.MessageBlockAck {
					return uint8(bdx.MessageBlockAckEOF), payload
				}
				return opcode, payload
			},
		})
		expectOwnError(t, r.clientErr, bdx.StatusUnexpectedMessage)
		if !errors.Is(r.clientErr, bdx.ErrUnexpectedMessage) {
			t.Fatalf("%v does not match ErrUnexpectedMessage", r.clientErr)
		}
		lastStatus(t, "client", r.client, bdx.StatusUnexpectedMessage)
	})

	t.Run("answers a SendInit whose file designator is longer than the message with BAD_MESSAGE_CONTENTS", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048),
			clientManipulate: onType(bdx.MessageSendInit, func(p []byte) []byte {
				init, err := bdx.DecodeInit(p)
				if err != nil {
					t.Error(err)
					return p
				}
				// The designator's length field sits just before it.
				out := bytes.Clone(p)
				at := len(out) - len(init.FileDesignator) - 2
				binary.LittleEndian.PutUint16(out[at:], uint16(len(init.FileDesignator)+10)) //nolint:gosec // a short designator
				return out
			}),
		})
		expectPeerStatus(t, r.clientErr, bdx.StatusBadMessageContent)
		expectRecords(t, "server", r.server, []string{wantStatus(bdx.StatusBadMessageContent)})
	})
}

// levelLog records the level of each log record by message.
type levelLog struct {
	mu   sync.Mutex
	recs map[string][]slog.Level
}

func (l *levelLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *levelLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recs == nil {
		l.recs = map[string][]slog.Level{}
	}
	l.recs[r.Message] = append(l.recs[r.Message], r.Level)
	return nil
}
func (l *levelLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *levelLog) WithGroup(string) slog.Handler      { return l }

// expect fails unless msg was logged, every time at level.
func (l *levelLog) expect(t *testing.T, msg string, level slog.Level) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	got := l.recs[msg]
	if len(got) == 0 {
		t.Fatalf("no %q logged (%v)", msg, l.recs)
	}
	for _, lv := range got {
		if lv != level {
			t.Fatalf("%q logged at %v, want %v", msg, got, level)
		}
	}
}
