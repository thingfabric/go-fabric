// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

// secondPasscode is the passcode of the second device of twoDevices; the
// first has the site's default.
const secondPasscode uint32 = 34567890

// acceptTestAttestation pairs the site's devices, whose attestation is the
// module's test one.
var acceptTestAttestation = attestation.Policy{On: attestation.Accept}

// twoDevices is a site with two devices of one discriminator and different
// passcodes. The second announces itself while the first attempt of a
// pairing starts: progress, the pairing's Progress hook, waits then until
// the controller has seen it, so the first device is always tried first.
func twoDevices(t *testing.T) (site *fabrictest.Site, first, second *fabrictest.Device, c *controller.Controller, progress func(context.Context, controller.PairingStep)) {
	t.Helper()
	site, first, c = siteController(t, fabrictest.Topology{}, nil)
	second = site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) { cfg.Commissioning.Passcode = secondPasscode }})
	if first.Discriminator() != second.Discriminator() || first.Passcode() == second.Passcode() {
		t.Fatalf("the devices' discriminators %d, %d and passcodes", first.Discriminator(), second.Discriminator())
	}
	adv := fabrictestseam.DeviceOf(second).Advertiser()
	services := adv.Active()
	if len(services) != 1 {
		t.Fatalf("the second device publishes %+v, want its commissionable service", services)
	}
	if err := adv.Withdraw(t.Context(), services[0].InstanceName, services[0].ServiceType); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	return site, first, second, c, func(ctx context.Context, st controller.PairingStep) {
		if st.Name != commissioner.StepPASE || st.Phase != controller.PairingStarted {
			return
		}
		once.Do(func() {
			if err := adv.Publish(ctx, services[0], mdns.EventStartup); err != nil {
				t.Error(err)
			}
			found, err := c.DiscoverWith(ctx, discovery.ByInstanceID(services[0].InstanceName), 5*time.Second, controller.DiscoverOptions{First: true})
			if err != nil || len(found) != 1 {
				t.Errorf("the second device's announcement: %+v, %v", found, err)
			}
		})
	}
}

// pairTarget runs one Pair of target on the site.
func pairTarget(t *testing.T, site *fabrictest.Site, c *controller.Controller, target controller.PairTarget, opts controller.PairOptions) (*client.Node, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var n *client.Node
	var err error
	if rerr := site.Run(ctx, func(ctx context.Context) error {
		n, err = c.Pair(ctx, target, opts)
		return nil
	}); rerr != nil {
		t.Fatalf("Pair did not return: %v", rerr)
	}
	return n, err
}

// fabricsOn is how many fabrics dev holds.
func fabricsOn(t *testing.T, dev *fabrictest.Device) int {
	t.Helper()
	infos, err := dev.Node().FabricInfos(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(infos)
}

// lastPairing is the report of the latest pairing.
func lastPairing(t *testing.T, c *controller.Controller) *diagreport.Report {
	t.Helper()
	sums := c.DiagnosticReports(diagreport.KindPairing)
	if len(sums) == 0 {
		t.Fatal("no pairing report")
	}
	r, ok := c.DiagnosticReport(sums[0].ID)
	if !ok {
		t.Fatalf("report %s not kept", sums[0].ID)
	}
	return r
}

// TestPairFindsTheDeviceOfThePasscode (go-fabric#866): two devices share a
// discriminator, and the one that has another passcode is found first. It
// refuses the passcode, and the search that found it goes on to the device
// that takes it — by an identifier and the passcode as by the pairing code.
func TestPairFindsTheDeviceOfThePasscode(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]func(*testing.T, *fabrictest.Device) controller.PairTarget{
		"ByPasscode": func(_ *testing.T, dev *fabrictest.Device) controller.PairTarget {
			return controller.ByPasscode(discovery.ByLongDiscriminator(dev.Discriminator()), dev.Passcode())
		},
		"ByCode": func(t *testing.T, dev *fabrictest.Device) controller.PairTarget {
			t.Helper()
			return controller.ByCode(manualCode(t, dev))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, first, second, c, progress := twoDevices(t)
			n, err := pairTarget(t, site, c, target(t, second), controller.PairOptions{OnAttestationFailure: acceptTestAttestation, Progress: progress})
			if err != nil {
				t.Fatalf("Pair: %v", err)
			}
			if !n.IsCommissioned() || len(c.Nodes()) != 1 {
				t.Fatalf("commissioned %v, %d nodes", n.IsCommissioned(), len(c.Nodes()))
			}
			if a, b := fabricsOn(t, first), fabricsOn(t, second); a != 0 || b != 1 {
				t.Fatalf("the first device has %d fabrics, the second %d; want 0 and 1", a, b)
			}
			cands := lastPairing(t, c).Pairing.Discovery.Candidates
			if len(cands) != 2 {
				t.Fatalf("candidates %+v, want both devices", cands)
			}
			if cands[0].Result != "failed" || !cands[0].Error.Has(diagreport.KindPasscodeMismatch) || cands[1].Result != "won" {
				t.Fatalf("candidates %+v, want the first refused for its passcode, then the second won", cands)
			}
		})
	}
}

