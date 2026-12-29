// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/mrp"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/cluster/core"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/im"
)

// The DiagnosticLogs BDX tests follow chip's diagnostic-logs-server at the
// harness pin 043d5633.

// dlPipe is one end of an in-memory exchange.
type dlPipe struct {
	in, out chan bdx.Message
	closed  chan struct{}
	once    sync.Once
}

func newDLPipes() (node, peer *dlPipe) {
	a, b := make(chan bdx.Message, 64), make(chan bdx.Message, 64)
	return &dlPipe{in: a, out: b, closed: make(chan struct{})}, &dlPipe{in: b, out: a, closed: make(chan struct{})}
}

func (p *dlPipe) Send(_ context.Context, proto uint16, op uint8, payload []byte) error {
	p.out <- bdx.Message{ProtocolID: proto, Opcode: op, Payload: append([]byte(nil), payload...)}
	return nil
}

func (p *dlPipe) Receive(ctx context.Context) (bdx.Message, error) {
	select {
	case m := <-p.in:
		return m, nil
	case <-ctx.Done():
		return bdx.Message{}, ctx.Err()
	}
}
func (p *dlPipe) MaxPayloadSize() int { return 1178 }
func (p *dlPipe) Close() error        { p.once.Do(func() { close(p.closed) }); return nil }

// dlOpener hands out the node end of a fresh pipe per exchange.
type dlOpener struct {
	mu    sync.Mutex
	peers chan *dlPipe
	nodes []*dlPipe
	err   error
}

func newDLOpener() *dlOpener { return &dlOpener{peers: make(chan *dlPipe, 4)} }

func (o *dlOpener) open(context.Context) (bdx.Exchange, error) {
	if o.err != nil {
		return nil, o.err
	}
	n, p := newDLPipes()
	o.mu.Lock()
	o.nodes = append(o.nodes, n)
	o.mu.Unlock()
	o.peers <- p
	return n, nil
}

// receive serves the next exchange as chip-tool's BDX receiver does:
// SendAccept, then the blocks into the returned buffer.
func (o *dlOpener) receive(t *testing.T, refuse bool) (*bytes.Buffer, chan error, bdx.Init) {
	t.Helper()
	// The exchange opens on the server's own goroutine; a server that
	// never opens one hangs the test until go test's timeout dumps it —
	// no wall-clock bound that a loaded machine could outrun.
	p := <-o.peers
	first, err := p.Receive(context.Background())
	if err != nil || bdx.MessageType(first.Opcode) != bdx.MessageSendInit {
		t.Fatalf("first message %+v %v", first, err)
	}
	init, err := bdx.DecodeInit(first.Payload)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	buf := &bytes.Buffer{}
	if refuse {
		_ = p.Send(context.Background(), bdx.SecureChannelProtocolID, bdx.OpcodeStatusReport, mrp.StatusReport{General: mrp.GeneralStatusFailure, ProtocolID: bdx.ProtocolID, Protocol: uint16(bdx.StatusFileDesignatorUnknown)}.Encode())
		done <- nil
		return buf, done, init
	}
	go func() {
		// The receiver's idle bound is not under test: an hour, so the
		// gap a test leaves between the SendAccept and the blocks (the
		// response held back until after.Run) never times it out on a
		// loaded machine, as 5 s could.
		_, err := bdx.Serve(context.Background(), bdx.NewMessenger(p, nil, time.Hour), bdx.ServeOptions{
			InitType: bdx.MessageSendInit, Init: init, TransferFileDesignator: bdx.FileDesignator(init.FileDesignator),
			Sink: &bufSink{buf: buf},
		})
		done <- err
	}()
	return buf, done, init
}

type bufSink struct{ buf *bytes.Buffer }

func (s *bufSink) Write(p []byte) (int, error) { return s.buf.Write(p) }
func (s *bufSink) Close(error) error           { return nil }

// dlCollector is a LogCollector over a byte slice with oldest-entry
// timestamps, recording the end of each collection.
type dlCollector struct {
	logs     []byte
	utc      *uint64
	boot     *uint64
	startErr error
	sizeErr  error
	ended    chan error
	gate     chan struct{} // when set, CollectLog waits for it
}

func (c *dlCollector) LogSize(context.Context, diaglogsdef.IntentEnum) (uint64, error) {
	return uint64(len(c.logs)), c.sizeErr
}

func (c *dlCollector) NewestLogs(_ context.Context, _ diaglogsdef.IntentEnum, maxBytes int) ([]byte, core.LogTimestamps, error) {
	b := c.logs
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	return b, core.LogTimestamps{UTC: c.utc, SinceBoot: c.boot}, nil
}

