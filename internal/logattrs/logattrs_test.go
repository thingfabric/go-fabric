// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package logattrs

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

func line(attrs []slog.Attr) string {
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).LogAttrs(context.Background(), slog.LevelInfo, "x", attrs...)
	_, after, _ := strings.Cut(buf.String(), "level=INFO ")
	return strings.TrimSpace(after)
}

// TestRequestAttrs: a request states its peer, session, exchange and message
// counter, and leaves the counter out where nobody knows it.
func TestRequestAttrs(t *testing.T) {
	t.Parallel()
	id := datatype.MessageCounter(0)
	r := Request{Exchange: Exchange{FabricIndex: 1, NodeID: 0x10, SessionID: 7, ExchangeID: 9}, MessageID: &id}
	if got, want := line(r.Attrs(slog.Int("endpoint", 2))), "msg=x fabric_index=1 node_id=16 session_id=7 exchange_id=9 message_id=0 endpoint=2"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	r.MessageID = nil
	if got, want := line(r.Attrs()), "msg=x fabric_index=1 node_id=16 session_id=7 exchange_id=9"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRequestFrom: a context hands on the request it was given, and none
// otherwise.
func TestRequestFrom(t *testing.T) {
	t.Parallel()
	if _, ok := RequestFrom(t.Context()); ok {
		t.Error("a bare context has a request")
	}
	want := Request{Exchange: Exchange{SessionID: 7}}
	if got, ok := RequestFrom(WithRequest(t.Context(), want)); !ok || got != want {
		t.Errorf("got %+v, %v", got, ok)
	}
	requestKey{}.ModuleRequestKey()
}
