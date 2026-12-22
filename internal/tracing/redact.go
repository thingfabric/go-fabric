// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tracing

import (
	"net/netip"
	"regexp"
	"strings"
)

// addrPattern finds the candidates of a network address in an error's
// text: a bracketed host with an optional port ("[fe80::1%en0]:5540"), a
// dotted IPv4 address with an optional port, and a bare IPv6 address with
// an optional zone. Each candidate is checked by netip before it is
// replaced, so a word with colons ("udp: write") is left alone.
var addrPattern = regexp.MustCompile(`\[[^\]\s]+\](:\d+)?|\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b|[0-9A-Fa-f]{0,4}(:[0-9A-Fa-f]{0,4}){2,7}(%[\w.-]+)?`)

// redactedAddr replaces an address in an error's text.
const redactedAddr = "<addr>"

// redact returns s with every network address replaced by "<addr>"
// (concept v16 rule T6: a send error of the transport names its
// destination, transport/udp's "udp: write [addr]: …").
func redact(s string) string {
	if !strings.ContainsAny(s, ".:") {
		return s
	}
	return addrPattern.ReplaceAllStringFunc(s, func(m string) string {
		if isAddr(m) {
			return redactedAddr
		}
		return m
	})
}

// isAddr reports whether m is an address, with or without port and zone.
func isAddr(m string) bool {
	if _, err := netip.ParseAddrPort(m); err == nil {
		return true
	}
	host := strings.TrimSuffix(strings.TrimPrefix(m, "["), "]")
	if i := strings.LastIndex(m, "]:"); i >= 0 && strings.HasPrefix(m, "[") {
		host = m[1:i]
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return false
}

// failure is the error a span fails with: the module's error, whose text
// names no network address. It unwraps to the module's error, so
// errors.Is and errors.As still find a sentinel or a typed status.
type failure struct {
	err error
	msg string
}

func (f failure) Error() string { return f.msg }
func (f failure) Unwrap() error { return f.err }

// redactErr returns err itself when its text names no address, and the
// redacted failure otherwise.
func redactErr(err error) error {
	msg := err.Error()
	if r := redact(msg); r != msg {
		return failure{err: err, msg: r}
	}
	return err
}
