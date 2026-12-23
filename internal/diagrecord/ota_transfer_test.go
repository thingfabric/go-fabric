// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"bytes"
	"context"
	"io/fs"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// pipeEnd is one end of an in-memory BDX exchange.
type pipeEnd struct {
	in, out chan bdx.Message
}

func newPipe() (a, b *pipeEnd) {
	x, y := make(chan bdx.Message, 64), make(chan bdx.Message, 64)
	return &pipeEnd{in: y, out: x}, &pipeEnd{in: x, out: y}
}

func (p *pipeEnd) Send(_ context.Context, protocolID uint16, opcode uint8, payload []byte) error {
	p.out <- bdx.Message{ProtocolID: protocolID, Opcode: opcode, Payload: append([]byte(nil), payload...)}
	return nil
}

func (p *pipeEnd) Receive(ctx context.Context) (bdx.Message, error) {
	select {
	case m := <-p.in:
		return m, nil
	case <-ctx.Done():
		return bdx.Message{}, ctx.Err()
	}
}

func (p *pipeEnd) MaxPayloadSize() int { return 1178 }
func (p *pipeEnd) Close() error        { return nil }

type memImages map[string][]byte

func (s memImages) Open(_ context.Context, name string) (bdx.Blob, error) {
	b, ok := s[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return bytes.NewReader(b), nil
}

// serveOTA serves one transfer of 3000 bytes to the requestor 0x1234 on
// fabric 1 and has the requestor stop after one block with abort, when
// set, as its StatusReport.
func serveOTA(t *testing.T, b *OTABook, abort bdx.StatusCode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	peer := bdx.Peer{FabricIndex: 1, NodeID: 0x1234, SessionID: 7}
	r := bdx.NewResponder(nil)
	if r.EnablePeerForScope(peer, "ota", memImages{"img": bytes.Repeat([]byte{0x5A}, 3000)}, bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}, MessageTimeout: time.Minute}) == nil {
		t.Fatal("enable refused")
	}
	closed := make(chan struct{})
	off := r.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, scope string) {
		if scope == "ota" {
			b.Transfer(s)
		}
		s.OnClosed(func(_ context.Context) { close(closed) })
	})
	defer off()
	a, z := newPipe()
	init := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("ota/img")}
	payload, _ := init.Encode()
	go r.HandleExchange(ctx, peer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: payload}, z)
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
		if abort != 0 {
			_ = m.SendError(ctx, abort)
			break
		}
		if typ == bdx.MessageBlockEOF {
			_ = m.SendBlockAckEOF(ctx, c)
			break
		}
	}
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("the session never closed")
	}
}

// TestOTABookTransfer follows a served transfer: its negotiated block
// size and drive, its blocks and bytes, its end — and a requestor's
// StatusReport with the code it sent, read as the peer's.
func TestOTABookTransfer(t *testing.T) {
	k := OTAKey{Fabric: 1, Node: 0x1234}
	b, _, _ := newTestBook(diagreport.OTASideProvider)
	serveOTA(t, b, 0)
	rec, _, _ := b.Snapshot(k, nil, nil)
	if rec == nil || len(rec.Transfers) != 1 {
		t.Fatalf("record %+v", rec)
	}
	tr := rec.Transfers[0]
	if tr.Result != diagreport.TransferFinished || tr.Bytes != 3000 || tr.Blocks != 3 || tr.BlockSize != 1024 || tr.Drive != "receiver" || tr.Status != nil {
		t.Errorf("finished transfer %+v", tr)
	}

	b, _, _ = newTestBook(diagreport.OTASideProvider)
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAState, FabricIndex: 1, PeerNodeID: 0x1234, From: 1, To: 4})
	b.SetPeerState(k, "downloading")
	serveOTA(t, b, bdx.StatusCode(0x1F))
	r := b.Report(k, diagreport.RoleController, diagreport.TriggerOnDemand, nil, nil, nil)
	tr = r.OTA.Transfers[0]
	if tr.Result != diagreport.TransferCancelled || tr.Status == nil || *tr.Status != 0x1F || tr.StatusBy != "peer" || tr.Blocks != 1 {
		t.Errorf("aborted transfer %+v", tr)
	}
	if r.Diagnosis.Code != diagreport.CodeOTAPeerStuckDownloading {
		t.Errorf("0x1F while Downloading: %q", r.Diagnosis.Code)
	}
}

