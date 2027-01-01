// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command live writes a node's database with the release it is built on: the
// release's own commissioner puts the node on two fabrics over loopback UDP,
// writes attributes and subscribes; the release's store methods write what no
// commissioner of it can. The files beside it that name releases have what
// differs between them.
package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

const (
	passcode      = 20202021
	discriminator = 3840

	clBasic, clBridged, clOnOff, clScenes = 0x0028, 0x0039, 0x0006, 0x0062
	attrNodeLabel, attrUniqueID           = 0x0005, 0x0012
	attrStartUpOnOff                      = 0x4003
)

var pbkdfSalt = []byte("SPAKE2P Key Salt")

func nodeConfig() node.Config {
	return node.Config{
		Commissioning:      node.Commissioning{Passcode: passcode, Discriminator: discriminator, PBKDFIterations: 1000, Salt: pbkdfSalt},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation: node.BasicInformation{
			VendorName: "Fixture vendor", ProductName: "Fixture product", NodeLabel: "before", SerialNumber: "FIXTURE-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Logger: slog.New(slog.DiscardHandler),
	}
}

func attr(ep, cluster, attribute int) (p im.ConcreteAttributePath) {
	set(&p.Endpoint, ep)
	set(&p.Cluster, cluster)
	set(&p.Attribute, attribute)
	p.HasEndpoint, p.HasCluster, p.HasAttribute = true, true, true
	return p
}

// set assigns an integer to an identifier field, whose type differs between
// the releases.
func set[T ~uint8 | ~uint16 | ~uint32 | ~uint64](dst *T, v int) { *dst = T(v) }

func readString(ctx context.Context, s *bridgetest.Session, ep, cluster, attribute int) string {
	p := attr(ep, cluster, attribute)
	r := must1(s.Read(ctx, p))
	v, ok := r.Value(p.Endpoint, p.Cluster, p.Attribute)
	if !ok {
		log.Fatalf("no value of %d/%#x/%#x", ep, cluster, attribute)
	}
	return v.String
}

func write(ctx context.Context, s *bridgetest.Session, ep, cluster, attribute int, v func(e *tlv.Encoder, tag tlv.Tag)) {
	if st := must1(s.Write(ctx, attr(ep, cluster, attribute), v)); st != 0 {
		log.Fatalf("write %d/%#x/%#x: status %v", ep, cluster, attribute, st)
	}
}

// firstBoot writes what a controller leaves in the settings: a scene, a
// binding, an AccessControl extension and a label. A release that refuses one
// of them has it in leftOut.
func firstBoot(ctx context.Context, n *node.Node, s *bridgetest.Session, exp *expectation) {
	leftOut := func(what string, status any) {
		exp.LeftOut = append(exp.LeftOut, fmt.Sprintf("%s: the release answers %v", what, status))
	}
	invoke := func(what string, ep, cluster, command int, fields func(e *tlv.Encoder)) {
		var p im.ConcreteCommandPath
		set(&p.Endpoint, ep)
		set(&p.Cluster, cluster)
		set(&p.Command, command)
		commandPresent(&p)
		res, err := s.Invoke(ctx, p, func(e *tlv.Encoder, tag tlv.Tag) {
			e.StartStruct(tag)
			fields(e)
			must(e.EndContainer())
		})
		switch {
		case err != nil:
			leftOut(what, err)
		case res.Status != 0:
			leftOut(what, res.Status)
		}
	}
	invoke("scene", int(endpointOf(n, "lamp:1")), clScenes, 0, func(e *tlv.Encoder) {
		e.PutUint(tlv.ContextTag(0), 0)
		e.PutUint(tlv.ContextTag(1), 5)
		e.PutUint(tlv.ContextTag(2), 1000)
		e.PutUTF8(tlv.ContextTag(3), "evening")
		e.StartArray(tlv.ContextTag(4))
		must(e.EndContainer())
	})
	invoke("time zone", 0, 0x0038, 2, func(e *tlv.Encoder) {
		e.StartArray(tlv.ContextTag(0))
		e.StartStruct(tlv.AnonymousTag())
		e.PutInt(tlv.ContextTag(0), 3600)
		e.PutUint(tlv.ContextTag(1), 0)
		e.PutUTF8(tlv.ContextTag(2), "Europe/Berlin")
		must(e.EndContainer())
		must(e.EndContainer())
	})
	for _, w := range []struct {
		what                   string
		ep, cluster, attribute int
		value                  func(e *tlv.Encoder, tag tlv.Tag)
	}{
		{"binding", int(endpointOf(n, "switch:1")), 0x001E, 0, func(e *tlv.Encoder, tag tlv.Tag) {
			e.StartArray(tag)
			e.StartStruct(tlv.AnonymousTag())
			e.PutUint(tlv.ContextTag(2), 0x0102)
			must(e.EndContainer())
			must(e.EndContainer())
		}},
		{"ACL extension", 0, 0x001F, 1, func(e *tlv.Encoder, tag tlv.Tag) {
			e.StartArray(tag)
			e.StartStruct(tlv.AnonymousTag())
			e.PutOctets(tlv.ContextTag(1), []byte{0x17, 0x18})
			must(e.EndContainer())
			must(e.EndContainer())
		}},
		{"user label", 0, 0x0041, 0, func(e *tlv.Encoder, tag tlv.Tag) {
			e.StartArray(tag)
			e.StartStruct(tlv.AnonymousTag())
			e.PutUTF8(tlv.ContextTag(0), "room")
			e.PutUTF8(tlv.ContextTag(1), "cellar")
			must(e.EndContainer())
			must(e.EndContainer())
		}},
	} {
		if st, err := s.Write(ctx, attr(w.ep, w.cluster, w.attribute), w.value); err != nil || st != 0 {
			leftOut(w.what, fmt.Sprint(st, err))
		}
	}
}

func main() {
	log.SetFlags(log.Lshortfile)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	path := outPath("node.db")
	exp := expectation{
		Origin:   originOf(),
		Bridged:  map[string]bridged{},
		Counters: map[string]uint64{},
		Settings: map[string]string{},
	}
	sec := secrets{
		Identities:  map[uint8]identity{},
		Controllers: map[uint8]controllerIdentity{},
		EpochKeys:   map[string][][]byte{},
	}
	if variant() == "sealed" {
		sec.SealerKey = sealerKey
	}
	t := &tb{}

	// The first boot: two commissionings, a removed endpoint, attribute
	// writes.
	port := freePort()
	n := openNode(ctx, path, port)
	agg := n.Aggregator()
	for _, key := range []string{"lamp:1", "lamp:2", "lamp:3"} {
		must(agg.Add(ctx, newLamp(ctx, key)))
	}
	must(agg.Add(ctx, newSwitch(ctx, "switch:1")))
	must(n.Start(ctx))
	a := bridgetest.Dial(t, port, bridgetest.Options{Passcode: passcode, Discriminator: discriminator, FabricID: 0xA1, NodeID: 0x1001, Seed: 1})
	sa := must1(a.Commission(ctx))
	must(n.OpenBasicWindow(ctx, windowCredentials()))
	b := bridgetest.Dial(t, port, bridgetest.Options{Passcode: passcode, Discriminator: discriminator, FabricID: 0xB2, NodeID: 0x2002, ControllerNodeID: 0x445566, Seed: 2})
	sb := must1(b.Commission(ctx))
	exp.FreedKey, exp.FreedEP = "lamp:2", endpointOf(n, "lamp:2")
	must(agg.Remove(ctx, endpointKey("lamp:2")))
	must(agg.Add(ctx, newLamp(ctx, "lamp:4")))
	write(ctx, sa, 0, clBasic, attrNodeLabel, func(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, "Fixture bridge") })
	write(ctx, sa, int(endpointOf(n, "lamp:1")), clBridged, attrNodeLabel, func(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, "Kitchen lamp") })
	write(ctx, sb, int(endpointOf(n, "lamp:3")), clOnOff, attrStartUpOnOff, func(e *tlv.Encoder, tag tlv.Tag) { e.PutUint(tag, 1) })
	firstBoot(ctx, n, sa, &exp)
	sa.Close()
	sb.Close()
	stopNode(ctx, n)

	// The second boot writes the records through the store.
	n = openNode(ctx, path, port)
	writeStore(ctx, n.Store(), &exp, &sec)
	stopNode(ctx, n)

	// The third boot loads them, and leaves a subscription and the resumption
	// record of its last session behind.
	n = openNode(ctx, path, port)
	agg = n.Aggregator()
	for _, key := range []string{"lamp:4", "lamp:3", "lamp:1"} {
		must(agg.Add(ctx, newLamp(ctx, key)))
	}
	must(agg.Add(ctx, newSwitch(ctx, "switch:1")))
	must(n.Start(ctx))
	sa = must1(a.CASE(ctx))
	exp.UniqueID = readString(ctx, sa, 0, clBasic, attrUniqueID)
	exp.NodeLabel = readString(ctx, sa, 0, clBasic, attrNodeLabel)
	exp.Location = readString(ctx, sa, 0, clBasic, 0x0006)
	must(raiseConfigurationVersion(ctx, n.Aggregator()))
	for _, key := range []string{"lamp:1", "lamp:3", "lamp:4", "switch:1"} {
		ep := endpointOf(n, key)
		label := map[string]string{"lamp:1": "Kitchen lamp"}[key]
		if got := readString(ctx, sa, int(ep), clBridged, attrNodeLabel); label != "" && got != label {
			log.Fatalf("%s: label %q after a restart of the release", key, got)
		}
		exp.Bridged[key] = bridged{Endpoint: ep, UniqueID: readString(ctx, sa, int(ep), clBridged, attrUniqueID), Label: label}
	}
	must1(sa.Subscribe(ctx, 1, 300, attr(0, clBasic, attrNodeLabel)))
	time.Sleep(time.Second)
	stopNode(ctx, n)
	collect(ctx, path, &exp, &sec)
	for i, c := range []*bridgetest.Commissioner{a, b} {
		node := []uint64{uint64(bridgetest.DefaultControllerNodeID), 0x445566}[i]
		id := controllerOf(c.ControllerIdentity, node)
		sec.Controllers[uint8(i+1)] = controllerIdentity{
			NodeID: node, NOC: id.NOC, ICAC: id.ICAC, PrivateKey: privateKey(id), OperationalIPK: id.IPK[:],
		}
	}
	st, closeStore := openStore(ctx, path)
	lastWrites(ctx, st, &exp)
	closeStore()
	readRows(ctx, path, &exp)
	writeJSON("expect.json", exp)
	writeJSON("keys.json", sec)
	t.close()
	os.Exit(0)
}

