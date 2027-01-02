// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/mdns"
)

// The startup probes: neither reference probes at start; each is the
// module's own.

// NotRun is probe's finding when it did not run or could not observe what
// it checks: never a pass, the reason its evidence.
func NotRun(probe, reason string) diagreport.Finding {
	return finding(probe, diagreport.CodeProbeNotRun, reason)
}

// StoreLockFinding states whether the database file is instance-locked:
// where the operating system offers no lock (store.LocksInstances false)
// it is [diagreport.CodeStoreUnlocked].
func StoreLockFinding(locks bool) diagreport.Finding {
	if locks {
		return diagreport.Finding{Probe: diagreport.ProbeStoreLock, OK: true}
	}
	return finding(diagreport.ProbeStoreLock, diagreport.CodeStoreUnlocked,
		"This operating system offers no file lock the store uses: a second process on the same database file is not refused.")
}

// CloneMDNS is a copy of m that shares no slice with it: a start's DNS-SD
// part keeps growing under the recorder's lock while the responder joins
// interfaces, so a probe that reads it after [StartRecorder.Body] returns
// reads a clone taken inside the callback.
func CloneMDNS(m *diagreport.StartMDNS) *diagreport.StartMDNS {
	if m == nil {
		return nil
	}
	c := *m
	c.Joins = slices.Clone(m.Joins)
	return &c
}

// JoinsFinding states the responder's per-interface joins: some refused
// beside some joined is [diagreport.CodeMulticastJoinPartial] — a finding,
// expected for some virtual interfaces; all refused is the diagnosis
// [diagreport.CodeMulticastJoinFailed], which the classifier reads from
// the body. unobserved, when not empty, says why the joins are not in
// the record (an advertiser the host supplied, a self-test after the
// start): the probe did not run.
func JoinsFinding(m *diagreport.StartMDNS, unobserved string) diagreport.Finding {
	ok := diagreport.Finding{Probe: diagreport.ProbeJoins, OK: true}
	if unobserved != "" {
		return NotRun(diagreport.ProbeJoins, unobserved)
	}
	if m == nil {
		return ok
	}
	var refused []string
	var ids []diagreport.Identifier
	for _, j := range m.Joins {
		if !j.OK {
			refused = append(refused, fmt.Sprintf("The %s join on %s was refused: %s.", j.Family, j.Interface, j.Error))
			ids = append(ids, diagreport.Identifier{Kind: diagreport.IdentifierInterface, Value: j.Interface})
		}
	}
	if len(refused) == 0 || len(refused) == len(m.Joins) {
		return ok
	}
	f := finding(diagreport.ProbeJoins, diagreport.CodeMulticastJoinPartial, refused...)
	f.Identifiers = ids
	return f
}

// PublicationFinding states whether the advertiser took the records, err being
// its refusal: [diagreport.CodeMDNSPortUnavailable] when its sockets did not open,
// [diagreport.CodeMDNSPublishFailed] for any other reason. rec takes the refusal
// into the report's body, where the diagnosis reads it.
func PublicationFinding(rec *StartRecorder, err error) diagreport.Finding {
	if err == nil {
		return diagreport.Finding{Probe: diagreport.ProbePublication, OK: true}
	}
	code := diagreport.CodeMDNSPublishFailed
	rec.Body(func(b *diagreport.Startup) {
		if b.MDNS == nil {
			b.MDNS = &diagreport.StartMDNS{}
		}
		notPublished(b.MDNS, err.Error())
		if b.MDNS.BindError != "" {
			code = diagreport.CodeMDNSPortUnavailable
		}
	})
	return finding(diagreport.ProbePublication, code, fmt.Sprintf("The advertiser refused a record: %v. It is offered again until the advertiser takes it.", err))
}

