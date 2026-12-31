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
	"levelcontrol/levelcontrol_server.go": 3,
	"levelcontrol/transitions.go":         2,
	"levelcontrol/typed.go":               2,
	"light/colorcontrol_server.go":        2,
	"light/colorcontrol_transitions.go":   1,
	"light/colorcontrol_typed.go":         1,
	"thermo/atomic.go":                    2,
	"thermo/events.go":                    1,
	"thermo/presets.go":                   3,
	"thermo/schedules.go":                 3,
	"thermo/schedules_write.go":           1,
	"thermo/suggestions.go":               3,
	"thermo/temperaturecontrol.go":        1,
	"thermo/thermostat_server.go":         14,
	"thermo/thermostat_typed.go":          2,
}

// valuesUnstated are the attributes a call of NotifyValues or ChangedValues
// names as unstated, and those a call of NotifyUnstated or ChangedUnstated
// tells, as "file: the arguments", each with the reason why the
// server cannot capture their values where it stores them. An attribute it
// could capture does not belong here: a listener that finds no value reads
// it, and may read another change's.
var valuesUnstated = map[string]string{
	"core/access_control.go: moved":        "the lists are the store's rows, which a read asks it for, fabric by fabric",
	"core/access_control_local.go: attrID": "the lists are the store's rows, which a read asks it for, fabric by fabric",
	"core/ecosystem_information.go: ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory": "the host's directory answers each read",
	"core/general_diagnostics.go: gendiagAttrNetworkInterfaces":                               "the operating system answers each read; nothing is stored",
	"core/group_key_management.go: groupKeyMgmtAttrGroupKeyMap":                               "the map is the store's rows, which a read asks it for, fabric by fabric",
	"core/group_key_management.go: moved":                                                     "the map and the table are the store's rows, which a read asks it for, fabric by fabric",
	"core/scenes_management.go: scenesAttrFabricSceneInfo":                                    "a read lists an entry for every fabric of the node, which the node's fabric list answers",
	"core/time_synchronization_features.go: computed":                                         "UTCTime runs on with the clock; a read computes it",
	"specserver/markchanged.go: ids":                                                          "the host computes the attribute on read; nothing is stored",
	"specserver/quiet.go: attrID":                                                             "the host computes the attribute on read; nothing is stored",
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
