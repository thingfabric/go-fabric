// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
)

func usable(addrs ...diagreport.Address) diagreport.Environment {
	return diagreport.Environment{Interfaces: []diagreport.Interface{
		{Name: "lo", Up: true, Loopback: true, Addresses: []diagreport.Address{{IP: "::1", Class: diagreport.ClassLoopback}}},
		{Name: "eth0", Up: true, Multicast: true, Addresses: addrs},
	}}
}

// TestIPv6Finding: a routable IPv6 address passes, link-local only is the
// finding, none at all host-no-ipv6, an unlistable host passes.
func TestIPv6Finding(t *testing.T) {
	for name, c := range map[string]struct {
		env  diagreport.Environment
		ok   bool
		code diagreport.Code
	}{
		"ula":        {usable(diagreport.Address{IP: "fd00::1", Class: diagreport.ClassULA}), true, ""},
		"global":     {usable(diagreport.Address{IP: "2001:db8::1", Class: diagreport.ClassGlobal}), true, ""},
		"link-local": {usable(diagreport.Address{IP: "fe80::1", Class: diagreport.ClassLinkLocal}), false, diagreport.CodeIPv6LinkLocalOnly},
		"ipv4 only":  {usable(diagreport.Address{IP: "192.0.2.1", Class: diagreport.ClassIPv4}), false, diagreport.CodeHostNoIPv6},
		"unlistable": {diagreport.Environment{Error: "denied"}, true, ""},
	} {
		f := diagrecord.IPv6Finding(c.env)
		if f.OK != c.ok || f.Diagnosis.Code != c.code || f.Probe != diagreport.ProbeIPv6 {
			t.Errorf("%s: %+v, want ok %v code %q", name, f, c.ok, c.code)
		}
	}
}

func TestClockQueriesAndOwnRecordFindings(t *testing.T) {
	if f := diagrecord.ClockFinding(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); f.OK || f.Diagnosis.Code != diagreport.CodeClockImplausible {
		t.Errorf("2020: %+v", f)
	}
	if f := diagrecord.ClockFinding(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)); !f.OK {
		t.Errorf("now: %+v", f)
	}
	if f := diagrecord.QueriesFinding(false); f.OK || f.Diagnosis.Code != diagreport.CodeMDNSQueriesNotObservable {
		t.Errorf("unobservable: %+v", f)
	}
	if f := diagrecord.QueriesFinding(true); !f.OK {
		t.Errorf("observable: %+v", f)
	}
	if f := diagrecord.OwnRecordFinding("X", errors.New("timeout")); f.OK || f.Diagnosis.Code != diagreport.CodeMDNSSelfUnresolvable || len(f.Diagnosis.Evidence) != 1 {
		t.Errorf("unresolved: %+v", f)
	}
	if f := diagrecord.OwnRecordFinding("X", nil); !f.OK {
		t.Errorf("resolved: %+v", f)
	}
}

// TestRouteFinding: the loopback has a route; an invalid address is
// skipped.
func TestRouteFinding(t *testing.T) {
	f := diagrecord.RouteFinding(context.Background(), []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:5540"), {}})
	if !f.OK || f.Probe != diagreport.ProbeRoute {
		t.Errorf("loopback: %+v", f)
	}
}
