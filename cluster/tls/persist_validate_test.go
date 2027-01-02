// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestLoadRefusesARecordTheServerCannotWrite: a stored table with an id
// two entries hold, an id at the bound or an allocator past it is
// ErrStore, not a server whose allocator hands out an id above the
// bound or never returns.
func TestLoadRefusesARecordTheServerCannotWrite(t *testing.T) {
	keys := &mockKeys{invalid: map[string]bool{}}
	for name, raw := range map[string]string{
		"duplicate CAID":    `{"roots":[{"fabric":1,"caid":3,"certificate":"AA=="},{"fabric":2,"caid":3,"certificate":"AQ=="}]}`,
		"CAID at the bound": `{"roots":[{"fabric":1,"caid":65534,"certificate":"AA=="}]}`,
		"duplicate CCDID":   `{"clients":[{"fabric":1,"ccdid":7},{"fabric":1,"ccdid":7}]}`,
		"allocator past":    `{"nextRoot":65535}`,
		"client allocator":  `{"nextClient":65535}`,
	} {
		st := &mapStore{m: map[string]string{"tls.certificates:k": raw}}
		_, err := tls.NewCertificateManagement(context.Background(), tls.CertificateManagementConfig{
			Version:             versiontest.Profile(),
			MaxRootCertificates: 5, MaxClientCertificates: 5, Port: keys, Store: st, Key: "k",
		})
		if !errors.Is(err, tls.ErrStore) {
			t.Errorf("%s: %v, want ErrStore", name, err)
		}
	}
	for name, raw := range map[string]string{
		"duplicate endpoint id": `{"endpoints":[{"fabric":1,"endpointId":2},{"fabric":2,"endpointId":2}]}`,
		"endpoint id 0xFFFF":    `{"endpoints":[{"fabric":1,"endpointId":65535}]}`,
	} {
		st := &mapStore{m: map[string]string{"tls.endpoints:k": raw}}
		_, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Store: st, Key: "k"})
		if !errors.Is(err, tls.ErrStore) {
			t.Errorf("%s: %v, want ErrStore", name, err)
		}
	}
}

// An endpoint an earlier release saved with a bare count is named in the log
// and removable: nobody is known who would give the count back. A record with
// holders keeps theirs and logs nothing.
func TestLoadNamesTheEndpointsWithABareCount(t *testing.T) {
	st := &mapStore{m: map[string]string{"tls.endpoints:k": `{"endpoints":[
		{"fabric":1,"endpointId":2,"hostname":"YWFhYQ==","port":1,"caid":1,"referenceCount":3},
		{"fabric":1,"endpointId":3,"hostname":"YWFhYQ==","port":1,"caid":1,"referenceCount":0},
		{"fabric":1,"endpointId":4,"hostname":"YWFhYQ==","port":1,"caid":1,"holders":{"push":1}}]}`}}
	var log bytes.Buffer
	m, err := tls.NewClientManagement(t.Context(), tls.ClientManagementConfig{
		Version: versiontest.Profile(), MaxProvisioned: 5, Store: st, Key: "k", Logger: slog.New(slog.NewTextHandler(&log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := log.String(); strings.Count(got, "references.unknown") != 1 || !strings.Contains(got, "endpoint_id=2") || !strings.Contains(got, "count=3") {
		t.Errorf("logged %q, want endpoint 2 with its count alone", got)
	}
	if err := m.MutateEndpointReferenceCount(t.Context(), "push", 1, 2, 1); err != nil {
		t.Fatal(err)
	}
	if raw := st.m["tls.endpoints:k"]; strings.Contains(raw, "referenceCount") {
		t.Errorf("the count is saved again: %s", raw)
	}
}
