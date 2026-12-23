// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"sort"
	"strings"
)

// Severity ranks a finding by what it costs an operator.
type Severity string

// Severity values.
const (
	// SeverityError marks a condition under which commissioning or
	// operational discovery cannot work at all.
	SeverityError Severity = "error"
	// SeverityWarning marks a condition that works for some ecosystems
	// and not others, or that depends on the network the daemon runs on.
	SeverityWarning Severity = "warning"
)

// Finding is one diagnosed condition of the advertised records.
type Finding struct {
	Severity Severity
	// Code is a stable machine-readable identifier; the message is
	// prose for an operator and may be reworded.
	Code    string
	Message string
	// Service names the advertised record the finding applies to, empty
	// when it concerns the advertisement as a whole.
	Service string
}

// Diagnose inspects the records the bridge currently advertises and
// reports what would keep a controller from finding or commissioning it.
//
// It exists because every one of these conditions is silent: the daemon
// advertises successfully, the log says so, and the controller simply
// never shows the bridge. Each check below corresponds to a failure that
// has actually happened rather than a rule read off the spec.
func Diagnose(services []Service) []Finding {
	var findings []Finding

	if len(services) == 0 {
		return []Finding{{
			Severity: SeverityError,
			Code:     "no_services",
			Message: "The bridge advertises no mDNS records, so no controller can discover it. " +
				"Either advertising is set to `noop` or publishing failed at start-up.",
		}}
	}

	var hasCommissionable bool
	for i := range services {
		svc := &services[i]
		name := svc.ServiceType
		if svc.InstanceName != "" {
			name = svc.InstanceName + "." + svc.ServiceType
		}
		if svc.ServiceType == ServiceTypeCommissionable {
			hasCommissionable = true
			findings = append(findings, diagnoseCommissionable(svc, name)...)
		}
		findings = append(findings, diagnoseAddresses(svc, name)...)
	}

	if !hasCommissionable {
		// Operational-only advertising is the correct state for a bridge
		// that is already commissioned everywhere it needs to be, so this
		// is not an error — but it is the first thing to check when
		// "adding the bridge" finds nothing.
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Code:     "no_commissionable_service",
			Message: "No commissionable (`_matterc._udp`) record is advertised, so a controller cannot " +
				"add this bridge right now. Open a commissioning window to advertise one.",
		})
	}

	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Severity != findings[j].Severity {
			return findings[i].Severity == SeverityError
		}
		return findings[i].Code < findings[j].Code
	})
	return findings
}

// matterDefaultCommissioningPort is the UDP port Matter assigns to
// operational and commissionable discovery.
const matterDefaultCommissioningPort = 5540

// diagnoseCommissionable checks the record a controller browses for when
// adding the bridge.
func diagnoseCommissionable(svc *Service, name string) []Finding {
	var out []Finding

	// A commissioner that has a discriminator browses the subtype PTRs rather
	// than the bare service type (Apple Home's browse is recorded in
	// OpenCCU-Loom's CHANGELOG, 0.26.5), so a record without them is invisible
	// to it.
	if len(svc.Subtypes) == 0 {
		out = append(out, Finding{
			Severity: SeverityError,
			Code:     "no_subtypes",
			Service:  name,
			Message: "The commissionable record announces no service subtypes (`_L<discriminator>`, " +
				"`_S<short>`, `_CM`). A controller that looks for a discriminator, as Apple Home does, browses " +
				"through these and will not find the bridge even though it is advertising.",
		})
	}

	// Alexa discovers a node on UDP 5540 only (matter.js docs/ECOSYSTEMS.md:127
	// and docs/KNOWN_ISSUES.md:17 at effbe2151). A configured port is
	// legitimate
	// for the other ecosystems, which is why this is a warning attached
	// to the record rather than a refusal to advertise.
	if svc.Port != 0 && svc.Port != matterDefaultCommissioningPort {
		out = append(out, Finding{
			Severity: SeverityWarning,
			Code:     "non_default_commissioning_port",
			Service:  name,
			Message: "Commissioning is advertised on a port other than 5540. Amazon Alexa is reported to discover " +
				"nodes on 5540 only and will then not find the bridge; other controllers take the " +
				"advertised port.",
		})
	}
	return out
}

// diagnoseAddresses checks what the record tells a controller to connect
// to.
func diagnoseAddresses(svc *Service, name string) []Finding {
	var (
		out         []Finding
		hasIPv6     bool
		unroutable  []string
		hasRoutable bool
	)
	for _, ip := range svc.Addresses {
		if ip == nil {
			continue
		}
		if ip.To4() == nil {
			hasIPv6 = true
		}
		if isContainerInternal(ip) {
			unroutable = append(unroutable, ip.String())
			continue
		}
		hasRoutable = true
	}

	if len(svc.Addresses) == 0 {
		out = append(out, Finding{
			Severity: SeverityError,
			Code:     "no_addresses",
			Service:  name,
			Message:  "The record announces no IP address, so a controller has nothing to connect to.",
		})
		return out
	}

	// A container-internal address in the announcement is the classic
	// host-network add-on failure: the daemon sees the bridge network's
	// own addresses, announces them, and the controller cannot route to
	// them. It looks like a working advertisement from inside.
	if len(unroutable) > 0 {
		severity := SeverityWarning
		if !hasRoutable {
			severity = SeverityError
		}
		out = append(out, Finding{
			Severity: severity,
			Code:     "container_internal_address",
			Service:  name,
			Message: "The record announces container-internal addresses (" + strings.Join(unroutable, ", ") +
				") that a controller on the LAN cannot reach. This is what a container with its own " +
				"bridge network announces when it is not restricted to the host's LAN addresses.",
		})
	}

	// Matter's operational traffic is IPv6 first: a controller that has no
	// other way than IPv6 cannot reach a record that announces IPv4 alone.
	if !hasIPv6 {
		out = append(out, Finding{
			Severity: SeverityWarning,
			Code:     "no_ipv6_address",
			Service:  name,
			Message: "The record announces no IPv6 address. Matter is IPv6-first: a controller that uses IPv6 only " +
				"cannot reach the bridge, although one that also uses IPv4 can.",
		})
	}
	return out
}

// isContainerInternal reports whether ip is in the one range a container
// runtime is known to hand out by default: Docker's `docker0` bridge,
// 172.17.0.0/16 (dockerd's fixed default when `bip` is unset). It
// deliberately does not treat every RFC1918 address as suspect: a LAN is
// private too, and flagging it would make the check useless in exactly the
// deployments where it matters.
//
// The wider 172.16.0.0/12 is not a container signal. Docker's
// `default-address-pools` carve user networks out of it — but so do home
// and office LANs (a bridge on 172.18.x.x is an ordinary deployment), and
// the same pool also spans 192.168.0.0/16, which this check has never
// flagged. An address alone cannot tell the two apart; the interface-name
// filter ([Responder.InterfaceFilter]) is what keeps user-network bridges
// out of the announcement, and it works by name, not by range.
func isContainerInternal(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 172 && v4[1] == 17
}
