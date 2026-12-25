// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
)

type memStorage map[string][]byte

func (s memStorage) Open(_ context.Context, name string) (bdx.Blob, error) {
	b, ok := s[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return bytes.NewReader(b), nil
}

var testPeer = bdx.Peer{FabricIndex: 1, NodeID: 0x1234, SessionID: 7}

// TestResponder_ServesAnEnabledScope: a ReceiveInit for `<scope>/<file>`
// of an enabled peer is served from the scope's storage; the started
// listener sees the session before it negotiates and registers its
// observers (BdxProtocol.ts:166-270), and the session is gone once the
// transfer ended.
func TestResponder_ServesAnEnabledScope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := bdx.NewResponder(nil)
	data := testData(2000)
	if r.EnablePeerForScope(testPeer, "ota", memStorage{"img": data}, bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}, MessageTimeout: time.Minute}) == nil {
		t.Fatal("enable refused")
	}
	type seen struct {
		scope, file string
		finished    uint64
		closed      bool
	}
	got := make(chan seen, 1)
	off := r.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, scope string) {
		var sn seen
		sn.scope, sn.file = scope, s.File()
		s.OnFinished(func(_ context.Context, n uint64) { sn.finished = n })
		s.OnClosed(func(_ context.Context) { sn.closed = true; got <- sn })
		if r.SessionFor(testPeer, "ota") != s {
			t.Error("SessionFor does not return the started session")
		}
	})
	defer off()

	a, b := newPipe(1178)
	init := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/img")}
	payload, _ := init.Encode()
	go r.HandleExchange(ctx, testPeer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: payload}, b)

	// The first message is already taken: the receiver continues after it.
	m := bdx.NewMessenger(a, nil, time.Second)
	if _, v, err := m.Next(ctx, bdx.MessageReceiveAccept); err != nil || !v.(bdx.ReceiveAccept).TransferControl.ReceiverDrive {
		t.Fatalf("accept %v %v", v, err)
	}
	var out []byte
	for c := uint32(0); ; c++ {
		_ = m.SendBlockQuery(ctx, c)
		typ, blk, err := m.ReadBlock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, blk.Data...)
		if typ == bdx.MessageBlockEOF {
			_ = m.SendBlockAckEOF(ctx, c)
			break
		}
	}
	select {
	case sn := <-got:
		if sn.scope != "ota" || sn.file != "img" || sn.finished != 2000 || !sn.closed {
			t.Fatalf("session %+v", sn)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session never closed")
	}
	if !bytes.Equal(out, data) || r.SessionFor(testPeer, "ota") != nil {
		t.Fatal("transfer or session bookkeeping wrong")
	}
}

// TestResponder_ScopeRules: enabling again with another configuration is
// refused while a transfer runs, disabling without force fails then, and
// a forced disable closes the transfer (`enablePeerForScope`,
// BdxProtocol.ts:96-133; `disablePeerForScope`, BdxProtocol.ts:149-164).
func TestResponder_ScopeRules(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := bdx.NewResponder(nil)
	st := memStorage{"img": testData(5000)}
	cfg := bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}}
	r.EnablePeerForScope(testPeer, "ota", st, cfg)
	if r.EnablePeerForScope(testPeer, "ota", st, bdx.ScopeConfig{MaxBlockSize: 10}) == nil {
		t.Fatal("a reconfiguration without a running transfer was refused")
	}
	r.EnablePeerForScope(testPeer, "ota", st, cfg)

	started := make(chan *bdx.ServerSession, 1)
	r.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, _ string) { started <- s })
	a, b := newPipe(1178)
	payload, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/img")}.Encode()
	handled := make(chan struct{})
	go func() {
		r.HandleExchange(ctx, testPeer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: payload}, b)
		close(handled)
	}()
	s := <-started
	if s.Peer() != testPeer {
		t.Fatalf("peer %+v", s.Peer())
	}
	if _, _, err := bdx.NewMessenger(a, nil, time.Second).Next(ctx, bdx.MessageReceiveAccept); err != nil {
		t.Fatal(err)
	}
	if r.EnablePeerForScope(testPeer, "ota", st, bdx.ScopeConfig{MaxBlockSize: 10}) != nil {
		t.Fatal("a reconfiguration during a transfer was accepted")
	}
	if r.EnablePeerForScope(testPeer, "ota", st, cfg) == nil {
		t.Fatal("the same configuration during a transfer was refused")
	}
	if err := r.DisablePeerForScope(testPeer, "ota", false); !errors.Is(err, bdx.ErrActiveSession) {
		t.Fatalf("disable without force: %v", err)
	}
	if err := r.DisablePeerForScope(testPeer, "ota", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("a forced disable did not end the transfer")
	}
}

