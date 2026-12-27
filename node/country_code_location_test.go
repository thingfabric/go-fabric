// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
)

// nodeLocation is the Location the device's node serves.
func nodeLocation(t *testing.T, d *fabrictest.Device) string {
	t.Helper()
	v, err := d.Node().ReadAttribute(parityCtx(t), 0, basicinfo.ClusterID, basicinfo.AttrLocation)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := v.Value.(tlv.BoundedString)
	if !ok {
		t.Fatalf("Location reads as %T", v.Value)
	}
	return s.Value
}

// wifiPair is an uncommissioned Wi-Fi device: the commissioner sends
// SetRegulatoryConfig to a device with a radio.
func wifiPair(site *fabrictest.Site, configure func(cfg *node.Config)) *fabrictest.Pair {
	return site.UncommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: acceptingWiFi{}}
		if configure != nil {
			configure(cfg)
		}
	}}})
}

func withCountry(code string) fabrictest.CommissionOptions {
	return fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.WiFiNetwork = &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"}
		o.RegulatoryCountryCode = code
	}}
}

// TestCommissionersCountryCodeLastsWithTheCommissioning: the country code a
// commissioner sends is the node's Location, over a restart, and goes with
// the last fabric.
func TestCommissionersCountryCodeLastsWithTheCommissioning(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	u := wifiPair(site, nil)
	ctx := parityCtx(t)
	p, err := u.Controller.Commission(ctx, u.Device, withCountry("NL"))
	if err != nil {
		t.Fatal(err)
	}
	if got := nodeLocation(t, p.Device); got != "NL" {
		t.Fatalf("Location %q after the commissioning, want NL", got)
	}
	if err := p.Device.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nodeLocation(t, p.Device); got != "NL" {
		t.Fatalf("Location %q after a restart, want NL", got)
	}
	removeOnlyFabric(t, p.Device)
	if err := site.Eventually(ctx, "the Location to go with the last fabric", func() bool { return nodeLocation(t, p.Device) == "XX" }); err != nil {
		t.Fatalf("Location %q: %v", nodeLocation(t, p.Device), err)
	}
}

// removeOnlyFabric removes the one fabric of the device's node.
func removeOnlyFabric(t *testing.T, d *fabrictest.Device) {
	t.Helper()
	ctx := parityCtx(t)
	infos, err := d.Node().FabricInfos(ctx)
	if err != nil || len(infos) != 1 {
		t.Fatalf("fabrics %+v, %v", infos, err)
	}
	if err := d.Node().Root().OperationalCredentials.RemoveFabric(ctx, infos[0].FabricIndex); err != nil {
		t.Fatal(err)
	}
}

// expireWithCountry sends the device code in a commissioning whose fail-safe
// ends before CommissioningComplete.
func expireWithCountry(t *testing.T, site *fabrictest.Site, p *fabrictest.Pair, code string) {
	t.Helper()
	ctx := parityCtx(t)
	for _, req := range []spec.RequestPayload{
		gencomm.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 1},
		gencomm.SetRegulatoryConfigRequest{NewRegulatoryConfig: gencomm.RegulatoryLocationTypeOutdoor, CountryCode: code, Breadcrumb: 2},
		gencomm.ArmFailSafeRequest{},
	} {
		if _, err := fabrictest.Invoke(ctx, p, 0, req); err != nil {
			t.Fatal(err)
		}
	}
	gc := p.Device.Node().Root().GeneralCommissioning
	if err := site.Eventually(ctx, "the rollback", func() bool {
		v, _ := gc.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), gencomm.AttrBreadcrumb)
		return !gc.FailSafeArmed() && v == uint64(0)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestCountryCodeGoesWithAStopBeforeIdle: a node that stops between the removal
// of its last fabric and the moment it is idle returns the Location when it
// starts, once; a code set after that in a commissioning that fails stays, over
// a restart too.
func TestCountryCodeGoesWithAStopBeforeIdle(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	u := wifiPair(site, nil)
	ctx := parityCtx(t)
	p, err := u.Controller.Commission(ctx, u.Device, withCountry("NL"))
	if err != nil {
		t.Fatal(err)
	}
	// An armed fail-safe keeps the node from being idle.
	if err := node.FailSafeOf(p.Device.Node().Root()).ArmFailSafeFor(ctx, 60, 0); err != nil {
		t.Fatal(err)
	}
	removeOnlyFabric(t, p.Device)
	if got := nodeLocation(t, p.Device); got != "NL" {
		t.Fatalf("Location %q before the node is idle, want NL", got)
	}
	if err := p.Device.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nodeLocation(t, p.Device); got != "XX" {
		t.Fatalf("Location %q after the restart, want XX", got)
	}
	again, err := u.Controller.PASE(ctx, p.Device)
	if err != nil {
		t.Fatal(err)
	}
	expireWithCountry(t, site, again, "DE")
	if err := p.Device.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nodeLocation(t, p.Device); got != "DE" {
		t.Fatalf("Location %q after a failed commissioning and a restart, want DE", got)
	}
}

// TestCountryCodeStaysWhenTheFailSafeExpires: the rollback of a
// commissioning that did not complete leaves the Location, as matter.js's
// restores the networks, the fabric and the Breadcrumb alone
// (packages/protocol/src/common/FailsafeContext.ts:301-318 at 2fc8945be:
// restoreNetworkState, restoreFabric, restoreBreadcrumb). A restart leaves it
// too: no fabric is not yet a fabric that went.
func TestCountryCodeStaysWhenTheFailSafeExpires(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	u := wifiPair(site, nil)
	ctx := parityCtx(t)
	p, err := u.Controller.PASE(ctx, u.Device)
	if err != nil {
		t.Fatal(err)
	}
	expireWithCountry(t, site, p, "NL")
	if got := nodeLocation(t, p.Device); got != "NL" {
		t.Fatalf("Location %q after the fail-safe, want NL", got)
	}
	if err := p.Device.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nodeLocation(t, p.Device); got != "NL" {
		t.Fatalf("Location %q after a restart, want NL", got)
	}
}

// TestCountryCodeOptionsReachTheServer: a node that takes no code, or not
// this one, keeps its Location; the commissioner goes on with "XX".
func TestCountryCodeOptionsReachTheServer(t *testing.T) {
	t.Parallel()
	for name, configure := range map[string]func(cfg *node.Config){
		"RefuseCountryCodeChange": func(cfg *node.Config) { cfg.Commissioning.RefuseCountryCodeChange = true },
		"CountryCodeWhitelist":    func(cfg *node.Config) { cfg.Commissioning.CountryCodeWhitelist = []string{"DE"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := wifiPair(quietSite(t), configure)
			p, err := u.Controller.Commission(parityCtx(t), u.Device, withCountry("NL"))
			if err != nil {
				t.Fatal(err)
			}
			if got := nodeLocation(t, p.Device); got != "XX" {
				t.Errorf("Location %q, want XX", got)
			}
		})
	}
}

// TestCountryCodeWhitelistIsValidated: a code of another length than two
// fails the configuration.
func TestCountryCodeWhitelistIsValidated(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Commissioning.CountryCodeWhitelist = []string{"DE"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DE: %v", err)
	}
	cfg.Commissioning.CountryCodeWhitelist = []string{"DEU"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("DEU was accepted")
	}
}