// TestPairNobodyTakesThePasscode (go-fabric#866): devices answer and none
// takes the passcode. The search runs to its end, on the controller's clock,
// and its error holds each device's refusal; it is not ErrNoDevice. It is
// the parity case at the facade of matter.js's DiscoveryAggregateError of the
// failed attempts
// (packages/node/src/behavior/system/controller/discovery/ParallelPaseDiscovery.ts:227-232
// at 2fc8945be).
func TestPairNobodyTakesThePasscode(t *testing.T) {
	t.Parallel()
	site, first, _, c, progress := twoDevices(t)
	start := site.Clock().Now()
	_, err := pairTarget(t, site, c, controller.ByPasscode(discovery.ByLongDiscriminator(first.Discriminator()), 45678901), controller.PairOptions{
		SearchTimeout: searchBound, OnAttestationFailure: acceptTestAttestation, Progress: progress,
	})
	var all *discovery.AggregateError
	if !errors.As(err, &all) || len(all.Errs) != 2 {
		t.Fatalf("Pair: %v, want the two attempts' errors", err)
	}
	for _, e := range all.Errs {
		if !errors.Is(e, handshake.ErrPasscodeMismatch) {
			t.Errorf("attempt: %v, want ErrPasscodeMismatch", e)
		}
	}
	if errors.Is(err, controller.ErrNoDevice) {
		t.Fatalf("Pair: %v is ErrNoDevice though devices answered", err)
	}
	if d := site.Clock().Now().Sub(start); d < searchBound || d > searchBound+5*time.Second {
		t.Fatalf("the search ended after %v, want its bound %v", d, searchBound)
	}
	if code := lastPairing(t, c).Diagnosis.Code; code != diagreport.CodePasscodeMismatch {
		t.Fatalf("diagnosis %s, want %s", code, diagreport.CodePasscodeMismatch)
	}
	if len(c.Nodes()) != 0 {
		t.Fatalf("%d commissioned nodes after refusals alone", len(c.Nodes()))
	}
}

// TestPairByPasscodeNoDevice (go-fabric#866): an identifier no device has is
// ErrNoDevice once the search's bound has passed.
func TestPairByPasscodeNoDevice(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	start := site.Clock().Now()
	_, err := pairTarget(t, site, c, controller.ByPasscode(discovery.ByLongDiscriminator(dev.Discriminator()^1), dev.Passcode()), controller.PairOptions{SearchTimeout: searchBound})
	if !errors.Is(err, controller.ErrNoDevice) || !errors.Is(err, discovery.ErrDeviceNotDiscovered) {
		t.Fatalf("Pair: %v, want ErrNoDevice of a search that found nothing", err)
	}
	if d := site.Clock().Now().Sub(start); d < searchBound || d > searchBound+5*time.Second {
		t.Fatalf("the search ended after %v, want its bound %v", d, searchBound)
	}
}

// TestPairByPasscodeCanceled (go-fabric#866): the caller's cancel, after a
// device refused the passcode and while the search goes on, ends the pairing
// with the cancel's reason.
func TestPairByPasscodeCanceled(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	stop := errors.New("the user gave up")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	start := site.Clock().Now()
	site.Clock().AfterFunc(searchBound, func() { cancel(stop) })
	runCtx, runCancel := context.WithTimeout(context.Background(), time.Minute)
	defer runCancel()
	var err error
	if rerr := site.Run(runCtx, func(context.Context) error {
		_, err = c.Pair(ctx, controller.ByPasscode(discovery.ByLongDiscriminator(dev.Discriminator()), secondPasscode), controller.PairOptions{})
		return nil
	}); rerr != nil {
		t.Fatal(rerr)
	}
	if !errors.Is(err, stop) || errors.Is(err, controller.ErrNoDevice) {
		t.Fatalf("Pair: %v, want the cancel's reason", err)
	}
	if d := site.Clock().Now().Sub(start); d < searchBound || d > searchBound+5*time.Second {
		t.Fatalf("the pairing ended after %v, want at the cancel (%v)", d, searchBound)
	}
	if cands := lastPairing(t, c).Pairing.Discovery.Candidates; len(cands) != 1 || !cands[0].Error.Has(diagreport.KindPasscodeMismatch) {
		t.Fatalf("candidates %+v, want the one that refused the passcode", cands)
	}
}

