// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// netcommServer is what the Wi-Fi and the Thread server have in common for
// a test.
type netcommServer interface {
	contract.ClusterServer
	contract.ClusterDataVersion
	contract.AttributeChangeNotifier
	OnFailSafeExpired(ctx context.Context, fabricIndex datatype.FabricIndex)
	OnCommissioningComplete(ctx context.Context, fabricIndex datatype.FabricIndex)
}

// netcommRadio is the driver of one server under test, a Wi-Fi radio and a
// border router in one: a scan and a join that wait, when held, for their
// context or for release.
type netcommRadio struct {
	*simBorderRouter
	mu      sync.Mutex
	hold    bool
	entered chan struct{}
	release chan struct{}
	// deaf leaves the end of the context unheard.
	deaf bool
}

func newNetcommRadio() *netcommRadio {
	return &netcommRadio{simBorderRouter: &simBorderRouter{}, entered: make(chan struct{}, 8), release: make(chan struct{})}
}

func (r *netcommRadio) setHold(hold, deaf bool) {
	r.mu.Lock()
	r.hold, r.deaf = hold, deaf
	r.mu.Unlock()
}

// wait holds the call until its context ends or the test releases it.
func (r *netcommRadio) wait(ctx context.Context) error {
	r.mu.Lock()
	hold, deaf := r.hold, r.deaf
	r.mu.Unlock()
	if !hold {
		return nil
	}
	r.entered <- struct{}{}
	if deaf {
		<-r.release
		return nil
	}
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *netcommRadio) ScanNetworks(ctx context.Context, _ []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	if err := r.wait(ctx); err != nil {
		return uint8(netcommdef.NetworkCommissioningStatusUnknownError), "", nil
	}
	return 0, "", nil
}

func (r *netcommRadio) ConnectNetwork(ctx context.Context, _, _ []byte) (status uint8, debugText string, errorValue int32) {
	if err := r.wait(ctx); err != nil {
		return uint8(netcommdef.NetworkCommissioningStatusOtherConnectionFailure), "", 0
	}
	return 0, "", 0
}

func (r *netcommRadio) SetActiveDataset(ctx context.Context, ds []byte) error {
	// The revert's empty or earlier dataset is not the command's attach.
	if bytes.Equal(ds, threadDataset) {
		if err := r.wait(ctx); err != nil {
			return err
		}
	}
	return r.simBorderRouter.SetActiveDataset(ctx, ds)
}

// netcommUnderTest is a server with what the tests move and watch.
type netcommUnderTest struct {
	netcommServer
	radio  *netcommRadio
	clk    *clocktest.Fake // held: no rejoin runs
	mu     sync.Mutex
	armed  bool
	crumbs []uint64
	heard  *heardAttrs
}

func (u *netcommUnderTest) arm(v bool) {
	u.mu.Lock()
	u.armed = v
	u.mu.Unlock()
}

func (u *netcommUnderTest) failSafe() (datatype.FabricIndex, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return 0, u.armed
}

func (u *netcommUnderTest) crumb(v uint64) {
	u.mu.Lock()
	u.crumbs = append(u.crumbs, v)
	u.mu.Unlock()
}

// netcommFlavor is one of the two servers and the requests that name its
// network.
type netcommFlavor struct {
	name string
	make func(t *testing.T) *netcommUnderTest
	// add is AddOrUpdate…Network's id; good, bad and other its requests.
	add              datatype.CommandID
	good, bad, other any
	id               []byte
}

func netcommFlavors() []netcommFlavor {
	return []netcommFlavor{
		{
			name: "Wi-Fi", add: netcommdef.CmdAddOrUpdateWiFiNetwork, id: []byte("lab"),
			good:  netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte("secret12"), Breadcrumb: bc(3)},
			bad:   netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte("abc"), Breadcrumb: bc(3)},
			other: netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("other"), Credentials: []byte("secret12"), Breadcrumb: bc(3)},
			make: func(t *testing.T) *netcommUnderTest {
				t.Helper()
				u := &netcommUnderTest{radio: newNetcommRadio(), clk: clocktest.New(time.Unix(0, 0))}
				w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{
					Version: versiontest.Profile(),
					Driver:  u.radio, ConnectMaxTimeSeconds: 2, ScanMaxTimeSeconds: 2,
					Clock: u.clk,
				}, u.failSafe, u.crumb)
				if err != nil {
					t.Fatal(err)
				}
				u.netcommServer = w
				u.heard = threadChangeListener(t, w)
				return u
			},
		},
		{
			name: "Thread", add: netcommdef.CmdAddOrUpdateThreadNetwork, id: threadExtPANID,
			good:  netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: threadDataset, Breadcrumb: bc(3)},
			bad:   netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: []byte{1}, Breadcrumb: bc(3)},
			other: netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: otherDataset(), Breadcrumb: bc(3)},
			make: func(t *testing.T) *netcommUnderTest {
				t.Helper()
				u := &netcommUnderTest{radio: newNetcommRadio(), clk: clocktest.New(time.Unix(0, 0))}
				n, err := NewThreadNetworkCommissioning(context.Background(), ThreadNetworkCommissioningConfig{Version: versiontest.Profile(), BorderRouter: u.radio, ConnectMaxTimeSeconds: 2, Clock: u.clk})
				if err != nil {
					t.Fatal(err)
				}
				n.AttachFailSafe(u.failSafe, u.crumb)
				u.netcommServer = n
				u.heard = threadChangeListener(t, n)
				return u
			},
		},
	}
}

