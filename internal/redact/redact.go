// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package redact takes secret values out of texts: those the diagnostic
// recorders keep and those a device answers a commissioning with.
package redact

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/thread"
)

// Values is a replacer that puts "[redacted]" in the place of every value of at
// least four characters. A value that begins with another one goes as a whole.
func Values(values []string) *strings.Replacer {
	// The replacer prefers the pair it was given first.
	longest := slices.Clone(values)
	slices.SortStableFunc(longest, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, s := range longest {
		if len(s) >= 4 {
			pairs = append(pairs, s, "[redacted]")
		}
	}
	return strings.NewReplacer(pairs...)
}

// Commissioning are the secret values a commissioning sends to a device or
// proves to it: the passcode as written and zero-padded, the Wi-Fi credentials,
// and the Thread dataset with its network key and PSKc, in hex and as they are.
// Credentials that are empty add nothing.
func Commissioning(passcode uint32, wifiCredentials string, dataset []byte) []string {
	out := []string{strconv.FormatUint(uint64(passcode), 10), fmt.Sprintf("%08d", passcode), wifiCredentials}
	octets := func(b []byte) {
		h := hex.EncodeToString(b)
		out = append(out, h, strings.ToUpper(h), string(b))
	}
	octets(dataset)
	if v, err := thread.NewDatasetView(dataset); err == nil {
		for _, get := range []func() ([]byte, error){v.NetworkKey, v.PSKc} {
			if k, err := get(); err == nil {
				octets(k)
			}
		}
	}
	return out
}
