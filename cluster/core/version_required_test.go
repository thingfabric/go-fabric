// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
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
		"NewAccessControl": {"core.AccessControlConfig", func() error { _, err := core.NewAccessControl(t.Context(), core.AccessControlConfig{}); return err }},
		"NewActions":       {"core.ActionsConfig", func() error { _, err := core.NewActions(core.ActionsConfig{}); return err }},
		"NewAdministratorCommissioning": {"core.AdministratorCommissioningConfig", func() error {
			_, err := core.NewAdministratorCommissioning(core.AdministratorCommissioningConfig{})
			return err
		}},
		"NewBasicInformation":              {"core.BasicInformationConfig", func() error { _, err := core.NewBasicInformation(core.BasicInformationConfig{}); return err }},
		"NewBinding":                       {"core.BindingConfig", func() error { _, err := core.NewBinding(core.BindingConfig{}); return err }},
		"NewBridgedDeviceBasicInformation": {"core.BridgedConfig", func() error { _, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{}); return err }},
		"NewCommissionerControl":           {"core.CommissionerControlConfig", func() error { _, err := core.NewCommissionerControl(core.CommissionerControlConfig{}); return err }},
		"NewDescriptor":                    {"core.DescriptorConfig", func() error { _, err := core.NewDescriptor(core.DescriptorConfig{}); return err }},
		"NewDiagnosticLogs":                {"core.DiagnosticLogsConfig", func() error { _, err := core.NewDiagnosticLogs(core.DiagnosticLogsConfig{}); return err }},
		"NewEcosystemInformation":          {"core.EcosystemInformationConfig", func() error { _, err := core.NewEcosystemInformation(core.EcosystemInformationConfig{}); return err }},
		"NewEthernetNetworkDiagnostics": {"core.EthernetNetworkDiagnosticsConfig", func() error {
			_, err := core.NewEthernetNetworkDiagnostics(core.EthernetNetworkDiagnosticsConfig{})
			return err
		}},
		"NewFixedLabel":           {"core.FixedLabelConfig", func() error { _, err := core.NewFixedLabel(core.FixedLabelConfig{}); return err }},
		"NewGeneralCommissioning": {"core.GeneralCommissioningConfig", func() error { _, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{}); return err }},
		"NewGeneralDiagnostics":   {"core.GeneralDiagnosticsConfig", func() error { _, err := core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{}); return err }},
		"NewGroupKeyManagement":   {"core.GroupKeyMgmtConfig", func() error { _, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{}); return err }},
		"NewGroupcast":            {"core.GroupcastConfig", func() error { _, err := core.NewGroupcast(core.GroupcastConfig{}); return err }},
		"NewGroups":               {"core.GroupsConfig", func() error { _, err := core.NewGroups(core.GroupsConfig{}); return err }},
		"NewICDManagement":        {"core.ICDManagementConfig", func() error { _, err := core.NewICDManagement(core.ICDManagementConfig{}); return err }},
		"NewIdentify":             {"core.IdentifyConfig", func() error { _, err := core.NewIdentify(core.IdentifyConfig{}); return err }},
		"NewLocalizationConfiguration": {"core.LocalizationConfigurationConfig", func() error {
			_, err := core.NewLocalizationConfiguration(core.LocalizationConfigurationConfig{})
			return err
		}},
		"NewMessages":             {"core.MessagesConfig", func() error { _, err := core.NewMessages(core.MessagesConfig{}); return err }},
		"NewNetworkCommissioning": {"core.NetworkCommissioningConfig", func() error { _, err := core.NewNetworkCommissioning(core.NetworkCommissioningConfig{}); return err }},
		"NewThreadNetworkCommissioning": {"core.ThreadNetworkCommissioningConfig", func() error {
			_, err := core.NewThreadNetworkCommissioning(t.Context(), core.ThreadNetworkCommissioningConfig{})
			return err
		}},
		"NewWiFiNetworkCommissioning": {"core.WiFiNetworkCommissioningConfig", func() error {
			_, err := core.NewWiFiNetworkCommissioning(core.WiFiNetworkCommissioningConfig{})
			return err
		}},
		"NewOperationalCredentials":     {"core.OpcredsConfig", func() error { _, err := core.NewOperationalCredentials(core.OpcredsConfig{}); return err }},
		"NewOTAProvider":                {"core.OTAProviderConfig", func() error { _, err := core.NewOTAProvider(core.OTAProviderConfig{}); return err }},
		"NewOTASoftwareUpdateRequestor": {"core.OTARequestorConfig", func() error { _, err := core.NewOTASoftwareUpdateRequestor(core.OTARequestorConfig{}); return err }},
		"NewPowerSourceConfiguration": {"core.PowerSourceConfigurationConfig", func() error {
			_, err := core.NewPowerSourceConfiguration(core.PowerSourceConfigurationConfig{})
			return err
		}},
		"NewScenesState":         {"core.ScenesStateConfig", func() error { _, err := core.NewScenesState(core.ScenesStateConfig{}); return err }},
		"NewScenesManagement":    {"core.ScenesConfig", func() error { _, err := core.NewScenesManagement(core.ScenesConfig{}); return err }},
		"NewSoftwareDiagnostics": {"core.SoftwareDiagnosticsConfig", func() error { _, err := core.NewSoftwareDiagnostics(core.SoftwareDiagnosticsConfig{}); return err }},
		"NewTimeFormatLocalization": {"core.TimeFormatLocalizationConfig", func() error {
			_, err := core.NewTimeFormatLocalization(core.TimeFormatLocalizationConfig{})
			return err
		}},
		"NewTimeSynchronization": {"core.TimeSynchronizationConfig", func() error { _, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{}); return err }},
		"NewUnitLocalization":    {"core.UnitLocalizationConfig", func() error { _, err := core.NewUnitLocalization(core.UnitLocalizationConfig{}); return err }},
		"NewUserLabel":           {"core.UserLabelConfig", func() error { _, err := core.NewUserLabel(core.UserLabelConfig{}); return err }},
		"NewWiFiNetworkDiagnostics": {"core.WiFiNetworkDiagnosticsConfig", func() error {
			_, err := core.NewWiFiNetworkDiagnostics(core.WiFiNetworkDiagnosticsConfig{})
			return err
		}},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
