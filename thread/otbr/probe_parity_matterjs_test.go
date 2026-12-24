// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// The ten cases of matter.js packages/thread-br-client/test/
// OtbrRestProbeTest.ts at effbe2151, ported by meaning. What holds of
// CaseNormalizerTest.ts here, a record that reads alike in both key casings,
// is TestTranslateReadsBothKeyCasings.

// probe is the capability [Probe] finds, nil for a miss.
func probe(t *testing.T, s *stub, timeout time.Duration) *Capability {
	t.Helper()
	c, ok, err := Probe(context.Background(), Config{Host: "br.example", Port: 8081, Timeout: timeout, HTTPClient: &http.Client{Transport: s}})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	return &c
}

// OtbrRestProbeTest.ts:32-52.
func TestOtbrRestProbePascalLegacy(t *testing.T) {
	t.Parallel()
	s := newStub().on("GET", "/node", 200, otbrtest.NodePascal).on("GET", "/api/diagnostics", 404, "").on("GET", "/diagnostics", 200, "[]")
	c := probe(t, s, 500*time.Millisecond)
	if c == nil || c.KeyFormat != KeyFormatPascal || c.DiagnosticsAPI != DiagnosticsAPILegacy || c.NetworkName != "TestNet" ||
		hexOf(c.ExtPANID) != "1122334455667788" || c.BaseURL != "http://br.example:8081" || c.ProbedAt.IsZero() {
		t.Errorf("capability %+v", c)
	}
}

// OtbrRestProbeTest.ts:54-71.
func TestOtbrRestProbeCamelCollection(t *testing.T) {
	t.Parallel()
	s := newStub().on("GET", "/node", 200, otbrtest.NodeCamel).on("GET", "/api/diagnostics", 200, "[]")
	c := probe(t, s, 500*time.Millisecond)
	if c == nil || c.KeyFormat != KeyFormatCamel || c.DiagnosticsAPI != DiagnosticsAPICollection || c.NetworkName != "MockThread" ||
		hexOf(c.ExtPANID) != "1122334455667799" {
		t.Errorf("capability %+v", c)
	}
}

// OtbrRestProbeTest.ts:73-86.
func TestOtbrRestProbeNoDiagnostics(t *testing.T) {
	t.Parallel()
	s := newStub().on("GET", "/node", 200, otbrtest.NodeCamel).on("GET", "/api/diagnostics", 404, "").on("GET", "/diagnostics", 404, "")
	if c := probe(t, s, 500*time.Millisecond); c == nil || c.DiagnosticsAPI != DiagnosticsAPINone {
		t.Errorf("capability %+v", c)
	}
}

// OtbrRestProbeTest.ts:88-103: the probe reads /node and the diagnostics
// statuses, never /api/actions.
func TestOtbrRestProbeNeverFetchesActions(t *testing.T) {
	t.Parallel()
	s := newStub().on("GET", "/node", 200, otbrtest.NodeCamel).on("GET", "/api/diagnostics", 200, "[]")
	probe(t, s, 500*time.Millisecond)
	seen := make([]string, 0, len(s.requests))
	for _, r := range s.requests {
		seen = append(seen, r.url)
	}
	if !slices.Equal(seen, []string{"http://br.example:8081/node", "http://br.example:8081/api/diagnostics"}) {
		t.Errorf("requests %v", seen)
	}
}

// OtbrRestProbeTest.ts:105-187: a network error, a body that is not JSON,
// an object without networkName/extPanId, an empty object, an error
// status and a timeout are all "not an OTBR".
func TestOtbrRestProbeMisses(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]*stub{
		"garbage":       newStub().on("GET", "/node", 200, "not even json"),
		"no fields":     newStub().on("GET", "/node", 200, `{"foo":1}`),
		"empty object":  newStub().on("GET", "/node", 200, `{}`),
		"error status":  newStub().on("GET", "/node", 500, "err"),
		"network error": {routes: map[string]func(*http.Request) (*http.Response, error){"GET /node": func(*http.Request) (*http.Response, error) { return nil, errors.New("fetch failed") }}},
		"timeout": {routes: map[string]func(*http.Request) (*http.Response, error){"GET /node": func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}}},
	} {
		if c := probe(t, s, 20*time.Millisecond); c != nil {
			t.Errorf("%s: capability %+v, want none", name, c)
		}
	}
	if _, _, err := Probe(context.Background(), Config{}); err == nil {
		t.Error("a probe without a host")
	}
}

// detectKeyFormat (caseNormalizer.ts:32-47): any upper-case first letter
// is pascal, lower-case keys camel, no non-empty key no signal.
func TestDetectKeyFormat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		want KeyFormat
	}{
		{`{"networkName": 1, "State": 1}`, KeyFormatPascal},
		{`{"networkName": 1}`, KeyFormatCamel},
		{`{"": 1, "networkName": 1}`, KeyFormatCamel},
		{`{}`, ""},
		{`{"": 1}`, ""},
		{`[{"State": 1}]`, ""},
	} {
		if got := keyFormat(json.RawMessage(c.in)); got != c.want {
			t.Errorf("%s: %q, want %q", c.in, got, c.want)
		}
	}
}
