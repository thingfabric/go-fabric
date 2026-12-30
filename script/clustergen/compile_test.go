// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// fixtureClusters are the generated packages of the clusters
// bridge/testdata/application-wire-fixtures.json has matter.js encodings
// for.
var fixtureClusters = []string{
	"fancontrol", "smokecoalarm", "pumpconfigurationandcontrol", "switchcluster", "operationalstate",
	"rvcoperationalstate", "rvcrunmode", "laundrywashermode", "dishwashermode", "rvccleanmode",
}

// fixtureTest round-trips every matter.js wire fixture through the
// generated codecs: the fixture's bytes decode with the definition's
// decoder for the element, and the decoded value encodes back to the same
// bytes.
const fixtureTest = fileheader.Own + `
package fixtures_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
%s)

func TestMatterJSFixtures(t *testing.T) {
	raw, err := os.ReadFile(%q)
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Label    string ` + "`json:\"label\"`" + `
		Kind     string ` + "`json:\"kind\"`" + `
		Cluster  datatype.ClusterID ` + "`json:\"cluster\"`" + `
		Element  string ` + "`json:\"element\"`" + `
		BytesHex string ` + "`json:\"bytesHex\"`" + `
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range fixtures {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(f.Cluster)
		if def == nil {
			t.Errorf("%%s: cluster 0x%%04X has no generated definition", f.Label, f.Cluster)
			continue
		}
		var decode func(spec.Node) (any, error)
		switch f.Kind {
		case "commands":
			if c := def.CommandByName(f.Element); c != nil {
				decode = c.Decode
			}
		case "events":
			for i := range def.Events {
				if def.Events[i].Name == f.Element {
					decode = def.Events[i].Decode
				}
			}
		case "attributes":
			if a := def.AttributeByName(f.Element); a != nil {
				decode = a.Decode
			}
		}
		if decode == nil {
			continue // a scalar or scalar-list attribute: no generated type
		}
		want, err := hex.DecodeString(f.BytesHex)
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(want))
		if err != nil {
			t.Errorf("%%s: %%v", f.Label, err)
			continue
		}
		v, err := decode(n)
		if err != nil {
			t.Errorf("%%s: decode: %%v", f.Label, err)
			continue
		}
		enc := tlv.NewEncoder()
		v.(spec.Encodable).EncodeTLV(enc, tlv.AnonymousTag())
		got, err := enc.Bytes()
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%%s: %%T re-encodes as %%X, matter.js %%X (%%v)", f.Label, v, got, want, err)
		}
		checked++
	}
	if checked < 40 {
		t.Errorf("only %%d fixtures checked", checked)
	}
}
`

// TestEveryClusterGeneratesAndCompiles generates every cluster of the
// snapshot into a scratch directory, builds every package and compiles
// its generated test, and runs the generated tests of the clusters
// matter.js wire fixtures exist for, together with a test that
// round-trips each fixture through the generated codecs. (The committed
// packages run their generated tests, TestTypedServer among them, in the
// module's own suite.)
//
// The scratch packages are this module's packages: a generated package
// binds its typed server through the module's internal seam
// (internal/wrapseam), which a package of another module may not import.
// They reach the go tool through an overlay under
// script/clustergen/testdata/gentest — files the go tool reads from the
// scratch directory and that never exist in the checkout, so a test that
// walks the tree in parallel never sees them. The go tool cannot vet a
// package that exists only in an overlay (vet changes into the package's
// directory); the module's own `go vet ./...` vets the committed ones.
func TestEveryClusterGeneratesAndCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles every cluster; skipped in -short")
	}
	t.Parallel()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	dir := filepath.Join(scratch, "gentest")
	if err := run([]string{"-all", "-out", dir}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	snap := testUnion(t).merged
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(snap.Clusters) {
		t.Fatalf("%d packages for %d clusters", len(entries), len(snap.Clusters))
	}
	stateOnly := map[string]bool{}
	for _, n := range definitionOnly {
		stateOnly[packageName(n)] = true
	}
	for _, e := range entries {
		file := "server_gen.go"
		if stateOnly[e.Name()] {
			file = "state_gen.go" // a definition-only cluster: typed state, no server
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), file)); err != nil {
			t.Errorf("%s has no %s: %v", e.Name(), file, err)
		}
	}
	const virtual = "script/clustergen/testdata/gentest"
	var imports strings.Builder
	for _, p := range fixtureClusters {
		fmt.Fprintf(&imports, "\t_ \"thingfabric.dev/go-fabric/%s/%s\"\n", virtual, p)
	}
	fixtures := filepath.Join(dir, "fixtures", "fixtures_test.go")
	if err := os.MkdirAll(filepath.Dir(fixtures), 0o755); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf(fixtureTest, imports.String(), filepath.Join(root, "bridge", "testdata", "application-wire-fixtures.json"))
	if err := os.WriteFile(fixtures, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	// The overlay: every generated file under its virtual path.
	replace := map[string]string{}
	var pkgs []string
	pkgEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range pkgEntries {
		files, err := os.ReadDir(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			replace[filepath.Join(root, virtual, e.Name(), f.Name())] = filepath.Join(dir, e.Name(), f.Name())
		}
		if e.Name() != "fixtures" { // a test only
			pkgs = append(pkgs, "./"+virtual+"/"+e.Name())
		}
	}
	overlay, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	gotool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool on PATH")
	}
	bin := filepath.Join(scratch, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY=off")
	for _, args := range [][]string{
		append([]string{"build", "-overlay", overlayFile}, pkgs...),
		append([]string{"test", "-c", "-vet=off", "-overlay", overlayFile, "-o", bin + string(filepath.Separator), "./" + virtual + "/fixtures"}, pkgs...),
	} {
		cmd := exec.CommandContext(t.Context(), gotool, args...) //nolint:gosec // the go tool of this toolchain, fixed arguments
		cmd.Dir = root
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", args[0], err, out)
		}
	}
	// The fixture round trip and the generated tests of the fixture
	// clusters, run from the scratch directory (the packages' own
	// directories exist only in the overlay).
	for _, p := range append([]string{"fixtures"}, fixtureClusters...) {
		cmd := exec.CommandContext(t.Context(), filepath.Join(bin, p+".test"), "-test.count=1") //nolint:gosec // a test binary this test compiled
		cmd.Dir = scratch
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", p, err, out)
		}
	}
}