// collect reads the records back with the release's store.
func collect(ctx context.Context, path string, exp *expectation, sec *secrets) {
	st, closeStore := openStore(ctx, path)
	defer closeStore()
	for _, f := range must1(st.ListFabrics(ctx)) {
		id := must1(st.GetIdentity(ctx, f.FabricIndex))
		idx := uint8(f.FabricIndex)
		exp.Fabrics = append(exp.Fabrics, fabricState{
			Index: idx, FabricID: uint64(f.FabricID), NodeID: uint64(f.NodeID), VendorID: uint16(f.VendorID), Label: f.Label,
			RootPublicKey: f.RootPublicKey, RootCert: f.RootCert, CompressedID: f.CompressedID[:], NOC: id.NOC, ICAC: id.ICAC,
		})
		sec.Identities[idx] = identity{PrivateKey: id.PrivateKey, IPK: id.IPK}
		for _, e := range must1(st.ListACL(ctx, f.FabricIndex)) {
			entry := aclEntry{Fabric: idx, Privilege: uint8(e.Privilege), AuthMode: uint8(e.AuthMode), Subjects: e.Subjects}
			for _, t := range e.Targets {
				entry.Targets = append(entry.Targets, aclTarget{Cluster: number[uint32](t.Cluster), Endpoint: number[uint16](t.Endpoint), DeviceType: number[uint32](t.DeviceType)})
			}
			exp.ACL = append(exp.ACL, entry)
		}
		for _, k := range must1(st.ListGroupKeySets(ctx, f.FabricIndex)) {
			exp.KeySets = append(exp.KeySets, keySet{Fabric: idx, ID: k.GroupKeySetID, Policy: uint8(k.SecurityPolicy), Starts: [3]uint64{k.EpochStart0, k.EpochStart1, k.EpochStart2}})
			sec.EpochKeys[fmt.Sprintf("%d/%d", idx, k.GroupKeySetID)] = [][]byte{k.EpochKey0, k.EpochKey1, k.EpochKey2}
		}
		for _, m := range must1(st.ListGroupKeyMappings(ctx, f.FabricIndex)) {
			exp.KeyMap = append(exp.KeyMap, keyMapping{Fabric: idx, Group: uint16(m.GroupID), KeySet: m.GroupKeySetID})
		}
		for _, g := range must1(st.ListGroupTable(ctx, f.FabricIndex)) {
			entry := groupEntry{Fabric: idx, Group: uint16(g.GroupID), Name: groupName(g)}
			for _, ep := range g.Endpoints {
				entry.Endpoints = append(entry.Endpoints, uint16(ep))
			}
			exp.Groups = append(exp.Groups, entry)
		}
	}
	for _, peer := range []struct {
		fabric uint8
		node   uint64
	}{{1, uint64(bridgetest.DefaultControllerNodeID)}, {2, 0x445566}} {
		r := resumptionOf(ctx, st.GetResumptionByPeer, peer.fabric, peer.node)
		sec.Resumptions = append(sec.Resumptions, resumption{Fabric: peer.fabric, Peer: peer.node, ResumptionID: r.ResumptionID, SharedSecret: r.SharedSecret, CATs: r.CASEAuthTags})
	}
	for _, p := range must1(st.ListDefaultOTAProviders(ctx)) {
		exp.OTAProviders = append(exp.OTAProviders, otaProvider{Fabric: uint8(p.FabricIndex), Node: uint64(p.ProviderNodeID), Endpoint: uint16(p.Endpoint)})
	}
	if state, ok := must2(st.LoadOTARequestorState(ctx)); ok {
		exp.OTAState = state
	}
}

