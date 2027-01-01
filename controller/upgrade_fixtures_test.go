// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/store"
)

// The databases under testdata/upgrade were written by controllers of
// released versions of the module (testdata/upgrade/README.md).

const upgradeFixtureDir = "testdata/upgrade"

// afterOlderRelease is the fixture of an operator who went back from v0.37.0
// to v0.36.1 for a while and paired a node there.
const afterOlderRelease = "v0.36.1-after-v0.37.0"

// upgradeExpectation is what the release stored, as its generator recorded it.
type upgradeExpectation struct {
	RootCert        []byte            `json:"rootCert"`
	ICAC            []byte            `json:"icac"`
	FabricID        datatype.FabricID `json:"fabricId"`
	NodeID          datatype.NodeID   `json:"nodeId"`
	VendorID        datatype.VendorID `json:"vendorId"`
	Label           string            `json:"label"`
	NOC             []byte            `json:"noc"`
	NextCertificate int64             `json:"nextCertificate"`
	Nodes           []upgradedNode    `json:"nodes"`
	KeyMap          []struct {
		Group  datatype.GroupID `json:"group"`
		KeySet uint16           `json:"keySet"`
	} `json:"keyMap"`
	ConsentVersion uint32 `json:"consentVersion"`
}

type upgradedNode struct {
	ID           string                  `json:"id"`
	NodeID       datatype.NodeID         `json:"nodeId"`
	Disabled     bool                    `json:"disabled"`
	NodeLabel    string                  `json:"nodeLabel"`
	SerialNumber string                  `json:"serialNumber"`
	Light        datatype.EndpointNumber `json:"light"`
	ICD          bool                    `json:"icd"`
}

type upgradeKeys struct {
	IPK       []byte              `json:"ipk"`
	SealerKey []byte              `json:"sealerKey"`
	Codes     map[string]string   `json:"codes"`
	ICDKeys   map[string][]byte   `json:"icdKeys"`
	GroupKeys map[string][][]byte `json:"groupKeys"`
	Images    map[string][]struct {
		Endpoint datatype.EndpointNumber         `json:"endpoint"`
		Cluster  datatype.ClusterID              `json:"cluster"`
		Version  *datatype.DataVersion           `json:"version"`
		Values   map[datatype.AttributeID][]byte `json:"values"`
	} `json:"images"`
}

type upgradeFixture struct {
	name string
	exp  upgradeExpectation
	keys upgradeKeys
}

