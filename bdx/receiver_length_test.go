// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
)

// lengthSink counts what reaches it and how it was closed.
type lengthSink struct {
	n      int
	closed error
}

func (s *lengthSink) Write(p []byte) (int, error) { s.n += len(p); return len(p), nil }
func (s *lengthSink) Close(err error) error       { s.closed = err; return nil }

// sendBlocks answers the served SendInit's SendAccept with blocks of the
// given sizes, the last as BlockEof when eof is set.
func sendBlocks(ctx context.Context, t *testing.T, a *pipeEnd, eof bool, sizes ...int) {
	t.Helper()
	m := bdx.NewMessenger(a, nil, time.Second)
	if _, _, err := m.Next(ctx, bdx.MessageSendAccept); err != nil {
		t.Fatalf("accept: %v", err)
	}
	for i, n := range sizes {
		blk := bdx.Block{BlockCounter: uint32(i), Data: testData(n)} //nolint:gosec // a few blocks
		var err error
		if eof && i == len(sizes)-1 {
			err = m.SendBlockEOF(ctx, blk)
		} else {
			err = m.SendBlock(ctx, blk)
		}
		if err != nil {
			return // the server refused an earlier block
		}
		if i < len(sizes)-1 {
			if _, err := m.ReadBlockAck(ctx); err != nil {
				return
			}
		}
	}
}

// TestServe_SendInitHoldsItsDefiniteLength: a served SendInit's definite
// length is the length the transfer must meet — a block past it, and a
// BlockEof short of it, are refused with LengthMismatch before they reach
// the sink. Ports matter.js packages/protocol/test/bdx/BdxTest.ts
// "holds an upload to the definite length of the SendInit and logs the
// failure at debug" by meaning (at effbe2151), without the log level.
func TestServe_SendInitHoldsItsDefiniteLength(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		eof   bool
		sizes []int
		code  bdx.StatusCode
		sunk  int
	}{
		{"a block past the length", false, []int{11}, bdx.StatusLengthMismatch, 0},
		{"the second block past it", false, []int{6, 6}, bdx.StatusLengthMismatch, 6},
		{"BlockEof short of it", true, []int{5}, bdx.StatusLengthMismatch, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a, b := newPipe(1178)
			sink := &lengthSink{}
			done := make(chan error, 1)
			go func() {
				_, err := bdx.Serve(ctx, bdx.NewMessenger(b, nil, time.Second), bdx.ServeOptions{
					InitType: bdx.MessageSendInit,
					Init: bdx.Init{
						TransferControl: bdx.TransferControl{SenderDrive: true}, MaxBlockSize: 64,
						MaxLength: u64(10), FileDesignator: []byte("log/x"),
					},
					TransferFileDesignator: bdx.FileDesignator("log/x"), Sink: sink,
					PreferredDriverModes: []bdx.DriverMode{bdx.SenderDrive},
				})
				done <- err
			}()
			sendBlocks(ctx, t, a, tc.eof, tc.sizes...)
			expectBdxError(t, <-done, tc.code)
			if sink.n != tc.sunk || sink.closed == nil {
				t.Fatalf("the sink saw %d bytes (closed with %v), want %d and a discard", sink.n, sink.closed, tc.sunk)
			}
		})
	}
}

// lengthStorage is a SinkStorage whose sinks it keeps.
type lengthStorage struct{ sinks chan *lengthSink }

func (s lengthStorage) Open(context.Context, string) (bdx.Blob, error) { return nil, nil }
func (s lengthStorage) Create(context.Context, string) (bdx.Sink, error) {
	k := &lengthSink{}
	s.sinks <- k
	return k, nil
}

// TestResponder_ScopeMaxTransferSize: a scope's MaxTransferSize refuses a
// SendInit announcing more before a sink is created; of a transfer that states
// no length, no byte past it reaches the sink. Ports
// matter.js packages/protocol/test/bdx/BdxTest.ts "refuses a SendInit whose
// definite length exceeds the maximum transfer size" and "ends a transfer
// without definite length that exceeds the maximum transfer size" by meaning
// (at effbe2151).
func TestResponder_ScopeMaxTransferSize(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, length *uint64) (*pipeEnd, lengthStorage, context.Context) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		r := bdx.NewResponder(nil)
		st := lengthStorage{sinks: make(chan *lengthSink, 1)}
		if r.EnablePeerForScope(testPeer, "log", st, bdx.ScopeConfig{
			AllowedInitMessages:  []bdx.MessageType{bdx.MessageSendInit},
			PreferredDriverModes: []bdx.DriverMode{bdx.SenderDrive}, MessageTimeout: time.Second, MaxTransferSize: 10,
		}) == nil {
			t.Fatal("enable refused")
		}
		a, b := newPipe(1178)
		init := bdx.Init{TransferControl: bdx.TransferControl{SenderDrive: true}, MaxBlockSize: 64, MaxLength: length, FileDesignator: []byte("log/x")}
		payload, _ := init.Encode()
		go r.HandleExchange(ctx, testPeer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageSendInit), Payload: payload}, b)
		return a, st, ctx
	}
	t.Run("an Init announcing more", func(t *testing.T) {
		t.Parallel()
		a, st, _ := open(t, u64(11))
		expectStatus(t, a, bdx.StatusLengthTooLarge)
		select {
		case <-st.sinks:
			t.Fatal("a sink was created")
		default:
		}
	})
	t.Run("an indefinite transfer past it", func(t *testing.T) {
		t.Parallel()
		a, st, ctx := open(t, nil)
		sendBlocks(ctx, t, a, false, 6, 6)
		sink := <-st.sinks
		expectStatus(t, a, bdx.StatusLengthTooLarge)
		if sink.n != 6 {
			t.Fatalf("the sink saw %d bytes, want the first block's 6", sink.n)
		}
	})
}