// TestPairByPasscodeIdentifiers (go-fabric#866): each identifier Discover
// takes finds and commissions the device; the trace's start and the report
// name the identifier, and no variant of the report, nor the trace, holds
// the passcode.
func TestPairByPasscodeIdentifiers(t *testing.T) {
	t.Parallel()
	type target struct {
		id     func(client.Device) discovery.Identifier
		detail func(client.Device) map[string]string
	}
	for kind, tc := range map[string]target{
		"instance": {
			func(d client.Device) discovery.Identifier {
				return discovery.ByInstanceID(strings.ToLower(d.InstanceID))
			},
			func(d client.Device) map[string]string {
				return map[string]string{"instance": strings.ToLower(d.InstanceID)}
			},
		},
		"long-discriminator": {
			func(d client.Device) discovery.Identifier { return discovery.ByLongDiscriminator(d.D) },
			func(client.Device) map[string]string { return map[string]string{"discriminator": "3840"} },
		},
		"short-discriminator": {
			func(client.Device) discovery.Identifier { return discovery.ByShortDiscriminator(15) },
			func(client.Device) map[string]string { return map[string]string{"discriminator": "15"} },
		},
		"vendor": {
			func(client.Device) discovery.Identifier { return discovery.ByVendorProduct(0xFFF1, 0x8001) },
			func(client.Device) map[string]string {
				return map[string]string{"vendor_id": "65521", "product_id": "32769"}
			},
		},
		"product": {
			func(client.Device) discovery.Identifier { return discovery.ByProduct(0x8001) },
			func(client.Device) map[string]string { return map[string]string{"product_id": "32769"} },
		},
		"device-type": {
			func(d client.Device) discovery.Identifier { return discovery.ByDeviceType(*d.DT) },
			func(d client.Device) map[string]string {
				return map[string]string{"device_type": strconv.FormatUint(uint64(*d.DT), 10)}
			},
		},
		"any": {
			func(client.Device) discovery.Identifier { return discovery.AnyCommissionable() },
			func(client.Device) map[string]string { return map[string]string{} },
		},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			site, dev, c, _, found := discoveredSite(t)
			n, err := pairTarget(t, site, c, controller.ByPasscode(tc.id(found), dev.Passcode()), controller.PairOptions{OnAttestationFailure: acceptTestAttestation})
			if err != nil || !n.IsCommissioned() {
				t.Fatalf("Pair: %v", err)
			}
			want := tc.detail(found)
			want["identifier"] = kind
			r := lastPairing(t, c)
			in := r.Pairing.Input
			if in.Entry != "pair-passcode" || in.Identifier != kind || in.Transport != "search" || in.CodeKind != "" || in.Instance != want["instance"] {
				t.Fatalf("report input %+v", in)
			}
			started := false
			for _, e := range c.DiagnosticEvents() {
				if e.Message == "Pairing started." {
					started = true
					for k, v := range want {
						if e.Detail[k] != v {
							t.Errorf("the start's %s is %q, want %q", k, e.Detail[k], v)
						}
					}
				}
			}
			if !started {
				t.Fatal("no start in the trace")
			}
		})
	}
}