func loadUpgradeFixture(t *testing.T, name string) upgradeFixture {
	t.Helper()
	fx := upgradeFixture{name: name}
	b, err := os.ReadFile(filepath.Join(upgradeFixtureDir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fx.exp); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(gunzip(t, filepath.Join(upgradeFixtureDir, name+".keys.json.gz")), &fx.keys); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fx
}

func (fx upgradeFixture) sealer(t *testing.T) store.Sealer {
	t.Helper()
	if len(fx.keys.SealerKey) == 0 {
		return nil
	}
	s, err := store.NewAESGCMSealer(fx.keys.SealerKey)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestUpgradeFromReleases opens the database of every fixture with
// controller.New: the controller has its root of trust, its fabric and its
// nodes with all they reported, and a second start finds the same. A database
// in clear is opened a second time with a Sealer, which a host may add with
// the update.
func TestUpgradeFromReleases(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(upgradeFixtureDir, "*.db.gz"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, file := range files {
		fx := loadUpgradeFixture(t, strings.TrimSuffix(filepath.Base(file), ".db.gz"))
		if fx.name == afterOlderRelease {
			continue // TestUpgradeAfterAnOlderRelease
		}
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			fx.holdsAfterUpgrade(t, fx.sealer(t))
		})
		if len(fx.keys.SealerKey) != 0 {
			continue
		}
		t.Run(fx.name+"/sealed by the update", func(t *testing.T) {
			t.Parallel()
			s, err := store.NewAESGCMSealer(bytes.Repeat([]byte{7}, 32))
			if err != nil {
				t.Fatal(err)
			}
			fx.holdsAfterUpgrade(t, s)
		})
	}
}

// TestUpgradeAfterAnOlderRelease opens the database that v0.37.0 had
// upgraded and v0.36.1 wrote to afterwards: what v0.37.0 had stored is there
// after the update, and so is the node v0.36.1 paired.
func TestUpgradeAfterAnOlderRelease(t *testing.T) {
	t.Parallel()
	fx := loadUpgradeFixture(t, afterOlderRelease)
	path := filepath.Join(t.TempDir(), "logged.db")
	if err := os.WriteFile(path, gunzip(t, filepath.Join(upgradeFixtureDir, fx.name+".db.gz")), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	if err := errors.Join(store.Apply(t.Context(), db, log), sqlstore.Apply(t.Context(), db, log)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "matter.controller.client.store.older_node_moved") {
		t.Errorf("the log given does not name the node: %s", &logged)
	}
	fx.holdsAfterUpgrade(t, nil)
}

func (fx upgradeFixture) holdsAfterUpgrade(t *testing.T, sealer store.Sealer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.db")
	if err := os.WriteFile(path, gunzip(t, filepath.Join(upgradeFixtureDir, fx.name+".db.gz")), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.holdsImages(t, path, sealer)
	serial := big.NewInt(fx.exp.NextCertificate - 1)
	for range 2 {
		serial = fx.holdsInController(t, path, sealer, serial)
	}
	fx.holdsImages(t, path, sealer)
}

// holdsImages holds that the tables are those of a new database and that
// every value a node reported is stored with its DataVersion.
func (fx upgradeFixture) holdsImages(t *testing.T, path string, sealer store.Sealer) {
	t.Helper()
	ctx := t.Context()
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	fresh, err := controller.OpenDB(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	if err := applyAll(ctx, db); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if err := applyAll(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	got, err := store.SchemaFingerprint(ctx, db)
	want, freshErr := store.SchemaFingerprint(ctx, fresh)
	if err != nil || freshErr != nil || got != want {
		t.Errorf("the schema after the upgrade is %s (%v), a new database has %s (%v)", got, err, want, freshErr)
	}
	got, err = sqlstore.SchemaFingerprint(ctx, db)
	want, freshErr = sqlstore.SchemaFingerprint(ctx, fresh)
	if err != nil || freshErr != nil || got != want {
		t.Errorf("the registry's schema after the upgrade is %s (%v), a new database has %s (%v)", got, err, want, freshErr)
	}
	images := sqlstore.New(db)
	if sealer != nil {
		if images, err = sqlstore.NewSealed(ctx, db, sealer); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range fx.exp.Nodes {
		endpoints, err := images.Load(ctx, n.ID)
		if err != nil {
			t.Errorf("the image of %s: %v", n.NodeLabel, err)
			continue
		}
		stored := map[datatype.EndpointNumber]map[datatype.ClusterID]client.StoredCluster{}
		for _, ep := range endpoints {
			stored[ep.Number] = map[datatype.ClusterID]client.StoredCluster{}
			for _, cl := range ep.Clusters {
				stored[ep.Number][cl.ID] = cl
			}
		}
		for _, cl := range fx.keys.Images[n.ID] {
			have := stored[cl.Endpoint][cl.Cluster]
			if (have.Version == nil) != (cl.Version == nil) || have.Version != nil && *have.Version != *cl.Version {
				t.Errorf("%s: the DataVersion of %d/%#x changed", n.NodeLabel, cl.Endpoint, cl.Cluster)
			}
			for attr, value := range cl.Values {
				if !bytes.Equal(have.Values[attr], value) {
					t.Errorf("%s: %d/%#x/%#x is %x, was %x", n.NodeLabel, cl.Endpoint, cl.Cluster, attr, have.Values[attr], value)
				}
			}
		}
	}
}

// holdsInController starts a controller on the file. last is the highest
// serial number given to a certificate so far; the one of the certificate
// issued here is returned.
func (fx upgradeFixture) holdsInController(t *testing.T, path string, sealer store.Sealer, last *big.Int) *big.Int {
	t.Helper()
	exp := fx.exp
	db, err := controller.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// The nodes are not on the site: what the controller says of them is what
	// it has stored. The instant is in the validity of every fixture's
	// certificates.
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clocktest.New(time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC))})
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{
		FabricID: exp.FabricID, NodeID: exp.NodeID, VendorID: exp.VendorID, IntermediateCA: exp.ICAC != nil, OTA: &controller.OTAConfig{},
	})
	cfg.DB, cfg.Sealer, cfg.KeepOnboardingCodes = db, sealer, true
	cfg.Label = "" // the stored one stays
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	defer run(func(ctx context.Context) error { return c.Close(ctx) })

	f := c.Fabric()
	if !bytes.Equal(f.CA.RootCert(), exp.RootCert) || !bytes.Equal(f.CA.ICACCert(), exp.ICAC) {
		t.Error("the controller has another root of trust")
	}
	if f.FabricID != exp.FabricID || f.RootNodeID != exp.NodeID || f.RootVendorID != exp.VendorID || f.CurrentLabel() != exp.Label {
		t.Errorf("the fabric is %#x, node %#x, vendor %#x, %q; it was %#x, %#x, %#x, %q",
			f.FabricID, f.RootNodeID, f.RootVendorID, f.CurrentLabel(), exp.FabricID, exp.NodeID, exp.VendorID, exp.Label)
	}
	if !bytes.Equal(f.IPK, fx.keys.IPK) {
		t.Error("the fabric has another IPK")
	}
	// The controller's own certificate is a new one at every start, for the
	// same node; the one the release issued is still of this fabric.
	for _, noc := range [][]byte{f.Identity.NOC, exp.NOC} {
		if id, err := f.CA.Verifier().Verify(noc, f.CA.ICACCert()); err != nil || id.NodeID != exp.NodeID || id.FabricID != exp.FabricID {
			t.Errorf("the controller's certificate names node %#x on fabric %#x: %v", id.NodeID, id.FabricID, err)
		}
	}
	serial := issuedSerial(t, c)
	if serial.Cmp(last) <= 0 {
		t.Errorf("the next certificate has the serial number %d, which %d had", serial, last)
	}
	fx.holdsNodes(t, c)
	groups, err := c.Groups().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != len(exp.KeyMap) {
		t.Errorf("the controller holds %d groups, had %d", len(groups), len(exp.KeyMap))
	}
	for i, g := range groups {
		if want := exp.KeyMap[i]; g.ID != want.Group || g.KeySet.GroupKeySetID != want.KeySet || !bytes.Equal(g.KeySet.EpochKey0, fx.keys.GroupKeys["1/42"][0]) {
			t.Errorf("group %#x changed", g.ID)
		}
	}
	return serial
}

// issuedSerial has the controller issue a certificate, verifies it up to the
// root and returns its serial number.
func issuedSerial(t *testing.T, c *controller.Controller) *big.Int {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := c.Fabric()
	noc, err := f.CA.GenerateNOC(t.Context(), key.PublicKey().Bytes(), f.FabricID, 0x77, nil)
	if err != nil {
		t.Fatalf("issue a certificate: %v", err)
	}
	if id, err := f.CA.Verifier().Verify(noc, f.CA.ICACCert()); err != nil || id.NodeID != 0x77 || id.FabricID != f.FabricID {
		t.Errorf("the issued certificate does not verify: %+v %v", id, err)
	}
	cert, err := mattercert.Decode(noc)
	if err != nil {
		t.Fatal(err)
	}
	return new(big.Int).SetBytes(cert.SerialNumber)
}

func (fx upgradeFixture) holdsNodes(t *testing.T, c *controller.Controller) {
	t.Helper()
	nodes := map[string]controller.InventoryEntry{}
	inventory := c.Inventory()
	for i := range inventory {
		nodes[inventory[i].Node.ID()] = inventory[i]
	}
	if len(nodes) != len(fx.exp.Nodes) {
		t.Errorf("%d nodes are commissioned, %d were", len(nodes), len(fx.exp.Nodes))
	}
	for _, want := range fx.exp.Nodes {
		e, ok := nodes[want.ID]
		if !ok {
			t.Errorf("the node %q is not commissioned any more", want.NodeLabel)
			continue
		}
		n := e.Node
		if e.NodeID != want.NodeID || e.Label != want.NodeLabel || e.SerialNumber != want.SerialNumber || n.Disabled() != want.Disabled {
			t.Errorf("the node %q is now %#x %q %q, disabled %v", want.NodeLabel, e.NodeID, e.Label, e.SerialNumber, n.Disabled())
		}
		if light := n.Endpoint(want.Light); light == nil || light.Cluster(6) == nil {
			t.Errorf("%q has no light any more", want.NodeLabel)
		} else if _, ok := light.Cluster(6).Value(0); !ok {
			t.Errorf("the light of %q has no value any more", want.NodeLabel)
		}
		if want.ICD {
			if reg, ok := n.ICD().Registration(); !ok || !bytes.Equal(reg.Key, fx.keys.ICDKeys[want.ID]) {
				t.Errorf("the ICD registration at %q is gone", want.NodeLabel)
			}
		}
		if code := fx.keys.Codes[want.ID]; code != "" {
			if got, ok := n.OnboardingCode(); !ok || got.Code.Reveal() != code {
				t.Errorf("the onboarding code of %q is gone", want.NodeLabel)
			}
		}
	}
	if v := fx.exp.ConsentVersion; v != 0 {
		if addr, ok := nodes[fx.exp.Nodes[0].ID].Node.PeerAddress(); !ok || !c.SoftwareUpdates().HasConsent(addr, v) {
			t.Errorf("the consent to the update %d is gone", v)
		}
	}
}
