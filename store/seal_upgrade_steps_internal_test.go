// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// sealBaselineVersion is the schema step whose secrets [sealedAtBaseline]
// lists: the lists as they stood at v11.
const sealBaselineVersion = "v11"

// sealedAtBaseline is every secret [NewSealed] seals at
// [sealBaselineVersion], in the form [secretEntries] names them. These
// need no upgrade step: the seal canary came in with them as secrets, at
// schema v11, so a database the canary marks never holds them in clear —
// they are exempt by being in v11, nothing else. The Rotating Device
// Identifier unique id ("commissioning.rotating_device_id.unique_id") is
// one of them.
var sealedAtBaseline = []string{
	"setting commissioning.rotating_device_id.unique_id",
	"setting controller.ca",
	"setting controller.ca.fabric",
	"setting door_lock.credential_key",
	"setting icd_management.key",
	"setting netcomm.wifi.networks",
	"setting operational_credentials.pending_noc",
	"setting operational_credentials.pending_noc_update",
	"setting-prefix jointfabric.datastore:",
	"table matter_doorlock_credentials aad(endpoint_key,credential_type,credential_index) form blob",
	"column matter_doorlock_credentials.credential_data",
	"table matter_group_keys aad(fabric_index,group_key_set_id) form blob",
	"column matter_group_keys.epoch_key_0",
	"column matter_group_keys.epoch_key_1",
	"column matter_group_keys.epoch_key_2",
	"table matter_icd_registrations aad(fabric_index,check_in_node_id,monitored_subject) form icd",
	"column matter_icd_registrations.icd_key",
	"table matter_node_identities aad(fabric_index) form blob",
	"column matter_node_identities.private_key",
	"column matter_node_identities.ipk",
	"column matter_node_identities.prior_private_key",
	"table matter_resumption aad(fabric_index,peer_node_id) form blob",
	"column matter_resumption.shared_secret",
	"table matter_settings aad(key) form setting-text",
	"column matter_settings.value",
}

// sealUpgradeSteps names, for every secret added after
// [sealBaselineVersion], the test that proves its upgrade step: a marked
// database that holds the value in clear — written by a sealed store while
// it was not yet a secret — opens under [NewSealed], the value sealed.
// Empty: no secret has been added since.
var sealUpgradeSteps = map[string]string{}

// secretEntries names every secret the store seals, one entry per
// legacySecretSettings key, legacySecretSettingPrefixes prefix, secretTables table
// (its aad key columns and its form: either changing is a new secret to a
// sealed row) and secret column.
func secretEntries() []string {
	forms := map[sealForm]string{sealBlob: "blob", sealICD: "icd", sealSettingText: "setting-text"}
	var out []string
	for k := range legacySecretSettings {
		out = append(out, "setting "+k)
	}
	for _, p := range legacySecretSettingPrefixes {
		out = append(out, "setting-prefix "+p)
	}
	for _, t := range secretTables {
		form, ok := forms[t.form]
		if !ok {
			form = "unnamed"
		}
		out = append(out, "table "+t.table+" aad("+strings.Join(t.keys, ",")+") form "+form)
		for _, c := range t.secrets {
			out = append(out, "column "+t.table+"."+c)
		}
	}
	return out
}

