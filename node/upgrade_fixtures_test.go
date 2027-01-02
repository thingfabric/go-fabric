// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/cluster/lock"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The databases under testdata/upgrade were written by released versions of
// the module (testdata/upgrade/README.md). The tests here open a copy of each
// with the code of today and hold that what the release had stored still
// works.

const upgradeFixtureDir = "testdata/upgrade"

// upgradeExpectation is what the release stored, as its generator recorded it.
type upgradeExpectation struct {
	Origin struct {
		Tag     string `json:"tag"`
		Variant string `json:"variant"`
	} `json:"origin"`
	Fabrics []struct {
		Index         datatype.FabricIndex `json:"index"`
		FabricID      datatype.FabricID    `json:"fabricId"`
		NodeID        datatype.NodeID      `json:"nodeId"`
		VendorID      datatype.VendorID    `json:"vendorId"`
		Label         string               `json:"label"`
		RootPublicKey []byte               `json:"rootPublicKey"`
		RootCert      []byte               `json:"rootCert"`
		CompressedID  []byte               `json:"compressedId"`
		NOC           []byte               `json:"noc"`
		ICAC          []byte               `json:"icac"`
	} `json:"fabrics"`
	ACL []struct {
		Fabric    datatype.FabricIndex `json:"fabric"`
		Privilege uint8                `json:"privilege"`
		AuthMode  uint8                `json:"authMode"`
		Subjects  []uint64             `json:"subjects"`
		Targets   []store.ACLTarget    `json:"targets"`
	} `json:"acl"`
	KeySets []struct {
		Fabric datatype.FabricIndex `json:"fabric"`
		ID     uint16               `json:"id"`
		Policy uint8                `json:"policy"`
		Starts [3]uint64            `json:"starts"`
	} `json:"keySets"`
	KeyMap []struct {
		Fabric datatype.FabricIndex `json:"fabric"`
		Group  datatype.GroupID     `json:"group"`
		KeySet uint16               `json:"keySet"`
	} `json:"keyMap"`
	Groups []struct {
		Fabric    datatype.FabricIndex      `json:"fabric"`
		Group     datatype.GroupID          `json:"group"`
		Name      string                    `json:"name"`
		Endpoints []datatype.EndpointNumber `json:"endpoints"`
	} `json:"groups"`
	Bridged map[string]struct {
		Endpoint datatype.EndpointNumber `json:"endpoint"`
		UniqueID string                  `json:"uniqueId"`
		Label    string                  `json:"label"`
	} `json:"bridged"`
	FreedEndpoint        datatype.EndpointNumber `json:"freedEndpoint"`
	FreedKey             string                  `json:"freedKey"`
	UniqueID             string                  `json:"uniqueId"`
	NodeLabel            string                  `json:"nodeLabel"`
	Location             string                  `json:"location"`
	ConfigurationVersion uint32                  `json:"configurationVersion"`
	Counters             map[string]uint64       `json:"counters"`
	Diagnostics          *struct {
		RebootCount      uint16 `json:"rebootCount"`
		OperationalHours uint32 `json:"operationalHours"`
	} `json:"diagnostics"`
	Settings      map[string]string `json:"settings"`
	Subscriptions []struct {
		ID     uint32               `json:"id"`
		Fabric datatype.FabricIndex `json:"fabric"`
		Peer   datatype.NodeID      `json:"peer"`
	} `json:"subscriptions"`
	OTAProviders []struct {
		Fabric   datatype.FabricIndex    `json:"fabric"`
		Node     datatype.NodeID         `json:"node"`
		Endpoint datatype.EndpointNumber `json:"endpoint"`
	} `json:"otaProviders"`
	OTAState []byte `json:"otaState"`
	TLS      *struct {
		Fabric   datatype.FabricIndex `json:"fabric"`
		ID       uint16               `json:"id"`
		Hostname string               `json:"hostname"`
		CAID     uint16               `json:"caid"`
		Count    uint8                `json:"count"`
	} `json:"tls"`
	LockKey      string `json:"lockKey"`
	LockUser     string `json:"lockUser"`
	PresetsKey   string `json:"presetsKey"`
	Presets      []byte `json:"presets"`
	ActivePreset []byte `json:"activePreset"`
	ICD          []struct {
		Fabric  datatype.FabricIndex `json:"fabric"`
		CheckIn datatype.NodeID      `json:"checkIn"`
		Subject uint64               `json:"subject"`
		Type    uint8                `json:"type"`
	} `json:"icd"`
	PendingFabric datatype.FabricIndex `json:"pendingFabric"`
	OwedFabric    datatype.FabricIndex `json:"owedFabric"`
	VID           *struct {
		Fabric    datatype.FabricIndex `json:"fabric"`
		Statement []byte               `json:"statement"`
		VVSC      []byte               `json:"vvsc"`
	} `json:"vid"`
}

