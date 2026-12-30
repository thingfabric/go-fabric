// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/surface"
)

// mdnsTestConfig is the smallest configuration New accepts, on its own
// SQLite file, never started.
func mdnsTestConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Surface:            surface.Policies{Version: surface.Matter16},
		Network:            Network{Listen: "127.0.0.1:0", PreferIPv4: true},
		Commissioning:      Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation:   BasicInformation{NodeLabel: "mdns test", SerialNumber: "MDNS-1"},
		Store:              StorePath{Path: filepath.Join(t.TempDir(), "mdns.db")},
		Logger:             slog.New(slog.DiscardHandler),
	}
}

func newMDNSTestNode(t *testing.T, cfg Config) *Node {
	t.Helper()
	n, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	return n
}

// TestDefaultAdvertiser: Network.MDNS as MDNSResponder is the node's mDNS
// responder, as MDNSOff a Noop; the advertiser of an MDNSAdvertiser stays
// the host's. The nodes are never started: nothing is published.
func TestDefaultAdvertiser(t *testing.T) {
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	n := newMDNSTestNode(t, cfg)
	if _, ok := n.advertiser.(*mdns.Noop); !ok || !n.ownsAdvertiser {
		t.Fatalf("MDNSOff: advertiser %T, want the node's *mdns.Noop", n.advertiser)
	}
	if n.MDNSEnabled() || n.DiagnoseMDNS() != nil || len(n.MDNSServices()) != 0 {
		t.Fatal("a Noop advertiser reads as advertising")
	}

	cfg = mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSResponder{HostName: "bs-host"}
	n = newMDNSTestNode(t, cfg)
	r, ok := n.advertiser.(*mdns.Responder)
	if !ok || !n.ownsAdvertiser || r.HostName != "bs-host" {
		t.Fatalf("MDNSResponder: advertiser %T, want the node's *mdns.Responder with the host name", n.advertiser)
	}
	if !n.MDNSEnabled() {
		t.Fatal("the responder reads as not advertising")
	}
	// Unstarted, it publishes nothing, which the diagnosis reports.
	if f := n.DiagnoseMDNS(); len(f) == 0 || f[0].Code != "no_services" {
		t.Fatalf("DiagnoseMDNS before Start = %+v, want no_services", f)
	}

	host := mdns.NewNoop()
	cfg = mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSAdvertiser{Advertiser: host}
	n = newMDNSTestNode(t, cfg)
	if n.advertiser != mdns.Advertiser(host) || n.ownsAdvertiser {
		t.Fatal("the host's advertiser was replaced")
	}
}

// connectedAdvertiser records the ServiceConnected calls.
type connectedAdvertiser struct {
	*mdns.Noop
	mu        sync.Mutex
	connected []string
}

func (a *connectedAdvertiser) ServiceConnected(instance, serviceType string) {
	a.mu.Lock()
	a.connected = append(a.connected, instance+"|"+serviceType)
	a.mu.Unlock()
}

// TestOperationalConnectedEndsTheBroadcast: a CASE session on a fabric
// tells the advertiser that fabric's operational service is connected
// (matter.js DeviceAdvertiser.ts:121-136); a session without a loaded
// identity, or a PASE session's fabric index 0, tells it nothing.
func TestOperationalConnectedEndsTheBroadcast(t *testing.T) {
	adv := &connectedAdvertiser{Noop: mdns.NewNoop()}
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSAdvertiser{Advertiser: adv}
	n := newMDNSTestNode(t, cfg)
	n.caseIDs.mu.Lock()
	n.caseIDs.byIdx[3] = &caseFabric{identity: &sigma.Identity{CompressedFabricID: [8]byte{0, 0, 0, 0, 0, 0, 0, 0x18}, NodeID: 1}}
	n.caseIDs.mu.Unlock()
	n.operationalConnected(0)
	n.operationalConnected(2)
	n.operationalConnected(3)
	adv.mu.Lock()
	defer adv.mu.Unlock()
	if want := []string{"0000000000000018-0000000000000001|_matter._tcp"}; !slices.Equal(adv.connected, want) {
		t.Errorf("ServiceConnected calls %v, want %v", adv.connected, want)
	}
}

// failedAdvertiser is a host's advertiser that publishes and whose
// network path stopped for good.
type failedAdvertiser struct {
	*mdns.Noop
	err error
}

func (a *failedAdvertiser) Enabled() bool { return true }
func (a *failedAdvertiser) Err() error    { return a.err }

// TestDiagnoseMDNSReportsAFailedAdvertiser: the terminal failure of the
// advertiser's network path (mdns.Advertiser.Err) reaches the node's
// owner as the first finding of DiagnoseMDNS.
func TestDiagnoseMDNSReportsAFailedAdvertiser(t *testing.T) {
	adv := &failedAdvertiser{Noop: mdns.NewNoop(), err: fmt.Errorf("%w (v4): recvmsg: broken", mdns.ErrReceiveStopped)}
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSAdvertiser{Advertiser: adv}
	n := newMDNSTestNode(t, cfg)
	f := n.DiagnoseMDNS()
	if len(f) == 0 || f[0].Code != mdns.CodeAdvertiserFailed || f[0].Severity != mdns.SeverityError {
		t.Fatalf("DiagnoseMDNS = %+v, want %s first", f, mdns.CodeAdvertiserFailed)
	}
	adv.err = nil
	if f := n.DiagnoseMDNS(); len(f) > 0 && f[0].Code == mdns.CodeAdvertiserFailed {
		t.Fatalf("DiagnoseMDNS = %+v on a serving advertiser, want no %s", f, mdns.CodeAdvertiserFailed)
	}
}