func (c *dlCollector) StartLogCollection(context.Context, diaglogsdef.IntentEnum) (core.LogSession, core.LogTimestamps, error) {
	if c.startErr != nil {
		return nil, core.LogTimestamps{}, c.startErr
	}
	return &dlSession{c: c, rest: c.logs}, core.LogTimestamps{UTC: c.utc, SinceBoot: c.boot}, nil
}

type dlSession struct {
	c    *dlCollector
	rest []byte
}

func (s *dlSession) CollectLog(ctx context.Context, buf []byte) (n int, endOfLog bool, err error) {
	if s.c.gate != nil {
		select {
		case <-s.c.gate:
		case <-ctx.Done():
			return 0, false, ctx.Err()
		}
	}
	n = copy(buf, s.rest)
	s.rest = s.rest[n:]
	return n, len(s.rest) == 0, nil
}

func (s *dlSession) EndLogCollection(_ context.Context, err error) {
	if s.c.ended != nil {
		s.c.ended <- err
	}
}

func ptr64(v uint64) *uint64 { return &v }

func bdxRequest(designator string) diaglogsdef.RetrieveLogsRequestRequest {
	return diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &designator}
}

// invokeCtx is a command on a session o opens exchanges on that defers work until
// its response is out, as the bridge's receive path does.
func invokeCtx(o *dlOpener) (context.Context, *im.AfterResponse) {
	after := &im.AfterResponse{}
	return im.WithAfterResponse(core.WithInvokeBDX(context.Background(), o.open), after), after
}

func dlStatusOf(t *testing.T, err error) contract.Status {
	t.Helper()
	var se interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want an IM status", err)
	}
	return se.MatterStatusCode()
}

// TestDiagLogsBDX_RequestRules: BDX without a designator is
// InvalidCommand, one over 32 characters ConstraintError (DiagnosticLogsCluster.cpp:121-125); an
// intent or protocol outside its enum InvalidCommand (DiagnosticLogsCluster.cpp:194-197).
func TestDiagLogsBDX_RequestRules(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: &dlCollector{logs: bytes.Repeat([]byte{1}, 5000)}}))
	ctx, _ := invokeCtx(newDLOpener())
	req := bdxRequest("x")
	req.TransferFileDesignator = nil
	if _, err := d.MatterInvoke(ctx, 0x00, req); dlStatusOf(t, err) != contract.StatusInvalidCommand {
		t.Fatalf("no designator: %v", err)
	}
	if _, err := d.MatterInvoke(ctx, 0x00, bdxRequest(strings.Repeat("a", 33))); dlStatusOf(t, err) != contract.StatusConstraintError {
		t.Fatalf("33 characters: %v", err)
	}
	if _, err := d.MatterInvoke(ctx, 0x00, diaglogsdef.RetrieveLogsRequestRequest{Intent: 3}); dlStatusOf(t, err) != contract.StatusInvalidCommand {
		t.Fatalf("intent 3: %v", err)
	}
	if _, err := d.MatterInvoke(ctx, 0x00, diaglogsdef.RetrieveLogsRequestRequest{RequestedProtocol: 2}); dlStatusOf(t, err) != contract.StatusInvalidCommand {
		t.Fatalf("protocol 2: %v", err)
	}
}

// TestDiagLogsBDX_WithoutTransfer: no collector is NoLogs (DiagnosticLogsCluster.cpp:126-131),
// no logs NoLogs (DiagnosticLogsCluster.cpp:133-135), logs that fit the response Exhausted with the
// content and no BDX session (DiagnosticLogsCluster.cpp:137-140), and a node without BDX the newest
// 1024 bytes, Exhausted (DiagnosticLogsCluster.cpp:158-160).
func TestDiagLogsBDX_WithoutTransfer(t *testing.T) {
	t.Parallel()
	opener := newDLOpener()
	ctx, _ := invokeCtx(opener)
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), BDX: true}))
	resp, err := d.MatterInvoke(ctx, 0x00, bdxRequest("logs.txt"))
	if err != nil || resp.(diaglogsdef.RetrieveLogsResponse).Status != diaglogsdef.StatusNoLogs {
		t.Fatalf("no collector: %+v %v", resp, err)
	}
	d = mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), BDX: true, Collector: &dlCollector{}}))
	if resp, _ := d.MatterInvoke(ctx, 0x00, bdxRequest("logs.txt")); resp.(diaglogsdef.RetrieveLogsResponse).Status != diaglogsdef.StatusNoLogs {
		t.Fatalf("no logs: %+v", resp)
	}
	small := bytes.Repeat([]byte("s"), 100)
	d = mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), BDX: true, Collector: &dlCollector{logs: small, utc: ptr64(7)}}))
	r := mustResp(t, d, ctx, bdxRequest("logs.txt"))
	if r.Status != diaglogsdef.StatusExhausted || !bytes.Equal(r.LogContent, small) || deref(r.UtcTimeStamp) != 7 {
		t.Fatalf("100 bytes: %+v", r)
	}
	if r.TimeSinceBoot != nil {
		t.Fatal("the collector's UTC timestamp alone")
	}
	if len(opener.nodes) != 0 {
		t.Fatal("a BDX exchange was opened for logs that fit the response")
	}

	big := append(bytes.Repeat([]byte("b"), 2000), []byte("end")...)
	d2 := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: &dlCollector{logs: big}}))
	r = mustResp(t, d2, ctx, bdxRequest("logs.txt"))
	if r.Status != diaglogsdef.StatusExhausted || len(r.LogContent) != 1024 || !bytes.HasSuffix(r.LogContent, []byte("end")) {
		t.Fatalf("no BDX support: status %d, %d bytes", r.Status, len(r.LogContent))
	}
}

