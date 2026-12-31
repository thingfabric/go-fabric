// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package esphome_test

import (
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"

	"thingfabric.dev/go-fabric/ble/esphome"
	"thingfabric.dev/go-fabric/ble/esphome/esphometest"
	"thingfabric.dev/go-fabric/ble/esphome/internal/wire"
)

// TestKeyedProxyJoinsAfterAnotherAnswered: a keyed proxy whose name was first
// announced with the address of a device that does not hold its key joins once
// it is reached itself, under the same name and config_hash. The refusals in
// between are logged once.
func TestKeyedProxyJoinsAfterAnotherAnswered(t *testing.T) {
	const mac = "AABBCCDDEE61"
	at := func(p *esphometest.Proxy) netip.AddrPort { return netip.MustParseAddrPort(p.Addr()) }
	for name, tc := range map[string]struct {
		other esphometest.Options
		first func(other, dev netip.AddrPort) discovery.Instance
		// both is that the first record already has the device's address.
		both, plaintext bool
	}{
		"plaintext": {
			first: func(other, _ netip.AddrPort) discovery.Instance { return instanceAt("hall-proxy", mac, other) },
		},
		"another key": {
			other: esphometest.Options{Key: base64Key(9)},
			first: func(other, _ netip.AddrPort) discovery.Instance { return instanceAt("hall-proxy", mac, other) },
		},
		"both addresses": {
			both: true,
			first: func(other, dev netip.AddrPort) discovery.Instance {
				in := instanceAt("hall-proxy", mac, other)
				in.Addresses = append(in.Addresses, discovery.Address{IP: dev.Addr(), Port: dev.Port()})
				return in
			},
		},
		"a record without the mac": {first: recordWithoutMAC},
		"a record without the mac, plaintext allowed": {
			other: esphometest.Options{FeatureFlags: wire.FeaturePassiveScan}, plaintext: true, first: recordWithoutMAC,
		},
	} {
		t.Run(name, func(t *testing.T) {
			given := fake(t, esphometest.Options{Name: "given", MAC: "AABBCCDDEE60"})
			other := fake(t, tc.other)
			dev := fake(t, esphometest.Options{Name: "hall-proxy", MAC: mac, Key: testKey})
			inner := &swapListBrowserA8{}
			inner.set(tc.first(at(other), at(dev)))
			b := paced(inner)
			log := &capture{}
			central(t, esphome.Options{Logger: slog.New(log), Discover: &esphome.DiscoverOptions{
				Browser: b, Keys: esphome.Keys{mac: testKey}, AllowPlaintext: tc.plaintext, Rescan: 20 * time.Millisecond, Timeout: 5 * time.Millisecond,
			}}, esphome.Proxy{Addr: given.Addr(), Name: "given"})
			if !tc.both {
				if !b.until(t.Context(), func() bool { return b.n.Load() >= 4 }) {
					t.Fatal("no further browse")
				}
				if n := log.count("ble.esphome.proxy_skipped"); n != 1 {
					t.Errorf("%d proxy_skipped lines for one refusal over three browses", n)
				}
				inner.set(instanceAt("hall-proxy", mac, at(dev)))
			}
			eventually(t, "the device joined", func() bool { return dev.Clients() == 1 })
		})
	}
}

func recordWithoutMAC(other, _ netip.AddrPort) discovery.Instance {
	in := instanceAt("hall-proxy", "", other)
	in.Parameters = nil
	return in
}

// TestProxyWithoutFeaturesIsDialledOnce: what a device states on the keyed
// connection holds until its configuration changes.
func TestProxyWithoutFeaturesIsDialledOnce(t *testing.T) {
	given := fake(t, esphometest.Options{Name: "given", MAC: "AABBCCDDEE62"})
	dev := fake(t, esphometest.Options{Name: "passive", MAC: "AABBCCDDEE63", Key: testKey, FeatureFlags: wire.FeaturePassiveScan})
	b := paced(listBrowser{instanceAt("passive", "AABBCCDDEE63", netip.MustParseAddrPort(dev.Addr()))})
	dials := &dialLog{}
	central(t, esphome.Options{Dial: dials.dial, Discover: &esphome.DiscoverOptions{
		Browser: b, Keys: esphome.Keys{"passive": testKey}, Rescan: 20 * time.Millisecond, Timeout: 5 * time.Millisecond,
	}}, esphome.Proxy{Addr: given.Addr(), Name: "given"})
	if !b.until(t.Context(), func() bool { return b.n.Load() >= 4 }) {
		t.Fatal("no further browse")
	}
	if n := dials.count(dev.Addr()); n != 1 {
		t.Errorf("dialled %d times over three browses, want once", n)
	}
}

func (d *dialLog) count(addr string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, a := range d.addrs {
		if a == addr {
			n++
		}
	}
	return n
}
