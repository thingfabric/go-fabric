// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command early writes a node's database with a release that has no
// commissioner to drive it: the release's store methods write what its
// clusters would have stored, its assembler allocates the endpoint numbers.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strconv"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/store"
)

// light is a host's source of an endpoint; its clusters leave nothing in the
// database.
type light struct{}

func (light) MatterDeviceType() uint16                       { return 0x0100 }
func (light) MatterClusterServers() []contract.ClusterServer { return nil }

func main() {
	log.SetFlags(log.Lshortfile)
	ctx := context.Background()
	path := outPath("node.db")
	db := must1(sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"))
	must(store.Apply(ctx, db))
	must(sqlitestore.Apply(ctx, db))
	st := store.New(db)
	exp := expectation{
		Origin: originOf(), Bridged: map[string]bridged{}, Counters: map[string]uint64{}, Settings: map[string]string{},
		NodeLabel: "Fixture bridge", Location: "DE", UniqueID: "00112233445566778899aabbccddeeff",
	}
	sec := secrets{Identities: map[uint8]identity{}, Controllers: map[uint8]controllerIdentity{}, EpochKeys: map[string][][]byte{}}

	var issued []issuedFabric
	must(json.Unmarshal(must1(os.ReadFile(os.Getenv("FIXTURE_CREDENTIALS"))), &issued))
	for i, f := range issued {
		rec := store.FabricRecord{FabricID: f.FabricID, NodeID: f.NodeID, RootPublicKey: f.RootPublicKey, RootCert: f.RootCert, VendorID: 0xFFF1, Label: "Fixture " + string(rune('A'+i))}
		copy(rec.CompressedID[:], f.CompressedID)
		idx := must1(st.AddFabric(ctx, rec))
		must(st.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: idx, NOC: f.NOC, ICAC: f.ICAC, PrivateKey: f.PrivateKey, IPK: f.IPK}))
		onOff, plug := uint32(6), uint16(2)
		entries := []store.ACLEntry{{FabricIndex: idx, Privilege: 5, AuthMode: 2, Subjects: []uint64{f.Controller.NodeID}}}
		if i == 0 {
			entries = append(
				entries,
				store.ACLEntry{FabricIndex: idx, Privilege: 3, AuthMode: 2, Subjects: []uint64{0x778899, 0xFFFFFFFD00010001}, Targets: []store.ACLTarget{{Cluster: &onOff}, {Endpoint: &plug}}},
				store.ACLEntry{FabricIndex: idx, Privilege: 3, AuthMode: 3, Subjects: []uint64{0x0102}},
			)
		}
		must(st.ReplaceACL(ctx, idx, entries))
		must(st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: idx, EpochKey0: f.IPK}))
		must(st.UpsertResumption(ctx, store.ResumptionRecord{FabricIndex: idx, PeerNodeID: f.Controller.NodeID, ResumptionID: f.ResumptionID, SharedSecret: f.SharedSecret}))
		sec.Controllers[idx] = f.Controller
		sec.Identities[idx] = identity{PrivateKey: f.PrivateKey, IPK: f.IPK}
		sec.Resumptions = append(sec.Resumptions, resumption{Fabric: idx, Peer: f.Controller.NodeID, ResumptionID: f.ResumptionID, SharedSecret: f.SharedSecret})
	}
	must(st.UpsertGroupKeySet(ctx, store.GroupKeySet{
		FabricIndex: 1, GroupKeySetID: 42,
		EpochKey0: bytesOf(0xD0), EpochStart0: 1000, EpochKey1: bytesOf(0xD1), EpochStart1: 2000, EpochKey2: bytesOf(0xD2), EpochStart2: 3000,
	}))
	must(st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: 2, GroupKeySetID: 7, EpochKey0: bytesOf(0xE0), EpochStart0: 500}))
	for _, group := range []uint16{0x0101, 0x0102} {
		must(st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: 1, GroupID: group, GroupKeySetID: 42}))
	}
	must(st.SetSetting(ctx, store.SettingNodeLabel, exp.NodeLabel))
	must(st.SetSetting(ctx, store.SettingLocation, exp.Location))
	must(st.SetSetting(ctx, store.SettingUniqueID, exp.UniqueID))
	must(st.SetMetadataCounter(ctx, store.MetadataKeyEventNumber, 5000))
	exp.Diagnostics = &diagnosticsRow{RebootCount: 17, OperationalHours: 1234}
	must(st.SaveDiagnostics(ctx, store.DiagnosticsRecord{RebootCount: 17, BaseOperationalHours: 1234}))

	// Two assemblies: the second without lamp:2, whose number stays free.
	assembler := must1(endpoint.New(sqlitestore.New(db), endpoint.Config{VendorID: 0xFFF1, ProductID: 0x8001, NodeLabel: "before"}, slog.New(slog.DiscardHandler)))
	assemble := func(keys ...string) map[string]uint16 {
		s := endpoint.Snapshot{Scope: scope, ModelComplete: true}
		for _, key := range keys {
			s.Endpoints = append(s.Endpoints, endpoint.Spec{StableKey: endpoint.StringKey(key), DeviceType: 0x0100, FriendlyName: key, Source: light{}})
		}
		numbers := map[string]uint16{}
		for _, ep := range must1(assembler.Assemble(ctx, []endpoint.Snapshot{s})).Endpoints {
			if ep.SourceKey != nil {
				numbers[ep.SourceKey.String()] = ep.ID
			}
		}
		return numbers
	}
	first := assemble("lamp:1", "lamp:2", "lamp:3", "switch:1")
	exp.FreedKey, exp.FreedEP = "lamp:2", first["lamp:2"]
	assemble("lamp:1", "lamp:3", "switch:1")
	for key, number := range assemble("lamp:4", "lamp:3", "lamp:1", "switch:1") {
		exp.Bridged[key] = bridged{Endpoint: number}
	}
	if len(exp.Bridged) != 4 || exp.Bridged["lamp:3"].Endpoint != first["lamp:3"] {
		log.Fatalf("endpoint numbers %v, then %v", first, exp.Bridged)
	}
	writeMore(ctx, db, st, issued, &exp)
	must(db.Close())

	collect(ctx, path, &exp, &sec)
	writeJSON("expect.json", exp)
	writeJSON("keys.json", sec)
}