func netcommPASE() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
}

// refusedWith is [netcommUnderTest.call]'s word for a refusal with s.
func refusedWith(s contract.Status) string { return fmt.Sprintf("refused 0x%02X", uint8(s)) }

// call invokes cmd and answers it in one word: the IM status of a refusal,
// the networking status of a response, or "nothing".
func (u *netcommUnderTest) call(t *testing.T, cmd datatype.CommandID, fields any) string {
	t.Helper()
	resp, err := u.MatterInvoke(netcommPASE(), cmd, fields)
	if errors.Is(err, im.ErrUnsupportedCommand) {
		return "unsupported command"
	}
	if err != nil {
		return refusedWith(wifiStatusOf(t, err))
	}
	switch r := resp.(type) {
	case netcommdef.NetworkConfigResponse:
		return fmt.Sprintf("status %d", r.NetworkingStatus)
	case netcommdef.ConnectNetworkResponse:
		return fmt.Sprintf("status %d", r.NetworkingStatus)
	case netcommdef.ScanNetworksResponse:
		return fmt.Sprintf("status %d", r.NetworkingStatus)
	case im.NoResponse:
		return "nothing"
	}
	t.Fatalf("answer %T", resp)
	return ""
}

// last is LastNetworkingStatus, LastNetworkID and LastConnectErrorValue.
func (u *netcommUnderTest) last(t *testing.T) string {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	status, _ := u.MatterRead(ctx, netcommAttrLastNetworkingStatus)
	v, _ := u.MatterRead(ctx, netcommAttrLastNetworkID)
	id, _ := v.([]byte)
	code, _ := u.MatterRead(ctx, netcommAttrLastConnectErrorValue)
	return fmt.Sprintf("%v %x %v", status, id, code)
}

