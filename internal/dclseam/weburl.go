// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam

import "net/url"

// WebURL is raw when it is a URL a host can show as a link to a page, http://
// or https:// with a host, and "" for anything else. A vendor writes its URLs
// into the ledger and into an OTA image's header as it likes, and every one the
// module hands to a host passes here.
func WebURL(raw string) string {
	// Parse lowers the scheme.
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return ""
	}
	return raw
}
