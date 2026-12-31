// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package otbr

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestDiagnosticsEntryBound: of an answer with one entry per device at most
// maxEntries are read, whichever way they are fetched.
func TestDiagnosticsEntryBound(t *testing.T) {
	t.Parallel()
	var many strings.Builder
	for i := range maxEntries + 500 {
		fmt.Fprintf(&many, `,{"extAddress":"%016x"}`, i)
	}
	list := "[" + many.String()[1:] + "]"
	s := newStub().on("GET", pathDiagnostics, 200, list).
		on("GET", pathDevices, 200, list).
		on("GET", pathDiagnosticsCollection, 200, `{"data":`+list+`}`)
	c := s.client(t)
	nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPILegacy)
	if err != nil || len(nodes) != maxEntries {
		t.Errorf("%d records, %v, want %d", len(nodes), err, maxEntries)
	}
	devices, err := c.Devices(t.Context())
	if err != nil || len(devices) != maxEntries {
		t.Errorf("%d devices, %v, want %d", len(devices), err, maxEntries)
	}
	results, err := c.DiagnosticsCollection(t.Context())
	if err != nil || len(results) != maxEntries {
		t.Errorf("%d results, %v, want %d", len(results), err, maxEntries)
	}
}

// TestDiagnosticsRecordWithoutDevice: a record with neither an extended
// address nor an RLOC16 is left out, one with either is kept.
func TestDiagnosticsRecordWithoutDevice(t *testing.T) {
	t.Parallel()
	c := newStub().on("GET", pathDiagnostics, 200,
		`[{},{"version":4},{"extAddress":"aaaaaaaaaaaaaaaa"},{"rloc16":"0x4800"},{"extAddress":"zz","rloc16":""}]`).client(t)
	nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPILegacy)
	if err != nil || len(nodes) != 2 || len(nodes[0].ExtMACAddress) != 8 || nodes[1].Rloc16 == nil {
		t.Errorf("nodes %+v, %v", nodes, err)
	}
}

// TestDefaultClientUsesNoProxy: the default client connects to the border
// router itself, whatever proxy the environment names.
func TestDefaultClientUsesNoProxy(t *testing.T) {
	t.Parallel()
	c, err := NewClient(Config{Host: "br.example"})
	if err != nil {
		t.Fatal(err)
	}
	if tr, ok := c.http.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Errorf("transport %T has a proxy", c.http.Transport)
	}
}