// TestSecretsAddedAfterV11ShipAnUpgradeStep (decision 157) holds the class
// "a value becomes a secret in a database the canary already marks": in a
// marked database [NewSealed] refuses a clear row of a secret table and a
// clear setting [isLegacySecretSetting] covers (openMarked,
// clearSecretTable), and a sealed store refuses to read a [SecretSetting]
// whose row is in clear, so a release that adds a key to
// legacySecretSettings, a prefix to legacySecretSettingPrefixes, a
// [SecretSetting] anywhere in the module
// (TestModuleSecretSettingsAreDeclared), a table or column to
// secretTables, or changes a
// table's aad columns or form, meets databases that hold the value in
// clear, or sealed under another aad, and they stop opening. Every such
// entry ships with an upgrade step that seals it there first, and with
// the test that proves the step, named in sealUpgradeSteps; the v11
// baseline is exempt by being in v11.
func TestSecretsAddedAfterV11ShipAnUpgradeStep(t *testing.T) {
	t.Parallel()
	if !slices.Contains(migrationVersions, sealBaselineVersion) {
		t.Fatalf("the baseline names schema step %s, which migrationVersions does not hold", sealBaselineVersion)
	}
	tests := testFuncNames(t)
	declared, _ := moduleSecretSettings(t)
	current := secretEntries()
	for _, e := range declared {
		if !slices.Contains(current, e) {
			current = append(current, e)
		}
	}
	for _, e := range current {
		if slices.Contains(sealedAtBaseline, e) {
			if step, ok := sealUpgradeSteps[e]; ok {
				t.Errorf("sealUpgradeSteps names %s for %q, which the %s baseline already holds: drop the entry", step, e, sealBaselineVersion)
			}
			continue
		}
		step, ok := sealUpgradeSteps[e]
		if !ok {
			t.Errorf("%q is a secret added after %s without an upgrade step: a database the seal canary marks may hold it in clear "+
				"and NewSealed then refuses to open it. Add the step that seals it there, and name the test that proves it in sealUpgradeSteps", e, sealBaselineVersion)
			continue
		}
		if !tests[step] {
			t.Errorf("sealUpgradeSteps names %s for %q, but the package has no such test", step, e)
		}
	}
	for _, e := range sealedAtBaseline {
		if !slices.Contains(current, e) {
			t.Errorf("the %s baseline lists %q, which the store no longer seals in this form: a marked database holds it sealed so, and dropping or changing it needs its own step; update the baseline with that step", sealBaselineVersion, e)
		}
	}
	for e := range sealUpgradeSteps {
		if !slices.Contains(current, e) {
			t.Errorf("sealUpgradeSteps names %q, which the store does not seal", e)
		}
	}
}

// testFuncNames returns the names of the package's Test functions.
func testFuncNames(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	names := make(map[string]bool)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				names[fn.Name.Name] = true
			}
		}
	}
	return names
}

// dynamicSecretSettings are the module's [SecretSetting]s whose name the
// source does not spell as a literal or a literal prefix: each names the
// declaration that makes it, which the test finds in the file, and the
// entry it stands for — "" for a conversion of a name the host chooses, an
// entry for a key derived from another one without a conversion.
var dynamicSecretSettings = map[string]struct{ file, decl, entry string }{
	"controller/ca/persist.go:SettingStore.key": {
		"controller/ca/persist.go", "return store.SecretSetting(s.Key)", "",
	},
	"controller/ca/persist.go:SettingStore.FabricKey": {
		"controller/ca/persist.go", `func (s SettingStore) FabricKey() store.SecretSetting { return s.key() + ".fabric" }`, "setting controller.ca.fabric",
	},
}

