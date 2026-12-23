// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package diagrecord is what the controller's and the node's diagnostic
// recorders share: the log capture that copies a running operation's
// records at debug level whatever the host's level, the bounded lists, the
// secret attribute keys, the host's environment, and the keeper that holds
// the newest reports per kind in memory and in the store. The recorders
// themselves — what an operation records — stay with their role
// (controller/diagreport.go, node/diagreport.go).
package diagrecord

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// ReportAttr is the log attribute that binds a record to one recorder: a
// role's own loggers for one operation carry it, so a record of one
// operation does not enter another's capture. A record without it enters
// every running capture.
const ReportAttr = "diag_report"

// IsReportAttr reports the attribute that binds a record to a recorder,
// also inside a group (a logger's WithGroup prefixes it).
func IsReportAttr(key string) bool {
	return key == ReportAttr || strings.HasSuffix(key, "."+ReportAttr)
}

// The bounds of a recorder's lists while an operation runs: the first and
// the last entries are kept, the middle counted as dropped; the report's
// JSON is cut to [diagreport.MaxBytes] at the end.
const (
	KeepHead = 500
	KeepTail = 2500
)

// Bounded keeps the first [KeepHead] and the last [KeepTail] entries it is
// given and counts the others in Dropped; [Ring] bounds it otherwise.
type Bounded[T any] struct {
	head    []T
	tail    []T // a ring once full; next is its oldest entry
	next    int
	Dropped int
	// ring marks a Bounded from [Ring]: no head, tailN the last kept.
	ring  bool
	tailN int
}

// Ring is a Bounded that keeps only the last n entries.
func Ring[T any](n int) Bounded[T] {
	return Bounded[T]{ring: true, tailN: max(1, n)}
}

// Add keeps v, or counts an entry dropped.
func (b *Bounded[T]) Add(v T) {
	headN, tailN := KeepHead, KeepTail
	if b.ring {
		headN, tailN = 0, b.tailN
	}
	switch {
	case len(b.head) < headN:
		b.head = append(b.head, v)
	case len(b.tail) < tailN:
		b.tail = append(b.tail, v)
	default:
		b.tail[b.next] = v
		b.next = (b.next + 1) % tailN
		b.Dropped++
	}
}

// Items are the kept entries in order.
func (b *Bounded[T]) Items() []T {
	out := make([]T, 0, len(b.head)+len(b.tail))
	out = append(out, b.head...)
	out = append(out, b.tail[b.next:]...)
	return append(out, b.tail[:b.next]...)
}

// Capturer is a running recorder the capture handler copies records to.
type Capturer interface {
	// ReportID is the id records bound to it carry ([ReportAttr]).
	ReportID() string
	// Capture records one log record, its secrets the recorder's to
	// remove.
	Capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr)
	// Secrets is the recorder's scrubber of its secret values.
	Secrets() *strings.Replacer
}

// Hub is the set of running recorders a role's log handler copies records
// to, each from its own level up.
type Hub struct {
	running atomic.Int32
	// min is the lowest level a running recorder takes.
	min  atomic.Int64
	mu   sync.Mutex
	recs []hubEntry
}

// hubEntry is a running recorder and the lowest level it takes.
type hubEntry struct {
	rec   Capturer
	level slog.Level
}

// Add starts copying records to rec at every level down to Debug.
func (h *Hub) Add(rec Capturer) { h.AddAt(rec, slog.LevelDebug) }

// AddAt starts copying records from level up to rec, or moves a running
// rec to level.
func (h *Hub) AddAt(rec Capturer, level slog.Level) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.recs {
		if h.recs[i].rec == rec {
			h.recs[i].level = level
			h.updateLocked()
			return
		}
	}
	h.recs = append(h.recs, hubEntry{rec: rec, level: level})
	h.updateLocked()
}

// Remove stops copying records to rec.
func (h *Hub) Remove(rec Capturer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.recs {
		if h.recs[i].rec == rec {
			h.recs = append(h.recs[:i:i], h.recs[i+1:]...)
			break
		}
	}
	h.updateLocked()
}

func (h *Hub) updateLocked() {
	lowest := slog.Level(0)
	for i := range h.recs {
		if i == 0 || h.recs[i].level < lowest {
			lowest = h.recs[i].level
		}
	}
	h.min.Store(int64(lowest))
	h.running.Store(int32(len(h.recs))) //nolint:gosec // a handful of operations
}

