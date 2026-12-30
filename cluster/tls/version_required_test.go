// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// TestConfigWithoutAVersionIsRefused: a constructor whose configuration names
// no Matter version says so, by the configuration's name, before anything else.
func TestConfigWithoutAVersionIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		build  func() error
	}{
		"NewCertificateManagement": {"tls.CertificateManagementConfig", func() error {
			_, err := tls.NewCertificateManagement(t.Context(), tls.CertificateManagementConfig{})
			return err
		}},
		"NewClientManagement": {"tls.ClientManagementConfig", func() error { _, err := tls.NewClientManagement(t.Context(), tls.ClientManagementConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
