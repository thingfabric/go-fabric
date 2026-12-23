// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2022 Project CHIP Authors, Apache-2.0.

// The guard over this host's root-endpoint wiring.
//
// The cluster servers come from the module and are tested there; what the
// module cannot test is the wiring between them — the hooks the node closes
// on the root, the providers it installs when it starts. A hook nobody
// wires is indistinguishable from a wired one on every read, so each test
// here drives the node as main() assembles it and asserts the effect.
package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// testRootClusters builds endpoint 0 exactly as main() does — the node
// over a throw-away database and the CSA test attestation chain — and
// returns its servers in mount order and their handles.
func testRootClusters(t *testing.T) (servers []contract.ClusterServer, root *node.RootClusters) {
	t.Helper()
	n := testNode(t, newFleet(), filepath.Join(t.TempDir(), "reference-bridge.db"))
	return n.Root().Servers(), n.Root()
}

// TestCommissioningCompleteClearsThePendingCredentialState drives the
// sequence a commissioner leaves behind: a window armed, a CSR issued,
// CommissioningComplete accepted — then the auto-arm a later PASE
// establishment triggers. After Complete, OperationalCredentials must hold
// no pending state: the next AddNOC has to answer MissingCsr, not consume
// the CSR (and, in the real flow, the installed fabric index) the finished
// commissioning left behind. Left pending, that index is what a lapsed
// auto-armed window reverts — deleting the committed fabric.
//
// AddNOC checks the trusted root before the CSR (matter.js's order), so
// the new fail-safe context is given a root first: without one AddNOC
// answers "no trusted root" whether or not the CSR survived.
//
// The answer here is the combined one: the arm of the next fail-safe runs
// the fresh-fail-safe hook after Complete's commit, so either alone
// passes it. The node holds each clearing path on its own — the commit,
// on an Ethernet and on a Wi-Fi node, the fresh fail-safe's start and the
// expiry — with the others unwired
// (node:TestEachPathClearsThePendingCredentialState).
func TestCommissioningCompleteClearsThePendingCredentialState(t *testing.T) {
	_, root := testRootClusters(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	const fabric = 1
	// The fail-safe is armed as a commissioner arms it, by ArmFailSafe
	// over the fabric's CASE session: its operations are the node's
	// (mattercore.FailSafeControl), no method of the root's server.
	arm := func(subject contract.Subject) {
		t.Helper()
		raw, err := root.GeneralCommissioning.MatterInvoke(contract.WithSubject(ctx, subject), gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		if err != nil {
			t.Fatalf("ArmFailSafe: %v", err)
		}
		if resp, ok := raw.(gencommdef.ArmFailSafeResponse); !ok || resp.ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe = %#v, want ErrorCode OK", raw)
		}
	}
	arm(contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric})
	// The CSR comes from the fabric the window is armed for: a window is
	// armed for its accessing fabric only (chip FailSafeContext.h:79-82).
	// CSRRequest signs over the invoking session's attestation challenge,
	// which the bridge stamps on a real invoke.
	csrCtx := mattercore.WithInvokeAttestationChallenge(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric}), make([]byte, 16))
	if _, err := root.OperationalCredentials.MatterInvoke(csrCtx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}

	raw, err := root.GeneralCommissioning.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric}), 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	if resp, ok := raw.(gencommdef.CommissioningCompleteResponse); !ok || resp.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("CommissioningComplete = %#v, want ErrorCode OK", raw)
	}

	// The next commissioner's arm over its PASE session. From the
	// disarmed state it starts a new fail-safe context: the node's role
	// (FailSafeStarting, PrepareFreshFailSafe) runs before the arm is
	// recorded and drops what an earlier attempt left pending.
	arm(contract.Subject{AuthMode: datatype.AuthModePASE})

	// A root for the new context, so that AddNOC's root check passes and
	// its CSR check is the one that answers.
	// The root and the NOC come over the PASE session that armed.
	pase := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE})
	authority, err := ca.New(context.Background(), ca.Config{})
	if err != nil {
		t.Fatalf("ca.New: %v", err)
	}
	if _, err := root.OperationalCredentials.MatterInvoke(pase, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: authority.RootCert()}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}

	raw, err = root.OperationalCredentials.MatterInvoke(pase, 0x06, opcredsdef.AddNocRequest{NocValue: []byte{0x15}, IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	resp, ok := raw.(opcredsdef.NocResponse)
	if !ok {
		t.Fatalf("AddNOC returned %T, want NOCResponse", raw)
	}
	if resp.StatusCode != opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Fatalf("AddNOC after CommissioningComplete = status %d (%+v), want MissingCsr (%d): the finished "+
			"commissioning's CSR survived Complete and the next fail-safe's start — neither the role's commit "+
			"(CommitFailSafe) nor its start (PrepareFreshFailSafe) dropped the pending state",
			resp.StatusCode, resp, opcredsdef.NodeOperationalCertStatusMissingCsr)
	}
}

