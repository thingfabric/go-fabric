// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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
	// hashes are the hashes [publicizer.token] gave: free text the known
	// identifiers already replaced is not hashed a second time.
	hashes map[string]bool
}

func newPublicizer(r *Report) *publicizer {
	salt := r.Salt
	if len(salt) == 0 {
		// A report without its salt (one built by hand, or a public one
		// parsed back) gets a fresh random salt: its hashes then link to
		// nothing, never to a value anyone could derive from the report.
		salt = make([]byte, 16)
		_, _ = rand.Read(salt)
	}
	return &publicizer{salt: salt, known: map[string]string{}, hashes: map[string]bool{}}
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
	p.hashes[t] = true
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
	pb.Input.ThreadNetworkName = p.token("net", pb.Input.ThreadNetworkName)
	if id := pb.Input.ThreadExtPANID; id != "" {
		pb.Input.ThreadExtPANID = p.token("net", id)
		p.known[strings.ToUpper(id)] = pb.Input.ThreadExtPANID
	}
	env := &r.Environment
	env.Hostname = ""
	for i := range env.Interfaces {
		env.Interfaces[i].Name = p.iface(env.Interfaces[i].Name)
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
	if c := r.Commissionee; c != nil {
		p.commissionee(c)
	}
	if b := r.Reachability; b != nil {
		p.reachability(b)
	}
	if b := r.Composition; b != nil {
		p.composition(b)
	}
	if b := r.Command; b != nil {
		p.command(b)
	}
	if b := r.OTA; b != nil {
		p.ota(b)
	}
	if b := r.Camera; b != nil {
		p.camera(b)
	}
	if b := r.Startup; b != nil {
		p.startup(b)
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
		p.sectionRef(&r.Sections[i])
	}
	p.freeText(r, pb)
}

// commissionee replaces a device-side body's identifiers: the
// advertisement's instance, the peers and BLE centrals, the Wi-Fi network
// names; the discriminators — the enhanced window's and the advertised
// one — are dropped (a 12-bit value a hash would not hide).
func (p *publicizer) commissionee(c *Commissionee) {
	c.Window.Discriminator = nil
	c.Advertisement.Discriminator = nil
	c.Advertisement.Instance = p.token("instance", c.Advertisement.Instance)
	for i := range c.Attempts {
		c.Attempts[i].Peer = p.peer(c.Attempts[i].Peer)
	}
	for i := range c.BLE {
		c.BLE[i].Peer = p.peer(c.BLE[i].Peer)
	}
	for i := range c.WindowBLE {
		c.WindowBLE[i].Peer = p.peer(c.WindowBLE[i].Peer)
	}
	for i := range c.Commands {
		c.Commands[i].SSID = p.token("ssid", c.Commands[i].SSID)
	}
}

// reachability replaces a reachability body's identifiers (fact note §5
// of notes/reads/2026-12-14-fact-reachability-report.md): node ids — the
// peer's, a subscriber's, a remover's subject — and DNS-SD instance and
// query names are hashed, a name as a whole (it is the compressed fabric
// id and the node id), addresses keep their class and port. Session and
// subscription ids, intervals, status codes, vendor ids and fabric
// indexes stay.
func (p *publicizer) reachability(b *Reachability) {
	b.NodeID = p.token("node", b.NodeID)
	b.Instance = p.token("instance", b.Instance)
	p.addresses(b.Addresses)
	for i := range b.Subscriptions {
		b.Subscriptions[i].Peer = p.token("node", b.Subscriptions[i].Peer)
	}
	for i := range b.Events {
		e := &b.Events[i]
		e.Peer = p.peer(e.Peer)
		e.NodeID = p.token("node", e.NodeID)
		e.Instance = p.token("instance", e.Instance)
	}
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
	if b := r.Reachability; b != nil {
		for i := range b.Events {
			b.Events[i].Text = s(b.Events[i].Text)
		}
	}
	if b := r.OTA; b != nil {
		p.otaText(b, s)
	}
	if b := r.Startup; b != nil {
		p.startupText(b, s)
	}
	if b := r.Camera; b != nil && b.Failure != nil {
		// A camera start's error text can quote an SDP or an ICE server
		// URL with its credentials; the failure's class and typed fields
		// carry what the public variant needs. The evidence is read again
		// from the body without the text, so no quoting of it — verbatim
		// or not — survives.
		if b.Failure.Text != "" {
			b.Failure.Text = ""
			r.Diagnosis.Evidence = cameraClassifier{}.Classify(r).Evidence
		}
	}
	if c := r.Commissionee; c != nil {
		for i := range c.Commands {
			c.Commands[i].DebugText = s(c.Commands[i].DebugText)
		}
		for i := range c.Network {
			c.Network[i].DebugText = s(c.Network[i].DebugText)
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

// attrs replaces the attribute values of the public variant: a key that
// names an identifier is hashed in its class; a key of publicKeys, and a
// value that is a number, a boolean or a duration, stays (free text is
// scrubbed afterwards); every other value is hashed. An allow-list, so a
// key the module adds later is hidden until it is classified.
func (p *publicizer) attrs(attrs []Attr) {
	for j := range attrs {
		a := &attrs[j]
		class, ok := publicAttrClass(a.Key)
		switch {
		case lastKey(a.Key) == "iface" || lastKey(a.Key) == "interface":
			a.Value = p.iface(a.Value)
		case ok && class == "addr":
			a.Value = p.ipList(a.Value)
		case ok:
			a.Value = p.token(class, a.Value)
		case publicKeys[lastKey(a.Key)] || plainValue(a.Value):
		default:
			a.Value = p.token("v", a.Value)
		}
	}
}

// sectionRef replaces a section's reference to the host's report as
// [SectionRef] describes: a random-looking id stays, any other is hashed;
// a path that is not relative is dropped, and of one that is, a segment
// that is the id takes the id's public value, a segment without a digit
// or naming an API version (v1, v2, …: [apiVersionSegment]) stays and
// every other is hashed.
func (p *publicizer) sectionRef(sec *Section) {
	*sec = sec.Sanitized()
	ref := sec.Ref
	if ref == nil {
		return
	}
	id := ref.ID
	if !opaqueReportID.MatchString(id) {
		ref.ID = p.token("report", id)
	}
	if ref.Path == "" {
		return
	}
	segs := strings.Split(ref.Path, "/")
	for i, seg := range segs {
		switch {
		case id != "" && seg == id:
			segs[i] = ref.ID
		case apiVersionSegment.MatchString(seg):
		case strings.ContainsAny(seg, "0123456789"):
			segs[i] = p.token("v", seg)
		}
	}
	ref.Path = strings.Join(segs, "/")
}

// apiVersionSegment is a path segment that names an API version — "v"
// and one to three digits, as api/v1/… — and with it no installation,
// so the public variant keeps it (issue 810).
var apiVersionSegment = regexp.MustCompile(`^v\d{1,3}$`)

// opaqueReportID is the shape of a random report id: an optional
// lower-case prefix and a hyphen, then 16 to 64 lower-case hex digits
// (64 bits at least) — [Report].ID's, and a host's that follows it.
var opaqueReportID = regexp.MustCompile(`^([a-z]{1,16}-)?[0-9a-f]{16,64}$`)

// publicKeys are the attribute keys whose text the public variant keeps:
// descriptions, states and errors, which name no identifier of their
// own (the free-text scrubber still replaces any it finds); and a
// device's model, paramset and parameter, which name a product type or a
// schema entry, never one installation.
var publicKeys = map[string]bool{
	"err": true, "error": true, "reason": true, "why": true, "hint": true, "step": true, "phase": true,
	"state": true, "status": true, "result": true, "outcome": true, "code": true, "kind": true,
	"transport": true, "origin": true, "event": true, "discovery": true, "command": true,
	"attribute": true, "cluster": true, "check": true, "level": true, "policy": true, "mode": true,
	"role": true, "direction": true, "code_kind": true, "entry": true, "subsystem": true,
	"protocol": true, "opcode": true, "message": true, "detail": true,
	"model": true, "paramset": true, "parameter": true,
}

// lastKey is key's last dotted segment (a group's attribute).
func lastKey(key string) string {
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// plainValue reports a value that is a number, a boolean or a duration.
func plainValue(v string) bool {
	if v == "" || v == "true" || v == "false" {
		return true
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return true
	}
	if _, err := time.ParseDuration(v); err == nil {
		return true
	}
	return false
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
	// urlPattern finds a URI with an authority (https://, bdx://, turns:
	// URLs have none and are scrubbed by their host): its user info, path
	// and query may carry credentials, tokens and file names.
	urlPattern = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>|]+`)
	// secretHexPattern finds a hex run of 16 bytes or more: an update
	// token, a key or a digest a free text quotes (a node id is 8 bytes and
	// a known identifier).
	secretHexPattern = regexp.MustCompile(`\b[0-9A-Fa-f]{32,}\b`)
)

// replaceAddresses replaces every IP address in v by its hash, and
// reports how many it replaced.
func (p *publicizer) replaceAddresses(v string) (out string, n int) {
	out = addrPattern.ReplaceAllStringFunc(v, func(m string) string {
		trimmed := strings.TrimRight(m, ".:")
		a, err := netip.ParseAddr(trimmed)
		if err != nil {
			// An IPv4 address with its port (a socket error's
			// "192.168.1.10:5580->…") matches as one run; an IPv6 one
			// carries brackets and matches without them.
			ap, perr := netip.ParseAddrPort(trimmed)
			if perr != nil || !ap.Addr().Is4() {
				return m
			}
			host := trimmed[:strings.LastIndexByte(trimmed, ':')]
			if strings.Count(host, ".") != 3 {
				return m
			}
			n++
			return p.ip(host) + m[len(host):]
		}
		if a.Is4() && strings.Count(trimmed, ".") != 3 {
			return m
		}
		n++
		return p.ip(trimmed) + m[len(trimmed):]
	})
	return out, n
}

// scrubber is the free-text replacement: every known identifier, longest
// first and in any letter case — a log line may print a node id or an
// instance name in lower case where the record holds it in upper case —
// then any URI with an authority (scheme and host hash only), then any MAC
// and IP address.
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
	to := make(map[string]string, len(pairs))
	alts := make([]string, 0, len(pairs))
	for _, pr := range pairs {
		k := strings.ToLower(pr.from)
		if _, dup := to[k]; dup {
			continue
		}
		to[k] = pr.to
		alts = append(alts, regexp.QuoteMeta(pr.from))
	}
	var known *regexp.Regexp
	if len(alts) > 0 {
		known = regexp.MustCompile("(?i)" + strings.Join(alts, "|"))
	}
	return func(v string) string {
		if v == "" {
			return v
		}
		if known != nil {
			v = known.ReplaceAllStringFunc(v, func(m string) string { return to[strings.ToLower(m)] })
		}
		v = urlPattern.ReplaceAllStringFunc(v, p.uri)
		v = secretHexPattern.ReplaceAllStringFunc(v, func(m string) string { return p.token("opaque", strings.ToLower(m)) })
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
	case "name", "network", "proxy", "device", "service", "label", "node_label", "peripheral":
		return "id", true
	case "address", "addresses", "peer", "src", "target", "targets", "srv_target", "listen", "central":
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