// TestPairByPasscodeHoldsNoPasscode (go-fabric#866): a pairing by an instance
// id and a passcode — refused, so that its report is kept in full — leaves
// the passcode in no variant of its report, in no trace event and not in the
// error; the public variant hashes the instance id, also when the search
// found no device whose record would name it.
func TestPairByPasscodeHoldsNoPasscode(t *testing.T) {
	t.Parallel()
	const instance = "ABCDEF0123456789"
	for name, tc := range map[string]struct {
		id func(client.Device) discovery.Identifier
		// instance is the instance id asked for, "" for the device's.
		instance string
	}{
		"a device refuses": {id: func(d client.Device) discovery.Identifier { return discovery.ByInstanceID(d.InstanceID) }},
		"no device":        {id: func(client.Device) discovery.Identifier { return discovery.ByInstanceID(instance) }, instance: instance},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, _, c, _, found := discoveredSite(t)
			target := controller.ByPasscode(tc.id(found), secondPasscode)
			_, err := pairTarget(t, site, c, target, controller.PairOptions{SearchTimeout: searchBound})
			if err == nil {
				t.Fatal("paired with another passcode")
			}
			hidden := tc.instance
			if hidden == "" {
				hidden = found.InstanceID
			}
			secret := strconv.FormatUint(uint64(secondPasscode), 10)
			r := lastPairing(t, c)
			if len(r.Log) == 0 || r.Pairing.Input.Instance != hidden {
				t.Fatalf("%d log records, input %+v; want the attempt in full", len(r.Log), r.Pairing.Input)
			}
			for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
				b, jerr := r.JSON(v)
				if jerr != nil {
					t.Fatal(jerr)
				}
				for _, out := range []string{string(b), r.Markdown(v)} {
					if strings.Contains(out, secret) {
						t.Errorf("the %s variant holds the passcode", v)
					}
					if v == diagreport.Public && strings.Contains(strings.ToUpper(out), hidden) {
						t.Errorf("the public variant holds the instance id")
					}
				}
			}
			events, jerr := json.Marshal(c.DiagnosticEvents())
			if jerr != nil {
				t.Fatal(jerr)
			}
			for what, text := range map[string]string{
				"the trace": string(events), "the error": err.Error(),
				"the target": fmt.Sprintf("%v %+v %#v", target, target, target),
			} {
				if strings.Contains(text, secret) || strings.Contains(text, strconv.FormatUint(uint64(secondPasscode), 16)) {
					t.Errorf("%s holds the passcode: %s", what, text)
				}
			}
		})
	}
}

// TestPairByPasscodeAddress (go-fabric#866): PairOptions.Address dials the
// device without a search, whatever the identifier.
func TestPairByPasscodeAddress(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	l := &progressLog{}
	n, err := pairTarget(t, site, c, controller.ByPasscode(discovery.ByLongDiscriminator(dev.Discriminator()^1), dev.Passcode()), controller.PairOptions{
		Address: dev.Addr(), OnAttestationFailure: acceptTestAttestation, Progress: l.add,
	})
	if err != nil || !n.IsCommissioned() {
		t.Fatalf("Pair: %v", err)
	}
	if got := l.lines(); len(got) == 0 || got[0] != "2.1 Discovery skipped" {
		t.Fatalf("progress %q, want no search", got)
	}
	if in := lastPairing(t, c).Pairing.Input; in.Transport != "address" {
		t.Fatalf("report input %+v", in)
	}
}

// targetsOf is each PairTarget for a device with the passcode given.
func targetsOf(t *testing.T, dev client.Device, passcode uint32) map[string]controller.PairTarget {
	t.Helper()
	code, err := setup.ManualCode(dev.D, passcode)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]controller.PairTarget{
		"ByCode":     controller.ByCode(code),
		"ByPasscode": controller.ByPasscode(discovery.ByLongDiscriminator(dev.D), passcode),
		"Discovered": controller.Discovered(dev, passcode),
	}
}

// TestPairTargetsAreEquallyStrict (go-fabric#866): whichever way the device
// is named, the zero attestation policy rejects its test attestation — also
// after another device refused the passcode — and a passcode that is not its
// own is refused by PASE; neither leaves a commissioned node or a fabric on
// the device.
func TestPairTargetsAreEquallyStrict(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ByCode", "ByPasscode", "Discovered"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, dev, c, _, found := discoveredSite(t)
			if _, err := pairTarget(t, site, c, targetsOf(t, found, secondPasscode)[name], controller.PairOptions{
				SearchTimeout: searchBound, OnAttestationFailure: acceptTestAttestation,
			}); !errors.Is(err, handshake.ErrPasscodeMismatch) {
				t.Errorf("another passcode: %v, want ErrPasscodeMismatch", err)
			}
			_, err := pairTarget(t, site, c, targetsOf(t, found, dev.Passcode())[name], controller.PairOptions{})
			if !errors.Is(err, commissioner.ErrAttestationRejected) {
				t.Errorf("the zero policy: %v, want ErrAttestationRejected", err)
			}
			if a, b := len(c.Nodes()), fabricsOn(t, dev); a != 0 || b != 0 {
				t.Errorf("%d nodes, %d fabrics on the device after refused pairings", a, b)
			}
		})
	}
	t.Run("the device behind a refusal", func(t *testing.T) {
		t.Parallel()
		site, _, second, c, progress := twoDevices(t)
		_, err := pairTarget(t, site, c, controller.ByPasscode(discovery.ByLongDiscriminator(second.Discriminator()), second.Passcode()), controller.PairOptions{Progress: progress})
		if !errors.Is(err, commissioner.ErrAttestationRejected) {
			t.Errorf("the zero policy: %v, want ErrAttestationRejected", err)
		}
		if a, b := len(c.Nodes()), fabricsOn(t, second); a != 0 || b != 0 {
			t.Errorf("%d nodes, %d fabrics on the device after a refused pairing", a, b)
		}
	})
}