// TestResponder_Refusals: a first message that is no *Init is answered
// UnexpectedMessage (BdxProtocol.ts:264-268 at effbe2151); an Init for a
// scope the peer is not enabled for, or without a file,
// FileDesignatorUnknown (:185-199); a SendInit on a scope that allows only
// ReceiveInit UnexpectedMessage (:204-213), one that is allowed on a
// storage that cannot write FileDesignatorUnknown.
func TestResponder_Refusals(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	r := bdx.NewResponder(nil)
	r.EnablePeerForScope(testPeer, "ota", memStorage{}, bdx.ScopeConfig{})
	r.EnablePeerForScope(testPeer, "w", memStorage{}, bdx.ScopeConfig{AllowedInitMessages: []bdx.MessageType{bdx.MessageSendInit}})
	initFor := func(fd string) []byte {
		p, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 64, FileDesignator: []byte(fd)}.Encode()
		return p
	}
	for _, tc := range []struct {
		name  string
		first bdx.Message
		peer  bdx.Peer
		code  bdx.StatusCode
	}{
		{"BlockQuery first", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageBlockQuery), Payload: bdx.CounterOnly{}.Encode()}, testPeer, bdx.StatusUnexpectedMessage},
		{"other scope", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: initFor("log/x")}, testPeer, bdx.StatusFileDesignatorUnknown},
		{"no file", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: initFor("ota")}, testPeer, bdx.StatusFileDesignatorUnknown},
		{"other peer", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: initFor("ota/x")}, bdx.Peer{FabricIndex: 1, NodeID: 9}, bdx.StatusFileDesignatorUnknown},
		{"missing file", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: initFor("ota/x")}, testPeer, bdx.StatusFileDesignatorUnknown},
		{"SendInit not allowed", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageSendInit), Payload: initFor("ota/x")}, testPeer, bdx.StatusUnexpectedMessage},
		{"SendInit without sink storage", bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageSendInit), Payload: initFor("w/x")}, testPeer, bdx.StatusFileDesignatorUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := newPipe(1178)
			r.HandleExchange(ctx, tc.peer, tc.first, b)
			expectStatus(t, a, tc.code)
		})
	}
}

// TestServerSession_OnMessage: an observer sees every message after the
// Init, sent and received, in order — the ReceiveAccept, each BlockQuery
// and the Block it draws, the BlockEOF and the BlockAckEOF — which is what
// the Go-TH leg reads a transfer's counters from, as the cert suite reads
// them from matter.js's message log (tc-bdx-support.ts:264-285).
func TestServerSession_OnMessage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := bdx.NewResponder(nil)
	if r.EnablePeerForScope(testPeer, "ota", memStorage{"img": testData(2000)}, bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}, MessageTimeout: time.Minute}) == nil {
		t.Fatal("enable refused")
	}
	var mu sync.Mutex
	var seen []string
	done := make(chan struct{})
	r.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, _ string) {
		s.OnMessage(func(e bdx.MessageEvent) {
			dir := "in"
			if e.Sent {
				dir = "out"
			}
			v, err := bdx.Decode(bdx.MessageType(e.Opcode), e.Payload)
			if err != nil {
				t.Errorf("decode %v: %v", bdx.MessageType(e.Opcode), err)
			}
			n := ""
			switch m := v.(type) {
			case bdx.CounterOnly:
				n = strconv.FormatUint(uint64(m.BlockCounter), 10)
			case bdx.Block:
				n = fmt.Sprintf("%d/%d", m.BlockCounter, len(m.Data))
			}
			mu.Lock()
			seen = append(seen, fmt.Sprintf("%s %v %s", dir, bdx.MessageType(e.Opcode), n))
			mu.Unlock()
		})
		s.OnClosed(func(_ context.Context) { close(done) })
	})
	a, b := newPipe(1178)
	init := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/img")}
	payload, _ := init.Encode()
	go r.HandleExchange(ctx, testPeer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: payload}, b)
	m := bdx.NewMessenger(a, nil, time.Second)
	if _, _, err := m.Next(ctx, bdx.MessageReceiveAccept); err != nil {
		t.Fatal(err)
	}
	for c := uint32(0); ; c++ {
		_ = m.SendBlockQuery(ctx, c)
		typ, _, err := m.ReadBlock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == bdx.MessageBlockEOF {
			_ = m.SendBlockAckEOF(ctx, c)
			break
		}
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session never closed")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"out ReceiveAccept ", "in BlockQuery 0", "out Block 0/1024", "in BlockQuery 1", "out BlockEof 1/976", "in BlockAckEof 1",
	}
	if !slices.Equal(seen, want) {
		t.Fatalf("messages %q, want %q", seen, want)
	}
}