func number[D, S ~uint8 | ~uint16 | ~uint32 | ~uint64](p *S) *D {
	if p == nil {
		return nil
	}
	v := D(*p)
	return &v
}

// readRows reads the settings, the counters and the subscriptions as the file
// holds them. Secret settings are left out.
func readRows(ctx context.Context, path string, exp *expectation) {
	db := must1(sql.Open("sqlite", "file:"+path+"?mode=ro"))
	defer db.Close()
	rows := must1(db.QueryContext(ctx, `SELECT key, value FROM matter_settings ORDER BY key`))
	for rows.Next() {
		var k, v string
		must(rows.Scan(&k, &v))
		switch {
		case strings.Contains(k, "credential_key"), strings.Contains(k, "icd_management.key"), strings.Contains(k, "wifi"),
			strings.Contains(k, "seal"), strings.Contains(k, "jointfabric"), strings.Contains(k, "diagreport"),
			strings.Contains(k, "surface_digest"):
			continue
		}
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
	rows = must1(db.QueryContext(ctx, `SELECT subscription_id, fabric_index FROM matter_server_subscriptions ORDER BY subscription_id`))
	for rows.Next() {
		var s subscriptionRow
		must(rows.Scan(&s.ID, &s.Fabric))
		s.Peer = uint64(bridgetest.DefaultControllerNodeID)
		exp.Subscriptions = append(exp.Subscriptions, s)
	}
	must(rows.Err())
}

// writeStore writes the records no commissioner of the release writes, with
// the store's own methods.
func writeStore(ctx context.Context, st storePort, exp *expectation, sec *secrets) {
	var onOff, plug store.ACLTarget
	setNew(&onOff.Cluster, clOnOff)
	setNew(&plug.Endpoint, 2)
	entries := must1(st.ListACL(ctx, 1))
	entries = append(
		entries,
		store.ACLEntry{FabricIndex: 1, Privilege: 3, AuthMode: 2, Subjects: []uint64{0x778899, 0xFFFFFFFD00010001}, Targets: []store.ACLTarget{onOff, plug}},
		store.ACLEntry{FabricIndex: 1, Privilege: 3, AuthMode: 3, Subjects: []uint64{0x0102}},
	)
	must(st.ReplaceACL(ctx, 1, entries))
	must(st.UpdateFabricLabel(ctx, 1, "Fixture A"))
	must(st.UpdateFabricLabel(ctx, 2, "Fixture B"))
	must(st.UpsertGroupKeySet(ctx, store.GroupKeySet{
		FabricIndex: 1, GroupKeySetID: 42,
		EpochKey0: bytesOf(0xD0), EpochStart0: 1000, EpochKey1: bytesOf(0xD1), EpochStart1: 2000, EpochKey2: bytesOf(0xD2), EpochStart2: 3000,
	}))
	must(st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: 2, GroupKeySetID: 7, EpochKey0: bytesOf(0xE0), EpochStart0: 500}))
	must(st.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: 1, GroupID: 0x0102, McastAddrPolicy: 1, HasAuxiliaryACL: true}))
	must(st.SaveOTARequestorState(ctx, []byte("fixture requestor state")))
	exp.PresetsKey, exp.Presets, exp.ActivePreset = "thermostat:1", []byte{0x16, 0x18}, []byte{0x07}
	must(st.SaveThermostatPresets(ctx, exp.PresetsKey, exp.Presets, exp.ActivePreset))
	must(st.ReplaceDefaultOTAProviders(ctx, 1, []store.OTAProviderLocation{{FabricIndex: 1, ProviderNodeID: 0x3003, Endpoint: 1}}))
	group := namedGroup("Ground floor")
	group.FabricIndex, group.GroupID, group.Endpoints = 1, 0x0102, []endpointNumber{2, 4}
	must(st.UpsertGroupTableEntry(ctx, group))
	writeKeyMap(ctx, st)
	exp.VID = &vidData{Fabric: 1, Statement: append([]byte{0x21}, bytesOf(0x30)...), VVSC: bytesOf(0x50)}
	writeVID(ctx, st, exp)
	writeICD(ctx, st, exp, sec)
	sec.WiFi = `[{"ssid":"Zml4dHVyZQ==","credentials":"Zml4dHVyZS1wYXNz"}]`
	must(st.SetSetting(ctx, wifiNetworks, sec.WiFi))
	adoptSecret(ctx, st)
	writeTLS(ctx, st, exp)
	makeCredentialKey(ctx, st)
	writeLock(ctx, st, exp, sec)
}

