// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// stuckRadio is a radio, or a border router, whose every call takes until its
// context ends.
type stuckRadio struct {
	*linkDriver
	entered chan struct{}
}

func (r stuckRadio) wait(ctx context.Context) {
	r.entered <- struct{}{}
	<-ctx.Done()
}

func (r stuckRadio) ConnectNetwork(ctx context.Context, _, _ []byte) (status uint8, debugText string, errorValue int32) {
	r.wait(ctx)
	return uint8(netcommdef.NetworkCommissioningStatusUnknownError), "", 0
}

func (r stuckRadio) ScanNetworks(ctx context.Context, _ []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	r.wait(ctx)
	return uint8(netcommdef.NetworkCommissioningStatusUnknownError), "", nil
}

func (r stuckRadio) DisconnectNetwork(ctx context.Context) error {
	r.wait(ctx)
	return ctx.Err()
}

type stuckBorderRouter struct {
	*simBorderRouter
	stuckRadio
}

func (r stuckBorderRouter) SetActiveDataset(ctx context.Context, _ []byte) error {
	r.wait(ctx)
	return ctx.Err()
}

// TestHostCallsAreBoundedOnTheConfiguredClock: each call to the host's radio,
// approver and commissioner is given up when the server's clock has moved its
// bound on, however long the machine's clock runs meanwhile.
func TestHostCallsAreBoundedOnTheConfiguredClock(t *testing.T) {
	t.Parallel()
	armed := func() (datatype.FabricIndex, bool) { return 0, true }
	invoke := func(t *testing.T, s contract.ClusterServer, cmd datatype.CommandID, fields any) {
		t.Helper()
		if _, err := s.MatterInvoke(netcommPASE(), cmd, fields); err != nil {
			t.Errorf("command 0x%02X: %v", cmd, err)
		}
	}
	wifi := func(t *testing.T, clk *clocktest.Fake, r stuckRadio) *WiFiNetworkCommissioning {
		t.Helper()
		w, err := newAttachedWiFi(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: r, Clock: clk, ScanMaxTimeSeconds: 5, ConnectMaxTimeSeconds: 5}, armed, nil)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	for name, begin := range map[string]func(t *testing.T, clk *clocktest.Fake, r stuckRadio) (call func()){
		"Wi-Fi scan": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			w := wifi(t, clk, r)
			return func() { invoke(t, w, netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{}) }
		},
		"Wi-Fi connect": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			w := wifi(t, clk, r)
			invoke(t, w, netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("home"), Credentials: []byte("secret12")})
			return func() {
				invoke(t, w, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: []byte("home")})
			}
		},
		"Wi-Fi rejoin": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			w := wifi(t, clk, r)
			return func() { w.joinCommitted(t.Context(), wifiNetwork{ssid: []byte("home")}) }
		},
		"Wi-Fi disconnect": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			return wifi(t, clk, r).disconnect
		},
		"Thread connect": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			n, err := NewThreadNetworkCommissioning(t.Context(), ThreadNetworkCommissioningConfig{
				Version:      versiontest.Profile(),
				BorderRouter: stuckBorderRouter{&simBorderRouter{enabled: true}, r}, ConnectMaxTimeSeconds: 5, Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			n.AttachFailSafe(armed, func(uint64) {})
			invoke(t, n, netcommdef.CmdAddOrUpdateThreadNetwork, netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: threadDataset})
			return func() {
				invoke(t, n, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: threadExtPANID})
			}
		},
		"approval": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			h := newCCHarness(t, func(c *CommissionerControlConfig) {
				c.Clock, c.ApprovalTimeout = clk, 5*time.Second
				c.Approver = approverFunc(func(ctx context.Context, _ CommissioningApprovalRequest) (bool, error) {
					r.wait(ctx)
					return false, ctx.Err()
				})
			})
			return func() {
				if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
					t.Error(err)
				}
				<-h.events.ch // next has a bound of its own
				if got := h.events.got[0].StatusCode; got != contract.StatusTimeout {
					t.Errorf("the approval's result is %v", got)
				}
			}
		},
		"commissioning": func(t *testing.T, clk *clocktest.Fake, r stuckRadio) func() {
			t.Helper()
			h := newCCHarness(t, func(c *CommissionerControlConfig) {
				c.Clock = clk
				c.Commissioner = reverseCommissionerFunc(func(ctx context.Context, _ ReverseCommissioning) error {
					r.wait(ctx)
					return ctx.Err()
				})
			})
			ctx, release := h.c.detach(t.Context())
			h.c.wg.Add(1)
			return func() { h.c.commission(ctx, release, 0, ReverseCommissioning{CommissioningTimeout: 5 * time.Second}) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				clk := clocktest.New(time.Unix(1_700_000_000, 0))
				r := stuckRadio{newLinkDriver("home"), make(chan struct{}, 1)}
				call := begin(t, clk, r)
				done := make(chan struct{})
				go func() {
					defer close(done)
					call()
				}()
				<-r.entered
				time.Sleep(time.Hour)
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("the call was given up with the clock standing")
				default:
				}
				clk.Advance(5 * time.Second)
				<-done
			})
		})
	}
}
