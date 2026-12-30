// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// defaultVersion is the Matter version of a daemon started without
// --matter-version. The module has no default (surface.Version); this one is
// this host's choice, the complete version.
const defaultVersion = surface.Matter16

// versionList names the versions --matter-version takes, with their states,
// for the flag's help: what a host that leaves the choice to its operator
// offers.
func versionList() string {
	infos := surface.Versions()
	out := make([]string, 0, len(infos))
	for _, i := range infos {
		out = append(out, fmt.Sprintf("%s (%s)", i.Version, i.State))
	}
	return strings.Join(out, ", ")
}

// matterProfile is the profile of a version surfacePolicies accepted. One the
// module does not serve is a programming error in this program.
func matterProfile(v surface.Version) *schema.VersionProfile {
	p, err := v.Profile()
	if err != nil {
		panic(err)
	}
	return p
}

// surfacePolicies are the daemon's surface policies, the node's and every
// device's (node.Config.Surface, device.Options.Surface): the version
// --matter-version names, one of surface.Versions; the
// "Ahead of matter.js" register rows --extensions names and
// BD-chip-GeneralCommissioning-TermsAndConditions with --tc-required and
// BD-chip-TimeSynchronization-Features with --timesync-full; the level
// --spec-level names; the controller profiles --profile names. Every ID
// must be one the module knows (node.AheadRows, the open rows only:
// BD-chip-Thermostat-Schedules, whose row closed, is refused —
// --thermostat-schedules is the demo thermostat's own switch), the
// level one of schema.Levels and every profile one of surface.Profiles; a
// typo stops the daemon with the list of the known ones.
func surfacePolicies(f flags) (surface.Policies, error) {
	known := node.AheadRows()
	slices.Sort(known)
	known = slices.Compact(known)
	var ids []string
	for id := range strings.SplitSeq(f.extensions, ",") {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		if !slices.Contains(known, id) {
			return surface.Policies{}, fmt.Errorf("--extensions: %q is no extension this module declares; known: %s", id, strings.Join(known, ", "))
		}
		ids = append(ids, id)
	}
	if f.tcRequired {
		ids = append(ids, termsAndConditionsRow)
	}
	if f.timeSyncFull {
		ids = append(ids, timeSyncRow)
	}
	p := surface.Policies{Version: surface.Version(strings.TrimSpace(f.matterVersion))}
	if _, err := p.Version.Profile(); err != nil {
		return surface.Policies{}, fmt.Errorf("--matter-version: %w", err)
	}
	if len(ids) > 0 {
		p.Extensions = surface.NewExtensions(ids...)
	}
	// --spec-level: an operator's setting; "" is the version's newest patch. An
	// unknown level stops the daemon with the list.
	p.Level = schema.Level(strings.TrimSpace(f.specLevel))
	if err := (surface.Policies{Version: p.Version, Level: p.Level}).Validate(); err != nil {
		return surface.Policies{}, fmt.Errorf("--spec-level: %w", err)
	}
	// --profile: an operator's setting. An unknown profile, or two whose
	// levels differ without --spec-level, stops the daemon.
	for name := range strings.SplitSeq(f.profiles, ",") {
		if name = strings.TrimSpace(name); name != "" {
			p.Profiles = append(p.Profiles, name)
		}
	}
	if err := p.Validate(); err != nil {
		return surface.Policies{}, fmt.Errorf("--profile: %w", err)
	}
	return p, nil
}