// TestRootPartsListNamesEveryDescendantEndpoint reads the root
// Descriptor's PartsList off the mounted cluster and requires the
// full-family shape: every endpoint below the root, not the aggregator
// alone. The aggregator's list is held to the same rule over the bridged
// endpoints.
func TestRootPartsListNamesEveryDescendantEndpoint(t *testing.T) {
	// The node mounts the root and the Aggregator and installs both
	// PartsList providers when it starts.
	_, br := startFleetBridge(t)

	topology := br.Topology()
	if topology == nil {
		t.Fatal("bridge has no topology after Start")
	}
	var wantRoot, wantAggregator []datatype.EndpointNumber
	for _, ep := range topology.Endpoints {
		if ep == nil || ep.IsRoot() {
			continue
		}
		wantRoot = append(wantRoot, ep.ID)
		if !ep.IsAggregator() {
			wantAggregator = append(wantAggregator, ep.ID)
		}
	}
	slices.Sort(wantRoot)
	slices.Sort(wantAggregator)
	if len(wantAggregator) < 2 {
		t.Fatalf("the fleet mounted only %d bridged endpoints; the test needs several to tell a full-family list from a tree", len(wantAggregator))
	}

	if got := partsList(t, topology.FindByID(0)); !slices.Equal(got, wantRoot) {
		t.Errorf("root PartsList = %v, want every descendant %v (root-node.element.ts:17 composition full-family)", got, wantRoot)
	}
	if got := partsList(t, topology.FindByID(1)); !slices.Equal(got, wantAggregator) {
		t.Errorf("aggregator PartsList = %v, want every bridged endpoint %v", got, wantAggregator)
	}
}

// partsList reads Descriptor.PartsList off the cluster server mounted on ep.
func partsList(t *testing.T, ep *endpoint.Endpoint) []datatype.EndpointNumber {
	t.Helper()
	if ep == nil {
		t.Fatal("endpoint is not in the topology")
	}
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv == nil || srv.MatterDescribe().ID != 0x001D {
			continue
		}
		raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
		if !ok {
			t.Fatalf("endpoint %d: Descriptor.PartsList unreadable", ep.ID)
		}
		ids, ok := raw.([]datatype.EndpointNumber)
		if !ok {
			t.Fatalf("endpoint %d: Descriptor.PartsList is %T, want []datatype.EndpointNumber", ep.ID, raw)
		}
		return ids
	}
	t.Fatalf("endpoint %d mounts no Descriptor", ep.ID)
	return nil
}

// TestRootMountsGroupcastWithTheAuxiliaryACL: the bridged lights and plugs
// require the RootNode GroupcastListenerCond in Matter 1.6.1, so the root
// mounts Groupcast — Listener, Sender and PerGroup — and AccessControl advertises
// the Auxiliary feature the Listener feature needs (matter.js
// ServerNode.RootEndpoint: GroupcastServer + AccessControlServer.with(
// "Extension", "Auxiliary")). The Descriptor's ServerList names it.
func TestRootMountsGroupcastWithTheAuxiliaryACL(t *testing.T) {
	t.Parallel()
	servers, _ := testRootClusters(t)
	features := map[uint32]uint32{}
	for _, srv := range servers {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); ok {
			if fm, isU32 := v.(uint32); isU32 {
				features[uint32(srv.MatterDescribe().ID)] = fm
			}
		}
	}
	if fm, ok := features[uint32(mattercore.GroupcastClusterID)]; !ok || fm != 0x7 {
		t.Errorf("Groupcast FeatureMap = %#x (mounted %v), want Listener|Sender|PerGroup 0x7", fm, ok)
	}
	if fm := features[0x001F]; fm != 0x5 {
		t.Errorf("AccessControl FeatureMap = %#x, want Extension|Auxiliary 0x5", fm)
	}
	for _, srv := range servers {
		if srv.MatterDescribe().ID != 0x001D {
			continue
		}
		raw, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
		if list, _ := raw.([]datatype.ClusterID); !slices.Contains(list, mattercore.GroupcastClusterID) {
			t.Errorf("root ServerList %v does not name Groupcast", list)
		}
	}
}

