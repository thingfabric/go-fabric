// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/internal/paritytest"

	"thingfabric.dev/go-fabric/bridge"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// singletonServer is a BasicInformation-id server: a RootNode singleton.
type singletonServer struct{}

func (singletonServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (singletonServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (singletonServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s singletonServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0028)
	return d
}

func stopBridge(t *testing.T, b *bridge.Bridge) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.Stop(ctx)
	})
}

func aggregatorDescriptor(t *testing.T) contract.ClusterServer {
	t.Helper()
	d, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// In the default mode a non-conforming topology is installed and its
// violations recorded; a misplaced singleton refuses the reassembly and
// the bridge keeps serving the topology it had.
func TestDeviceTypeValidationWarnByDefault(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newTestBridge(t)
		stopBridge(t, b)
		if got := b.DeviceTypeViolations(); len(got) != 0 {
			t.Fatalf("violations before Start: %v", got)
		}
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start refused a topology in warn mode: %v", err)
		}
		// The root and the Aggregator carry no servers, so their mandatory
		// clusters are missing.
		if got := b.DeviceTypeViolations(); len(got) == 0 || got[0].Endpoint != 0 || got[0].Kind != endpoint.ViolationMissing {
			t.Errorf("recorded violations = %v", got)
		}
		installed := b.Topology()

		if err := b.AttachAggregatorClusters([]contract.ClusterServer{aggregatorDescriptor(t), singletonServer{}}); err != nil {
			t.Fatal(err)
		}
		err := b.Reassemble(context.Background())
		var refusal *endpoint.DeviceTypeConformanceError
		if !errors.As(err, &refusal) || refusal.Violations[0].Kind != endpoint.ViolationSingletonMisplaced || refusal.Violations[0].Endpoint != 1 {
			t.Fatalf("Reassemble with a misplaced singleton = %v", err)
		}
		if b.Topology() != installed {
			t.Error("a refused topology was installed")
		}
	})
}

// Strict refuses any new violation at Start; off judges nothing but
// singleton placement.
func TestDeviceTypeValidationModes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		strict := newTestBridge(t)
		stopBridge(t, strict)
		strict.SetDeviceTypeValidation(endpoint.DeviceTypeValidationStrict)
		var refusal *endpoint.DeviceTypeConformanceError
		serveInMemory(t, strict)
		bridge.SkipRequiredPortCheck(strict)
		if err := strict.Start(context.Background()); !errors.As(err, &refusal) {
			t.Errorf("strict Start = %v, want a refusal", err)
		}

		off := newTestBridge(t)
		stopBridge(t, off)
		off.SetDeviceTypeValidation(endpoint.DeviceTypeValidationOff)
		serveInMemory(t, off)
		bridge.SkipRequiredPortCheck(off)
		if err := off.Start(context.Background()); err != nil {
			t.Fatalf("off Start = %v", err)
		}
		if got := off.DeviceTypeViolations(); len(got) != 0 {
			t.Errorf("off recorded %v", got)
		}
	})
}

// levelRecorder keeps the message and level of every record, at every level.
type levelRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *levelRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *levelRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *levelRecorder) WithGroup(string) slog.Handler            { return h }
func (h *levelRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

// requirements are the requirements the records with message msg name at
// level on endpoint ep.
func (h *levelRecorder) requirements(msg string, level slog.Level, ep int64) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for i := range h.records {
		r := &h.records[i]
		if r.Message != msg || r.Level != level {
			continue
		}
		var onEP bool
		var req string
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "endpoint":
				onEP = a.Value.Int64() == ep
			case "requirement":
				req = a.Value.String()
			}
			return true
		})
		if onEP {
			out = append(out, req)
		}
	}
	return out
}

// lightSource is an OnOffLight source serving no cluster of its own: the
// assembler refuses a Spec with no Source, Measurement or PowerSource.
type lightSource struct{}

func (lightSource) MatterDeviceType() datatype.DeviceTypeID        { return 0x0100 }
func (lightSource) MatterClusterServers() []contract.ClusterServer { return nil }

// TestDeviceTypeValidationLogsRootAssertedAtDebug: in warn mode the
// violations of the node endpoint that only a Root assertion raises (a
// bare test root leaves Groupcast so) are logged at debug, each a
// root-asserted violation the verdict holds, and none of them as a
// warning — matter.js splits them by assertedAtRoot
// (DeviceTypeConformanceService.ts:440-449 at 2fc8945be).
func TestDeviceTypeValidationLogsRootAssertedAtDebug(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("light"), DeviceType: 0x0100, FriendlyName: "Light", Source: lightSource{},
			}}}})
		}
		rec := &levelRecorder{}
		b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, slog.New(rec))
		if err != nil {
			t.Fatal(err)
		}
		stopBridge(t, b)
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start refused a topology in warn mode: %v", err)
		}
		debug := rec.requirements("matter.devicetype.root_asserted", slog.LevelDebug, 0)
		if len(debug) == 0 {
			t.Fatal("nothing root-asserted logged at debug on the root")
		}
		verdict := b.DeviceTypeViolations()
		for _, req := range debug {
			if !slices.ContainsFunc(verdict, func(v endpoint.DeviceTypeViolation) bool {
				return v.Endpoint == 0 && v.Requirement == req && v.AssertedAtRoot
			}) {
				t.Errorf("%s logged at debug is no root-asserted violation of the root: %+v", req, verdict)
			}
		}
		if warned := rec.requirements("matter.devicetype.violation", slog.LevelWarn, 0); slices.ContainsFunc(warned, func(r string) bool { return slices.Contains(debug, r) }) {
			t.Fatalf("a root-asserted requirement was warned of: %v (debug %v)", warned, debug)
		}
	})
}