// profileList names the selectable controller profiles (surface.Profiles)
// for the flag's help.
func profileList() string {
	names := make([]string, 0, len(surface.Profiles()))
	for _, p := range surface.Profiles() {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

// levelsOf are the levels Matter version v can be limited to: those of
// schema.Levels up to its newest patch.
func levelsOf(v surface.Version) []schema.Level {
	return slices.DeleteFunc(schema.Levels(), func(l schema.Level) bool {
		return (surface.Policies{Version: v, Level: l}).Validate() != nil
	})
}

// levelList names the levels of the default version for the flag's help.
func levelList() string {
	names := make([]string, 0, len(schema.Levels()))
	for _, l := range levelsOf(defaultVersion) {
		names = append(names, string(l))
	}
	return strings.Join(names, ", ")
}

// withheldOr returns the device the specification level withheld with its
// error, so the node records it (node.Aggregator.Add), and nil with any
// other error.
func withheldOr[T any](d *T, err error) (*T, error) {
	if errors.Is(err, surface.ErrWithheld) && d != nil {
		return d, err
	}
	return nil, err
}

// nilEndpoint reports whether ep holds no device: a nil interface, or a
// nil pointer of a device type inside it — what a constructor's
// "return nil, err" and withheldOr's nil result turn into once they are
// passed as a node.Endpoint.
func nilEndpoint(ep node.Endpoint) bool {
	if ep == nil {
		return true
	}
	v := reflect.ValueOf(ep)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// addAll adds eps to the node's Aggregator and returns those it added. A
// device the specification level withheld is logged once, with its type
// and the level, and skipped: the daemon runs on.
func addAll(ctx context.Context, agg *node.Aggregator, eps []node.Endpoint, logger *slog.Logger) ([]node.Endpoint, error) {
	added := make([]node.Endpoint, 0, len(eps))
	for _, ep := range eps {
		err := agg.Add(ctx, ep)
		var w *surface.WithheldError
		switch {
		case errors.As(err, &w):
			name, _ := matterProfile(w.Report.Version).DeviceTypeName(ep.Spec().DeviceType)
			logger.Warn("surface.withheld", slog.String("key", w.Endpoint), slog.String("device_type", name),
				slog.String("spec_level", string(w.Report.Level)))
		case err != nil:
			return nil, fmt.Errorf("aggregator: %w", err)
		default:
			added = append(added, ep)
		}
	}
	return added, nil
}

// surfaceDB is the in-memory SQLite store a --dump-surface composition
// runs on: shared by the pool's connections, gone when the last closes.
const surfaceDB = "file:reference-bridge-surface?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

// dumpSurface composes the node exactly as run() does, on an in-memory
// store, a scratch OTA directory and without mDNS, starts it on a
// loopback port the system assigns so the topology is assembled, writes
// its surface report (node.Node.Surface, assembled) to w and stops the
// node. No record is published and --db is not opened.
func dumpSurface(ctx context.Context, f flags, logger *slog.Logger, passcode uint32, discriminator uint16, tcpConfig node.TCPConfig, w io.Writer) error {
	dir, err := os.MkdirTemp("", "reference-bridge-surface-")
	if err != nil {
		return fmt.Errorf("--dump-surface: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sql.Open("sqlite", surfaceDB)
	if err != nil {
		return fmt.Errorf("--dump-surface: %w", err)
	}
	defer func() { _ = db.Close() }()
	n, _, err := compose(ctx, f, logger, passcode, discriminator, tcpConfig, &dumpEnv{db: db, otaDir: dir})
	if err != nil {
		return err
	}
	defer func() { _ = n.Stop(context.WithoutCancel(ctx)) }()
	if err := n.Start(ctx); err != nil {
		return fmt.Errorf("--dump-surface: %w", err)
	}
	compact, err := json.Marshal(n.Surface())
	if err != nil {
		return fmt.Errorf("--dump-surface: %w", err)
	}
	out, err := formatSurface(compact)
	if err != nil {
		return fmt.Errorf("--dump-surface: %w", err)
	}
	_, err = w.Write(out)
	return err
}

// formatSurface lays the canonical JSON out for a review diff: an array of
// scalars and an object whose members are scalars, arrays of scalars or
// objects of those (a decision with its reason, a change with its sides)
// is written on one line, compact; every other one member per line,
// indented by two spaces. The
// key order is the canonical one (sorted) and json.Compact of the result
// is the canonical encoding again.
func formatSurface(compact []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := formatValue(&buf, json.RawMessage(compact), ""); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func formatValue(buf *bytes.Buffer, raw json.RawMessage, indent string) error {
	raw = bytes.TrimSpace(raw)
	if flat(raw) {
		return json.Compact(buf, raw)
	}
	inner := indent + "  "
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		buf.WriteString("[\n")
		for i, it := range items {
			buf.WriteString(inner)
			if err := formatValue(buf, it, inner); err != nil {
				return err
			}
			if i < len(items)-1 {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString(indent + "]")
		return nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	buf.WriteString("{\n")
	for i, k := range keys {
		name, err := json.Marshal(k)
		if err != nil {
			return err
		}
		buf.WriteString(inner)
		buf.Write(name)
		buf.WriteString(": ")
		if err := formatValue(buf, members[k], inner); err != nil {
			return err
		}
		if i < len(keys)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString(indent + "}")
	return nil
}

// flat reports whether raw is a scalar, an array of scalars, or an object
// whose members are scalars, arrays of scalars and objects of those: one
// line.
func flat(raw json.RawMessage) bool { return flatAt(raw, 1) }

// flatAt is flat with depth levels of objects nested in an object.
func flatAt(raw json.RawMessage, depth int) bool {
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return true
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return true
		}
		for _, it := range items {
			if t := bytes.TrimSpace(it); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
				return false
			}
		}
		return true
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return true
	}
	for _, v := range members {
		t := bytes.TrimSpace(v)
		if len(t) > 0 && t[0] == '{' && (depth == 0 || !flatAt(t, depth-1)) {
			return false
		}
		if len(t) > 0 && t[0] == '[' && !flatAt(t, 0) {
			return false
		}
	}
	return true
}

// termsAndConditionsRow is the "Ahead of matter.js" register row of
// GeneralCommissioning's TermsAndConditions feature (cluster/core/ahead.go),
// which --tc-required enables.
const termsAndConditionsRow = "BD-chip-GeneralCommissioning-TermsAndConditions"

// termsAndConditions is node.Commissioning.TermsAndConditions under
// --tc-required: revision 1 and acknowledgement bit 0, what the CGEN cases
// expect as PIXIT.CGEN.TCRevision and PIXIT.CGEN.RequiredTCAcknowledgements
// (connectedhomeip's app in TC_CGEN_2_5.py's CI arguments at 043d5633). nil
// without the flag.
func termsAndConditions(f flags) *node.TermsAndConditions {
	if !f.tcRequired {
		return nil
	}
	return &node.TermsAndConditions{Version: 1, Acknowledgements: 1}
}