// TestNetcommCommandStatusOrder holds, command by command and for both
// servers, which check answers first when several fail, and whether the
// command writes the Breadcrumb.
func TestNetcommCommandStatusOrder(t *testing.T) {
	t.Parallel()
	var (
		invalid    = refusedWith(contract.StatusInvalidCommand)
		busy       = refusedWith(contract.StatusBusy)
		constraint = refusedWith(contract.StatusConstraintError)
		noFailSafe = refusedWith(contract.StatusFailsafeRequired)
	)
	const (
		success    = "status 0"
		outOfRange = "status 1"
		tooMany    = "status 2"
		notFound   = "status 3"
	)
	long := bytes.Repeat([]byte{1}, 33)
	for _, f := range netcommFlavors() {
		badNetwork := constraint
		if f.name == "Thread" {
			badNetwork = outOfRange
		}
		for _, tc := range []struct {
			name string
			// armed, staged: the state the command meets.
			armed, staged bool
			cmd           datatype.CommandID
			fields        any
			want          string
			crumb         bool
		}{
			{"scan, wrong fields", false, false, netcommdef.CmdScanNetworks, 1, invalid, false},
			{"scan without a fail-safe", false, false, netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{Breadcrumb: bc(3)}, success, true},
			{"add, wrong fields without a fail-safe", false, false, f.add, 1, invalid, false},
			{"add, a bad network without a fail-safe", false, false, f.add, f.bad, noFailSafe, false},
			{"add, a bad network", true, false, f.add, f.bad, badNetwork, false},
			{"add, a bad network over a full list", true, true, f.add, f.bad, badNetwork, false},
			{"add over a full list without a fail-safe", false, true, f.add, f.other, noFailSafe, false},
			{"add over a full list", true, true, f.add, f.other, tooMany, false},
			{"add", true, false, f.add, f.good, success, true},
			{"add again", true, true, f.add, f.good, success, true},
			{"remove, wrong fields without a fail-safe", false, false, netcommdef.CmdRemoveNetwork, 1, invalid, false},
			{"remove an unknown one without a fail-safe", false, false, netcommdef.CmdRemoveNetwork, netcommdef.RemoveNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, noFailSafe, false},
			{"remove an unknown one", true, false, netcommdef.CmdRemoveNetwork, netcommdef.RemoveNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, notFound, false},
			{"remove an overlong id", true, false, netcommdef.CmdRemoveNetwork, netcommdef.RemoveNetworkRequest{NetworkId: long, Breadcrumb: bc(3)}, notFound, false},
			{"remove", true, true, netcommdef.CmdRemoveNetwork, netcommdef.RemoveNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, success, true},
			{"connect, wrong fields without a fail-safe", false, false, netcommdef.CmdConnectNetwork, 1, invalid, false},
			{"connect an overlong id without a fail-safe", false, false, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: long, Breadcrumb: bc(3)}, constraint, false},
			{"connect an unknown one without a fail-safe", false, false, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, noFailSafe, false},
			{"connect an unknown one", true, false, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, notFound, false},
			{"connect", true, true, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, success, true},
			{"reorder, wrong fields", false, false, netcommdef.CmdReorderNetwork, 1, invalid, false},
			{"reorder an unknown one to a bad index", false, false, netcommdef.CmdReorderNetwork, netcommdef.ReorderNetworkRequest{NetworkId: f.id, NetworkIndex: 1, Breadcrumb: bc(3)}, notFound, false},
			{"reorder to a bad index without a fail-safe", false, true, netcommdef.CmdReorderNetwork, netcommdef.ReorderNetworkRequest{NetworkId: f.id, NetworkIndex: 1, Breadcrumb: bc(3)}, outOfRange, false},
			{"reorder without a fail-safe", false, true, netcommdef.CmdReorderNetwork, netcommdef.ReorderNetworkRequest{NetworkId: f.id, Breadcrumb: bc(3)}, success, true},
			{"an unknown command", false, false, 0x7F, nil, "unsupported command", false},
		} {
			t.Run(f.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				u := f.make(t)
				if tc.staged {
					u.arm(true)
					if got := u.call(t, f.add, f.good); got != success {
						t.Fatalf("stage the network: %s", got)
					}
				}
				u.arm(tc.armed)
				u.crumbs = nil
				if got := u.call(t, tc.cmd, tc.fields); got != tc.want {
					t.Errorf("answered %s, want %s", got, tc.want)
				}
				if got := slices.Equal(u.crumbs, []uint64{3}); got != tc.crumb {
					t.Errorf("Breadcrumb written %v, want it written: %t", u.crumbs, tc.crumb)
				}
			})
		}
		// While one command holds the driver, every other is Busy before
		// anything of it is looked at.
		t.Run(f.name+"/busy", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				u := f.make(t)
				u.arm(true)
				if got := u.call(t, f.add, f.good); got != success {
					t.Fatalf("stage the network: %s", got)
				}
				u.radio.setHold(true, false)
				done := make(chan string, 1)
				go func() {
					done <- u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id})
				}()
				<-u.radio.entered
				u.arm(false)
				for _, cmd := range []datatype.CommandID{netcommdef.CmdScanNetworks, f.add, netcommdef.CmdRemoveNetwork, netcommdef.CmdConnectNetwork, netcommdef.CmdReorderNetwork, 0x7F} {
					if got := u.call(t, cmd, 1); got != busy {
						t.Errorf("command 0x%02X while a connect runs: %s, want %s", cmd, got, busy)
					}
				}
				close(u.radio.release)
				if got := <-done; got != success {
					t.Errorf("the connect answered %s", got)
				}
			})
		})
	}
}

