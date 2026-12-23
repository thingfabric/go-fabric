// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The responder's start offset, scope restrictions and cancel: matter.js
// packages/protocol/test/bdx/BdxTest.ts "ReceiveInit with a start offset,
// as an OTA requestor resuming a download", "scope restrictions" and
// "BdxMessenger cancel" (at effbe2151), ported by meaning.

func TestBdxReceiveInitWithAStartOffset(t *testing.T) {
	t.Parallel()
	blob := bdxRandom(3000)
	withOffset := func(off uint64, length *uint64) func(uint8, []byte) (uint8, []byte) {
		return rewriteInit(t, receiveInit, func(in *bdx.Init) { in.StartOffset, in.MaxLength = &off, length })
	}
	receive := func(t *testing.T, data []byte, manipulate func(uint8, []byte) (uint8, []byte)) (bdxRun, *bdx.Result) {
		t.Helper()
		var mu sync.Mutex
		var negotiated *bdx.Result
		r := runBdxTransfer(t, bdxCase{
			clientModes: receiverDriveOnly, serverBlobs: map[string][]byte{"data": data}, clientManipulate: manipulate,
			observe: func(s *bdx.ServerSession) {
				s.OnProgress(func(context.Context, uint64, *uint64) {
					if res, ok := s.Negotiated(); ok {
						mu.Lock()
						negotiated = &res
						mu.Unlock()
					}
				})
			},
		})
		mu.Lock()
		defer mu.Unlock()
		return r, negotiated
	}

	t.Run("sends the data from the start offset and reports the remaining length as total", func(t *testing.T) {
		t.Parallel()
		r, neg := receive(t, blob, withOffset(1000, nil))
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectReceived(t, r.clientSink, blob[1000:])
		if neg == nil || neg.Length == nil || *neg.Length != 2000 || neg.StartOffset != 1000 {
			t.Fatalf("negotiated %+v, want length 2000 from offset 1000", neg)
		}
	})

	t.Run("sends the last byte for the highest start offset inside the blob", func(t *testing.T) {
		t.Parallel()
		r, _ := receive(t, blob, withOffset(2999, nil))
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectReceived(t, r.clientSink, blob[2999:])
	})

	t.Run("sends an empty blob for start offset 0", func(t *testing.T) {
		t.Parallel()
		r, _ := receive(t, []byte{}, withOffset(0, nil))
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectReceived(t, r.clientSink, []byte{})
	})

	t.Run("rejects a start offset at the end of the blob with START_OFFSET_NOT_SUPPORTED also with a length", func(t *testing.T) {
		t.Parallel()
		r, _ := receive(t, blob, withOffset(3000, u64(10)))
		expectPeerStatus(t, r.clientErr, bdx.StatusStartOffsetNotSupported)
		expectRecords(t, "server", r.server, []string{wantStatus(bdx.StatusStartOffsetNotSupported)})
	})

	for _, off := range []uint64{3000, 3001, 1 << 40} {
		t.Run("rejects a start offset past a 3000 byte blob with START_OFFSET_NOT_SUPPORTED", func(t *testing.T) {
			t.Parallel()
			r, _ := receive(t, blob, withOffset(off, nil))
			expectPeerStatus(t, r.clientErr, bdx.StatusStartOffsetNotSupported)
			expectRecords(t, "server", r.server, []string{wantStatus(bdx.StatusStartOffsetNotSupported)})
		})
	}

	t.Run("accepts a ReceiveInit from offset 0 on a new exchange after it rejected the start offset", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{PreferredDriverModes: receiverDriveOnly})
		h.store.blobs["data"] = blob
		off := uint64(3000)
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/data", &off); code != bdx.StatusStartOffsetNotSupported {
			t.Fatalf("first Init answered %s", code)
		}
		if err := h.receive(t, "ota/data", nil); err != nil {
			t.Fatalf("second transfer: %v", err)
		}
	})
}

// scopeHarness is one responder over a memBlobs scope "ota" for testPeer.
type scopeHarness struct {
	r     *bdx.Responder
	store *memBlobs
	reg   *bdx.Registration
	peer  bdx.Peer
}

