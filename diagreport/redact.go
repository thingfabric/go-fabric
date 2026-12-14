// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package diagreport

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Public is r as fit for a public issue (concept v14 §D.3): every
// identifier that points at a home or a person replaced by a hash stable
// within the report — IP addresses keep their class, so "link-local" or
// "global" stays readable — and what identifies nothing useful dropped:
// interface MACs, the host name, the TXT keys DN and RI. Network names,
// instance and host names, certificate subjects, serials and key ids,
// node and fabric ids in log attributes are hashed; VID/PID stay. Free
// text (errors, log messages, evidence) has every identifier the report
// names replaced by the same hash, and any further IP or MAC address by
// one of its own. Secrets are absent from both variants already; Public
// removes the report's hash salt too. r is not changed.
func (r *Report) Public() *Report {
	out := r.Clone()
	if out.Variant == Public {
		return out
	}
	p := newPublicizer(r)
	p.report(out)
	out.Variant, out.Salt = Public, nil
	return out
}

// publicizer replaces a report's identifiers.
type publicizer struct {
	salt []byte
	// known maps an identifier's text to its hash, for free text.
	known map[string]string
}

func newPublicizer(r *Report) *publicizer {
	salt := r.Salt
	if len(salt) == 0 {
		sum := sha256.Sum256([]byte("diagreport:" + r.ID))
		salt = sum[:]
	}
	return &publicizer{salt: salt, known: map[string]string{}}
}

// token is value's hash in class, remembered for free text.
func (p *publicizer) token(class, value string) string {
	if value == "" {
		return ""
	}
	if t, ok := p.known[value]; ok {
		return t
	}
	m := hmac.New(sha256.New, p.salt)
	m.Write([]byte(value))
	t := class + "-" + hex.EncodeToString(m.Sum(nil)[:4])
	p.known[value] = t
	return t
}

// ip is an address's hash, prefixed by its class.
func (p *publicizer) ip(s string) string {
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return p.token("addr", s)
	}
	return p.token(string(ClassOf(a)), s)
}

// peer is a "[ip]:port" (or a BLE peripheral) with the address hashed.
func (p *publicizer) peer(s string) string {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		t := p.ip(ap.Addr().String())
		p.known[s] = t + ":" + strconv.Itoa(int(ap.Port()))
		return p.known[s]
	}
	return p.token("peer", s)
}

// report replaces r's identifiers in place: the structured fields first,
// so the free text afterwards finds every identifier they name.
func (p *publicizer) report(r *Report) {
	pb := r.Pairing
	if pb == nil {
		pb = &Pairing{}
	}
	pb.Input.WiFiSSID = p.token("ssid", pb.Input.WiFiSSID)
	env := &r.Environment
	env.Hostname = ""
	for i := range env.Interfaces {
		env.Interfaces[i].MAC = ""
		p.addresses(env.Interfaces[i].Addresses)
	}
	for i := range pb.Discovery.Candidates {
		c := &pb.Discovery.Candidates[i]
		c.Instance = p.token("instance", c.Instance)
		c.Hostname = p.token("host", c.Hostname)
		p.addresses(c.Addresses)
		delete(c.TXT, "DN")
		delete(c.TXT, "RI")
	}
	for i := range r.Messages {
		r.Messages[i].Peer = p.peer(r.Messages[i].Peer)
	}
	for i := range r.Steps {
		if d := r.Steps[i].Data; d != nil && d.Attestation != nil {
			p.certificate(d.Attestation.DAC, "dac")
			p.certificate(d.Attestation.PAI, "pai")
		}
	}
	for i := range r.Log {
		p.attrs(r.Log[i].Attrs)
	}
	for i := range r.Fabrics {
		r.Fabrics[i].FabricID = p.token("fabric", r.Fabrics[i].FabricID)
	}
	for i := range r.Sections {
		p.attrs(r.Sections[i].Attrs)
	}
	p.freeText(r, pb)
}

// freeText scrubs every free text of r — errors, debug texts, log
// messages and values, evidence, section texts — with every identifier
// the report names now known.
func (p *publicizer) freeText(r *Report, pb *Pairing) {
	s := p.scrubber()
	r.Error = s(r.Error)
	p.stepError(r.Failure, s)
	for i := range pb.Discovery.Candidates {
		p.stepError(pb.Discovery.Candidates[i].Error, s)
	}
	for i := range r.Steps {
		st := &r.Steps[i]
		p.stepError(st.Error, s)
		if d := st.Data; d != nil {
			d.NetworkDebugText = s(d.NetworkDebugText)
			d.ReconnectProbe = s(d.ReconnectProbe)
			if d.Attestation != nil {
				for j := range d.Attestation.Findings {
					d.Attestation.Findings[j].Message = s(d.Attestation.Findings[j].Message)
				}
			}
		}
	}
	for i := range r.Log {
		r.Log[i].Message = s(r.Log[i].Message)
		for j := range r.Log[i].Attrs {
			r.Log[i].Attrs[j].Value = s(r.Log[i].Attrs[j].Value)
		}
	}
	for i := range r.Diagnosis.Evidence {
		r.Diagnosis.Evidence[i] = s(r.Diagnosis.Evidence[i])
	}
	for i := range r.Findings {
		for j := range r.Findings[i].Diagnosis.Evidence {
			r.Findings[i].Diagnosis.Evidence[j] = s(r.Findings[i].Diagnosis.Evidence[j])
		}
	}
	for i := range r.Sections {
		sec := &r.Sections[i]
		sec.Text = s(sec.Text)
		for j := range sec.Attrs {
			sec.Attrs[j].Value = s(sec.Attrs[j].Value)
		}
	}
}