// TestNetcommExpiryReportedAttributes: both servers name the same to their
// subscribers when the fail-safe expires — Networks, which the revert may
// have moved, and of the rest only what it did move.
func TestNetcommExpiryReportedAttributes(t *testing.T) {
	t.Parallel()
	last := []datatype.AttributeID{netcommAttrLastNetworkingStatus, netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue}
	networks := []datatype.AttributeID{netcommAttrNetworks}
	all := slices.Concat(networks, last)
	flavors := netcommFlavors()
	wifi, threadNet := flavors[0], flavors[1]
	scan := func(t *testing.T, u *netcommUnderTest, _ netcommFlavor) {
		t.Helper()
		u.call(t, netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{})
	}
	add := func(t *testing.T, u *netcommUnderTest, f netcommFlavor) {
		t.Helper()
		u.call(t, f.add, f.good)
	}
	connect := func(t *testing.T, u *netcommUnderTest, f netcommFlavor) {
		t.Helper()
		add(t, u, f)
		u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id})
	}
	commit := func(t *testing.T, u *netcommUnderTest, f netcommFlavor) {
		t.Helper()
		connect(t, u, f)
		u.OnCommissioningComplete(context.Background(), 1)
	}
	for _, tc := range []struct {
		name   string
		f      netcommFlavor
		before func(t *testing.T, u *netcommUnderTest, f netcommFlavor)
		want   []datatype.AttributeID
		// after is the last networking status, id and error it leaves.
		after string
	}{
		{"nothing done", wifi, nil, networks, "<nil>  <nil>"},
		{"nothing done", threadNet, nil, networks, "<nil>  <nil>"},
		{"a scan", wifi, scan, all, "<nil>  <nil>"},
		{"a scan", threadNet, scan, all, "<nil>  <nil>"},
		{"a network added", wifi, add, networks, "<nil>  <nil>"},
		{"a network added", threadNet, add, networks, "<nil>  <nil>"},
		{"a network joined", wifi, connect, all, "<nil>  <nil>"},
		{"a network joined", threadNet, connect, append(slices.Clone(all), netcommAttrInterfaceEnabled), "<nil>  <nil>"},
		{"nothing done over a committed network", wifi, commit, networks, "0 6c6162 <nil>"},
		{"nothing done over a committed network", threadNet, commit, networks, "0 deaa00beef00caef <nil>"},
	} {
		t.Run(tc.f.name+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			u := tc.f.make(t)
			u.arm(true)
			if tc.before != nil {
				tc.before(t, u, tc.f)
			}
			u.arm(false)
			u.heard.take()
			version := u.MatterDataVersion()
			u.OnFailSafeExpired(context.Background(), 0)
			if got := u.heard.take(); !slices.Equal(got, tc.want) {
				t.Errorf("reported %v, want %v", got, tc.want)
			}
			if got := u.last(t); got != tc.after {
				t.Errorf("the last networking status, id and error read %q, want %q", got, tc.after)
			}
			// The link the border router reports after its revert is a change
			// of its own.
			advances := datatype.DataVersion(1)
			if slices.Contains(tc.want, netcommAttrInterfaceEnabled) {
				advances = 2
			}
			if got := u.MatterDataVersion(); got != version+advances {
				t.Errorf("DataVersion moved by %d, want %d", got-version, advances)
			}
		})
	}
}

// TestNetcommConnectAbandonedAnswersNothing holds, for both servers, that a
// ConnectNetwork the fail-safe's expiry overtakes answers nothing, moves no
// attribute and writes no Breadcrumb — whether the driver heard the end of
// its context or came back later.
func TestNetcommConnectAbandonedAnswersNothing(t *testing.T) {
	t.Parallel()
	for _, f := range netcommFlavors() {
		for _, deaf := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deaf=%t", f.name, deaf), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					u := f.make(t)
					u.arm(true)
					u.call(t, f.add, f.good)
					u.radio.setHold(true, deaf)
					done := make(chan string, 1)
					go func() {
						done <- u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id, Breadcrumb: bc(9)})
					}()
					<-u.radio.entered
					u.arm(false)
					u.OnFailSafeExpired(context.Background(), 0)
					if deaf {
						synctest.Wait()
						select {
						case got := <-done:
							t.Errorf("answered %s before the driver returned", got)
						default:
						}
						if got := u.call(t, netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{}); got != refusedWith(contract.StatusBusy) {
							t.Errorf("a scan before the driver returned: %s, want it Busy", got)
						}
						close(u.radio.release)
					}
					if got := <-done; got != "nothing" {
						t.Errorf("answered %s, want nothing", got)
					}
					if got := u.last(t); got != "<nil>  <nil>" {
						t.Errorf("the abandoned connect left %q", got)
					}
					if slices.Contains(u.crumbs, 9) {
						t.Errorf("the abandoned connect wrote its Breadcrumb: %v", u.crumbs)
					}
				})
			})
		}
	}
}

// TestNetcommConnectBounded: a driver that does not answer holds a
// ConnectNetwork for the ConnectMaxTimeSeconds the server advertises and no
// longer — it then fails, and the next command has its turn. The staged
// network stays for another try; the fail-safe is what reverts it.
func TestNetcommConnectBounded(t *testing.T) {
	t.Parallel()
	for _, f := range netcommFlavors() {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				u := f.make(t)
				u.arm(true)
				u.call(t, f.add, f.good)
				u.radio.setHold(true, false)
				done := make(chan string, 1)
				go func() {
					done <- u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id, Breadcrumb: bc(9)})
				}()
				<-u.radio.entered
				u.clk.Advance(2*time.Second - time.Nanosecond)
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatalf("answered %s before ConnectMaxTimeSeconds", got)
				default:
				}
				u.clk.Advance(time.Nanosecond)
				synctest.Wait()
				select {
				case got := <-done:
					if got == "status 0" || got == "nothing" {
						t.Errorf("answered %s, want a failed join", got)
					}
				default:
					u.OnFailSafeExpired(context.Background(), 0) // ends it
					t.Fatal("not answered after ConnectMaxTimeSeconds")
				}
				if slices.Contains(u.crumbs, 9) {
					t.Error("the failed connect wrote its Breadcrumb")
				}
				u.radio.setHold(false, false)
				if got := u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id}); got != "status 0" {
					t.Errorf("another try answered %s", got)
				}
			})
		})
	}
}
