// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

// TestObserveInvokes: --th-observe writes what a commissioning controller
// sent the daemon and what it was answered, the fields as TLV, readable by the
// owner alone; and the file of a second run is added to, not replaced.
func TestObserveInvokes(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	file := filepath.Join(dir, "observed.jsonl")
	if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	applier := &otaApplier{vendorID: testVendorID, productID: testProductID, dir: filepath.Join(dir, "ota"), logger: logger}
	actions, err := mattercore.NewActions(mattercore.ActionsConfig{Version: versiontest.Profile(), Host: newFleet(at16).actions})
	if err != nil {
		t.Fatal(err)
	}
	const passcode, discriminator = 20202021, 3840
	cfg := nodeConfig(flags{dbPath: filepath.Join(dir, "daemon.db"), listen: "127.0.0.1:0", label: "reference-daemon", salt: "go-fabric-ref-salt", iterations: 1000}, at16,
		passcode, discriminator, node.TCPConfig{}, applier, actions, logger)
	if cfg.HandlerContext, err = observeInvokes(file, logger); err != nil {
		t.Fatal(err)
	}
	site.AddNode(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, site.ControllerConfig(fabrictest.ControllerOptions{}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Run(context.Background(), c.Close) })
	code, err := setup.ManualCode(discriminator, passcode)
	if err != nil {
		t.Fatal(err)
	}
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(file) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if lines[0] != "{}" {
		t.Errorf("the file was replaced: it begins with %q", lines[0])
	}
	seen := map[datatype.CommandID]observedInvoke{}
	complete := false
	for _, l := range lines[1:] {
		var in observedInvoke
		if err := json.Unmarshal([]byte(l), &in); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		switch in.Cluster {
		case opdef.ClusterID:
			seen[in.Command] = in
		case gcdef.ClusterID:
			complete = complete || in.Command == gcdef.CmdCommissioningComplete && !in.PASE && in.Fabric != 0
		default:
			t.Errorf("cluster 0x%04X is written", in.Cluster)
		}
	}
	if !complete {
		t.Error("no CommissioningComplete over CASE is written")
	}
	size := func(h string) int {
		b, err := hex.DecodeString(h)
		if err != nil {
			t.Errorf("%q: %v", h, err)
		}
		return len(b)
	}
	// The 32-byte nonce, the NOCSRElements with the 64-byte signature, and
	// the NOC with the 16-byte key: more than an empty structure has.
	for cmd, min := range map[datatype.CommandID]struct{ request, response int }{
		opdef.CmdAttestationRequest: {32, 64}, opdef.CmdCsrRequest: {32, 64}, opdef.CmdAddNoc: {100, 1},
	} {
		in, ok := seen[cmd]
		if !ok || !in.PASE || size(in.Request) < min.request || size(in.Response) < min.response {
			t.Errorf("command 0x%02X is written as %+v", cmd, in)
		}
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the file's mode is %v (%v), want 0600", st.Mode().Perm(), err)
	}
}

// TestObservedFields: a value without a TLV form is an error, not an empty
// field.
func TestObservedFields(t *testing.T) {
	t.Parallel()
	if s, err := fieldsHex(nil); s != "" || err != nil {
		t.Errorf("no fields: %q, %v", s, err)
	}
	if _, err := fieldsHex(struct{}{}); err == nil {
		t.Error("a value without a TLV form is no error")
	}
	if _, err := observeInvokes(filepath.Join(t.TempDir(), "missing", "f"), slog.New(slog.DiscardHandler)); err == nil {
		t.Error("a file that cannot be opened is no error")
	}
}

// TestObserveNeedsAFileOfItsOwner: a file that is there already is appended to
// only when its mode keeps others out.
func TestObserveNeedsAFileOfItsOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Windows file mode does not state who may read")
	}
	for mode, refused := range map[os.FileMode]bool{0o600: false, 0o640: true, 0o604: true, 0o622: true} {
		path := filepath.Join(t.TempDir(), "observed")
		if err := os.WriteFile(path, []byte("before\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := observeInvokes(path, slog.New(slog.DiscardHandler))
		if (err != nil) != refused || err != nil && !strings.Contains(err.Error(), "--th-observe") {
			t.Errorf("mode %04o: %v, want a refusal %t", mode, err, refused)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "before\n" {
			t.Errorf("mode %04o: the file holds %q, %v", mode, b, err)
		}
	}
}