// attrs hashes the values of the attributes whose key names an
// identifier.
func (p *publicizer) attrs(attrs []Attr) {
	for j := range attrs {
		a := &attrs[j]
		if class, ok := publicAttrClass(a.Key); ok {
			if class == "addr" {
				a.Value = p.ipList(a.Value)
			} else {
				a.Value = p.token(class, a.Value)
			}
		}
	}
}

func (p *publicizer) addresses(as []Address) {
	for i := range as {
		as[i].IP = p.ip(as[i].IP)
	}
}

// ipList hashes each address of a list a log attribute carries ("[a b]",
// "a, b" or one address); a value that holds none is hashed whole.
func (p *publicizer) ipList(v string) string {
	out, n := p.replaceAddresses(v)
	if n == 0 {
		return p.token("addr", v)
	}
	return out
}

func (p *publicizer) certificate(c *Certificate, class string) {
	if c == nil {
		return
	}
	c.Subject = p.token(class+"-subject", c.Subject)
	c.Serial = p.token(class+"-serial", c.Serial)
	c.KeyID = p.token(class+"-key", c.KeyID)
}

func (p *publicizer) stepError(e *StepError, s func(string) string) {
	if e == nil {
		return
	}
	e.Text = s(e.Text)
	if e.GeneralCommissioning != nil {
		e.GeneralCommissioning.DebugText = s(e.GeneralCommissioning.DebugText)
	}
	if e.Attestation != nil {
		e.Attestation.Message = s(e.Attestation.Message)
	}
}

// macPattern finds a MAC address; addrPattern a run that may be an IP
// address, checked by netip.
var (
	macPattern  = regexp.MustCompile(`\b(?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}\b`)
	addrPattern = regexp.MustCompile(`[0-9A-Fa-f:.]*[:.][0-9A-Fa-f:.]*(?:%[A-Za-z0-9_.-]+)?`)
)

// replaceAddresses replaces every IP address in v by its hash, and
// reports how many it replaced.
func (p *publicizer) replaceAddresses(v string) (out string, n int) {
	out = addrPattern.ReplaceAllStringFunc(v, func(m string) string {
		trimmed := strings.TrimRight(m, ".:")
		a, err := netip.ParseAddr(trimmed)
		if err != nil || (a.Is4() && strings.Count(trimmed, ".") != 3) {
			return m
		}
		n++
		return p.ip(trimmed) + m[len(trimmed):]
	})
	return out, n
}

// scrubber is the free-text replacement: every known identifier, longest
// first, then any MAC and IP address.
func (p *publicizer) scrubber() func(string) string {
	type pair struct{ from, to string }
	var pairs []pair
	for from, to := range p.known {
		if len(from) >= 3 {
			pairs = append(pairs, pair{from, to})
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		return cmp.Or(cmp.Compare(len(b.from), len(a.from)), strings.Compare(a.from, b.from))
	})
	args := make([]string, 0, 2*len(pairs))
	for _, pr := range pairs {
		args = append(args, pr.from, pr.to)
	}
	known := strings.NewReplacer(args...)
	return func(v string) string {
		if v == "" {
			return v
		}
		v = known.Replace(v)
		v = macPattern.ReplaceAllStringFunc(v, func(m string) string { return p.token("mac", strings.ToLower(m)) })
		v, _ = p.replaceAddresses(v)
		return v
	}
}

// publicAttrClass is the hash class of a log attribute key whose value
// identifies a home, a network or a person: "addr" for addresses.
func publicAttrClass(key string) (string, bool) {
	k := key
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	switch k {
	case "address", "addresses", "peer", "src", "target", "targets", "srv_target", "listen":
		return "addr", true
	case "host", "hostname", "host_name":
		return "host", true
	case "instance", "candidate", "qname":
		return "instance", true
	case "ssid", "network_name", "ext_address", "ext_pan_id", "extended_pan_id", "mesh_local_prefix", "pan_id", "network_id":
		return "net", true
	case "node_id", "node", "client_node_id", "source_node_id", "noc_subject_node_id", "monitored_subject", "uri_node":
		return "node", true
	case "fabric_id", "noc_subject_fabric_id", "fabric":
		return "fabric", true
	case "serial", "skid", "akid", "subject", "rotating_id", "resumption_id":
		return "id", true
	case "mac", "adapter", "file", "url":
		return "id", true
	}
	return "", false
}

// ClassOf is a's class.
func ClassOf(a netip.Addr) AddressClass {
	a = a.Unmap()
	switch {
	case a.IsLoopback():
		return ClassLoopback
	case a.IsMulticast():
		return ClassMulticast
	case a.Is4() && a.IsLinkLocalUnicast():
		return ClassIPv4LinkLocal
	case a.Is4() && a.IsPrivate():
		return ClassIPv4Private
	case a.Is4():
		return ClassIPv4
	case a.IsLinkLocalUnicast():
		return ClassLinkLocal
	case a.IsPrivate():
		return ClassULA
	case a.IsGlobalUnicast():
		return ClassGlobal
	}
	return ClassOther
}
