// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package paritytest_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// setIsOneCommitNotPerformable are the SetAttributes of cluster servers
// whose one-commit measurement (paritytest.SetIsOneCommit) is not
// performable, as "*pkg.Type", with the missing input: a set that changes
// two attributes the server accepts does not exist.
var setIsOneCommitNotPerformable = map[string]string{
	"*alarm.Server":                    "SetAttributes refuses every attribute: the state is the StateSource's (cluster/alarm/smokecoalarm_server.go)",
	"*appliance.DryerServer":           "SetAttributes accepts only SelectedDrynessLevel; SupportedDrynessLevels is the configuration's (cluster/appliance/laundry_typed.go)",
	"*fan.Server":                      "SetAttributes refuses every attribute: the state is the source's or the Config's (cluster/fan/fancontrol_server.go)",
	"*measurement.HeldBooleanState":    "BooleanState has one attribute, StateValue (cluster/spec/booleanstate/definition_gen.go:30)",
	"*modebase.Server":                 "SetAttributes accepts only CurrentMode; SupportedModes is the configuration's (cluster/modebase/typed.go)",
	"*camera.Requestor":                "SetAttributes takes CurrentSessions alone (cluster/camera/requestor.go:373-377)",
	"*camera.Zones":                    "SetAttributes takes Sensitivity alone (cluster/camera/zone.go:375-379)",
	"*core.Binding":                    "SetAttributes takes the Binding list alone (cluster/core/binding.go:572-578)",
	"*core.EcosystemInformation":       "SetAttributes refuses every attribute: the EcosystemDirectory's (cluster/core/ecosystem_information.go:286-288)",
	"*core.NetworkCommissioning":       "SetAttributes takes InterfaceEnabled alone (cluster/core/network_commissioning.go:281-290)",
	"*core.WiFiNetworkCommissioning":   "SetAttributes takes InterfaceEnabled alone (cluster/core/network_commissioning_wifi.go:877-886)",
	"*jointfabric.Administrator":       "the cluster has one attribute, AdministratorFabricIndex (cluster/spec/jointfabricadministrator/definition_gen.go:30)",
	"*netinfra.ThreadDirectoryServer":  "only PreferredExtendedPanID changes; ThreadNetworks and ThreadNetworkTableSize are refused unless unchanged (cluster/netinfra/threaddir.go:617-631)",
	"*netinfra.WiFiManagementServer":   "SetAttributes refuses every change: the values follow the credentials (cluster/netinfra/wifimgmt.go:243-251)",
	"*pump.Server":                     "SetAttributes refuses every attribute: the state is the StateSource's or the Config's (cluster/pump/pump_server.go)",
	"*switchserver.Server":             "only CurrentPosition is the host's to set; every other attribute is the configuration's (cluster/switch/typed.go)",
	"*thermo.TemperatureControlServer": "only TemperatureSetpoint (TN) or SelectedTemperatureLevel (TL) is the host's to set, and construction refuses both features together",
	"*specserver.SelfHeld":             "SelfHeld has no read or listener of its own; its SetAttributes forwards to the Server's (cluster/specserver/selfheld.go:201), held as *specserver.Server",
	"*threadbr.DiagnosticsServer":      "SetAttributes refuses every change: the values follow the border router (cluster/threadbr/diagnostics.go:444-452)",
	"*threadbr.ManagementServer":       "SetAttributes refuses every change: the values follow the border router (cluster/threadbr/management.go:501-509)",
	"*modeselect.Server":               "SetAttributes refuses every attribute: the state is the ModeSource's (cluster/modeselect/modeselect_server.go)",
	"*valve.Server":                    "SetAttributes refuses every attribute: the state is the StateSource's (cluster/valve/typed.go)",
}

var (
	setterDecl  = regexp.MustCompile(`(?m)^func \((?:\w+ )?\*?(\w+)\) SetAttributes\(values map\[uint32\]any\) error`)
	packageDecl = regexp.MustCompile(`(?m)^package (\w+)$`)
)

// TestEverySetterIsHeldToOneCommit holds every cluster server under
// cluster/ that declares SetAttributes (specserver.AttributeSetter) to
// the one-commit guard (F-db91886c-10): a test of its package calls
// SetIsOneCommit and names its type, or setIsOneCommitNotPerformable says
// why no set can be measured. A server that has SetAttributes only by
// embedding forwards to the one it embeds, which is held itself.
func TestEverySetterIsHeldToOneCommit(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "cluster")
	setters := map[string]string{} // "*pkg.Type" → dir
	tests := map[string]string{}   // dir → the concatenated test sources
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src, dir := string(b), filepath.Dir(path)
		if strings.HasSuffix(path, "_test.go") {
			tests[dir] += src
			return nil
		}
		pkg := packageDecl.FindStringSubmatch(src)
		for _, m := range setterDecl.FindAllStringSubmatch(src, -1) {
			setters["*"+pkg[1]+"."+m[1]] = dir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(setters) < 50 {
		t.Fatalf("the scan found %d setters: it broke", len(setters))
	}
	for name, dir := range setters {
		// The name is SetIsOneCommit's argument, written in the call or in
		// a table the call walks; SetIsOneCommit holds it to the server's
		// type at run time.
		held := strings.Contains(tests[dir], "paritytest.SetIsOneCommit(") && strings.Contains(tests[dir], `"`+name+`"`)
		_, exempt := setIsOneCommitNotPerformable[name]
		switch {
		case held && exempt:
			t.Errorf("%s is measured and listed in setIsOneCommitNotPerformable: remove the entry", name)
		case !held && !exempt:
			t.Errorf("%s (%s): no test calls paritytest.SetIsOneCommit for it", name, dir)
		}
	}
	for name := range setIsOneCommitNotPerformable {
		if _, ok := setters[name]; !ok {
			t.Errorf("%s is listed in setIsOneCommitNotPerformable and declares no SetAttributes", name)
		}
	}
}
