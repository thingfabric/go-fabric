// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// The probes both roles' reachability recorders run on demand
// (the host's IPv6 addresses, a route check per address and the clock
// are the module's own — neither reference reads the routing table or
// the clock for this). Each returns a [diagreport.Finding].

// finding is a failed probe's finding with code's diagnosis.
func finding(probe string, code diagreport.Code, evidence ...string) diagreport.Finding {
	d := diagreport.Describe(code)
	d.Evidence = evidence
	return diagreport.Finding{Probe: probe, Diagnosis: d}
}

// IPv6Finding reads env's usable interfaces: one with a ULA or global
// IPv6 address passes; only link-local addresses are
// [diagreport.CodeIPv6LinkLocalOnly], none at all
// [diagreport.CodeHostNoIPv6]. Interfaces that could not be listed pass:
// the environment says why.
func IPv6Finding(env diagreport.Environment) diagreport.Finding {
	if env.Error != "" || len(env.Interfaces) == 0 {
		return diagreport.Finding{Probe: diagreport.ProbeIPv6, OK: true}
	}
	linkLocal := false
	for _, in := range env.Interfaces {
		if !in.Up || in.Loopback || !in.Multicast {
			continue
		}
		for _, a := range in.Addresses {
			switch a.Class {
			case diagreport.ClassULA, diagreport.ClassGlobal:
				return diagreport.Finding{Probe: diagreport.ProbeIPv6, OK: true}
			case diagreport.ClassLinkLocal:
				linkLocal = true
			default:
			}
		}
	}
	if linkLocal {
		return finding(diagreport.ProbeIPv6, diagreport.CodeIPv6LinkLocalOnly,
			"Every usable interface holds only link-local IPv6 addresses; whether a given hub needs a routable one is not known.")
	}
	return finding(diagreport.ProbeIPv6, diagreport.CodeHostNoIPv6, "No usable interface holds an IPv6 address.")
}

// clockFloor is a time before this release existed: a host clock behind
// it is wrong.
var clockFloor = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// ClockFinding judges now: before this release existed it is
// [diagreport.CodeClockImplausible]: a finding, not a diagnosis. A wrong
// host clock never makes matter.js — or this module, mirrored — reject a
// peer; a connectedhomeip peer rejects our NOC only when our CA issued it
// with a notBefore in that peer's future.
func ClockFinding(now time.Time) diagreport.Finding {
	if now.Before(clockFloor) {
		return finding(diagreport.ProbeClock, diagreport.CodeClockImplausible,
			fmt.Sprintf("The host's clock reads %s, before this software was released.", now.UTC().Format(time.RFC3339)))
	}
	return diagreport.Finding{Probe: diagreport.ProbeClock, OK: true}
}

// QueriesFinding is the device side's statement on DNS-SD queries: a
// responder of the node's own sees them; a host's advertiser in front of
// it does not, and the report says so.
func QueriesFinding(observable bool) diagreport.Finding {
	if observable {
		return diagreport.Finding{Probe: diagreport.ProbeQueries, OK: true}
	}
	return finding(diagreport.ProbeQueries, diagreport.CodeMDNSQueriesNotObservable,
		"The node advertises through an advertiser other than its own responder, which does not report the queries it answers.")
}

// routeProbeTimeout bounds one route lookup.
const routeProbeTimeout = time.Second

// RouteFinding checks that the host has a route to each address: a UDP
// socket connected to it makes the kernel look the route up without a
// packet sent. A refusal for no route ("network is unreachable", "no route
// to host", matter.js PeerConnection.ts:767-771 at 2fc8945be reads the same
// kernel errors on a send) is [diagreport.CodeIPv6RouteMissing]; any
// other error says nothing about routing and passes.
func RouteFinding(ctx context.Context, addrs []netip.AddrPort) diagreport.Finding {
	var missing []string
	var ids []diagreport.Identifier
	for _, a := range addrs {
		if !a.IsValid() {
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, routeProbeTimeout)
		c, err := (&net.Dialer{}).DialContext(dctx, "udp", a.String())
		cancel()
		if err == nil {
			_ = c.Close()
			continue
		}
		if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
			missing = append(missing, fmt.Sprintf("No route to %s: %v.", a, err))
			ids = append(ids, diagreport.Identifier{Kind: diagreport.IdentifierAddress, Value: a.String()})
		}
	}
	if len(missing) > 0 {
		f := finding(diagreport.ProbeRoute, diagreport.CodeIPv6RouteMissing, missing...)
		f.Identifiers = ids
		return f
	}
	return diagreport.Finding{Probe: diagreport.ProbeRoute, OK: true}
}

// OwnRecordFinding is the self-resolve's verdict: err is the resolve of
// the side's own operational record over multicast, nil when it answered.
func OwnRecordFinding(instance string, err error) diagreport.Finding {
	if err == nil {
		return diagreport.Finding{Probe: diagreport.ProbeOwnRecord, OK: true}
	}
	f := finding(diagreport.ProbeOwnRecord, diagreport.CodeMDNSSelfUnresolvable,
		fmt.Sprintf("The query for %s from this host got no answer: %v. Which layer blocks it (container network, firewall, IGMP/MLD snooping) is not visible.", instance, err))
	f.Identifiers = []diagreport.Identifier{{Kind: diagreport.IdentifierInstance, Value: instance}}
	return f
}
