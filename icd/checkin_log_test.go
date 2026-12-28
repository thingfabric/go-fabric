// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package icd_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/icd"
)

// keyForms are the notations a log handler or a format verb would write key in.
func keyForms(key []byte) []string {
	return []string{string(key), hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), fmt.Sprintf("%d", key), fmt.Sprintf("%q", key)}
}

// TestCheckInIsLogged: an accepted Check-In leaves one line with its counter,
// under the key of the registration or the pending one of a refresh; a
// replayed one leaves none. No key is in any line.
func TestCheckInIsLogged(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	table := icd.NewPeerTable(nil, slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer table.Close()
	key, pending := []byte("marker-key-01234"), []byte("marker-pending-0")
	table.AddPeer(icd.Peer{PeerNodeID: 11, Key: key, CounterStart: 100}, nil)
	const accepted = "level=DEBUG msg=icd.peer.checkin_accepted "
	step := func(name string, key []byte, counter uint32, want ...string) {
		t.Helper()
		start := log.Len()
		if !processed(t, table, encodeICD(t, key, counter, 300)) {
			t.Fatalf("%s: no peer took the Check-In", name)
		}
		got := log.String()[start:]
		for _, w := range want {
			if !strings.Contains(got, w+"\n") {
				t.Errorf("%s: no %q in %q", name, w, got)
			}
		}
		if len(want) == 0 && strings.Contains(got, "accepted") {
			t.Errorf("%s: %q", name, got)
		}
	}
	step("the first", key, 105, accepted+"node_id=11 counter=105 last_offset=5 active_mode_threshold=300 under_pending_key=false")
	step("a replay", key, 105)
	if err := table.SetPendingKey(11, pending); err != nil {
		t.Fatal(err)
	}
	step("a replay under the pending key", pending, 105)
	step("the first under the pending key", pending, 107,
		"level=INFO msg=icd.peer.refreshed_key_checkin node_id=11 counter=107 counter_start=105",
		accepted+"node_id=11 counter=107 last_offset=2 active_mode_threshold=300 under_pending_key=true")
	for _, k := range [][]byte{key, pending} {
		for _, form := range keyForms(k) {
			if strings.Contains(log.String(), form) {
				t.Errorf("a key is in the log as %q", form)
			}
		}
	}
}