// TestOTABookBounds: a book keeps at most its peers, the one touched
// longest ago going first, and at most its transfers per peer, counting
// what it dropped; the manager's events and the requestor's own land in
// the record.
func TestOTABookBounds(t *testing.T) {
	b, clk, _ := newTestBook(diagreport.OTASideProvider)
	for i := range otaPeers + 1 {
		clk.add(time.Second)
		b.Event(OTAKey{Fabric: 1, Node: uint64(i + 1)}, diagreport.OTAEvent{Kind: diagreport.OTAEventQueued, Version: 2})
	}
	if b.Has(OTAKey{Fabric: 1, Node: 1}) || !b.Has(OTAKey{Fabric: 1, Node: otaPeers + 1}) {
		t.Error("the oldest peer was not the one that went")
	}
	k := OTAKey{Fabric: 1, Node: 2}
	for range otaTransfers + 2 {
		b.Sink(pairsignal.Event{Kind: pairsignal.OTADownload, FabricIndex: 1, PeerNodeID: 2, Cause: "failed", HasStatus: true, Code: 0x58})
	}
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAApply, FabricIndex: 1, PeerNodeID: 2, HasStatus: true, Status: 1, Version: 2})
	b.Sink(pairsignal.Event{Kind: pairsignal.OTANotify, FabricIndex: 1, PeerNodeID: 2, Version: 2})
	for _, cause := range []string{pairsignal.OTAAnnounced, pairsignal.OTAUnknownTokenVersion0, pairsignal.OTAStalledReset} {
		b.Sink(pairsignal.Event{Kind: pairsignal.OTAReason, FabricIndex: 1, PeerNodeID: 2, Cause: cause, TargetVersion: 2})
	}
	rec, _, dropped := b.Snapshot(k, nil, nil)
	if len(rec.Transfers) != otaTransfers || dropped != 2 {
		t.Errorf("%d transfers, %d dropped", len(rec.Transfers), dropped)
	}
	if tr := rec.Transfers[0]; tr.Status == nil || *tr.Status != 0x58 || tr.StatusBy != "peer" {
		t.Errorf("transfer %+v", tr)
	}
	if a := rec.Applies[0]; a.Action != diagreport.ApplyAwaitNextAction {
		t.Errorf("apply %+v", a)
	}
	kinds := make([]string, 0, len(rec.Events))
	for _, e := range rec.Events {
		kinds = append(kinds, e.Kind)
	}
	want := []string{diagreport.OTAEventQueued, diagreport.OTAEventNotifyApplied, diagreport.OTAEventAnnounced, diagreport.OTAEventApplyUnknownToken, diagreport.OTAEventStalledReset}
	if len(kinds) != len(want) {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("events %v, want %v", kinds, want)
			break
		}
	}
	for s, name := range map[uint8]string{0: "unknown", 4: "downloading", 8: "delayed-on-user-consent", 9: "state-9"} {
		if got := UpdateStateName(s); got != name {
			t.Errorf("UpdateStateName(%d) = %q", s, got)
		}
	}
	for a, name := range map[uint8]string{0: diagreport.ApplyProceed, 2: diagreport.ApplyDiscontinue, 7: "action-7"} {
		if got := applyAction(a); got != name {
			t.Errorf("applyAction(%d) = %q", a, got)
		}
	}
	for s, name := range map[uint8]string{0: "UpdateAvailable", 1: "Busy", 3: "DownloadProtocolNotSupported", 9: "status-9"} {
		if got := queryStatusName(s); got != name {
			t.Errorf("queryStatusName(%d) = %q", s, got)
		}
	}
	if driveName(bdx.SenderDrive) != "sender" {
		t.Error("driveName")
	}
}