// AttestationFinding states the node's attestation material: the CSA
// test material is [diagreport.CodeAttestationTestChain], a property of the
// node, not a failure; a provider's is not known before a commissioner asks.
func AttestationFinding(material string) diagreport.Finding {
	switch material {
	case diagreport.AttestationTestChain:
		return finding(diagreport.ProbeAttestation, diagreport.CodeAttestationTestChain,
			"The configuration lacks an attestation chain, a Certification Declaration or both: the node attests with the CSA test material in their place.")
	case diagreport.AttestationFromProvider:
		return NotRun(diagreport.ProbeAttestation, "The host's provider supplies the attestation material when a commissioner first asks for it.")
	default:
		return diagreport.Finding{Probe: diagreport.ProbeAttestation, OK: true}
	}
}

// interfaceCodes maps the advertiser's interface findings to their codes.
var interfaceCodes = map[string]diagreport.Code{
	"interface_not_found":    diagreport.CodeInterfaceNotFound,
	"interface_filtered":     diagreport.CodeInterfaceFiltered,
	"interface_no_addresses": diagreport.CodeInterfaceNoAddresses,
}

// InterfacesFinding judges the advertiser's interface allow-list
// (mdns.DiagnoseInterfaces): the first finding, nil allow passes.
func InterfacesFinding(allow []string) diagreport.Finding {
	for _, f := range mdns.DiagnoseInterfaces(allow) {
		if code, ok := interfaceCodes[f.Code]; ok {
			out := finding(diagreport.ProbeInterfaces, code, f.Message)
			for _, name := range allow {
				out.Identifiers = append(out.Identifiers, diagreport.Identifier{Kind: diagreport.IdentifierInterface, Value: name})
			}
			return out
		}
	}
	return diagreport.Finding{Probe: diagreport.ProbeInterfaces, OK: true}
}

// ContainerFinding looks for container-internal addresses in the
// advertisement (mdns.Diagnose's container_internal_address).
func ContainerFinding(services []mdns.Service) diagreport.Finding {
	if len(services) > 0 {
		for _, f := range mdns.Diagnose(services) {
			if f.Code == "container_internal_address" {
				return finding(diagreport.ProbeContainer, diagreport.CodeContainerNetwork, f.Message)
			}
		}
	}
	return diagreport.Finding{Probe: diagreport.ProbeContainer, OK: true}
}

// NameConflictWait is how long [NameConflictFinding] collects answers.
const NameConflictWait = 1500 * time.Millisecond

