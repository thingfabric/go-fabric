// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/store"
)

// quietRadio is a Wi-Fi driver that finds nothing and joins everything.
type quietRadio struct{}

func (quietRadio) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", nil
}

func (quietRadio) ConnectNetwork(context.Context, []byte, []byte) (status uint8, debugText string, errorValue int32) {
	return 0, "", 0
}

// orderParticipant is a topology participant that notes when it is called
// and what of the node has been undone by then.
type orderParticipant struct {
	name string
	note func(name string)
}

func (*orderParticipant) AttachFailSafe(func() (datatype.FabricIndex, bool), func(uint64)) {}
func (p *orderParticipant) OnFailSafeExpired(context.Context, datatype.FabricIndex) {
	p.note(p.name + " reverted")
}

func (p *orderParticipant) OnCommissioningComplete(context.Context, datatype.FabricIndex) {
	p.note(p.name + " committed")
}

// failSafeOrderNode is a started Wi-Fi node with two participants in its
// topology, an open PASE session, a fabric row an AddNOC left pending and a
// staged Wi-Fi network, and the log its fail-safe's end writes.
func failSafeOrderNode(t *testing.T) (n *Node, admin datatype.FabricIndex, take func() []string) {
	t.Helper()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSAdvertiser{Advertiser: mdns.NewNoop()}
	cfg.Network.WiFi = &WiFi{Driver: quietRadio{}}
	n = newMDNSTestNode(t, cfg)
	ctx := t.Context()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var (
		mu      sync.Mutex
		log     []string
		pending datatype.FabricIndex // the row an AddNOC left
	)
	wifi := n.root.WiFiNetworkCommissioning
	networks := func() int {
		v, _ := wifi.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), netcommdef.AttrNetworks)
		list, ok := v.(spec.List[netcommdef.NetworkInfoStruct])
		if !ok {
			t.Errorf("Networks reads %T", v)
		}
		return len(list)
	}
	add := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, s)
	}
	note := func(what string) {
		state := func(b bool, s string) string {
			if b {
				return " " + s
			}
			return ""
		}
		row, err := n.st.GetFabric(context.Background(), pending)
		add(what + state(err == nil && row.Pending != store.FabricCommitted, "row-pending") +
			state(networks() > 0, "network") + state(slices.ContainsFunc(n.sec.sessions.Sessions(), func(s operational.SessionInfo) bool { return s.IsPASE }), "pase-open"))
	}
	n.failSafe.mu.Lock()
	n.failSafe.participants = append(n.failSafe.participants, &orderParticipant{"first", note}, &orderParticipant{"second", note})
	n.failSafe.mu.Unlock()
	observeFailSafe(n.root.GeneralCommissioning, func(e pairsignal.Event) {
		if e.Kind == pairsignal.FailSafeEnded {
			note("signal " + e.Cause)
		}
	})
	n.root.GeneralCommissioning.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, gencommdef.AttrBreadcrumb) {
			note("breadcrumb")
		}
	})
	wifi.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, netcommdef.AttrNetworks) {
			note("wifi")
		}
	})
	n.sec.sessions.OnSessionClose(func(datatype.SessionID) { note("session closed") })

	stake, err := n.sec.sessions.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.sec.sessions.OpenFromPase(stake, operational.PASESession{LocalNodeID: 1, PeerNodeID: 2, PeerSessionID: 7, SharedSecret: []byte("pase-shared-secret")}); err != nil {
		t.Fatal(err)
	}
	admin, err = n.st.AddFabric(ctx, store.FabricRecord{FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65)})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.root.failSafe.ArmFailSafeFor(ctx, 60, admin); err != nil {
		t.Fatal(err)
	}
	row := store.FabricRecord{FabricID: 2, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: slices.Repeat([]byte{1}, 65), Pending: store.FabricPendingAdd}
	if pending, err = n.st.AddFabric(ctx, row); err != nil {
		t.Fatal(err)
	}
	commissioner := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: admin})
	crumb := uint64(5)
	if _, err := wifi.MatterInvoke(commissioner, netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte("secret12"), Breadcrumb: &crumb}); err != nil {
		t.Fatal(err)
	}
	// Joined, so no rejoin of the committed network runs beside the test.
	if _, err := wifi.MatterInvoke(commissioner, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: []byte("lab")}); err != nil {
		t.Fatal(err)
	}
	return n, admin, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := log
		log = nil
		return out
	}
}

