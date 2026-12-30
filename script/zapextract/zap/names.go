// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"strings"
	"unicode"
)

// canonical is a name without case and punctuation: the two sources write one
// name differently ("GroupID" and "GroupId", "Wi-Fi" and "WiFi").
func canonical(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// elementName writes a name of the XML as the snapshot writes the names of
// clusters, attributes, commands, events and members: each word with one
// capital, an abbreviation and its plural too ("GetDeviceAuthURI" is
// "GetDeviceAuthUri", "MessageIDs" is "MessageIds"). The calibration holds
// it to the names of the base.
func elementName(s string) string {
	runes := []rune(s)
	var b strings.Builder
	upper := true
	at := func(i int, is func(rune) bool) bool { return i >= 0 && i < len(runes) && is(runes[i]) }
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upper = true
			continue
		}
		plural := at(i+1, func(n rune) bool { return n == 's' }) && !at(i+2, unicode.IsLower)
		switch {
		case upper:
			r = unicode.ToUpper(r)
		case unicode.IsUpper(r) && at(i-1, unicode.IsUpper) && (!at(i+1, unicode.IsLower) || plural):
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
		upper = false
	}
	return b.String()
}