// TestPairRefusesATargetItCannotReach (go-fabric#866): the zero target, a
// passcode the setup codes refuse and the options a target cannot use are
// ErrConfiguration (a bad code ErrPairingCode); each is one pair.failures,
// and none sends anything: no attempt began, so no report is kept.
func TestPairRefusesATargetItCannotReach(t *testing.T) {
	t.Parallel()
	site, dev, c, m, found := discoveredSite(t)
	id := discovery.ByLongDiscriminator(dev.Discriminator())
	addr := &net.UDPAddr{IP: net.IPv6loopback, Port: 5540}
	noPort := client.Device{D: found.D, Addresses: []discovery.Address{{IP: netip.IPv6Loopback()}}}
	cases := map[string]struct {
		target controller.PairTarget
		opts   controller.PairOptions
		want   error
	}{
		"the zero target":                       {controller.PairTarget{}, controller.PairOptions{}, controller.ErrConfiguration},
		"no code":                               {controller.ByCode(""), controller.PairOptions{}, controller.ErrPairingCode},
		"ByCode, BLE and Address":               {controller.ByCode(manualCode(t, dev)), controller.PairOptions{BLE: bletest.NewCentral(), Address: addr, WiFi: &controller.WiFiNetwork{}}, controller.ErrConfiguration},
		"ByCode, BLE without a network":         {controller.ByCode(manualCode(t, dev)), controller.PairOptions{BLE: bletest.NewCentral()}, controller.ErrConfiguration},
		"ByPasscode, passcode 0":                {controller.ByPasscode(id, 0), controller.PairOptions{}, controller.ErrConfiguration},
		"ByPasscode, trivial passcode":          {controller.ByPasscode(id, 12345678), controller.PairOptions{}, controller.ErrConfiguration},
		"ByPasscode, trivial, at an address":    {controller.ByPasscode(id, 11111111), controller.PairOptions{Address: dev.Addr()}, controller.ErrConfiguration},
		"ByPasscode, passcode out of range":     {controller.ByPasscode(id, 99999999), controller.PairOptions{}, controller.ErrConfiguration},
		"ByPasscode, BLE and Address":           {controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{BLE: bletest.NewCentral(), Address: addr, WiFi: &controller.WiFiNetwork{}}, controller.ErrConfiguration},
		"ByPasscode, BLE without a network":     {controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{BLE: bletest.NewCentral()}, controller.ErrConfiguration},
		"ByPasscode, an address without a port": {controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{Address: &net.UDPAddr{IP: net.IPv6loopback}}, controller.ErrConfiguration},
		"Discovered, BLE":                       {controller.Discovered(found, dev.Passcode()), controller.PairOptions{BLE: bletest.NewCentral(), WiFi: &controller.WiFiNetwork{}}, controller.ErrConfiguration},
		"Discovered, Address":                   {controller.Discovered(found, dev.Passcode()), controller.PairOptions{Address: addr}, controller.ErrConfiguration},
		"Discovered, trivial passcode":          {controller.Discovered(found, 12345678), controller.PairOptions{}, controller.ErrConfiguration},
		"Discovered, the zero device":           {controller.Discovered(client.Device{}, dev.Passcode()), controller.PairOptions{}, controller.ErrConfiguration},
		"Discovered, an address without port":   {controller.Discovered(noPort, dev.Passcode()), controller.PairOptions{}, controller.ErrConfiguration},
	}
	for name, tc := range cases {
		if _, err := pairTarget(t, site, c, tc.target, tc.opts); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if got := m.counter(controller.MetricPairFailures); got != int64(len(cases)) {
		t.Errorf("pair.failures %d, want %d", got, len(cases))
	}
	if n := len(c.DiagnosticReports(diagreport.KindPairing)); n != 0 {
		t.Errorf("%d reports of pairings that never began", n)
	}
	if hasEvent(c.DiagnosticEvents(), diagevent.KindPairing, diagevent.SeverityInfo, "Pairing started.") {
		t.Error("a refused pairing started")
	}
}
