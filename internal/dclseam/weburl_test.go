// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam_test

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/dclseam"
)

func TestWebURL(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{
		"https://example.com", "http://example.com/a?b=c#d", "HTTPS://Example.com/", "https://[2001:db8::1]:8443/x", "https://exämple.com/ä",
	} {
		if got := dclseam.WebURL(keep); got != keep {
			t.Errorf("WebURL(%q) = %q, want it unchanged", keep, got)
		}
	}
	for _, clear := range []string{
		"", "example.com", "www.example.com/x", "//example.com", "javascript:alert(1)", "java\nscript:alert(1)", " https://example.com",
		"data:text/html,x", "file:///etc/hosts", "ftp://example.com", "https:", "https:///path", "https:example.com", "http://:80/", "https://%zz",
	} {
		if got := dclseam.WebURL(clear); got != "" {
			t.Errorf("WebURL(%q) = %q, want it cleared", clear, got)
		}
	}
}