// NameConflictFinding queries the host name (A, AAAA) and the instance
// (SRV) of each service over conn and compares every answer with the
// node's own records: an address that is none of this host's (own, and
// every address its interfaces hold) or an SRV with another target or
// port is [diagreport.CodeMDNSNameConflict]. An answer whose data equals
// the node's own is ignored, whatever its source: a reflector repeating
// the node's record, or the node's own responder. It collects until wait
// passes or conn's channel closes; the conflicts collected by then are
// the result. A probe that could not run — no socket, no service, a send
// that failed, ctx ended before the wait — is [NotRun], never a pass.
func NameConflictFinding(ctx context.Context, conn mdns.QueryConn, services []mdns.Service, own []netip.Addr, wait time.Duration) diagreport.Finding {
	switch {
	case conn == nil:
		return NotRun(diagreport.ProbeNameConflict, "No query socket was open.")
	case len(services) == 0:
		return NotRun(diagreport.ProbeNameConflict, "The node advertised no service to check.")
	}
	hosts := map[string]bool{}
	srvs := map[string]mdns.Service{}
	var qs []mdns.DNSQuestion
	for i := range services {
		s := &services[i]
		host := strings.ToLower(strings.TrimSuffix(s.HostFQDN(), "."))
		inst := strings.ToLower(strings.TrimSuffix(s.FQDN(), "."))
		if !hosts[host] {
			hosts[host] = true
			qs = append(qs, mdns.DNSQuestion{Name: host, Type: mdns.DNSTypeAAAA}, mdns.DNSQuestion{Name: host, Type: mdns.DNSTypeA})
		}
		srvs[inst] = *s
		qs = append(qs, mdns.DNSQuestion{Name: inst, Type: mdns.DNSTypeSRV})
	}
	msg, err := mdns.PackDNSQuery(qs, nil)
	if err == nil {
		err = conn.Send(msg)
	}
	if err != nil {
		return NotRun(diagreport.ProbeNameConflict, fmt.Sprintf("The query could not be sent: %v.", err))
	}
	mine := ownAddrs(own)
	var conflicts []string
	var ids []diagreport.Identifier
	result := func() diagreport.Finding {
		if len(conflicts) > 0 {
			f := finding(diagreport.ProbeNameConflict, diagreport.CodeMDNSNameConflict, conflicts...)
			f.Identifiers = ids
			return f
		}
		return diagreport.Finding{Probe: diagreport.ProbeNameConflict, OK: true}
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		select {
		case <-wctx.Done():
			if ctx.Err() != nil && len(conflicts) == 0 {
				return NotRun(diagreport.ProbeNameConflict, "The check was cancelled before its wait ended (the node stopped).")
			}
			return result()
		case resp, ok := <-conn.Responses():
			if !ok {
				return result()
			}
			m, err := mdns.ParseDNSMessage(resp.Msg)
			if err != nil || !m.Response {
				continue
			}
			for _, rec := range slices.Concat(m.Answers, m.Additional) {
				if c, named := conflictOf(rec, hosts, srvs, mine); c != "" && !slices.Contains(conflicts, c) {
					conflicts = append(conflicts, c)
					for _, id := range named {
						if !slices.Contains(ids, id) {
							ids = append(ids, id)
						}
					}
				}
			}
		}
	}
}

// conflictOf is the conflict one answer shows, "" for none, and the
// identifiers it names. The names are quoted: another device chose them.
func conflictOf(rec mdns.DNSRecord, hosts map[string]bool, srvs map[string]mdns.Service, mine map[netip.Addr]bool) (string, []diagreport.Identifier) {
	name := strings.ToLower(rec.Name)
	switch rec.Type {
	case mdns.DNSTypeA, mdns.DNSTypeAAAA:
		if hosts[name] && rec.IP.IsValid() && !mine[rec.IP.Unmap().WithZone("")] {
			return fmt.Sprintf("The host name %q was answered with %s, which is no address of this host.", rec.Name, rec.IP), []diagreport.Identifier{
				{Kind: diagreport.IdentifierHost, Value: rec.Name}, {Kind: diagreport.IdentifierAddress, Value: rec.IP.String()},
			}
		}
	case mdns.DNSTypeSRV:
		s, ok := srvs[name]
		if !ok {
			return "", nil
		}
		target := strings.ToLower(strings.TrimSuffix(rec.SRV.Target, "."))
		if target != strings.ToLower(strings.TrimSuffix(s.HostFQDN(), ".")) || rec.SRV.Port != s.Port {
			return fmt.Sprintf("The instance %q was answered with target %q port %d, where this node advertises %q port %d.", rec.Name, rec.SRV.Target, rec.SRV.Port, s.HostFQDN(), s.Port), []diagreport.Identifier{
				{Kind: diagreport.IdentifierInstance, Value: rec.Name},
				{Kind: diagreport.IdentifierHost, Value: rec.SRV.Target},
				{Kind: diagreport.IdentifierHost, Value: strings.TrimSuffix(s.HostFQDN(), ".")},
			}
		}
	case mdns.DNSTypePTR, mdns.DNSTypeTXT:
		// Shared records: answers from other devices are expected.
	}
	return "", nil
}

// ownAddrs are own and every address this host's interfaces hold.
func ownAddrs(own []netip.Addr) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	for _, a := range own {
		out[a.Unmap().WithZone("")] = true
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				out[p.Addr().Unmap().WithZone("")] = true
			}
		}
	}
	return out
}