// upgradeKeys are the keys of a fixture, the controllers' among them.
type upgradeKeys struct {
	Identities map[datatype.FabricIndex]struct {
		PrivateKey []byte `json:"privateKey"`
		IPK        []byte `json:"ipk"`
	} `json:"identities"`
	Controllers map[datatype.FabricIndex]struct {
		NodeID         datatype.NodeID `json:"nodeId"`
		NOC            []byte          `json:"noc"`
		ICAC           []byte          `json:"icac"`
		PrivateKey     []byte          `json:"privateKey"`
		OperationalIPK []byte          `json:"operationalIpk"`
	} `json:"controllers"`
	EpochKeys   map[string][][]byte `json:"epochKeys"`
	Resumptions []struct {
		Fabric       datatype.FabricIndex `json:"fabric"`
		Peer         datatype.NodeID      `json:"peer"`
		ResumptionID []byte               `json:"resumptionId"`
		SharedSecret []byte               `json:"sharedSecret"`
		CATs         []uint32             `json:"cats"`
	} `json:"resumptions"`
	LockPIN   string                     `json:"lockPin"`
	ICDKeys   map[datatype.NodeID][]byte `json:"icdKeys"`
	WiFi      string                     `json:"wifi"`
	SealerKey []byte                     `json:"sealerKey"`
}

type upgradeFixture struct {
	name string
	exp  upgradeExpectation
	keys upgradeKeys
}

