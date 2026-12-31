// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/redact"
)

type testCapturer struct {
	id      string
	secrets *strings.Replacer
	mu      sync.Mutex
	got     []string
}

func (c *testCapturer) ReportID() string           { return c.id }
func (c *testCapturer) Secrets() *strings.Replacer { return c.secrets }
func (c *testCapturer) Capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr) {
	lr := LogRecord(c.secrets, at, level, msg, attrs)
	var line strings.Builder
	line.WriteString(lr.Level + " " + lr.Message)
	for _, a := range lr.Attrs {
		line.WriteString(" " + a.Key + "=" + a.Value)
	}
	c.mu.Lock()
	c.got = append(c.got, line.String())
	c.mu.Unlock()
}

// TestHandlerCapture: a record bound to one recorder reaches it alone; an
// unbound one reaches every recorder, scrubbed of every recorder's
// secrets; secret attributes and the binding attribute never appear; Debug
// is captured while the inner handler is at Info; nothing is captured once
// the recorders are removed.
func TestHandlerCapture(t *testing.T) {
	hub := &Hub{}
	log := slog.New(NewHandler(slog.DiscardHandler, hub))
	if log.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("Debug enabled with no recorder running")
	}
	a := &testCapturer{id: "a", secrets: redact.Values([]string{"alpha-secret", "x"})}
	b := &testCapturer{id: "b", secrets: redact.Values([]string{"bravo-secret"})}
	hub.Add(a)
	hub.Add(b)
	if hub.Running() != 2 {
		t.Fatalf("Running = %d, want 2", hub.Running())
	}
	log.With(ReportAttr, "a").Debug("bound", slog.String("passcode", "20202021"))
	log.WithGroup("g").With(slog.Group("op", slog.String("k", "v"))).Info("grouped alpha-secret bravo-secret", ReportAttr, "b")
	log.WithGroup("").With().Info("shared alpha-secret bravo-secret", slog.String("ssid", "bravo-secret"))
	hub.Remove(a)
	hub.Remove(b)
	log.Info("after")

	if len(a.got) != 2 || len(b.got) != 2 {
		t.Fatalf("a %q, b %q", a.got, b.got)
	}
	if a.got[0] != "DEBUG bound passcode=[redacted]" {
		t.Errorf("a[0] = %q", a.got[0])
	}
	if !strings.HasPrefix(b.got[0], "INFO grouped alpha-secret [redacted] g.op.k=v") {
		t.Errorf("b[0] = %q", b.got[0])
	}
	for _, line := range append(a.got[1:], b.got[1:]...) {
		if strings.Contains(line, "alpha-secret") || strings.Contains(line, "bravo-secret") {
			t.Errorf("unscrubbed shared line %q", line)
		}
	}
	if hub.Running() != 0 {
		t.Fatalf("Running = %d after Remove", hub.Running())
	}
}

func TestSecretAttrAndIdentity(t *testing.T) {
	for k, want := range map[string]bool{"passcode": true, "g.credentials": true, "wifi_password": true, "my_secret_x": true, "token": true, "ota.update_token": true, "token_bytes": false, "ssid": false, "peer": false} {
		if SecretAttr(k) != want {
			t.Errorf("SecretAttr(%q) = %t", k, !want)
		}
	}
	if !IsReportAttr("x."+ReportAttr) || IsReportAttr("other") {
		t.Error("IsReportAttr")
	}
	if id := NewReportID(); len(id) != 16 {
		t.Errorf("NewReportID = %q", id)
	}
	if len(NewSalt()) != 16 {
		t.Error("NewSalt length")
	}
	if m := ModuleInfo(); m.GoVersion == "" {
		t.Errorf("ModuleInfo = %+v", m)
	}
	if e := Environment("go-fabric mdns", true, true); e.Clock != "injected" || !e.BLE {
		t.Errorf("Environment = %+v", e)
	}
}

// TestHubLevels: a recorder added at Info leaves Debug to the inner
// handler's level; moved to Debug it takes Debug records too.
func TestHubLevels(t *testing.T) {
	hub := &Hub{}
	log := slog.New(NewHandler(slog.DiscardHandler, hub))
	c := &testCapturer{id: "c", secrets: redact.Values(nil)}
	hub.AddAt(c, slog.LevelInfo)
	if log.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("Debug enabled for an Info recorder")
	}
	log.Debug("dropped")
	log.Info("kept")
	hub.AddAt(c, slog.LevelDebug)
	log.Debug("debug kept")
	if hub.Running() != 1 || len(c.got) != 2 || c.got[0] != "INFO kept" || c.got[1] != "DEBUG debug kept" {
		t.Fatalf("running %d, got %q", hub.Running(), c.got)
	}
}

func TestRing(t *testing.T) {
	r := Ring[int](3)
	for i := range 5 {
		r.Add(i)
	}
	if got := r.Items(); len(got) != 3 || got[0] != 2 || got[2] != 4 || r.Dropped != 2 {
		t.Fatalf("Items %v, Dropped %d", got, r.Dropped)
	}
}
