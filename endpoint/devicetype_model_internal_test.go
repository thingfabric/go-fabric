// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

var updateConditionScopes = flag.Bool("update-condition-scopes", false, "rewrite testdata/condition_scopes.golden")

// TestConditionScopesGolden holds, for every device type of the schema's
// model, the conditions its requirements may name: the names known
// without a qualifier, the names in scope, how each condition any type
// declares resolves there — stated as declared, in another case and
// qualified — and the applicability of its requirements with no name true
// and with every known one.
func TestConditionScopesGolden(t *testing.T) {
	t.Parallel()
	l := deviceTypeLookups(versiontest.Profile())
	var stated []string
	for _, dt := range l.m.all() {
		for _, c := range dt.Conditions {
			stated = append(stated, string(c), strings.ToUpper(string(c)), dt.Name+"."+string(c), strings.ToLower(dt.Name+"."+string(c)))
		}
	}
	stated = append(stated, "Nothing", "Base.Nothing", "")
	slices.Sort(stated)
	stated = slices.Compact(stated)

	var out []string
	// A list is given by its length and its digest: the names of one type
	// are a hundred and more.
	digest := func(list []string) string {
		return fmt.Sprintf("%d %.8x", len(list), sha256.Sum256([]byte(strings.Join(list, "\n"))))
	}
	keys := func(m map[string]bool) string { return digest(slices.Sorted(maps.Keys(m))) }
	// names are the stated names and the features known in a scope.
	names := func(s reqScope) map[string]bool {
		out, known := map[string]bool{}, l.known(s)
		for _, name := range stated {
			if known(name) {
				out[name] = true
			}
		}
		for _, f := range versiontest.Profile().ClusterFeatures(0x0006) {
			if known(f.Name) {
				out[f.Name] = true
			}
		}
		return out
	}
	for _, dt := range l.m.all() {
		s := reqScope{dt: dt, cluster: 0x0006, hasCluster: true}
		known, features := names(s), names(reqScope{cluster: 0x0006, hasCluster: true})
		out = append(out, fmt.Sprintf("%s: known %s, features %s, in scope %s", dt.Name, keys(known), keys(features), keys(l.scopes[dt].names)))
		var resolved []string
		for _, name := range stated {
			if got, suggestion := l.resolveStated([]*schema.DeviceTypeDefinition{dt}, name); got != "" || suggestion != "" {
				resolved = append(resolved, name+"="+got+"/"+suggestion)
			}
		}
		out = append(out, fmt.Sprintf("%s: resolved %s", dt.Name, digest(resolved)))
		walkRequirements(dt.Requirements, func(r *schema.DeviceTypeRequirement) {
			none, all := l.requirementApplicability(r, nil, l.known(s)), l.requirementApplicability(r, known, l.known(s))
			if none != schema.ApplicabilityOptional || all != schema.ApplicabilityOptional {
				out = append(out, fmt.Sprintf("%s: %s %s %q %d/%d", dt.Name, r.Element, r.Name, r.Conformance.Text, none, all))
			}
		})
	}
	known := names(reqScope{cluster: 0x0006, hasCluster: true})
	out = append(out, "no type: known "+keys(known))

	const path = "testdata/condition_scopes.golden"
	text := strings.Join(out, "\n") + "\n"
	if *updateConditionScopes {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(string(want), "\n"); text != string(want) {
		for n, line := range strings.Split(text, "\n") {
			if n >= len(lines) || lines[n] != line {
				t.Fatalf("%s:%d: got\n%s", path, n+1, line)
			}
		}
		t.Fatalf("%s has more lines", path)
	}
}
