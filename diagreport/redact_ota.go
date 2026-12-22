// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"net/netip"
	"net/url"
	"strings"
)

// ota replaces an ota body's identifiers
// (notes/reads/2026-12-14-fact-ota-camera-report.md §C): the peer's node
// id is hashed; the image URI keeps its scheme and the hash of its host
// — a bdx:// URI's host is the provider's node id, an https:// URI's a
// vendor host — and drops user info, path (the file designator) and
// query; the token's fingerprint is hashed again. Versions, statuses,
// reasons, BDX codes, VID and PID stay: they are the diagnosis.
func (p *publicizer) ota(b *OTARecord) {
	b.Peer = p.token("node", b.Peer)
	if b.ImageURI != "" {
		pub := p.uri(b.ImageURI)
		if u, err := url.Parse(b.ImageURI); err == nil {
			// The file designator (ota/<file name>) names the stored image:
			// free text that quotes it gets its hash.
			if d := strings.TrimPrefix(u.Path, "/"); len(d) >= 3 {
				p.known[d] = p.opaque(d)
			}
		}
		b.ImageURI = pub
	}
	if b.Token != nil {
		b.Token.ID = p.token("token", b.Token.ID)
	}
}

// uri is a URI with only its scheme and its host's hash: never its user
// info, path or query.
func (p *publicizer) uri(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return p.token("uri", raw)
	}
	host := u.Hostname()
	class := "host"
	if strings.EqualFold(u.Scheme, "bdx") {
		class = "node"
	}
	if host == "" {
		return strings.ToLower(u.Scheme) + "://"
	}
	if p.hashes[host] {
		// Free text whose host the known identifiers already replaced: one
		// host keeps one hash.
		return strings.ToLower(u.Scheme) + "://" + host + "/…"
	}
	return strings.ToLower(u.Scheme) + "://" + p.token(class, host) + "/…"
}

// camera replaces a camera body's identifiers (fact note §C): the camera's
// node id and the ICE servers' hosts are hashed — scheme and port stay
// (decided for wave E) — and each candidate's address is replaced by its
// class's hash, an mDNS name by its own hash; candidate type and
// transport stay. No SDP body, credential or user name is recorded in
// either variant.
func (p *publicizer) camera(b *CameraSession) {
	b.Node = p.token("node", b.Node)
	for i := range b.Request.ICEServers {
		s := &b.Request.ICEServers[i]
		s.Host = p.iceHost(s.Host)
	}
	for i := range b.Signals {
		for j := range b.Signals[i].Candidates {
			c := &b.Signals[i].Candidates[j]
			switch {
			case c.Address == "":
			case c.MDNS:
				c.Address = p.token("mdns", c.Address)
			default:
				c.Address = p.ip(c.Address)
			}
		}
	}
}

// iceHost hashes an ICE server's host: an address in its class, a name
// as a host.
func (p *publicizer) iceHost(h string) string {
	if h == "" {
		return ""
	}
	if a, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return p.ip(a.String())
	}
	return p.token("host", h)
}

// otaText scrubs an ota body's free text.
func (p *publicizer) otaText(b *OTARecord, s func(string) string) {
	for i := range b.Lookups {
		b.Lookups[i].Error = s(b.Lookups[i].Error)
	}
	for i := range b.Queries {
		b.Queries[i].Error = s(b.Queries[i].Error)
	}
	for i := range b.Transfers {
		b.Transfers[i].Error = s(b.Transfers[i].Error)
	}
	for i := range b.Applies {
		b.Applies[i].Error = s(b.Applies[i].Error)
	}
	for i := range b.Events {
		b.Events[i].Text = s(b.Events[i].Text)
	}
}