const (
	lockKey = "lock:1"
	lockPIN = "135790"
	// lockFeatures are PIN credentials and users.
	lockFeatures = 1<<0 | 1<<8
)

// writeLock stores a lock's records, the PIN encrypted under the key
// [makeCredentialKey] had the release's lock server make.
func writeLock(ctx context.Context, st storePort, exp *expectation, sec *secrets) {
	exp.LockKey, exp.LockUser, sec.LockPIN = lockKey, "Fixture guest", lockPIN
	key, _ := must2(st.GetSetting(ctx, store.SettingDoorLockCredentialKey))
	data := must1(must1(lock.NewCredentialCipher(must1(hex.DecodeString(key)))).Encrypt([]byte(lockPIN)))
	id := uint32(7001)
	must(st.SaveDoorLockAuth(ctx, exp.LockKey, store.DoorLockAuth{
		Users: []store.DoorLockUser{{
			UserIndex: 1, UserName: exp.LockUser, UserUniqueID: &id, UserStatus: 1, Credentials: []store.DoorLockCredentialRef{{Type: 1, Index: 1}},
			CreatorFabricIndex: 1, LastModifiedFabricIndex: 1,
		}},
		Credentials:      []store.DoorLockCredential{{Type: 1, Index: 1, Data: data, CreatorFabricIndex: 1, LastModifiedFabricIndex: 1}},
		WeekDaySchedules: []store.DoorLockWeekDaySchedule{{WeekDayIndex: 1, UserIndex: 1, DaysMask: 0x3E, StartHour: 8, EndHour: 17}},
		YearDaySchedules: []store.DoorLockYearDaySchedule{{YearDayIndex: 1, UserIndex: 1, LocalStartTime: 1000, LocalEndTime: 2000}},
		HolidaySchedules: []store.DoorLockHolidaySchedule{{HolidayIndex: 1, LocalStartTime: 3000, LocalEndTime: 4000, OperatingMode: 1}},
	}))
}

func setNew[T ~uint16 | ~uint32](dst **T, v int) {
	x := T(v)
	*dst = &x
}

func resumptionOf[F ~uint8, N ~uint64](ctx context.Context, get func(context.Context, F, N) (store.ResumptionRecord, error), fabric uint8, peer uint64) store.ResumptionRecord {
	return must1(get(ctx, F(fabric), N(peer)))
}

func controllerOf[N ~uint64](get func(N, ...uint32) sigma.Identity, node uint64) sigma.Identity {
	return get(N(node))
}

func endpointOf(n *node.Node, key string) uint16 {
	for _, ep := range n.Bridge().Topology().Endpoints {
		if ep.SourceKey != nil && ep.SourceKey.String() == key {
			return uint16(ep.ID)
		}
	}
	log.Fatalf("no endpoint %s", key)
	return 0
}

// freePort is a loopback port for the node, the same for every boot: the
// commissioners stay connected to one address.
func freePort() string {
	c := must1(net.ListenPacket("udp", "127.0.0.1:0"))
	defer c.Close()
	return c.LocalAddr().String()
}