// collect reads the records back from the closed file with the release's
// store.
func collect(ctx context.Context, path string, exp *expectation, sec *secrets) {
	db := must1(sql.Open("sqlite", "file:"+path+"?mode=ro"))
	defer db.Close()
	st := store.New(db)
	for _, f := range must1(st.ListFabrics(ctx)) {
		id := must1(st.GetIdentity(ctx, f.FabricIndex))
		exp.Fabrics = append(exp.Fabrics, fabricState{
			Index: f.FabricIndex, FabricID: f.FabricID, NodeID: f.NodeID, VendorID: f.VendorID, Label: f.Label,
			RootPublicKey: f.RootPublicKey, RootCert: f.RootCert, CompressedID: f.CompressedID[:], NOC: id.NOC, ICAC: id.ICAC,
		})
		for _, e := range must1(st.ListACL(ctx, f.FabricIndex)) {
			entry := aclEntry{Fabric: f.FabricIndex, Privilege: uint8(e.Privilege), AuthMode: uint8(e.AuthMode), Subjects: e.Subjects}
			for _, t := range e.Targets {
				entry.Targets = append(entry.Targets, aclTarget{Cluster: t.Cluster, Endpoint: t.Endpoint, DeviceType: t.DeviceType})
			}
			exp.ACL = append(exp.ACL, entry)
		}
		for _, k := range must1(st.ListGroupKeySets(ctx, f.FabricIndex)) {
			exp.KeySets = append(exp.KeySets, keySet{Fabric: f.FabricIndex, ID: k.GroupKeySetID, Policy: uint8(k.SecurityPolicy), Starts: [3]uint64{k.EpochStart0, k.EpochStart1, k.EpochStart2}})
			sec.EpochKeys[fmt.Sprintf("%d/%d", f.FabricIndex, k.GroupKeySetID)] = [][]byte{k.EpochKey0, k.EpochKey1, k.EpochKey2}
		}
		for _, m := range must1(st.ListGroupKeyMappings(ctx, f.FabricIndex)) {
			exp.KeyMap = append(exp.KeyMap, keyMapping{Fabric: f.FabricIndex, Group: m.GroupID, KeySet: m.GroupKeySetID})
		}
	}
	rows := must1(db.QueryContext(ctx, `SELECT key, value FROM matter_settings ORDER BY key`))
	for rows.Next() {
		var k, v string
		must(rows.Scan(&k, &v))
		exp.Settings[k] = v
	}
	version, _ := strconv.ParseUint(exp.Settings["basic_information.configuration_version"], 10, 32)
	exp.ConfigurationVersion = uint32(version)
	must(rows.Err())
	rows = must1(db.QueryContext(ctx, `SELECT key, value FROM matter_metadata ORDER BY key`))
	for rows.Next() {
		var k string
		var v int64
		must(rows.Scan(&k, &v))
		exp.Counters[k] = uint64(v)
	}
	must(rows.Err())
}