func newScopeHarness(t *testing.T, cfg bdx.ScopeConfig) *scopeHarness {
	t.Helper()
	h := &scopeHarness{r: bdx.NewResponder(nil), store: &memBlobs{blobs: map[string][]byte{}}, peer: bdx.Peer{FabricIndex: 1, NodeID: 1, SessionID: 1}}
	h.reg = h.r.EnablePeerForScope(h.peer, "ota", h.store, cfg)
	if h.reg == nil {
		t.Fatal("the first registration was refused")
	}
	return h
}

// serve runs the responder on a new exchange whose first message is an
// Init of kind for fd and returns the client's end and the server's end.
func (h *scopeHarness) serve(t *testing.T, kind bdx.MessageType, fd string, offset *uint64) (client *pipeEnd, done <-chan struct{}) {
	t.Helper()
	a, b := newPipe(bdxTestPayload)
	init, err := bdx.Init{TransferControl: bdx.TransferControl{SenderDrive: true, ReceiverDrive: true}, MaxBlockSize: 512, StartOffset: offset, FileDesignator: []byte(fd)}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		h.r.HandleExchange(t.Context(), h.peer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(kind), Payload: init}, b)
	}()
	return a, ch
}

// refused returns the code of the StatusReport the responder answers the
// Init with, failing when it answers something else.
func (h *scopeHarness) refused(t *testing.T, kind bdx.MessageType, fd string, offset *uint64) bdx.StatusCode {
	t.Helper()
	a, done := h.serve(t, kind, fd, offset)
	defer func() { <-done }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m, err := a.Receive(ctx)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	sr, ok := mrp.DecodeStatusReport(m.Payload)
	if m.ProtocolID != bdx.SecureChannelProtocolID || !ok || sr.General != mrp.GeneralStatusFailure {
		t.Fatalf("answered %+v, want a failure StatusReport", m)
	}
	return bdx.StatusCode(sr.Protocol)
}

// receive runs a whole Receive of fd against the responder.
func (h *scopeHarness) receive(t *testing.T, fd string, observe func(context.Context, *bdx.Messenger)) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := newPipe(bdxTestPayload)
	done := make(chan struct{})
	go func() {
		defer close(done)
		first, err := b.Receive(ctx)
		if err == nil {
			h.r.HandleExchange(ctx, h.peer, first, b)
		}
	}()
	defer func() { <-done }()
	m := bdx.NewMessenger(a, nil, 0)
	if observe != nil {
		observe(ctx, m)
	}
	_, err := bdx.Receive(ctx, m, bdx.ReceiveOptions{TransferFileDesignator: bdx.FileDesignator(fd), Sink: &memSink{}, PreferredDriverModes: receiverDriveOnly})
	return err
}

// started registers fn for the next session the responder starts.
func (h *scopeHarness) started(fn func(*bdx.ServerSession)) (off func()) {
	var once sync.Once
	return h.r.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, _ string) { once.Do(func() { fn(s) }) })
}