// moduleSecretSettings scans the module's non-test Go files — the nested
// modules, examples/ (hosts), store/storetest (the conformance suite's
// own keys) and controller/client (its keys name entries of the client
// registry's store, whose upgrade steps controller/client/sqlstore holds
// to its own test) left out — for the [SecretSetting]s they
// declare: a constant or variable of the type with a literal value
// ("setting <name>"), a conversion of a literal ("setting <name>") or of a
// constant prefix plus more ("setting-prefix <prefix>"). Every other
// conversion is returned in dynamic as "<file>:<func>".
func moduleSecretSettings(t *testing.T) (entries, dynamic []string) {
	t.Helper()
	root := ".."
	fset := token.NewFileSet()
	isSecretType := func(e ast.Expr, inStore bool) bool {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			return ok && id.Name == "store" && x.Sel.Name == "SecretSetting"
		case *ast.Ident:
			return inStore && x.Name == "SecretSetting"
		}
		return false
	}
	add := func(list *[]string, e string) {
		if !slices.Contains(*list, e) {
			*list = append(*list, e)
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || rel == "examples" || rel == "store/storetest" || rel == "controller/client") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && rel != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		inStore := f.Name.Name == "store" && filepath.ToSlash(filepath.Dir(rel)) == "store"
		consts := map[string]string{}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range g.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					v, _ := strconv.Unquote(lit.Value)
					consts[n.Name] = v
					if vs.Type != nil && isSecretType(vs.Type, inStore) {
						add(&entries, "setting "+v)
					}
				}
			}
		}
		fn := ""
		ast.Inspect(f, func(n ast.Node) bool {
			if fd, ok := n.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
				if fd.Recv != nil && len(fd.Recv.List) == 1 {
					recv := fd.Recv.List[0].Type
					if st, ok := recv.(*ast.StarExpr); ok {
						recv = st.X
					}
					if id, ok := recv.(*ast.Ident); ok {
						fn = id.Name + "." + fn
					}
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 || !isSecretType(call.Fun, inStore) {
				return true
			}
			switch a := call.Args[0].(type) {
			case *ast.BasicLit:
				v, _ := strconv.Unquote(a.Value)
				add(&entries, "setting "+v)
				return true
			case *ast.BinaryExpr:
				if a.Op == token.ADD {
					switch x := a.X.(type) {
					case *ast.Ident:
						if v, ok := consts[x.Name]; ok {
							add(&entries, "setting-prefix "+v)
							return true
						}
					case *ast.BasicLit:
						v, _ := strconv.Unquote(x.Value)
						add(&entries, "setting-prefix "+v)
						return true
					}
				}
			}
			add(&dynamic, rel+":"+fn)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site, d := range dynamicSecretSettings {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(d.file)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), d.decl) {
			t.Errorf("%s no longer declares %s", site, d.decl)
		}
		if d.entry != "" {
			add(&entries, d.entry)
		}
	}
	slices.Sort(entries)
	return entries, dynamic
}

// TestModuleSecretSettingsAreDeclared (#50, A-E14b): the store keeps no
// list of its consumers' secrets, so this test is the list of the ones
// the module declares. Every key of the upgrade step of
// legacySecretSettings is declared a [SecretSetting] by its owner — a
// key that lost its kind would be written in clear by a store that once
// sealed it, which the store refuses (ErrSettingKind) — and every
// conversion whose name the source does not spell is one
// dynamicSecretSettings names. A SecretSetting declared after the v11
// baseline needs an upgrade step (TestSecretsAddedAfterV11ShipAnUpgradeStep).
func TestModuleSecretSettingsAreDeclared(t *testing.T) {
	t.Parallel()
	declared, dynamic := moduleSecretSettings(t)
	legacy := make([]string, 0, len(legacySecretSettings)+len(legacySecretSettingPrefixes))
	for k := range legacySecretSettings {
		legacy = append(legacy, "setting "+k)
	}
	for _, p := range legacySecretSettingPrefixes {
		legacy = append(legacy, "setting-prefix "+p)
	}
	for _, e := range legacy {
		if !slices.Contains(declared, e) {
			t.Errorf("%q is a secret a release before sealed by name, but no package declares it a store.SecretSetting", e)
		}
	}
	for _, site := range dynamic {
		if _, ok := dynamicSecretSettings[site]; !ok {
			t.Errorf("%s converts a name the source does not spell to store.SecretSetting: name it in dynamicSecretSettings", site)
		}
	}
	for site := range dynamicSecretSettings {
		if d := dynamicSecretSettings[site]; d.entry == "" && !slices.Contains(dynamic, site) {
			t.Errorf("dynamicSecretSettings names %s, which converts nothing", site)
		}
	}
	t.Logf("the module's secret settings: %v", declared)
}