// TestBlindPositionSurvivesARestart: the blind persists every position it
// reaches and a new blind on the same database starts there (matter.js
// keeps WindowCovering state non-volatile; TC-WNCV-4.5).
func TestBlindPositionSurvivesARestart(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "reference-bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	saved := make(chan struct{}, 16)
	first := newDemoBlind("blind")
	restoreBlind(ctx, st, first, slog.Default())
	persist := first.persist
	first.persist = func(pos uint16) { persist(pos); saved <- struct{}{} }
	firstDevice, err := first.device(ctx, part("demo:blind:test"))
	if err != nil {
		t.Fatal(err)
	}
	srv := firstDevice.Server(wcdef.ClusterID)
	if _, err := srv.MatterInvoke(ctx, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 9000}); err != nil {
		t.Fatalf("GoToLiftPercentage: %v", err)
	}
	deadline := time.After(20 * time.Second)
	for {
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); v == uint16(9000) {
			break
		}
		select {
		case <-saved:
		case <-deadline:
			t.Fatal("the blind did not reach 9000")
		}
	}
	second := newDemoBlind("blind")
	restoreBlind(ctx, st, second, slog.Default())
	secondDevice, err := second.device(ctx, part("demo:blind:test"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := secondDevice.Server(wcdef.ClusterID).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); v != uint16(9000) {
		t.Fatalf("restarted blind at %v, want 9000", v)
	}
}

// TestTheDaemonCallsNoBridgeAccessor parses every non-test file of the
// daemon and refuses a call of a method named Bridge: the facade lists
// the endpoints itself (node.Node.Endpoints, node.Node.Topology), so the
// daemon reads the assembled tree through neither node.Node.Bridge nor
// anything else spelled that way. The check is syntactic — it has no
// type information, so it refuses the selector whatever its receiver.
func TestTheDaemonCallsNoBridgeAccessor(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files (%v)", err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Bridge" {
				t.Errorf("%s calls .Bridge(), which is below the facade", fset.Position(call.Pos()))
			}
			return true
		})
	}
}

// TestTopologyBlockIsTheAssembledTree holds the block the daemon prints
// from the facade (node.Node.Endpoints) against the assembled tree it was
// printed from before: one line per endpoint of Bridge().Topology(),
// ascending, with the endpoint's DeviceType — the lines the chip-tool
// suite resolves an endpoint from (internal/chiptool/bridge_test.go
// endpointFor) — and the banner's count against the tree's bridged
// endpoints.
func TestTopologyBlockIsTheAssembledTree(t *testing.T) {
	_, n := startFleetNode(t)
	topology := n.Bridge().Topology()
	if topology == nil {
		t.Fatal("no topology after Start")
	}
	ids := make([]uint16, 0, len(topology.Endpoints))
	for _, ep := range topology.Endpoints {
		if ep != nil {
			ids = append(ids, uint16(ep.ID))
		}
	}
	slices.Sort(ids)
	var want strings.Builder
	want.WriteString("  topology\n")
	for _, id := range ids {
		fmt.Fprintf(&want, "    endpoint %3d  device types 0x%04X\n", id, topology.FindByID(datatype.EndpointNumber(id)).DeviceType)
	}
	want.WriteString("  topology end\n\n")
	if got := topologyBlock(n.Endpoints()); got != want.String() {
		t.Errorf("the topology block from Node.Endpoints differs from the assembled tree:\n got:\n%s\nwant:\n%s", got, want.String())
	}
	if got, tree := len(n.Topology().Devices), len(topology.Bridged()); got != tree || got == 0 {
		t.Errorf("Node.Topology lists %d bridged devices, the assembled tree %d", got, tree)
	}
	if got := topologyBlock(nil); got != "" {
		t.Errorf("the topology block of a node without endpoints = %q, want none", got)
	}
}