func gunzipFile(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// upgradeFixtures are the fixtures of the directory, by name.
func upgradeFixtures(t *testing.T) []upgradeFixture {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(upgradeFixtureDir, "*.db.gz"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	out := make([]upgradeFixture, 0, len(files))
	for _, file := range files {
		fx := upgradeFixture{name: strings.TrimSuffix(filepath.Base(file), ".db.gz")}
		b, err := os.ReadFile(filepath.Join(upgradeFixtureDir, fx.name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &fx.exp); err != nil {
			t.Fatalf("%s: %v", fx.name, err)
		}
		if err := json.Unmarshal(gunzipFile(t, filepath.Join(upgradeFixtureDir, fx.name+".keys.json.gz")), &fx.keys); err != nil {
			t.Fatalf("%s: %v", fx.name, err)
		}
		out = append(out, fx)
	}
	return out
}

// copyTo writes the fixture's database to a file of the test.
func (fx upgradeFixture) copyTo(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node.db")
	if err := os.WriteFile(path, gunzipFile(t, filepath.Join(upgradeFixtureDir, fx.name+".db.gz")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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

func (fx upgradeFixture) nodeConfig(t *testing.T, path string, sealer store.Sealer) node.Config {
	t.Helper()
	cfg := minimalConfig(nil)
	cfg.BasicInformation.VendorName, cfg.BasicInformation.ProductName = "Fixture vendor", "Fixture product"
	cfg.BasicInformation.NodeLabel, cfg.BasicInformation.SerialNumber = "before", "FIXTURE-1"
	cfg.Store = node.StorePath{Path: path, Sealer: sealer}
	return cfg
}

func openSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(path, "synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestUpgradeFromReleases opens the database of every fixture with the real
// start: the node is on its fabrics with its identities, its endpoints keep
// their numbers, and no record the release stored is missing — and a second
// start on the upgraded file finds the same. A database in clear is opened a
// second time with a Sealer, which a host may add with the update.
func TestUpgradeFromReleases(t *testing.T) {
	t.Parallel()
	for _, fx := range upgradeFixtures(t) {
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

func (fx upgradeFixture) holdsAfterUpgrade(t *testing.T, sealer store.Sealer) {
	t.Helper()
	fx.holdsInFile(t, fx.copyTo(t), sealer)
}

// holdsInFile holds the database at path to what the release stored, in the store and
// in two starts of a node.
func (fx upgradeFixture) holdsInFile(t *testing.T, path string, sealer store.Sealer) {
	t.Helper()
	fx.holdsInStore(t, path, sealer)
	resumption := &handshake.MemoryResumptionStore{}
	for _, r := range fx.keys.Resumptions {
		if err := resumption.SaveResumptionRecord(t.Context(), handshake.ResumptionRecord{
			Peer: fx.peer(r.Fabric), SharedSecret: r.SharedSecret, ResumptionID: r.ResumptionID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var uniqueIDs map[string]string
	for start := 1; start <= 2; start++ {
		got := fx.holdsInNode(t, path, sealer, resumption, start)
		if uniqueIDs == nil {
			uniqueIDs = got
		}
		for key, id := range got {
			if uniqueIDs[key] != id {
				t.Errorf("start %d: the UniqueID of %q is %q, was %q", start, key, id, uniqueIDs[key])
			}
		}
	}
}

// readUint starts a node with the fixture's devices on the file and reads a
// number of its root endpoint.
func (fx upgradeFixture) readUint(t *testing.T, path string, cluster datatype.ClusterID, attr datatype.AttributeID) uint64 {
	t.Helper()
	ctx := t.Context()
	n := newNode(t, fx.nodeConfig(t, path, fx.sealer(t)))
	for key := range fx.exp.Bridged {
		if err := n.Aggregator().Add(ctx, upgradedDevice(t, key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := n.ReadAttribute(ctx, 0, cluster, attr)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	return must(strconv.ParseUint(string(must(v.JSON())), 10, 64))
}

// upgradedDevice is the device the fixture's release had under key.
func upgradedDevice(t *testing.T, key string) node.Endpoint {
	t.Helper()
	opts := device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey(key), Name: key}
	if strings.HasPrefix(key, "switch:") {
		return must(device.NewOnOffLightSwitch(t.Context(), opts))
	}
	return must(device.NewOnOffLight(t.Context(), opts))
}

// TestUpgradeKeepsTheBootCounters: a host of v0.1.0 or v0.2.0 kept the
// RebootCount and the operating hours with Store.SaveDiagnostics, before the
// node counted them itself.
func TestUpgradeKeepsTheBootCounters(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"v0.1.0-clear", "v0.2.0-clear"} {
		fx := upgradeFixtureNamed(t, name)
		path := fx.copyTo(t)
		if got, was := fx.readUint(t, path, 0x33, 1), uint64(fx.exp.Diagnostics.RebootCount); got <= was {
			t.Errorf("%s: the RebootCount is %d, was %d", name, got, was)
		}
		if got, was := fx.readUint(t, path, 0x33, 3), uint64(fx.exp.Diagnostics.OperationalHours); got < was {
			t.Errorf("%s: the TotalOperationalHours are %d, were %d", name, got, was)
		}
	}
}

// TestUpgradeAnnouncesTheNewSurface: where the surface of a node is another
// one with the new release, its ConfigurationVersion rises, once.
func TestUpgradeAnnouncesTheNewSurface(t *testing.T) {
	t.Parallel()
	for _, fx := range upgradeFixtures(t) {
		if len(storedSurfaceDigests(t, fx.copyTo(t))) == 0 {
			continue // TestUpgradeAnnouncesTheNewSurfaceWithoutADigest
		}
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			path := fx.copyTo(t)
			stored := storedSurfaceDigests(t, path)
			first := fx.readUint(t, path, 0x28, 0x18)
			if again := fx.readUint(t, path, 0x28, 0x18); again != first {
				t.Errorf("the second start raises the ConfigurationVersion again, from %d to %d", first, again)
			}
			if changed := !maps.Equal(storedSurfaceDigests(t, path), stored); changed != (first > uint64(fx.exp.ConfigurationVersion)) {
				t.Errorf("the surface changed: %v, and the ConfigurationVersion is %d, was %d", changed, first, fx.exp.ConfigurationVersion)
			}
		})
	}
}

// TestUpgradeAnnouncesTheNewSurfaceWithoutADigest: a release that had a
// ConfigurationVersion and kept no digest of its surface. Whether the surface
// is the same cannot be told, so the version rises, once.
func TestUpgradeAnnouncesTheNewSurfaceWithoutADigest(t *testing.T) {
	t.Parallel()
	for _, fx := range upgradeFixtures(t) {
		if fx.exp.ConfigurationVersion == 0 || len(storedSurfaceDigests(t, fx.copyTo(t))) != 0 {
			continue
		}
		path := fx.copyTo(t)
		want := uint64(fx.exp.ConfigurationVersion) + 1
		for start := range 2 {
			if got := fx.readUint(t, path, 0x28, 0x18); got != want {
				t.Errorf("%s: the ConfigurationVersion at start %d is %d, want %d", fx.name, start+1, got, want)
			}
		}
	}
}

// storedSurfaceDigests are the digests of the surfaces in the file, the
// root's and those of the bridged devices, whose change raises the root's
// ConfigurationVersion too.
func storedSurfaceDigests(t *testing.T, path string) map[string]string {
	t.Helper()
	db := openSQLite(t, path)
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `SELECT key, value FROM matter_settings WHERE key LIKE '%surface_digest%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	digests := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		digests[key] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return digests
}

// TestUpgradeKeepsTheTLSReferenceCount: an endpoint a host's own server
// uses is still in use. The release stored who uses it.
func TestUpgradeKeepsTheTLSReferenceCount(t *testing.T) {
	t.Parallel()
	upgradeFixtureNamed(t, "v0.51.0-clear").holdsTLSReferenceCount(t)
}

// TestUpgradeNamesTheTLSEndpointsWithoutAHolder: where the release stored the
// number alone it cannot be carried over, as it does not say whose uses it
// counts. The endpoint starts at 0 and is named in the log.
func TestUpgradeNamesTheTLSEndpointsWithoutAHolder(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"v0.39.0-clear", "v0.45.0-clear"} {
		fx := upgradeFixtureNamed(t, name)
		db := openSQLite(t, fx.copyTo(t))
		if err := store.Apply(t.Context(), db, nil); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		if got := fx.holdsTLS(t, store.New(db), slog.New(slog.NewTextHandler(&log, nil))); got != 0 {
			t.Errorf("%s: the ReferenceCount is %d", name, got)
		}
		if !strings.Contains(log.String(), "matter.tls.endpoint.references.unknown") {
			t.Errorf("%s: nothing names the endpoint:\n%s", name, &log)
		}
	}
}

func (fx upgradeFixture) holdsTLSReferenceCount(t *testing.T) {
	t.Helper()
	db := openSQLite(t, fx.copyTo(t))
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	if got := fx.holdsTLS(t, store.New(db), nil); got != fx.exp.TLS.Count {
		t.Errorf("%s: the ReferenceCount is %d, was %d", fx.name, got, fx.exp.TLS.Count)
	}
}

func upgradeFixtureNamed(t *testing.T, name string) upgradeFixture {
	t.Helper()
	all := upgradeFixtures(t)
	i := slices.IndexFunc(all, func(fx upgradeFixture) bool { return fx.name == name })
	if i < 0 {
		t.Fatalf("no fixture %s", name)
	}
	return all[i]
}

// peer is the node as the controller of fabric names it.
func (fx upgradeFixture) peer(fabric datatype.FabricIndex) exchange.PeerAddress {
	for i := range fx.exp.Fabrics {
		f := &fx.exp.Fabrics[i]
		if f.Index == fabric {
			return exchange.PeerAddress{FabricIndex: fabric, NodeID: f.NodeID}
		}
	}
	return exchange.PeerAddress{}
}

// holdsInStore upgrades the file with the stores alone and reads back every
// record of the fixture.
func (fx upgradeFixture) holdsInStore(t *testing.T, path string, sealer store.Sealer) {
	t.Helper()
	ctx, exp := t.Context(), fx.exp
	db := openSQLite(t, path)
	defer func() { _ = db.Close() }()
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatalf("store.Apply: %v", err)
	}
	if err := sqlitestore.Apply(ctx, db); err != nil {
		t.Fatalf("sqlitestore.Apply: %v", err)
	}
	holdsFreshSchema(t, db)
	st := store.New(db)
	if sealer != nil {
		var err error
		if st, err = store.NewSealed(ctx, db, sealer); err != nil {
			t.Fatalf("NewSealed: %v", err)
		}
		// A host's own secret is not the store's to recognise: the host has it
		// sealed once it has a Sealer.
		if _, kept := exp.Settings["fixture.host_secret"]; kept && len(fx.keys.SealerKey) == 0 {
			if _, _, _, err := st.AdoptSecret(ctx, store.SecretSetting("fixture.host_secret")); err != nil {
				t.Fatalf("AdoptSecret: %v", err)
			}
		}
	}
	fx.holdsRecords(t, st, 0)
	for _, s := range exp.Subscriptions {
		rows := must(st.LoadServerSubscriptions(ctx))
		if !slices.ContainsFunc(rows, func(b []byte) bool {
			p, err := subscription.UnmarshalPeerSubscription(b)
			return err == nil && p.SubscriptionID == s.ID && p.FabricIndex == s.Fabric && p.PeerNodeID == s.Peer
		}) {
			t.Errorf("subscription %d of %d is gone (%d stored)", s.ID, s.Peer, len(rows))
		}
	}
	for _, r := range fx.keys.Resumptions {
		got, err := st.GetResumptionByPeer(ctx, r.Fabric, r.Peer)
		if err != nil || !bytes.Equal(got.ResumptionID, r.ResumptionID) || !bytes.Equal(got.SharedSecret, r.SharedSecret) || !slices.Equal(got.CASEAuthTags, r.CATs) {
			t.Errorf("the resumption record of fabric %d: %v", r.Fabric, err)
		}
	}
}

// holdsFreshSchema holds that the upgraded tables are those of a database
// created today.
func holdsFreshSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	fresh := openSQLite(t, filepath.Join(t.TempDir(), "fresh.db"))
	if err := store.Apply(ctx, fresh, nil); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Apply(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if got, want := must(store.SchemaFingerprint(ctx, db)), must(store.SchemaFingerprint(ctx, fresh)); got != want {
		t.Errorf("the schema after the upgrade is %s, a new database has %s", got, want)
	}
	if got, want := must(sqlitestore.SchemaFingerprint(ctx, db)), must(sqlitestore.SchemaFingerprint(ctx, fresh)); got != want {
		t.Errorf("the endpoint schema after the upgrade is %s, a new database has %s", got, want)
	}
}

// must is for a store read that fails a test only when the database is
// broken.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// holdsRecords compares the records of the store with the fixture's. starts
// is how often a node started on the file since the upgrade.
//
//nolint:funlen,gocyclo,cyclop // one check per record of the store, in the order of its tables
func (fx upgradeFixture) holdsRecords(t *testing.T, st node.StorePort, starts int) {
	t.Helper()
	ctx, exp := t.Context(), fx.exp
	for i := range exp.Fabrics {
		f := &exp.Fabrics[i]
		got, err := st.GetFabric(ctx, f.Index)
		if err != nil {
			t.Errorf("fabric %d: %v", f.Index, err)
			continue
		}
		if got.FabricID != f.FabricID || got.NodeID != f.NodeID || got.VendorID != f.VendorID || got.Label != f.Label ||
			!bytes.Equal(got.RootPublicKey, f.RootPublicKey) || !bytes.Equal(got.RootCert, f.RootCert) || !bytes.Equal(got.CompressedID[:], f.CompressedID) {
			t.Errorf("fabric %d changed: %+v", f.Index, got)
		}
		id, err := st.GetIdentity(ctx, f.Index)
		if err != nil || !bytes.Equal(id.NOC, f.NOC) || !bytes.Equal(id.ICAC, f.ICAC) ||
			!bytes.Equal(id.PrivateKey, fx.keys.Identities[f.Index].PrivateKey) || !bytes.Equal(id.IPK, fx.keys.Identities[f.Index].IPK) {
			t.Errorf("the identity on fabric %d changed (%v)", f.Index, err)
		}
		var acl []store.ACLEntry
		for _, e := range exp.ACL {
			if e.Fabric == f.Index {
				acl = append(acl, store.ACLEntry{Privilege: datatype.Privilege(e.Privilege), AuthMode: datatype.AuthMode(e.AuthMode), Subjects: e.Subjects, Targets: e.Targets})
			}
		}
		stored := must(st.ListACL(ctx, f.Index))
		for i := range stored {
			stored[i] = store.ACLEntry{Privilege: stored[i].Privilege, AuthMode: stored[i].AuthMode, Subjects: stored[i].Subjects, Targets: stored[i].Targets}
		}
		if got, want := asJSON(stored), asJSON(acl); got != want {
			t.Errorf("the ACL of fabric %d is %s, was %s", f.Index, got, want)
		}
		var groups, mapped []datatype.GroupID
		for _, m := range exp.KeyMap {
			if m.Fabric == f.Index {
				mapped = append(mapped, m.Group)
			}
		}
		for _, m := range must(st.ListGroupKeyMappings(ctx, f.Index)) {
			groups = append(groups, m.GroupID)
		}
		if !slices.Equal(groups, mapped) {
			t.Errorf("the GroupKeyMap of fabric %d names %v, named %v", f.Index, groups, mapped)
		}
	}
	for _, k := range exp.KeySets {
		got, err := st.GetGroupKeySet(ctx, k.Fabric, k.ID)
		want := fx.keys.EpochKeys[fmt.Sprintf("%d/%d", k.Fabric, k.ID)]
		if err != nil || uint8(got.SecurityPolicy) != k.Policy || [3]uint64{got.EpochStart0, got.EpochStart1, got.EpochStart2} != k.Starts ||
			!bytes.Equal(got.EpochKey0, want[0]) || !bytes.Equal(got.EpochKey1, want[1]) || !bytes.Equal(got.EpochKey2, want[2]) {
			t.Errorf("key set %d of fabric %d changed (%v)", k.ID, k.Fabric, err)
		}
	}
	for _, g := range exp.Groups {
		if !slices.ContainsFunc(must(st.ListGroupTable(ctx, g.Fabric)), func(e store.GroupTableEntry) bool {
			return e.GroupID == g.Group && e.GroupName != nil && *e.GroupName == g.Name && slices.Equal(e.Endpoints, g.Endpoints)
		}) {
			t.Errorf("group %#x of fabric %d changed", g.Group, g.Fabric)
		}
	}
	for _, p := range exp.OTAProviders {
		if !slices.Contains(must(st.ListDefaultOTAProviders(ctx)), store.OTAProviderLocation{FabricIndex: p.Fabric, ProviderNodeID: p.Node, Endpoint: p.Endpoint}) {
			t.Errorf("the default OTA provider %#x is gone", p.Node)
		}
	}
	if len(exp.OTAState) != 0 {
		if got, ok, err := st.LoadOTARequestorState(ctx); err != nil || !ok || !bytes.Equal(got, exp.OTAState) {
			t.Errorf("the OTA requestor's state is %q %v %v", got, ok, err)
		}
	}
	if exp.PresetsKey != "" {
		presets, active, ok, err := st.LoadThermostatPresets(ctx, exp.PresetsKey)
		if err != nil || !ok || !bytes.Equal(presets, exp.Presets) || !bytes.Equal(active, exp.ActivePreset) {
			t.Errorf("the thermostat presets changed (%v %v)", ok, err)
		}
	}
	if exp.LockKey != "" {
		fx.holdsLock(t, st)
	}
	for _, r := range exp.ICD {
		if !slices.ContainsFunc(must(st.ListICDRegistrations(ctx)), func(got store.ICDRegistration) bool {
			return got.FabricIndex == r.Fabric && got.CheckInNodeID == r.CheckIn && got.MonitoredSubject == r.Subject && got.ClientType == r.Type &&
				bytes.Equal(got.Key, fx.keys.ICDKeys[r.CheckIn])
		}) {
			t.Errorf("the ICD registration of %#x changed", r.CheckIn)
		}
	}
	if want, ok := exp.Counters["icd_management.counter"]; ok {
		if got, stored, err := st.LoadICDCounter(ctx); err != nil || !stored || uint64(got) < want {
			t.Errorf("the ICD counter is %d (%v %v), was %d", got, stored, err, want)
		}
	}
	for _, key := range []string{store.MetadataKeyEventNumber, "next_fabric_index"} {
		if got, _, err := st.GetMetadataCounter(ctx, key); err != nil || got < exp.Counters[key] {
			t.Errorf("counter %s is %d (%v), was %d", key, got, err, exp.Counters[key])
		}
	}
	if v := exp.VID; v != nil {
		if got := must(st.GetFabric(ctx, v.Fabric)); !bytes.Equal(got.VIDVerificationStatement, v.Statement) || !bytes.Equal(got.VVSC, v.VVSC) {
			t.Errorf("the VID verification data of fabric %d is %x / %x", v.Fabric, got.VIDVerificationStatement, got.VVSC)
		}
	}
	if fx.keys.WiFi != "" {
		if got, ok, err := st.GetSetting(ctx, store.SecretSetting("netcomm.wifi.networks")); err != nil || !ok || got != fx.keys.WiFi {
			t.Errorf("the stored Wi-Fi networks changed (%v %v)", ok, err)
		}
	}
	if _, kept := exp.Settings["fixture.host_secret"]; kept {
		if got, ok, err := st.GetSetting(ctx, store.SecretSetting("fixture.host_secret")); err != nil || !ok || got != "host secret" {
			t.Errorf("a host's secret is %q (%v %v)", got, ok, err)
		}
	}
	for key, want := range exp.Settings {
		if fx.movedSetting(key, starts) {
			continue
		}
		if got, ok, err := st.GetSetting(ctx, store.Setting(key)); err != nil || !ok || got != want {
			t.Errorf("setting %s is %q (%v %v), was %q", key, got, ok, err, want)
		}
	}
	if exp.TLS != nil {
		fx.holdsTLS(t, st, nil)
	}
}

// movedSetting reports a setting whose text is not to be compared: one the
// upgrade moves to a column, a secret, and — after a start — the ones a node
// counts up or writes anew. Their own checks hold them.
func (fx upgradeFixture) movedSetting(key string, starts int) bool {
	switch {
	case strings.Contains(key, ".vid."), key == "fixture.host_secret", strings.HasPrefix(key, "tls."):
		return true
	case starts == 0:
		return false
	}
	return strings.HasPrefix(key, "gendiag.") || strings.Contains(key, "configuration_version") || strings.HasPrefix(key, "scenes.") || strings.HasPrefix(key, "endpoint_number_reserved.")
}

// holdsLock holds a lock's users and its PIN, which opens with the key in the
// settings.
func (fx upgradeFixture) holdsLock(t *testing.T, st node.StorePort) {
	t.Helper()
	ctx, exp := t.Context(), fx.exp
	auth, saved, err := st.LoadDoorLockAuth(ctx, exp.LockKey)
	if err != nil || !saved {
		t.Errorf("the lock's records: %v %v", saved, err)
		return
	}
	if len(auth.Users) != 1 || auth.Users[0].UserName != exp.LockUser || len(auth.Credentials) != 1 ||
		len(auth.WeekDaySchedules) != 1 || len(auth.YearDaySchedules) != 1 || len(auth.HolidaySchedules) != 1 {
		t.Errorf("the lock's records changed: %+v", auth)
		return
	}
	key, _, err := st.GetSetting(ctx, store.SettingDoorLockCredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := lock.NewCredentialCipher(must(hex.DecodeString(key)))
	if err != nil {
		t.Fatal(err)
	}
	if pin, err := cipher.Decrypt(auth.Credentials[0].Data); err != nil || string(pin) != fx.keys.LockPIN {
		t.Errorf("the PIN does not open any more: %v", err)
	}
}

// upgradeTLSKeys stands in for a host's TLS key store.
type upgradeTLSKeys struct{ tcmdef.CertificatePort }

// holdsTLS holds the provisioned TLS endpoint and returns its ReferenceCount.
// log takes what the server says of it, nil the default.
func (fx upgradeFixture) holdsTLS(t *testing.T, st node.StorePort, log *slog.Logger) uint8 {
	t.Helper()
	ctx, want := t.Context(), fx.exp.TLS
	certs, err := tls.NewCertificateManagement(ctx, tls.CertificateManagementConfig{
		Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5, Port: upgradeTLSKeys{}, Store: st, Key: "root",
	})
	if err != nil {
		t.Errorf("the TLS certificates: %v", err)
		return 0
	}
	endpoints, err := tls.NewClientManagement(ctx, tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: certs, Store: st, Key: "root", Logger: log})
	if err != nil {
		t.Errorf("the TLS endpoints: %v", err)
		return 0
	}
	got, ok := endpoints.ProvisionedEndpoint(want.Fabric, want.ID)
	if !ok || string(got.Hostname) != want.Hostname || got.Caid != want.CAID {
		t.Errorf("the TLS endpoint is %+v %v", got, ok)
	}
	if _, ok := certs.RootCertificate(want.Fabric, want.CAID); !ok {
		t.Error("the TLS endpoint's root certificate is gone")
	}
	return got.ReferenceCount
}

func asJSON(v any) string { return string(must(json.Marshal(v))) }

// holdsInNode starts a node on the file and returns the UniqueIDs it serves,
// by stable key, its own under "".
func (fx upgradeFixture) holdsInNode(t *testing.T, path string, sealer store.Sealer, resumption *handshake.MemoryResumptionStore, start int) map[string]string {
	t.Helper()
	ctx, exp := t.Context(), fx.exp
	cfg, opened := fx.nodeConfig(t, path, sealer), make(chan struct{}, 2*len(exp.Fabrics))
	cfg.Observers.OnSessionOpened = func(context.Context, node.SessionInfo) { opened <- struct{}{} }
	n := newNode(t, cfg)
	// Another order than the release's, and one endpoint it did not have.
	keys := []string{"switch:1", "lamp:new", "lamp:4", "lamp:1", "lamp:3"}
	for _, key := range keys {
		if err := n.Aggregator().Add(ctx, upgradedDevice(t, key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("start %d: %v", start, err)
	}
	ids := map[string]string{"": n.UniqueID()}
	if n.UniqueID() != exp.UniqueID {
		t.Errorf("the node's UniqueID is %q, was %q", n.UniqueID(), exp.UniqueID)
	}
	read := func(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) string {
		v, err := n.ReadAttribute(ctx, ep, cluster, attr)
		if err != nil {
			t.Errorf("read %d/%#x/%#x: %v", ep, cluster, attr, err)
			return ""
		}
		return string(must(v.JSON()))
	}
	if got := read(0, 0x28, 5); got != strconv.Quote(exp.NodeLabel) {
		t.Errorf("the NodeLabel is %s, was %q", got, exp.NodeLabel)
	}
	if got := read(0, 0x28, 6); got != strconv.Quote(exp.Location) {
		t.Errorf("the Location is %s, was %q", got, exp.Location)
	}
	if got, err := strconv.ParseUint(read(0, 0x28, 0x18), 10, 32); err != nil || got < uint64(exp.ConfigurationVersion) {
		t.Errorf("the ConfigurationVersion is %d (%v), was %d", got, err, exp.ConfigurationVersion)
	}
	if count, ok := exp.Settings["gendiag.reboot_count"]; ok {
		if got, want := read(0, 0x33, 1), strconv.FormatUint(must(strconv.ParseUint(count, 10, 16))+uint64(start), 10); got != want {
			t.Errorf("start %d: the RebootCount is %s, want %s", start, got, want)
		}
	}
	if ms, ok := exp.Settings["gendiag.operational_ms"]; ok {
		if got, err := strconv.ParseInt(read(0, 0x33, 3), 10, 64); err != nil || got < must(strconv.ParseInt(ms, 10, 64))/time.Hour.Milliseconds() {
			t.Errorf("start %d: the TotalOperationalHours are %d (%v), %s ms were counted", start, got, err, ms)
		}
	}
	if added, ok := endpointOf(t, n, "lamp:new"); !ok || added <= exp.FreedEndpoint || slices.ContainsFunc(keys, func(key string) bool {
		return key != "lamp:new" && exp.Bridged[key].Endpoint == added
	}) {
		t.Errorf("a new device got endpoint %d, which another one had", added)
	}
	for key, want := range exp.Bridged {
		ep, ok := endpointOf(t, n, key)
		if !ok || ep != want.Endpoint {
			t.Errorf("%s is endpoint %d, was %d", key, ep, want.Endpoint)
			continue
		}
		ids[key] = strings.Trim(read(ep, 0x39, 0x12), `"`)
		if want.UniqueID != "" && ids[key] != want.UniqueID {
			t.Errorf("the UniqueID of %s is %q, was %q", key, ids[key], want.UniqueID)
		}
		if want.Label != "" && read(ep, 0x39, 5) != strconv.Quote(want.Label) {
			t.Errorf("the NodeLabel of %s is %s, was %q", key, read(ep, 0x39, 5), want.Label)
		}
	}
	if exp.Settings["nonvolatile.lamp:3.0006.4003"] != "" {
		if got := read(exp.Bridged["lamp:3"].Endpoint, 6, 0x4003); got != "1" {
			t.Errorf("StartUpOnOff of lamp:3 is %s, was 1", got)
		}
	}
	// A fabric whose commissioning never completed, and one that was rolled
	// back, are gone.
	infos := must(n.FabricInfos(ctx))
	fabrics := make([]datatype.FabricIndex, 0, len(infos))
	for _, f := range infos {
		fabrics = append(fabrics, f.FabricIndex)
	}
	if len(fabrics) != len(exp.Fabrics) || slices.Contains(fabrics, exp.PendingFabric) || slices.Contains(fabrics, exp.OwedFabric) {
		t.Errorf("the node is on fabrics %v", fabrics)
	}
	fx.holdsSessions(t, n, resumption, opened)
	fx.holdsRecords(t, n.Store(), start)
	if err := n.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	return ids
}

// holdsSessions has the controller of each fabric resume its last session
// with the node, then make a new one, and read over both. opened tells of each
// session the node has established: it serves one before that, and one that ends
// by then leaves no resumption record for the next start.
func (fx upgradeFixture) holdsSessions(t *testing.T, n *node.Node, resumption *handshake.MemoryResumptionStore, opened <-chan struct{}) {
	t.Helper()
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	serve, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(serve, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) {
			mgr.HandleMessage(buf, route.FromUDPAddr(src))
		})
	}()
	defer func() {
		_ = mgr.Close(context.Background())
		stop()
		<-served
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	addr, err := net.ResolveUDPAddr("udp", n.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	for i := range fx.exp.Fabrics {
		f := &fx.exp.Fabrics[i]
		c := fx.keys.Controllers[f.Index]
		id := &sigma.Identity{
			NOC: c.NOC, ICAC: c.ICAC, NodeID: c.NodeID, FabricID: f.FabricID, FabricIndex: f.Index,
			Signer: must(ecdsa.ParseRawPrivateKey(elliptic.P256(), c.PrivateKey)),
		}
		copy(id.CompressedFabricID[:], f.CompressedID)
		copy(id.IPK[:], c.OperationalIPK)
		fabric := handshake.Fabric{Identity: id, RootPublicKey: f.RootPublicKey, Verifier: must(mattercert.NewVerifier(f.RootPublicKey))}
		for _, resume := range []bool{true, false} {
			records := resumption
			if !resume {
				records = &handshake.MemoryResumptionStore{}
			}
			s, resumed, err := handshake.CASE(ctx, mgr, route.FromUDPAddr(addr), fabric, f.NodeID, handshake.CASEOptions{Resumption: records})
			if err != nil {
				t.Errorf("CASE on fabric %d: %v", f.Index, err)
				continue
			}
			if resumed != resume {
				t.Errorf("fabric %d: resumed %v, want %v", f.Index, resumed, resume)
			}
			if got := readOverSession(ctx, t, mgr, s); !bytes.Contains(got, []byte(fx.exp.NodeLabel)) {
				t.Errorf("fabric %d: a read over the session answers %x", f.Index, got)
			}
			select {
			case <-opened:
			case <-ctx.Done():
				t.Fatalf("fabric %d: the node has not established the session", f.Index)
			}
			// The node keeps the record of the last session: the next start
			// resumes that one.
			if rec, ok, err := records.FindResumptionRecord(ctx, fx.peer(f.Index)); err != nil || !ok {
				t.Errorf("fabric %d: no resumption record: %v", f.Index, err)
			} else if err := resumption.SaveResumptionRecord(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// readOverSession reads the NodeLabel and returns the report's payload.
func readOverSession(ctx context.Context, t *testing.T, mgr *exchange.Manager, s *exchange.Session) []byte {
	t.Helper()
	x, err := mgr.Initiate(s, im.InteractionModelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	enc := tlv.NewEncoder()
	im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{
		Cluster: 0x28, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}}, FabricFiltered: true}.MarshalTLV(enc, versiontest.IM())
	if err := x.Send(ctx, im.OpcodeReadRequest, must(enc.Bytes()), exchange.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	msg, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return msg.Payload
}
