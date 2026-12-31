// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"cmp"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// eventName is the message of a record of this module's log: a dotted name
// of its own vocabulary, which free text's identifiers do not occur in.
var eventName = regexp.MustCompile(`^matter(\.[a-z0-9_]+){2,}$`)

// vocabulary is a term of a protocol's vocabulary as a peer or a host
// states one: a codec's name, a transport, a URL's scheme, a port.
var vocabulary = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/-]{0,31}$`)

// The shapes of the identifiers free text is searched for besides those the
// report names.
var (
	// urlPattern finds a URI with an authority (https://, bdx://, turns:
	// URLs have none and are scrubbed by their host): its user info, path
	// and query may carry credentials, tokens and file names.
	urlPattern = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>|]+`)
	// codePattern finds an onboarding code: a QR code's payload, or a manual
	// code's 11 or 21 digits, also in the groups they are printed in.
	codePattern = regexp.MustCompile(`\bMT:[A-Z0-9.-]{10,}|\b\d{4}-?\d{3}-?\d{4}(?:-?\d{5}-?\d{5})?\b`)
	// keyPattern finds 32 bytes or more in base64 with their padding.
	keyPattern = regexp.MustCompile(`[A-Za-z0-9+/_-]{42,}=`)
	// mailPattern finds a mail address.
	mailPattern = regexp.MustCompile(`\b[A-Za-z0-9._+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+\b`)
	// pathPattern finds an absolute file path of two segments or more, or a
	// Windows one, after what may stand before a path.
	pathPattern = regexp.MustCompile(`(^|[\s"'(=:\[])(/[^\s"':;,()\[\]/]+(?:/[^\s"':;,()\[\]/]+)+|[A-Za-z]:\\[^\s"':;,()]+)`)
	// instancePattern finds an operational instance name.
	instancePattern = regexp.MustCompile(`\b[0-9A-Fa-f]{16}-[0-9A-Fa-f]{16}\b`)
	// subtypePattern finds the DNS-SD subtypes that carry a compressed
	// fabric id or a discriminator.
	subtypePattern = regexp.MustCompile(`\b_(?:I[0-9A-Fa-f]{16}|[LS]\d{1,4})\b`)
	// localPattern finds a name under .local; the service labels it may end
	// in name none.
	localPattern = regexp.MustCompile(`(?i)([\pL\pN_-]+(?:\.[\pL\pN_-]+)*)(\.local)\b`)
	// ifacePattern finds an interface name with a MAC address in it.
	ifacePattern = regexp.MustCompile(`\b[a-z]{2,4}[0-9A-Fa-f]{12}\b`)
	// macPattern finds a MAC address, in pairs or in groups of four.
	macPattern = regexp.MustCompile(`\b(?:(?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}|(?:[0-9A-Fa-f]{4}\.){2}[0-9A-Fa-f]{4})\b`)
	// addrPattern finds a run that may be an IP address, checked by netip.
	addrPattern = regexp.MustCompile(`[0-9A-Fa-f:.]*[:.][0-9A-Fa-f:.]*(?:%[A-Za-z0-9_.-]+)?`)
	// hexPattern finds a hex run ([publicizer.hexRun]).
	hexPattern = regexp.MustCompile(`\b(?:0[xX][0-9A-Fa-f]{9,}|[0-9A-Fa-f]{12,})\b`)
	// numberedPattern finds a node id or a discriminator by the word before
	// it.
	numberedPattern = regexp.MustCompile(`(?i)\b((node(?:[ _]?id)?|discriminator)(?: is |[ =:]+))(0x[0-9a-f]+|\d+)\b`)
)

// eachMatch replaces each match of re in v by f of its groups.
func eachMatch(re *regexp.Regexp, v string, f func(m []string) string) string {
	return re.ReplaceAllStringFunc(v, func(m string) string { return f(re.FindStringSubmatch(m)) })
}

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
// then what has the shape of one.
func (p *publicizer) scrubber() func(string) string {
	known := p.knownReplacer()
	return func(v string) string {
		if v == "" {
			return v
		}
		return p.shapes(known(v))
	}
}