// Running is how many recorders run.
func (h *Hub) Running() int { return int(h.running.Load()) }

// takes reports a running recorder that takes records of level.
func (h *Hub) takes(level slog.Level) bool {
	return h.running.Load() > 0 && int64(level) >= h.min.Load()
}

// snapshot is the running recorders that take records of level.
func (h *Hub) snapshot(level slog.Level) []Capturer {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Capturer, 0, len(h.recs))
	for i := range h.recs {
		if level >= h.recs[i].level {
			out = append(out, h.recs[i].rec)
		}
	}
	return out
}

// Handler is a role's log handler: inner as the host configured it, and
// while an operation runs a copy of every record from the level each
// running recorder takes ([Hub.AddAt]; Debug for [Hub.Add]) whatever
// inner's level, to the running recorders — to the one a record's
// [ReportAttr] names, else to all.
type Handler struct {
	hub    *Hub
	inner  slog.Handler
	attrs  []slog.Attr
	prefix string
}

// NewHandler is inner with the capture of hub's recorders.
func NewHandler(inner slog.Handler, hub *Hub) *Handler {
	return &Handler{hub: hub, inner: inner}
}

// Enabled implements slog.Handler: every level a running recorder takes.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.hub.takes(level) || h.inner.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	if h.hub.takes(r.Level) {
		attrs := make([]slog.Attr, len(h.attrs), len(h.attrs)+r.NumAttrs())
		copy(attrs, h.attrs)
		r.Attrs(func(a slog.Attr) bool {
			attrs = FlattenAttr(attrs, h.prefix, a)
			return true
		})
		target := ""
		for _, a := range attrs {
			if IsReportAttr(a.Key) {
				target = a.Value.String()
			}
		}
		recs := h.hub.snapshot(r.Level)
		msg := r.Message
		if target == "" && len(recs) > 1 {
			// A record no operation is named in goes to every running
			// recorder: scrubbed first with every recorder's secrets, so no
			// report holds another's.
			msg, attrs = scrubAll(recs, msg, attrs)
		}
		for _, rec := range recs {
			if target == "" || target == rec.ReportID() {
				rec.Capture(r.Time, r.Level, msg, attrs)
			}
		}
	}
	if h.inner.Enabled(ctx, r.Level) {
		return h.inner.Handle(ctx, r)
	}
	return nil
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	own := append([]slog.Attr(nil), h.attrs...)
	for _, a := range attrs {
		own = FlattenAttr(own, h.prefix, a)
	}
	return &Handler{hub: h.hub, inner: h.inner.WithAttrs(attrs), attrs: own, prefix: h.prefix}
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &Handler{hub: h.hub, inner: h.inner.WithGroup(name), attrs: h.attrs, prefix: h.prefix + name + "."}
}

// scrubAll is msg and attrs with the secrets of every recorder in recs
// replaced; a secret attribute's value is left to Capture, which drops it.
func scrubAll(recs []Capturer, msg string, attrs []slog.Attr) (string, []slog.Attr) {
	out := make([]slog.Attr, len(attrs))
	copy(out, attrs)
	for _, rec := range recs {
		rp := rec.Secrets()
		msg = rp.Replace(msg)
		for i := range out {
			out[i].Value = slog.StringValue(rp.Replace(out[i].Value.String()))
		}
	}
	return msg, out
}

// FlattenAttr appends a to dst resolved, its key prefixed, groups
// expanded (logring's flatten).
func FlattenAttr(dst []slog.Attr, prefix string, a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p = prefix + a.Key + "."
		}
		for _, m := range a.Value.Group() {
			dst = FlattenAttr(dst, p, m)
		}
		return dst
	}
	if a.Equal(slog.Attr{}) {
		return dst
	}
	a.Key = prefix + a.Key
	return append(dst, a)
}

// SecretAttr reports a log attribute key whose value is a secret: never in
// a report, in either variant (concept v14 §D.3).
func SecretAttr(key string) bool {
	k := strings.ToLower(key)
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	switch k {
	case "passcode", "manual_code", "qr_code", "onboarding_code", "pending_key", "key", "credentials", "password",
		"psk", "pskc", "network_key", "dataset", "operational_dataset", "ipk", "ipk_value", "epoch_key", "verifier",
		"pake_verifier", "salt_verifier", "w0", "w1", "ke", "secret", "shared_secret", "resumption_secret",
		"challenge", "attestation_challenge", "private_key", "symmetric_key", "verification_key",
		// An OTA update token authorises ApplyUpdateRequest for the offered
		// version (fact note notes/reads/2026-12-14-fact-ota-camera-report.md §C).
		"token", "update_token":
		return true
	}
	return strings.Contains(k, "passcode") || strings.Contains(k, "password") || strings.Contains(k, "secret") || strings.Contains(k, "private")
}