func TestBdxScopeRestrictions(t *testing.T) {
	t.Parallel()

	t.Run("rejects a SendInit on a scope that allows only ReceiveInit", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		if code := h.refused(t, bdx.MessageSendInit, "ota/data", nil); code != bdx.StatusUnexpectedMessage {
			t.Fatalf("answered %s", code)
		}
	})

	t.Run("rejects a SendInit when the registration does not allow writes", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{AllowedInitMessages: []bdx.MessageType{bdx.MessageReceiveInit}, FileDesignators: []string{"ota/data"}})
		if code := h.refused(t, bdx.MessageSendInit, "ota/data", nil); code != bdx.StatusUnexpectedMessage {
			t.Fatalf("answered %s", code)
		}
		if _, ok := h.store.get("data"); ok {
			t.Fatal("a file was written")
		}
	})

	for _, fd := range []string{"ota/a/b", "ota/", "ota/.", "ota/..", "ota/.data", "ota/data.", "ota/da..ta", "ota"} {
		t.Run("rejects a ReceiveInit for the malformed designator "+fd, func(t *testing.T) {
			t.Parallel()
			h := newScopeHarness(t, bdx.ScopeConfig{})
			if code := h.refused(t, bdx.MessageReceiveInit, fd, nil); code != bdx.StatusFileDesignatorUnknown {
				t.Fatalf("answered %s", code)
			}
		})
	}

	t.Run("rejects a ReceiveInit for an existing file that is not in the enabled file designators", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{FileDesignators: []string{"ota/offered"}})
		h.store.blobs["other"] = bdxRandom(10)
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/other", nil); code != bdx.StatusFileDesignatorUnknown {
			t.Fatalf("answered %s", code)
		}
	})

	t.Run("transfers an enabled file with an allowed Init message", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{AllowedInitMessages: []bdx.MessageType{bdx.MessageReceiveInit}, FileDesignators: []string{"ota/offered"}})
		h.store.blobs["offered"] = bdxRandom(2048)
		if err := h.receive(t, "ota/offered", nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cancels the running transfer and removes its registration when it is released", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(4000)
		h.started(func(s *bdx.ServerSession) {
			s.OnProgress(func(_ context.Context, n uint64, _ *uint64) {
				if n > 0 {
					h.reg.Release()
				}
			})
		})
		err := h.receive(t, "ota/data", nil)
		expectPeerStatus(t, err, bdx.StatusTransferFailedUnknownError)
		// "refuses a transfer after the registration was released"
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/data", nil); code != bdx.StatusFileDesignatorUnknown {
			t.Fatalf("after the release: answered %s", code)
		}
		if h.reg.Release() {
			t.Fatal("a second release reported a removal")
		}
	})

	t.Run("cancels a transfer that is still negotiating before it accepts it", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(100)
		h.started(func(*bdx.ServerSession) { h.reg.Release() })
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/data", nil); code != bdx.StatusTransferFailedUnknownError {
			t.Fatalf("answered %s", code)
		}
	})

	t.Run("sends the cancel status and not a file error when it cancels a transfer for a missing file", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.started(func(*bdx.ServerSession) { h.reg.Release() })
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/missing", nil); code != bdx.StatusTransferFailedUnknownError {
			t.Fatalf("answered %s", code)
		}
	})

	t.Run("cancels the transfer and accepts a new one when a sessionStarted listener cancels it", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(100)
		h.started(func(s *bdx.ServerSession) {
			s.Cancel(&bdx.Error{Code: bdx.StatusTransferFailedUnknownError, Msg: "BDX sessionStarted listener failed"})
		})
		if code := h.refused(t, bdx.MessageReceiveInit, "ota/data", nil); code != bdx.StatusTransferFailedUnknownError {
			t.Fatalf("answered %s", code)
		}
		if err := h.receive(t, "ota/data", nil); err != nil {
			t.Fatalf("the next transfer: %v", err)
		}
	})

	t.Run("does not start a transfer that a sessionStarted listener closed", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(100)
		h.started(func(s *bdx.ServerSession) { s.Close(errors.New("closed by the listener")) })
		a, done := h.serve(t, bdx.MessageReceiveInit, "ota/data", nil)
		<-done
		select {
		case m := <-a.in:
			t.Fatalf("the closed session sent %+v", m)
		default:
		}
	})

	t.Run("sends no further Block after it cancels the transfer", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			clientModes: senderDriveOnly, serverModes: senderDriveOnly, serverBlobs: map[string][]byte{"data": bdxRandom(4000)},
			scope: &bdx.ScopeConfig{PreferredDriverModes: senderDriveOnly},
			observe: func(s *bdx.ServerSession) {
				s.OnMessage(func(e bdx.MessageEvent) {
					if e.Sent && bdx.MessageType(e.Opcode) == bdx.MessageBlock {
						s.Cancel(&bdx.Error{Code: bdx.StatusTransferFailedUnknownError, Msg: "cancelled"})
					}
				})
			},
		})
		expectPeerStatus(t, r.clientErr, bdx.StatusTransferFailedUnknownError)
		expectRecords(t, "server", r.server, []string{"", "", wantStatus(bdx.StatusTransferFailedUnknownError)})
	})

	t.Run("finishes a transfer whose BlockEof is already sent when it is cancelled", func(t *testing.T) {
		t.Parallel()
		data := bdxRandom(2048)
		finished := make(chan struct{}, 1)
		r := runBdxTransfer(t, bdxCase{
			clientModes: receiverDriveOnly, serverBlobs: map[string][]byte{"data": data},
			observe: func(s *bdx.ServerSession) {
				s.OnFinished(func(context.Context, uint64) { finished <- struct{}{} })
				s.OnMessage(func(e bdx.MessageEvent) {
					if e.Sent && bdx.MessageType(e.Opcode) == bdx.MessageBlockEOF {
						s.Cancel(&bdx.Error{Code: bdx.StatusTransferFailedUnknownError, Msg: "cancelled"})
					}
				})
			},
		})
		if r.clientErr != nil {
			t.Fatal(r.clientErr)
		}
		expectReceived(t, r.clientSink, data)
		select {
		case <-finished:
		default:
			t.Fatal("the transfer did not finish")
		}
	})

	t.Run("sends a status when it cancels a received transfer after its BlockEof arrived", func(t *testing.T) {
		t.Parallel()
		r := runBdxTransfer(t, bdxCase{
			sender: true, data: bdxRandom(2048), clientModes: senderDriveOnly,
			observe: func(s *bdx.ServerSession) {
				s.OnMessage(func(e bdx.MessageEvent) {
					if !e.Sent && bdx.MessageType(e.Opcode) == bdx.MessageBlockEOF {
						s.Cancel(&bdx.Error{Code: bdx.StatusTransferFailedUnknownError, Msg: "cancelled"})
					}
				})
			},
		})
		expectPeerStatus(t, r.clientErr, bdx.StatusTransferFailedUnknownError)
		lastStatus(t, "server", r.server, bdx.StatusTransferFailedUnknownError)
	})

	t.Run("closes a transfer without a status when its scope is disabled with force", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(4000)
		h.started(func(s *bdx.ServerSession) {
			s.OnProgress(func(_ context.Context, n uint64, _ *uint64) {
				if n > 0 {
					_ = h.r.DisablePeerForScope(h.peer, "ota", true)
				}
			})
		})
		recs := h.tapReceive(t)
		for _, rec := range recs.records() {
			if _, ok := rec.msg.(mrp.StatusReport); ok {
				t.Fatalf("the server sent %v, want no StatusReport", recs.records())
			}
		}
	})

	t.Run("sends no status when a forced disable follows the release of a running transfer", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(4000)
		h.started(func(s *bdx.ServerSession) {
			s.OnMessage(func(e bdx.MessageEvent) {
				if e.Sent && bdx.MessageType(e.Opcode) == bdx.MessageBlock {
					h.reg.Release()
					_ = h.r.DisablePeerForScope(h.peer, "ota", true)
				}
			})
		})
		recs := h.tapReceive(t)
		for _, rec := range recs.records() {
			if _, ok := rec.msg.(mrp.StatusReport); ok {
				t.Fatalf("the server sent %v, want no StatusReport", recs.records())
			}
		}
	})

	t.Run("answers a second Init of the peer for the scope with RESPONDER_BUSY while a transfer runs", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(4000)
		busy := make(chan bdx.StatusCode, 1)
		h.started(func(s *bdx.ServerSession) {
			s.OnProgress(func(_ context.Context, n uint64, _ *uint64) {
				if n > 0 && len(busy) == 0 {
					busy <- h.refused(t, bdx.MessageReceiveInit, "ota/data", nil)
				}
			})
		})
		if err := h.receive(t, "ota/data", nil); err != nil {
			t.Fatal(err)
		}
		if code := <-busy; code != bdx.StatusResponderBusy {
			t.Fatalf("second Init answered %s", code)
		}
	})

	t.Run("keeps a later registration when an earlier one is released", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(100)
		later := h.r.EnablePeerForScope(h.peer, "ota", h.store, bdx.ScopeConfig{})
		if later == nil || h.reg.Release() {
			t.Fatal("the earlier registration was still current")
		}
		if err := h.receive(t, "ota/data", nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("keeps the transfer of a registration made during it when the earlier one is released", func(t *testing.T) {
		t.Parallel()
		h := newScopeHarness(t, bdx.ScopeConfig{})
		h.store.blobs["data"] = bdxRandom(4000)
		h.started(func(s *bdx.ServerSession) {
			s.OnProgress(func(_ context.Context, n uint64, _ *uint64) {
				if n > 0 && h.r.EnablePeerForScope(h.peer, "ota", h.store, bdx.ScopeConfig{}) != nil {
					h.reg.Release()
				}
			})
		})
		if err := h.receive(t, "ota/data", nil); err != nil {
			t.Fatalf("the transfer of the later registration: %v", err)
		}
	})
}

// tapReceive runs a Receive of "ota/data" and records what the server sent.
func (h *scopeHarness) tapReceive(t *testing.T) *tapEnd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, b := newPipe(bdxTestPayload)
	server := &tapEnd{pipeEnd: b}
	done := make(chan struct{})
	go func() {
		defer close(done)
		first, err := b.Receive(ctx)
		if err == nil {
			h.r.HandleExchange(ctx, h.peer, first, server)
		}
	}()
	// The client gives up shortly after the server went quiet.
	rctx, rcancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer rcancel()
	_, _ = bdx.Receive(rctx, bdx.NewMessenger(a, nil, 0), bdx.ReceiveOptions{TransferFileDesignator: bdx.FileDesignator("ota/data"), Sink: &memSink{}, PreferredDriverModes: receiverDriveOnly})
	<-done
	return server
}

