// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
)

// The markers of what no line may show: a block's data and the metadata.
const (
	secretBlock    = "marker-block"
	secretMetadata = "marker-metadata"
)

// TestTransferMessagesAreLogged: a download leaves one debug line for each
// message, the Init and the Accept with their fields, a block with its counter
// and length. Every line names the same exchange, and none has block data or
// metadata. A block asked for again shows by its counter, with the refusal that
// ends the transfer.
func TestTransferMessagesAreLogged(t *testing.T) {
	t.Parallel()
	first := []string{
		`direction=received type=ReceiveInit version=0 drive=receiver max_block_size=1024 file_designator=ota/img start_offset=0 metadata_bytes=15`,
		`direction=sent type=ReceiveAccept version=0 drive=receiver max_block_size=1024 metadata_bytes=0`,
		`direction=received type=BlockQuery block_counter=0`, `direction=sent type=Block block_counter=0 bytes=1024`,
	}
	t.Run("a whole download", func(t *testing.T) {
		t.Parallel()
		loggedDownload(t, []uint32{0, 1}, append(slices.Clone(first),
			`direction=received type=BlockQuery block_counter=1`, `direction=sent type=BlockEof block_counter=1 bytes=476`,
			`direction=received type=BlockAckEof block_counter=1`))
	})
	t.Run("a block asked for again", func(t *testing.T) {
		t.Parallel()
		loggedDownload(t, []uint32{0, 0}, append(slices.Clone(first),
			`direction=received type=BlockQuery block_counter=0`, `direction=sent type=StatusReport general_code=1 protocol_code=23`))
	})
}

// loggedDownload downloads a file of two blocks by the block queries counters,
// until the last block or a refusal, and holds the log to want.
func loggedDownload(t *testing.T, counters []uint32, want []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var log bytes.Buffer
	r := bdx.NewResponder(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	data := bytes.Repeat([]byte(secretBlock), 125) // 1500 bytes
	peer := bdx.Peer{FabricIndex: 1, NodeID: 0x1234, SessionID: 7, ExchangeID: 99}
	r.EnablePeerForScope(peer, "ota", memStorage{"img": data}, bdx.ScopeConfig{PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}, MessageTimeout: time.Minute})

	a, b := newPipe(1178)
	offset := uint64(0)
	payload, err := bdx.Init{
		TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, StartOffset: &offset,
		FileDesignator: []byte("ota/img"), MetaData: []byte(secretMetadata),
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		r.HandleExchange(ctx, peer, bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: payload}, b)
	}()
	m := bdx.NewMessenger(a, nil, time.Second)
	if _, _, err := m.Next(ctx, bdx.MessageReceiveAccept); err != nil {
		t.Fatal(err)
	}
	for _, counter := range counters {
		_ = m.SendBlockQuery(ctx, counter)
		typ, _, err := m.ReadBlock(ctx)
		if err != nil {
			break // the refusal, which want has
		}
		if typ == bdx.MessageBlockEOF {
			_ = m.SendBlockAckEOF(ctx, counter)
		}
	}
	<-served

	var got []string
	for l := range strings.SplitSeq(log.String(), "\n") {
		if _, line, ok := strings.Cut(l, "level=DEBUG msg=bdx.message fabric_index=1 node_id=4660 session_id=7 exchange_id=99 "); ok {
			got = append(got, line)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, secret := range []string{secretBlock, secretMetadata} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("%s is in the log", secret)
		}
	}
}
