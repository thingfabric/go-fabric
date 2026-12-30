// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/custom/unittesting"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/tlv"
)

// unitTestingPath is the UnitTesting attribute attr on the Aggregator,
// endpoint 1 — matter.js's UNIT_TESTING_ENDPOINT
// (unit-testing-cluster.ts:64 at 2fc8945be).
func unitTestingPath(attr datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: 1, Cluster: unittesting.ClusterID, Attribute: attr,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
}

// startUnitTestingNode starts the fleet's node with --unit-testing's
// server on the Aggregator and returns a CASE session of a commissioner
// that commissioned it.
func startUnitTestingNode(t *testing.T) *bridgetest.Session {
	t.Helper()
	ut, err := newUnitTesting()
	if err != nil {
		t.Fatal(err)
	}
	n := testNodeWith(t, newFleet(at16), filepath.Join(t.TempDir(), "ut.db"), func(cfg *node.Config) {
		cfg.Network.PreferIPv4 = true
		cfg.AggregatorServers = append(cfg.AggregatorServers, contract.ClusterServer(ut))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	if err := n.Start(ctx); err != nil {
		t.Fatalf("node.Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), bridgetest.Options{
		Passcode: 20202021, Discriminator: 3840, FabricID: 0xFAB, NodeID: 0xD0D, Seed: 1,
	})
	s, err := c.Commission(ctx)
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	return s
}

// readBack reads one UnitTesting attribute and returns its value.
func readBack(t *testing.T, s *bridgetest.Session, attr datatype.AttributeID) bridgetest.TLV {
	t.Helper()
	r, err := s.Read(context.Background(), unitTestingPath(attr))
	if err != nil {
		t.Fatalf("read 0x%02X: %v", attr, err)
	}
	v, ok := r.Value(1, unittesting.ClusterID, attr)
	if !ok {
		st, _ := r.Status(1, unittesting.ClusterID, attr)
		t.Fatalf("read 0x%02X: no value (status %v)", attr, st)
	}
	return v
}

// write writes one UnitTesting attribute and fails unless the device
// answers SUCCESS.
func write(t *testing.T, s *bridgetest.Session, path im.ConcreteAttributePath, value func(*tlv.Encoder, tlv.Tag)) {
	t.Helper()
	st, err := s.Write(context.Background(), path, value)
	if err != nil {
		t.Fatalf("write 0x%02X: %v", path.Attribute, err)
	}
	if st != contract.StatusSuccess {
		t.Fatalf("write 0x%02X: status %v, want SUCCESS", path.Attribute, st)
	}
}

// TestUnitTestingServesWhatTheGoTHWrites settles, over the wire against the
// daemon, what steps 7, 8, 9 and 13 of TC-IDM-3.1 and step 7 of TC-IDM-4.1
// need of --unit-testing's cluster, a definition stated by hand through
// cluster/spec: the initial state of matter.js's UnitTestingServer, a written
// float, octet string and struct read back as written — the struct through the
// definition's own Decode, as no generated decoder knows the cluster — and the
// long octet-string list replaced whole.
//
// Mirrors matter.js support/chip-testing/src/cert/unit-testing-cluster.ts:91-106
// and test/cert/TC-IDM-3.1.test.ts:80-85 (the written values) at 2fc8945be.
func TestUnitTestingServesWhatTheGoTHWrites(t *testing.T) {
	t.Parallel()
	s := startUnitTestingNode(t)

	if v := readBack(t, s, unittesting.AttrListLongOctetString); len(v.Children) != 4 || !bytes.Equal(v.Children[0].Octets, unitTestingLongOctetStringEntry) {
		t.Errorf("initial listLongOctetString: %d entries, want 4 of the 512-byte entry", len(v.Children))
	}

	write(t, s, unitTestingPath(unittesting.AttrFloatSingle), func(e *tlv.Encoder, tag tlv.Tag) { e.PutFloat32(tag, 1.5) })
	if v := readBack(t, s, unittesting.AttrFloatSingle); v.Type != tlv.TypeFloat4 || v.Float != 1.5 {
		t.Errorf("floatSingle read back %v (type 0x%02X), want single 1.5", v.Float, v.Type)
	}

	octets := []byte{0x01, 0x02, 0xa5, 0x5a, 0xff}
	write(t, s, unitTestingPath(unittesting.AttrOctetString), func(e *tlv.Encoder, tag tlv.Tag) { e.PutOctets(tag, octets) })
	if v := readBack(t, s, unittesting.AttrOctetString); !bytes.Equal(v.Octets, octets) {
		t.Errorf("octetString read back %x, want %x", v.Octets, octets)
	}

	write(t, s, unitTestingPath(unittesting.AttrStructAttr), func(e *tlv.Encoder, tag tlv.Tag) {
		e.StartStruct(tag)
		e.PutUint(tlv.ContextTag(0), 7)
		e.PutBool(tlv.ContextTag(1), true)
		e.PutUint(tlv.ContextTag(2), 2)
		e.PutOctets(tlv.ContextTag(3), []byte{0xde, 0xad})
		e.PutUTF8(tlv.ContextTag(4), "")
		e.PutUint(tlv.ContextTag(5), 5)
		e.PutFloat32(tlv.ContextTag(6), 1.5)
		e.PutFloat64(tlv.ContextTag(7), -0.25)
		_ = e.EndContainer()
	})
	v := readBack(t, s, unittesting.AttrStructAttr)
	field := func(tag uint8) bridgetest.TLV {
		f, ok := v.Child(tag)
		if !ok {
			t.Errorf("structAttr read back without field %d", tag)
		}
		return f
	}
	if a, b, c, d, e, f, g, h := field(0), field(1), field(2), field(3), field(4), field(5), field(6), field(7); a.Uint != 7 || !b.Bool || c.Uint != 2 ||
		!bytes.Equal(d.Octets, []byte{0xde, 0xad}) || e.String != "" || f.Uint != 5 || g.Float != 1.5 || h.Float != -0.25 {
		t.Errorf("structAttr read back a=%d b=%v c=%d d=%x e=%q f=%d g=%v h=%v, want 7 true 2 dead \"\" 5 1.5 -0.25",
			a.Uint, b.Bool, c.Uint, d.Octets, e.String, f.Uint, g.Float, h.Float)
	}

	// The list replaced whole with one entry: three, as TC-IDM-3.1 step 13
	// writes them (TC-IDM-3.1.test.ts:85), fit no message and go as a chunked write
	// (TestUnitTestingListAppend).
	write(t, s, unitTestingPath(unittesting.AttrListLongOctetString), func(e *tlv.Encoder, tag tlv.Tag) {
		e.StartArray(tag)
		e.PutOctets(tlv.AnonymousTag(), unitTestingLongOctetStringEntry)
		_ = e.EndContainer()
	})
	if v := readBack(t, s, unittesting.AttrListLongOctetString); len(v.Children) != 1 {
		t.Errorf("listLongOctetString after the write: %d entries, want 1", len(v.Children))
	}
}

// TestUnitTestingServesEveryAttributeFromTheStart: a wildcard read of the
// cluster on endpoint 1 returns all four attributes before any write,
// floatSingle and octetString at matter.js's initial value
// (unit-testing-cluster.ts:91-106 at 2fc8945be), and a subscription to
// floatSingle is established — connectedhomeip's TC-IDM-10.1 reads every
// attribute AttributeList names, and TC-IDM-4.1 step 7 subscribes to
// floatSingle.
func TestUnitTestingServesEveryAttributeFromTheStart(t *testing.T) {
	t.Parallel()
	s := startUnitTestingNode(t)
	ctx := context.Background()
	wild := im.ConcreteAttributePath{Endpoint: 1, Cluster: unittesting.ClusterID, HasEndpoint: true, HasCluster: true}
	r, err := s.Read(ctx, wild)
	if err != nil {
		t.Fatal(err)
	}
	for _, attr := range []uint32{uint32(unittesting.AttrFloatSingle), uint32(unittesting.AttrOctetString), uint32(unittesting.AttrStructAttr), uint32(unittesting.AttrListLongOctetString)} {
		if _, ok := r.Value(1, unittesting.ClusterID, datatype.AttributeID(attr)); !ok {
			t.Errorf("the wildcard read of 1/UnitTesting returns no attribute 0x%02X", attr)
		}
	}
	if v, ok := r.Value(1, unittesting.ClusterID, unittesting.AttrFloatSingle); ok && (v.Type != tlv.TypeFloat4 || v.Float != 0) {
		t.Errorf("floatSingle starts at %v (type 0x%02X), want single 0", v.Float, v.Type)
	}
	if v, ok := r.Value(1, unittesting.ClusterID, unittesting.AttrOctetString); ok && (v.Type < tlv.TypeOctetStr1 || v.Type > tlv.TypeOctetStr8 || len(v.Octets) != 0) {
		t.Errorf("octetString starts at %x (type 0x%02X), want the empty octet string", v.Octets, v.Type)
	}
	sub, err := s.Subscribe(ctx, 0, 30, unitTestingPath(unittesting.AttrFloatSingle))
	if err != nil {
		t.Fatalf("subscribe to floatSingle: %v", err)
	}
	if _, ok := sub.Priming.Value(1, unittesting.ClusterID, unittesting.AttrFloatSingle); !ok {
		t.Error("the priming report holds no floatSingle")
	}
}

// TestUnitTestingListAppend is TC-IDM-3.1 step 13's write, as the Go-TH
// leg sends it: the module's controller writes listLongOctetString with
// three 512-byte entries, which fit no message, so the client sends it
// chunked — a REPLACE with the empty list, then one ADD (ListIndex null)
// per entry over several WriteRequest messages — and the list reads back
// with three entries; the controller's own Debug line counts the
// messages, the step's evidence. Each ADD is decoded with the definition's
// entry type, as matter.js decodes it with the list's elementSchema
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:446-460 at
// 2fc8945be).
func TestUnitTestingListAppend(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	applier := &otaApplier{vendorID: testVendorID, productID: testProductID, dir: filepath.Join(dir, "ota"), logger: logger}
	actions, err := mattercore.NewActions(mattercore.ActionsConfig{Version: versiontest.Profile(), Host: newFleet(at16).actions})
	if err != nil {
		t.Fatal(err)
	}
	ut, err := newUnitTesting()
	if err != nil {
		t.Fatal(err)
	}
	const passcode, discriminator = 20202021, 3840
	cfg := nodeConfig(flags{dbPath: filepath.Join(dir, "daemon.db"), listen: "127.0.0.1:0", label: "reference-daemon", salt: "go-fabric-ref-salt", iterations: 1000}, at16,
		passcode, discriminator, node.TCPConfig{}, applier, actions, logger)
	cfg.AggregatorServers = append(cfg.AggregatorServers, ut)
	site.AddNode(cfg)

	var logs bytes.Buffer
	var mu sync.Mutex
	ctlLog := slog.New(slog.NewTextHandler(lockedWriter{&mu, &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ccfg := site.ControllerConfig(fabrictest.ControllerOptions{Logger: ctlLog})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) { c, err = controller.New(ctx, ccfg); return err }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Run(context.Background(), c.Close) })
	code, err := setup.ManualCode(discriminator, passcode)
	if err != nil {
		t.Fatal(err)
	}
	p := unitTestingPath(unittesting.AttrListLongOctetString)
	entries := [][]byte{unitTestingLongOctetStringEntry, unitTestingLongOctetStringEntry, unitTestingLongOctetStringEntry}
	value := listOfOctets(entries)
	var st client.WriteStatuses
	var read *client.Report
	if err := site.Run(ctx, func(ctx context.Context) error {
		n, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		if err != nil {
			return err
		}
		mu.Lock()
		logs.Reset()
		mu.Unlock()
		if st, err = n.Write(ctx, []client.WriteRequest{{Path: p, Value: value}}, client.WriteOptions{}); err != nil {
			return err
		}
		read, err = n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{p}, IncludeKnownVersions: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Err(); err != nil {
		t.Fatalf("the chunked write: %v (statuses %+v)", err, st)
	}
	v, ok := read.Value(p.Endpoint, p.Cluster, p.Attribute)
	if !ok || len(v.Children) != len(entries) {
		t.Fatalf("listLongOctetString after the chunked write: %d entries (ok %v), want %d", len(v.Children), ok, len(entries))
	}
	for i, e := range v.Children {
		if !bytes.Equal(e.El.Octets, unitTestingLongOctetStringEntry) {
			t.Errorf("entry %d reads back %d bytes, not the long entry", i, len(e.El.Octets))
		}
	}
	mu.Lock()
	m := regexp.MustCompile(`msg=matter\.controller\.interaction\.write .*?chunks=(\d+)`).FindStringSubmatch(logs.String())
	mu.Unlock()
	if m == nil {
		t.Fatal("the controller logged no matter.controller.interaction.write line for the write")
	}
	if chunks, _ := strconv.Atoi(m[1]); chunks < 2 {
		t.Errorf("the write went as %d WriteRequest message, want at least 2 (chunked)", chunks)
	}
}

// lockedWriter serialises the controller's log writes into a buffer.
type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// listOfOctets encodes a list of octet strings.
func listOfOctets(entries [][]byte) spec.Encodable {
	return encodableFunc(func(enc *tlv.Encoder, tag tlv.Tag) { spec.PutList(spec.PutBytes)(enc, tag, entries) })
}

type encodableFunc func(enc *tlv.Encoder, tag tlv.Tag)

func (f encodableFunc) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { f(enc, tag) }