// TestFailSafeExpiryOrder holds the order in which the node undoes a
// commissioning when its fail-safe expires: the end is signalled and the
// Breadcrumb reported, the credentials go, the topology's participants
// revert in their order, the root's Wi-Fi network list after them, and the
// PASE session closes last.
func TestFailSafeExpiryOrder(t *testing.T) {
	t.Parallel()
	n, _, take := failSafeOrderNode(t)
	take()
	n.root.failSafe.ExpireFailSafe(context.Background())
	want := []string{
		"signal shutdown row-pending network pase-open",
		"breadcrumb row-pending network pase-open",
		"first reverted network pase-open",
		"second reverted network pase-open",
		"wifi pase-open",
		"session closed",
	}
	if got := take(); !slices.Equal(got, want) {
		t.Errorf("the expiry ran\n%q, want\n%q", got, want)
	}
}

// TestFailSafeCommitOrder holds the order of a commissioning's completion:
// what no command of it wrote is gone before the fail-safe ends, the
// participants commit after it, and the PASE session closes last.
func TestFailSafeCommitOrder(t *testing.T) {
	t.Parallel()
	n, admin, take := failSafeOrderNode(t)
	take()
	commissioner := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: admin})
	resp, err := n.root.GeneralCommissioning.MatterInvoke(commissioner, gencommdef.CmdCommissioningComplete, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := resp.(gencommdef.CommissioningCompleteResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
		t.Fatalf("CommissioningComplete: %v", code)
	}
	want := []string{
		"signal commissioned network pase-open",
		"first committed network pase-open",
		"second committed network pase-open",
		"session closed network",
	}
	if got := take(); !slices.Equal(got, want) {
		t.Errorf("the completion ran\n%q, want\n%q", got, want)
	}
}

// TestWiFiRevertsOnceAfterAReassembly: the root's Wi-Fi server is a
// participant of its own, not one of the topology's: a reassembled topology
// that carries the root's servers does not revert it a second time.
func TestWiFiRevertsOnceAfterAReassembly(t *testing.T) {
	t.Parallel()
	n, _, take := failSafeOrderNode(t)
	if err := n.Bridge().Reassemble(t.Context()); err != nil {
		t.Fatal(err)
	}
	take()
	n.root.failSafe.ExpireFailSafe(context.Background())
	want := []string{
		"signal shutdown row-pending network pase-open",
		"breadcrumb row-pending network pase-open",
		"wifi pase-open",
		"session closed",
	}
	if got := take(); !slices.Equal(got, want) {
		t.Errorf("the expiry ran\n%q, want\n%q", got, want)
	}
}

// panickingPreparer is a host's participant whose PrepareCommit panics.
type panickingPreparer struct{ orderParticipant }

func (*panickingPreparer) PrepareCommit(context.Context) (undo func(ctx context.Context), err error) {
	panic("the host's store is gone")
}

// undoPreparer is a participant whose undo panics after it noted its call.
type undoPreparer struct {
	orderParticipant
	undone *bool
}

func (p *undoPreparer) PrepareCommit(context.Context) (undo func(ctx context.Context), err error) {
	return func(context.Context) {
		*p.undone = true
		panic("the host's store is gone")
	}, nil
}

// TestPanicInPrepareCommitFailsTheCommand: PrepareCommit runs while the
// credentials and the fail-safe are locked, so a host's panic there must
// not unwind through them. The command fails, what was prepared before is
// taken back — a panic in one undo does not stop the next —, the fail-safe
// stays armed and still ends.
func TestPanicInPrepareCommitFailsTheCommand(t *testing.T) {
	t.Parallel()
	n, admin, _ := failSafeOrderNode(t)
	note := func(string) {}
	var undone bool
	n.failSafe.mu.Lock()
	n.failSafe.participants = []FailSafeParticipant{
		&undoPreparer{orderParticipant{"undone", note}, &undone}, &panickingPreparer{orderParticipant{"panics", note}},
	}
	n.failSafe.mu.Unlock()
	commissioner := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: admin})
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("the panic left CommissioningComplete: %v", r)
			}
		}()
		_, err = n.root.GeneralCommissioning.MatterInvoke(commissioner, gencommdef.CmdCommissioningComplete, nil)
	}()
	if specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("CommissioningComplete: %v, want FAILURE", err)
	}
	if !undone {
		t.Error("the write prepared before the panic was not taken back")
	}
	if v, _, err := n.st.GetSetting(t.Context(), wifiNetworksSetting); err != nil || strings.Contains(v, "ssid") {
		t.Errorf("the Wi-Fi list ahead of the commit stays stored: %q, %v", v, err)
	}
	if !n.root.failSafe.FailSafeArmed() {
		t.Error("the failed commit ended the fail-safe")
	}
	n.root.failSafe.ExpireFailSafe(context.Background()) // takes both locks
	if n.root.failSafe.FailSafeArmed() {
		t.Error("the fail-safe did not end")
	}
}

// wifiNetworksSetting is where the Wi-Fi server keeps its committed list.
const wifiNetworksSetting store.SecretSetting = "netcomm.wifi.networks"