// deref is an optional timestamp's value, 0 when absent.
func deref(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

func mustResp(t *testing.T, d *core.DiagnosticLogs, ctx context.Context, req diaglogsdef.RetrieveLogsRequestRequest) diaglogsdef.RetrieveLogsResponse { //nolint:revive // test helper, t first
	t.Helper()
	resp, err := d.MatterInvoke(ctx, 0x00, req)
	if err != nil {
		t.Fatal(err)
	}
	return resp.(diaglogsdef.RetrieveLogsResponse)
}

// TestDiagLogsBDX_Transfer: logs larger than the response go over BDX —
// a new exchange on the command's session, a SendInit offering sender
// drive and 1024-byte blocks with the request's designator and no length
// (BDXDiagnosticLogsProvider.cpp:67-79), Success with the collection's oldest-entry timestamps once
// the receiver accepted (BDXDiagnosticLogsProvider.cpp:167-174, BDXDiagnosticLogsProvider.cpp:250-263), the blocks only after the
// response is out, EndLogCollection on completion. While it runs a second
// request is Busy (DiagnosticLogsCluster.cpp:146-150).
func TestDiagLogsBDX_Transfer(t *testing.T) {
	t.Parallel()
	logs := make([]byte, 5*1024)
	for i := range logs {
		logs[i] = byte('a' + i%26)
	}
	gate := make(chan struct{})
	c := &dlCollector{logs: logs, utc: ptr64(1234), boot: ptr64(99), ended: make(chan error, 1), gate: gate}
	opener := newDLOpener()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: c, BDX: true}))

	ctx, after := invokeCtx(opener)
	type answer struct {
		r   diaglogsdef.RetrieveLogsResponse
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		resp, err := d.MatterInvoke(ctx, 0x00, bdxRequest("logs.txt"))
		r, _ := resp.(diaglogsdef.RetrieveLogsResponse)
		answered <- answer{r, err}
	}()
	buf, done, init := opener.receive(t, false)
	a := <-answered
	if a.err != nil || a.r.Status != diaglogsdef.StatusSuccess || len(a.r.LogContent) != 0 || deref(a.r.UtcTimeStamp) != 1234 || deref(a.r.TimeSinceBoot) != 99 {
		t.Fatalf("response %+v %v", a.r, a.err)
	}
	if !init.TransferControl.SenderDrive || init.TransferControl.ReceiverDrive || init.MaxBlockSize != 1024 || init.MaxLength != nil || string(init.FileDesignator) != "logs.txt" {
		t.Fatalf("SendInit %+v", init)
	}
	// Busy while the transfer runs.
	ctx2, _ := invokeCtx(opener)
	if r := mustResp(t, d, ctx2, bdxRequest("logs2.txt")); r.Status != diaglogsdef.StatusBusy {
		t.Fatalf("second request: %+v", r)
	}
	// Nothing streams before the response is out.
	select {
	case <-done:
		t.Fatal("the transfer ended before the response went out")
	case <-time.After(50 * time.Millisecond):
	}
	close(gate)
	after.Run()
	if err := <-done; err != nil {
		t.Fatalf("receiver: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), logs) {
		t.Fatalf("received %d bytes, want %d", buf.Len(), len(logs))
	}
	if err := <-c.ended; err != nil {
		t.Fatalf("EndLogCollection(%v), want nil", err)
	}
	// The transfer's goroutine ends the collection before it releases the
	// transfer slot; MatterClose returns once the slot is free (the
	// transfer already ended, so its cancel is a no-op). Without the wait a
	// request between the two is answered Busy and opens no exchange.
	_ = d.MatterClose(context.Background())
	// The next request is no longer Busy.
	ctx3, after3 := invokeCtx(opener)
	third := make(chan struct{})
	go func() {
		_, _ = d.MatterInvoke(ctx3, 0x00, bdxRequest("logs3.txt"))
		close(third)
	}()
	_, done3, _ := opener.receive(t, false)
	<-third
	after3.Run()
	if err := <-done3; err != nil {
		t.Fatal(err)
	}
}

