// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// imageURI is an OTA image URI in the public variant ([publicizer.uri]).
// Its file designator (ota/<file name>) names the stored image: free text
// that quotes it gets its hash.
func (p *publicizer) imageURI(raw string) string {
	if raw == "" {
		return ""
	}
	pub := p.uri(raw)
	if u, err := url.Parse(raw); err == nil {
		if d := strings.TrimPrefix(u.Path, "/"); len(d) >= 3 {
			p.know(d, p.opaque(d))
		}
	}
	return pub
}

// uri is a URI in the public variant: the scheme, the host hashed and
// nothing else — its user info, path and query may carry credentials,
// tokens and file names.
func (p *publicizer) uri(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return p.token("uri", raw)
	}
	scheme := strings.ToLower(u.Scheme) + "://"
	host := u.Hostname()
	switch {
	case host == "":
		return scheme
	case p.hashes[host]:
		// Free text whose host the known identifiers already replaced: one
		// host keeps one hash.
	case scheme == "bdx://":
		host = p.id64("node", host)
	default:
		host = p.host(host)
	}
	return scheme + host + "/…"
}

// pid remembers an instance lock holder's process id as store.LockError
// and the diagnosis state it; a bare number would rewrite every equal
// number of the report.
func (p *publicizer) pid(v string) {
	t := "pid-" + p.sum("pid "+v)
	p.know("pid "+v, "pid "+t)
	p.know("process "+v, "process "+t)
}

// path is a file path's hash; it keeps whether the path is absolute and
// its extension, which name the file's kind.
func (p *publicizer) path(v string) string {
	if v == "" {
		return ""
	}
	if t, ok := p.known[v]; ok {
		return t
	}
	t := "path-" + p.sum(v) + pathExt(v)
	if absPath(v) {
		t = "/" + t
	}
	p.hashes[t] = true
	p.know(v, t)
	return t
}

// windowsAbs is a Windows absolute path: a drive letter or a UNC share.
var windowsAbs = regexp.MustCompile(`^([A-Za-z]:[\\/]|\\\\)`)

// absPath reports an absolute path on any platform: a report may be
// rendered on another one than it was recorded on.
func absPath(v string) bool { return strings.HasPrefix(v, "/") || windowsAbs.MatchString(v) }

// pathExt is v's extension after the last separator of either platform.
func pathExt(v string) string {
	if i := strings.LastIndexAny(v, `/\`); i >= 0 {
		v = v[i+1:]
	}
	return filepath.Ext(v)
}

// listen is a listen address: an unspecified one stays (it is a default,
// no identifier), any other is hashed as a peer's.
func (p *publicizer) listen(v string) string {
	if ap, err := netip.ParseAddrPort(v); err == nil && ap.Addr().IsUnspecified() {
		return v
	}
	return p.peer(v)
}

// ifaceKept is an interface name the public variant keeps: a kernel's
// (eth0, br0, wlan0.10, docker0), lower case without a space.
var ifaceKept = regexp.MustCompile(`^[a-z0-9.-]+$`)

// ifaceMAC is an interface name's MAC digits (Linux names a USB or a
// wireless adapter enx…, wlx… after its address).
var ifaceMAC = regexp.MustCompile(`[0-9a-fA-F]{12}`)

// iface keeps an interface name that is a plain kernel name and replaces
// one that carries a MAC or a friendly name ("Wi-Fi 2") by a hash.
func (p *publicizer) iface(name string) string {
	if name == "" || p.hashes[name] || (ifaceKept.MatchString(name) && !ifaceMAC.MatchString(name)) {
		return name
	}
	t := "iface-" + p.sum(name)
	if loc := ifaceMAC.FindStringIndex(name); loc != nil && ifaceKept.MatchString(name) {
		t = name[:loc[0]] + t
	}
	p.hashes[t] = true
	p.know(name, t)
	return t
}

// wellKnownGroups are the mDNS multicast groups (RFC 6762 §3): the same
// on every host, so they name nothing.
var wellKnownGroups = map[string]bool{"ff02::fb": true, "224.0.0.251": true}

// group is a multicast group: the mDNS ones stay, any other is hashed as
// an address.
func (p *publicizer) group(v string) string {
	if v == "" || wellKnownGroups[strings.ToLower(v)] {
		return v
	}
	return p.ip(v)
}