// knownReplacer replaces the identifiers the report names.
func (p *publicizer) knownReplacer() func(string) string {
	froms := make([]string, 0, len(p.known))
	for from, to := range p.known {
		if len(from) >= 3 && from != to {
			froms = append(froms, from)
		}
	}
	if len(froms) == 0 {
		return func(v string) string { return v }
	}
	slices.SortFunc(froms, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b))
	})
	to := make(map[string]string, len(froms))
	alts := make([]string, 0, len(froms))
	for _, from := range froms {
		k := strings.ToLower(from)
		if _, dup := to[k]; dup {
			continue
		}
		to[k] = p.known[from]
		alt := regexp.QuoteMeta(from)
		if p.words[k] && wordByte(from[0]) && wordByte(from[len(from)-1]) {
			alt = `\b` + alt + `\b`
		}
		alts = append(alts, alt)
	}
	re := regexp.MustCompile("(?i)" + strings.Join(alts, "|"))
	return func(v string) string {
		return re.ReplaceAllStringFunc(v, func(m string) string {
			if t, ok := to[strings.ToLower(m)]; ok {
				return t
			}
			// A letter whose other case the pattern folds and ToLower does
			// not: hidden, never left.
			return p.token("v", m)
		})
	}
}

// wordByte reports a byte the pattern \b counts to a word.
func wordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// shapes replaces in v what has the shape of an identifier.
func (p *publicizer) shapes(v string) string {
	v = urlPattern.ReplaceAllStringFunc(v, p.uri)
	v = codePattern.ReplaceAllLiteralString(v, attrHidden)
	v = pathPattern.ReplaceAllStringFunc(v, func(m string) string {
		lead := pathPattern.FindStringSubmatch(m)[1]
		return lead + p.path(m[len(lead):])
	})
	v = keyPattern.ReplaceAllStringFunc(v, func(m string) string { return p.token("opaque", m) })
	v = mailPattern.ReplaceAllStringFunc(v, func(m string) string { return p.token("mail", m) })
	v = instancePattern.ReplaceAllStringFunc(v, p.instance)
	v = subtypePattern.ReplaceAllStringFunc(v, func(m string) string {
		if m[1] == 'I' {
			return m[:2] + p.canonical("cfid", strings.ToUpper(m[2:]), m[2:])
		}
		return m[:2] + attrHidden
	})
	v = eachMatch(localPattern, v, p.localName)
	v = macPattern.ReplaceAllStringFunc(v, p.mac)
	v = ifacePattern.ReplaceAllStringFunc(v, p.iface)
	v = eachMatch(numberedPattern, v, func(m []string) string {
		if strings.EqualFold(m[2], "discriminator") {
			return m[1] + attrHidden
		}
		return m[1] + p.id64("node", m[3])
	})
	v = hexPattern.ReplaceAllStringFunc(v, p.hexRun)
	v, _ = p.replaceAddresses(v)
	return v
}

// localName replaces the name before .local; of a name under a service the
// service's labels stay, and a service's own name stays whole.
func (p *publicizer) localName(m []string) string {
	name, service := m[1], ""
	if strings.HasPrefix(name, "_") {
		return m[0]
	}
	if i := strings.Index(name, "._"); i >= 0 {
		name, service = name[:i], name[i:]
	}
	if service == "" {
		return p.host(name + m[2])
	}
	return p.instance(name) + service + m[2]
}

// hexRun is a hex run in the public variant: 12 digits are a MAC address,
// 16 a node id or an instance name, more a token, a key or a digest, and a
// run after 0x longer than 32 bits an id. 13 to 15 digits without a letter
// are a count or a time and stay, as does the report's own id.
func (p *publicizer) hexRun(m string) string {
	if p.hashes[m] || m == p.own {
		return m
	}
	digits, prefixed := strings.CutPrefix(strings.ToLower(m), "0x")
	switch n := len(digits); {
	case prefixed && n <= 16, n == 16:
		return p.id64("node", m)
	case n == 12:
		return p.mac(m)
	case n < 16 && !strings.ContainsAny(digits, "abcdef"):
		return m
	}
	return p.token("opaque", digits)
}
