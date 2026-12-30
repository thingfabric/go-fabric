// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// tellsNoValues counts, for each file under cluster/, the calls that tell a
// change by the ids alone (Notify, NotifyFrom, ChangedFrom), as every server
// did before a change had values. A file states its values with NotifyValues
// and ChangedValues instead; its entry falls with each call it converts, in
// the same commit, and none is added.
var tellsNoValues = map[string]int{
	"closure/closurecontrol_events.go":         2,
	"closure/closurecontrol_server.go":         6,
	"closure/closuredimension_server.go":       2,
	"core/access_control.go":                   1,
	"core/access_control_local.go":             1,
	"core/basic_information.go":                2,
	"core/binding.go":                          1,
	"core/bridged_device_basic_information.go": 1,
	"core/ecosystem_information.go":            1,
	"core/failsafe.go":                         2,
	"core/general_commissioning.go":            1,
	"core/general_commissioning_tc.go":         2,
	"core/general_diagnostics.go":              2,
	"core/group_key_management.go":             2,
	"core/icd_management.go":                   1,
	"core/identify.go":                         1,
	"core/messages.go":                         1,
	"core/network_commissioning_core.go":       1,
	"core/network_commissioning.go":            1,
	"core/network_commissioning_thread.go":     2,
	"core/network_commissioning_wifi.go":       5,
	"core/ota_software_update_requestor.go":    2,
	"core/scenes_management.go":                1,
	"core/time_synchronization_features.go":    2,
	"levelcontrol/levelcontrol_server.go":      3,
	"levelcontrol/transitions.go":              2,
	"levelcontrol/typed.go":                    2,
	"light/colorcontrol_server.go":             2,
	"light/colorcontrol_transitions.go":        1,
	"light/colorcontrol_typed.go":              1,
	"modebase/modebase_server.go":              1,
	"opstate/state.go":                         2,
	"servicearea/servicearea.go":               2,
	"thermo/atomic.go":                         2,
	"thermo/events.go":                         1,
	"thermo/presets.go":                        3,
	"thermo/schedules.go":                      3,
	"thermo/schedules_write.go":                1,
	"thermo/suggestions.go":                    3,
	"thermo/temperaturecontrol.go":             1,
	"thermo/thermostat_server.go":              14,
	"thermo/thermostat_typed.go":               2,
}

// valuesUnstated are the attributes a call of NotifyValues or ChangedValues
// names as unstated, and those a call of NotifyUnstated or ChangedUnstated
// tells, as "file: the arguments", each with the reason why the
// server cannot capture their values where it stores them. An attribute it
// could capture does not belong here: a listener that finds no value reads
// it, and may read another change's.
var valuesUnstated = map[string]string{
	"specserver/markchanged.go: ids": "the host computes the attribute on read; nothing is stored",
	"specserver/quiet.go: attrID":    "the host computes the attribute on read; nothing is stored",
}

// TestChangesStateTheirValues holds tellsNoValues and valuesUnstated to the
// sources of cluster/.
func TestChangesStateTheirValues(t *testing.T) {
	t.Parallel()
	idsOnly, unstated := map[string]int{}, map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		file := filepath.ToSlash(path)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Notify", "NotifyFrom", "ChangedFrom":
				if file != "attribute_changes.go" { // the forms themselves
					idsOnly[file]++
				}
			case "NotifyValues", "ChangedValues", "NotifyUnstated", "ChangedUnstated":
				at := 3
				if strings.HasSuffix(sel.Sel.Name, "Unstated") {
					at = 2
				}
				if file != "attribute_changes.go" && len(call.Args) > at {
					ids := make([]string, 0, len(call.Args)-at)
					for _, a := range call.Args[at:] {
						ids = append(ids, types.ExprString(a))
					}
					unstated[file+": "+strings.Join(ids, ", ")] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range idsOnly {
		if n > tellsNoValues[file] {
			t.Errorf("%s: %d calls tell a change without its values, %d listed: capture the values where they are stored and call NotifyValues or ChangedValues", file, n, tellsNoValues[file])
		}
	}
	for file, n := range tellsNoValues {
		if idsOnly[file] < n {
			t.Errorf("%s: %d calls tell a change without its values, %d listed: lower the entry", file, idsOnly[file], n)
		}
	}
	for call := range unstated {
		if valuesUnstated[call] == "" {
			t.Errorf("%s: told as unstated: capture the value where it is stored, or give the reason in valuesUnstated", call)
		}
	}
	for call := range valuesUnstated {
		if !unstated[call] {
			t.Errorf("%s is listed in valuesUnstated and told nowhere: remove the entry", call)
		}
	}
}