func TestBdxMessengerCancel(t *testing.T) {
	t.Parallel()
	reason := &bdx.Error{Code: bdx.StatusTransferFailedUnknownError, Msg: "Transfer cancelled"}
	successStatus := bdx.Message{ProtocolID: bdx.SecureChannelProtocolID, Opcode: bdx.OpcodeStatusReport, Payload: mrp.StatusReport{ProtocolID: bdx.ProtocolID}.Encode()}

	t.Run("ends a read that waits for a message", func(t *testing.T) {
		t.Parallel()
		a, _ := newPipe(bdxTestPayload)
		waiting := make(chan struct{})
		m := bdx.NewMessenger(signalOnReceive{pipeEnd: a, entered: waiting}, nil, time.Minute)
		read := make(chan error, 1)
		go func() {
			_, _, err := m.ReadBlockQuery(t.Context())
			read <- err
		}()
		<-waiting // the read waits for a message
		m.Cancel(reason)
		if err := <-read; !errors.Is(err, reason) {
			t.Fatalf("read ended with %v, want the reason", err)
		}
	})

	t.Run("ends a read with a message already queued", func(t *testing.T) {
		t.Parallel()
		a, b := newPipe(bdxTestPayload)
		_ = b.Send(t.Context(), successStatus.ProtocolID, successStatus.Opcode, successStatus.Payload)
		m := bdx.NewMessenger(a, nil, time.Minute)
		m.Cancel(reason)
		if _, _, err := m.ReadBlockQuery(t.Context()); !errors.Is(err, reason) {
			t.Fatalf("read ended with %v, want the reason", err)
		}
	})

	t.Run("ends a read that took a queued message before the cancel", func(t *testing.T) {
		t.Parallel()
		a, b := newPipe(bdxTestPayload)
		_ = b.Send(t.Context(), successStatus.ProtocolID, successStatus.Opcode, successStatus.Payload)
		var m *bdx.Messenger
		m = bdx.NewMessenger(cancelOnReceive{pipeEnd: a, cancel: func() { m.Cancel(reason) }}, nil, time.Minute)
		if _, _, err := m.ReadBlockQuery(t.Context()); !errors.Is(err, reason) {
			t.Fatalf("read ended with %v, want the reason", err)
		}
	})

	t.Run("sends nothing once cancelled, but still a status", func(t *testing.T) {
		t.Parallel()
		a, b := newPipe(bdxTestPayload)
		m := bdx.NewMessenger(a, nil, time.Minute)
		m.Cancel(reason)
		if err := m.SendBlockQuery(t.Context(), 0); !errors.Is(err, reason) {
			t.Fatalf("send after the cancel: %v", err)
		}
		if err := m.SendError(t.Context(), reason.Code); err != nil {
			t.Fatal(err)
		}
		if got := <-b.in; got.ProtocolID != bdx.SecureChannelProtocolID {
			t.Fatalf("sent %+v, want only the StatusReport", got)
		}
	})
}

// cancelOnReceive cancels its messenger after its Receive took a message
// and before it returns it.
type cancelOnReceive struct {
	*pipeEnd
	cancel func()
}

func (c cancelOnReceive) Receive(ctx context.Context) (bdx.Message, error) {
	m, err := c.pipeEnd.Receive(ctx)
	c.cancel()
	return m, err
}

// signalOnReceive closes entered when its Receive starts to wait.
type signalOnReceive struct {
	*pipeEnd
	entered chan struct{}
}

func (c signalOnReceive) Receive(ctx context.Context) (bdx.Message, error) {
	close(c.entered)
	return c.pipeEnd.Receive(ctx)
}
