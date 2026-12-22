// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// startup replaces a startup body's identifiers
// (notes/reads/2026-12-14-fact-startup-report.md §5): the store path by a
// token that keeps whether it is absolute and its extension, the lock
// holder's pid dropped, the listen addresses hashed but for an
// unspecified one, interface names that carry a MAC or user text, and
// every multicast group but the well-known mDNS ones.
func (p *publicizer) startup(b *Startup) {
	if s := b.Store; s != nil {
		s.Path = p.path(s.Path)
		if s.LockedBy != 0 {
			// The holder's pid as store.LockError prints it; a bare
			// number would rewrite every equal number of the report.
			p.known["pid "+strconv.Itoa(s.LockedBy)] = "pid " + p.token("pid", strconv.Itoa(s.LockedBy))
			s.LockedBy = 0
		}
	}
	if l := b.Listen; l != nil {
		l.Configured = p.listen(l.Configured)
		l.Bound = p.listen(l.Bound)
	}
	if m := b.MDNS; m != nil {
		for i := range m.Joins {
			m.Joins[i].Interface = p.iface(m.Joins[i].Interface)
			m.Joins[i].Group = p.group(m.Joins[i].Group)
		}
		for i := range m.Sends {
			m.Sends[i].Interface = p.iface(m.Sends[i].Interface)
		}
	}
}

// startupText scrubs a startup body's free text.
func (p *publicizer) startupText(b *Startup, s func(string) string) {
	if m := b.MDNS; m != nil {
		m.BindError, m.PublishError = s(m.BindError), s(m.PublishError)
		for i := range m.Joins {
			m.Joins[i].Error = s(m.Joins[i].Error)
		}
	}
	if f := b.Fabrics; f != nil {
		f.ListError = s(f.ListError)
		for i := range f.Failed {
			f.Failed[i].Error = s(f.Failed[i].Error)
		}
	}
}

// path is a file path's token: "/" first for an absolute path, the
// extension kept ("/path-1a2b3c4d.db"), so the report still tells a
// relative path and a database file apart without naming the directory
// (a user name, the installation's layout).
func (p *publicizer) path(v string) string {
	if v == "" {
		return ""
	}
	if t, ok := p.known[v]; ok {
		return t
	}
	t := p.token("path", v) + pathExt(v)
	if absPath(v) {
		t = "/" + t
	}
	p.known[v] = t
	// An error text quotes the path with %q: a Windows path's backslashes
	// are doubled there.
	if q := strconv.Quote(v); q[1:len(q)-1] != v {
		p.known[q[1:len(q)-1]] = t
	}
	p.hashes[t] = true
	return t
}

// windowsAbs is a Windows drive or UNC path.
var windowsAbs = regexp.MustCompile(`^([A-Za-z]:[\\/]|\\\\)`)

// absPath reports an absolute path of either operating system's form,
// whichever one the report is read on.
func absPath(v string) bool { return strings.HasPrefix(v, "/") || windowsAbs.MatchString(v) }

// pathExt is v's extension, with either separator.
func pathExt(v string) string {
	if i := strings.LastIndexAny(v, `/\`); i >= 0 {
		v = v[i+1:]
	}
	return filepath.Ext(v)
}

// listen is a listen address with its IP hashed; an unspecified address
// ("[::]:5540") names nothing and stays.
func (p *publicizer) listen(v string) string {
	if ap, err := netip.ParseAddrPort(v); err == nil && ap.Addr().IsUnspecified() {
		return v
	}
	return p.peer(v)
}

// ifaceKept matches an interface name the public variant keeps: a
// kernel-style name ("eth0", "wlan0", "enp3s0", "en0", "docker0").
var ifaceKept = regexp.MustCompile(`^[a-z0-9.-]+$`)

// ifaceMAC matches the 12 hex digits a name like enx<mac> or wlx<mac>
// carries (and a bridge's id, br-<id>).
var ifaceMAC = regexp.MustCompile(`[0-9a-fA-F]{12}`)

// iface is an interface name as the public variant shows it: a
// kernel-style name kept — its kind is the evidence the container finding
// rests on — and a name that carries a MAC or is not kernel-style (a
// Windows or macOS friendly name is user text) replaced by a token, the
// letters before a MAC kept ("enx" + token).
func (p *publicizer) iface(name string) string {
	if name == "" || (ifaceKept.MatchString(name) && !ifaceMAC.MatchString(name)) {
		return name
	}
	if loc := ifaceMAC.FindStringIndex(name); loc != nil && ifaceKept.MatchString(name) {
		if t, ok := p.known[name]; ok {
			return t
		}
		t := name[:loc[0]] + p.token("iface", name)
		p.known[name] = t
		p.hashes[t] = true
		return t
	}
	return p.token("iface", name)
}

// wellKnownGroups are the multicast groups the public variant keeps: the
// mDNS groups. A Matter group's multicast address encodes its fabric and
// group id and is hashed like a fabric id.
var wellKnownGroups = map[string]bool{"ff02::fb": true, "224.0.0.251": true}

// group is a multicast group as the public variant shows it.
func (p *publicizer) group(v string) string {
	if v == "" || wellKnownGroups[strings.ToLower(v)] {
		return v
	}
	return p.ip(v)
}