// TestDiagLogsBDX_Denied: a receiver that refuses the SendInit
// (BDXDiagnosticLogsProvider.cpp:219-227), a collection that cannot start (DiagnosticLogsCluster.cpp:152-157 through
// BDXDiagnosticLogsProvider.cpp:65), a collector that fails and a session without an exchange are
// Denied, and the collection ends.
func TestDiagLogsBDX_Denied(t *testing.T) {
	t.Parallel()
	logs := bytes.Repeat([]byte{'x'}, 3000)

	c := &dlCollector{logs: logs, ended: make(chan error, 1)}
	opener := newDLOpener()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: c, BDX: true}))
	ctx, _ := invokeCtx(opener)
	answered := make(chan diaglogsdef.RetrieveLogsResponse, 1)
	go func() {
		resp, _ := d.MatterInvoke(ctx, 0x00, bdxRequest("logs.txt"))
		answered <- resp.(diaglogsdef.RetrieveLogsResponse)
	}()
	_, _, _ = opener.receive(t, true)
	if r := <-answered; r.Status != diaglogsdef.StatusDenied {
		t.Fatalf("refused SendInit: %+v", r)
	}
	if err := <-c.ended; err == nil {
		t.Fatal("EndLogCollection without the failure")
	}

	for name, coll := range map[string]*dlCollector{
		"start fails": {logs: logs, startErr: errors.New("no log store")},
		"size fails":  {logs: logs, sizeErr: errors.New("no log store")},
	} {
		d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: coll, BDX: true}))
		if r := mustResp(t, d, ctx, bdxRequest("logs.txt")); r.Status != diaglogsdef.StatusDenied {
			t.Errorf("%s: %+v", name, r)
		}
	}
	noExchange := newDLOpener()
	noExchange.err = errors.New("session gone")
	d = mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: &dlCollector{logs: logs}, BDX: true}))
	ctx, _ = invokeCtx(noExchange)
	if r := mustResp(t, d, ctx, bdxRequest("logs.txt")); r.Status != diaglogsdef.StatusDenied {
		t.Errorf("no exchange: %+v", r)
	}
	if r := mustResp(t, d, context.Background(), bdxRequest("logs.txt")); r.Status != diaglogsdef.StatusDenied {
		t.Errorf("no session to open an exchange on: %+v", r)
	}
	// Each failure released the transfer slot: not Busy afterwards.
	if r := mustResp(t, d, ctx, bdxRequest("logs.txt")); r.Status == diaglogsdef.StatusBusy {
		t.Error("a failed transfer left the server Busy")
	}
}

// dlDeafCollector collects without regard to its context until released.
type dlDeafCollector struct {
	*dlCollector
	entered, release chan struct{}
}

func (c *dlDeafCollector) StartLogCollection(ctx context.Context, intent diaglogsdef.IntentEnum) (core.LogSession, core.LogTimestamps, error) {
	close(c.entered)
	<-c.release
	return nil, core.LogTimestamps{}, ctx.Err()
}

// TestDiagLogsBDX_CloseEndsWithItsContext: a collector that ignores its
// cancelled context does not hold the bridge's Stop past the Stop's own
// context.
func TestDiagLogsBDX_CloseEndsWithItsContext(t *testing.T) {
	t.Parallel()
	c := &dlDeafCollector{&dlCollector{logs: make([]byte, 5*1024)}, make(chan struct{}), make(chan struct{})}
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: c, BDX: true}))
	ctx, _ := invokeCtx(newDLOpener())
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		_, _ = d.MatterInvoke(ctx, 0x00, bdxRequest("logs.txt"))
	}()
	<-c.entered
	stop, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.MatterClose(stop); !errors.Is(err, context.Canceled) {
		t.Errorf("MatterClose = %v, want its context's end", err)
	}
	close(c.release)
	<-answered
	if err := d.MatterClose(context.Background()); err != nil {
		t.Errorf("MatterClose without a transfer: %v", err)
	}
}