// Secrets is a scrubber of values: each of at least four characters is
// replaced by "[redacted]" in every text it is applied to.
func Secrets(values []string) *strings.Replacer {
	var pairs []string
	for _, s := range values {
		if len(s) >= 4 {
			pairs = append(pairs, s, "[redacted]")
		}
	}
	return strings.NewReplacer(pairs...)
}

// LogRecord is one captured record: secret attributes' values replaced,
// secrets scrubbed from every text, the binding attribute dropped.
func LogRecord(scrub *strings.Replacer, at time.Time, level slog.Level, msg string, attrs []slog.Attr) diagreport.LogRecord {
	lr := diagreport.LogRecord{At: at, Level: level.String(), Message: scrub.Replace(msg)}
	for _, a := range attrs {
		if IsReportAttr(a.Key) {
			continue
		}
		v := "[redacted]"
		if !SecretAttr(a.Key) {
			v = scrub.Replace(a.Value.String())
		}
		lr.Attrs = append(lr.Attrs, diagreport.Attr{Key: a.Key, Value: v})
	}
	return lr
}

// NewReportID is a random report id: 16 hex digits.
func NewReportID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// NewSalt is a report's random hash salt ([diagreport.Report].Salt).
func NewSalt() []byte {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	return salt
}

// modulePath is this module's path.
const modulePath = "thingfabric.dev/go-fabric"

// ModuleInfo is the build's module version, Go version and platform.
func ModuleInfo() diagreport.Module {
	m := diagreport.Module{Version: "(devel)", GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if bi.Main.Path == modulePath && bi.Main.Version != "" {
			m.Version = bi.Main.Version
		}
		for _, d := range bi.Deps {
			if d.Path == modulePath {
				m.Version = d.Version
			}
		}
	}
	return m
}

// Environment is the host as an operation sees it: its interfaces with
// their address classes, whether one carries IPv6 with multicast, the
// DNS-SD stack mdns ("" for none), BLE, and the clock ("injected" when the
// host set one).
func Environment(mdns string, ble, injectedClock bool) diagreport.Environment {
	env := diagreport.Environment{BLE: ble, Clock: "system", MDNS: mdns}
	if injectedClock {
		env.Clock = "injected"
	}
	env.Hostname, _ = os.Hostname()
	ifs, err := net.Interfaces()
	if err != nil {
		env.Error = err.Error()
		return env
	}
	for _, ifc := range ifs {
		in := diagreport.Interface{
			Name: ifc.Name, MAC: ifc.HardwareAddr.String(), Up: ifc.Flags&net.FlagUp != 0,
			Loopback: ifc.Flags&net.FlagLoopback != 0, Multicast: ifc.Flags&net.FlagMulticast != 0,
		}
		addrs, _ := ifc.Addrs()
		v6 := false
		for _, a := range addrs {
			pfx, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := pfx.Addr().Unmap()
			v6 = v6 || ip.Is6()
			in.Addresses = append(in.Addresses, diagreport.Address{IP: ip.String(), Class: diagreport.ClassOf(ip)})
		}
		usable := in.Up && !in.Loopback && in.Multicast
		env.Multicast = env.Multicast || usable
		env.IPv6 = env.IPv6 || (usable && v6)
		env.Interfaces = append(env.Interfaces, in)
	}
	return env
}

// replaceLast replaces the newest kept entry with v; nothing when none is
// kept.
func (b *Bounded[T]) replaceLast(v T) {
	switch {
	case len(b.tail) > 0 && b.ring && len(b.tail) == b.tailN:
		b.tail[(b.next+b.tailN-1)%b.tailN] = v
	case len(b.tail) > 0 && !b.ring && len(b.tail) == KeepTail:
		b.tail[(b.next+KeepTail-1)%KeepTail] = v
	case len(b.tail) > 0:
		b.tail[len(b.tail)-1] = v
	case len(b.head) > 0:
		b.head[len(b.head)-1] = v
	}
}
