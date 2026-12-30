// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of the read, subscribe, write and invoke cases of matter.js
// packages/node/test/endpoint/server/InteractionProtocolTest.ts at 2fc8945be
// that run end to end on a server node: matter.js calls
// InteractionServer's handlers on mocked exchanges of a MockServerNode, the
// port speaks over the wire from a commissioned fabrictest pair. The Go
// node's composition differs from the mock's where the rows say so:
// endpoint 1 is the Aggregator (the mock has none), so the mock's
// "unsupported endpoint" paths address a number no endpoint has here,
// and data versions are seeded at random (the mock's are 0x80808081), so
// the version cases read the version first. Invoke cases that need a
// mocked command server or a group message are in
// bridge:TestInteractionProtocolBridgeParityMatterJS; the register
// (script/testparity/register.json) names the tests of the others and the
// cases not ported.
package node_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	admincomm "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
)

const (
	unsupportedCluster  datatype.ClusterID      = 0x99
	unsupportedEndpoint datatype.EndpointNumber = 99
	descriptorCluster   datatype.ClusterID      = 0x1D
)

func TestInteractionProtocolParityMatterJS(t *testing.T) {
	t.Parallel()

	biAttr := func(attr datatype.AttributeID) im.ConcreteAttributePath {
		return attrPath(0, basicinfo.ClusterID, attr)
	}
	biEvent := func(ev uint32) im.ConcreteEventPath {
		return im.ConcreteEventPath{Endpoint: 0, Cluster: basicinfo.ClusterID, Event: datatype.EventID(ev), HasEndpoint: true, HasCluster: true, HasEvent: true}
	}
	startUp := func(t *testing.T, m *mockPair) {
		t.Helper()
		if err := m.pair.Device.Act(func(n *node.Node) error { n.Root().BasicInformation.EmitStartUp(context.Background()); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	readWith := func(t *testing.T, m *mockPair, req interaction.ReadRequest) *interaction.Report {
		t.Helper()
		r, err := fabrictest.ReadWith(parityCtx(t), m.pair, req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	statusOf := func(r *interaction.Report, p im.ConcreteAttributePath) (contract.Status, bool) {
		for _, s := range r.Statuses {
			if s.Path.Endpoint == p.Endpoint && s.Path.Cluster == p.Cluster && s.Path.Attribute == p.Attribute {
				return s.Status, true
			}
		}
		return 0, false
	}

	// InteractionProtocolTest.ts:1202-1212 with READ_REQUEST (:200-219):
	// the attribute paths answer data or their status, the wildcard path
	// of an unsupported cluster nothing; the event paths answer the
	// StartUp events and the statuses of the unsupported ones.
	t.Run("replies with attributes and events", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		startUp(t, m)
		wildEP := func(cluster datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Cluster: cluster, Attribute: attr, HasCluster: true, HasAttribute: true}
		}
		r := readWith(t, m, interaction.ReadRequest{
			Attributes: []im.ConcreteAttributePath{
				biAttr(basicinfo.AttrVendorId), biAttr(basicinfo.AttrProductId),
				biAttr(400), attrPath(0, unsupportedCluster, 4), attrPath(unsupportedEndpoint, basicinfo.ClusterID, 1),
				wildEP(basicinfo.ClusterID, basicinfo.AttrProductName), wildEP(unsupportedCluster, 3),
				attrPath(0, descriptorCluster, 1),
			},
			Events: []im.ConcreteEventPath{
				biEvent(uint32(basicinfo.EventStartUp)), biEvent(254),
				{Endpoint: 0, Cluster: unsupportedCluster, Event: 4, HasEndpoint: true, HasCluster: true, HasEvent: true},
				{Endpoint: unsupportedEndpoint, Cluster: basicinfo.ClusterID, Event: 1, HasEndpoint: true, HasCluster: true, HasEvent: true},
			},
		})
		for p, want := range map[im.ConcreteAttributePath]contract.Status{
			biAttr(400):                        contract.StatusUnsupportedAttribute,
			attrPath(0, unsupportedCluster, 4): contract.StatusUnsupportedCluster,
			attrPath(unsupportedEndpoint, basicinfo.ClusterID, 1): contract.StatusUnsupportedEndpoint,
		} {
			if got, ok := statusOf(r, p); !ok || got != want {
				t.Errorf("status of %+v %v (%v), want %v", p, got, ok, want)
			}
		}
		for _, p := range []im.ConcreteAttributePath{biAttr(basicinfo.AttrVendorId), biAttr(basicinfo.AttrProductId), biAttr(basicinfo.AttrProductName), attrPath(0, descriptorCluster, 1)} {
			if _, ok := r.Value(p.Endpoint, p.Cluster, p.Attribute); !ok {
				t.Errorf("no data for %+v", p)
			}
		}
		if len(r.Attributes) != 4 || len(r.Statuses) != 3 {
			t.Errorf("%d data, %d statuses, want 4 and 3", len(r.Attributes), len(r.Statuses))
		}
		var startUps int
		for _, ev := range r.Events {
			if ev.Path.Cluster == basicinfo.ClusterID && ev.Path.Event == basicinfo.EventStartUp {
				startUps++
			}
		}
		if startUps < 2 || len(r.EventStatuses) != 3 {
			t.Errorf("%d StartUp events, %d event statuses (%+v), want the boot's and the emitted one, and 3", startUps, len(r.EventStatuses), r.EventStatuses)
		}
	})

	// InteractionProtocolTest.ts:1238-1248 and :1250-1260 with READ_REQUEST_WILDCARD_EVENTS
	// (:236-246): every event of endpoint 0 in ascending event numbers,
	// the emitted StartUp last; with an event filter at its number only it.
	t.Run("replies with events for wildcard read  returns correct order", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		startUp(t, m)
		r := readWith(t, m, interaction.ReadRequest{Events: []im.ConcreteEventPath{{Endpoint: 0, HasEndpoint: true}}})
		if len(r.Events) < 3 {
			t.Fatalf("%d events, want the boot's StartUp and BootReason and the emitted StartUp", len(r.Events))
		}
		for i := 1; i < len(r.Events); i++ {
			if r.Events[i].Number <= r.Events[i-1].Number {
				t.Fatalf("event %d number %d after %d, want ascending", i, r.Events[i].Number, r.Events[i-1].Number)
			}
		}
		if last := r.Events[len(r.Events)-1]; last.Path.Cluster != basicinfo.ClusterID || last.Path.Event != basicinfo.EventStartUp {
			t.Fatalf("last event %+v, want the emitted StartUp", last.Path)
		}
	})
	t.Run("replies with events for wildcard read active version filter", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		startUp(t, m)
		all := readWith(t, m, interaction.ReadRequest{Events: []im.ConcreteEventPath{{Endpoint: 0, HasEndpoint: true}}})
		last := all.Events[len(all.Events)-1]
		r := readWith(t, m, interaction.ReadRequest{
			Events:       []im.ConcreteEventPath{{Endpoint: 0, HasEndpoint: true}},
			EventFilters: []im.EventMinimumNumber{{EventMin: last.Number}},
		})
		if len(r.Events) != 1 || r.Events[0].Number != last.Number {
			t.Fatalf("events %+v, want the emitted StartUp alone", r.Events)
		}
	})

	// InteractionProtocolTest.ts:1339-1366 with INVALID_SUBSCRIBE_REQUEST (:542-555): no path matches
	// anything, the subscription is refused with INVALID_ACTION.
	t.Run("errors when no path match the requested path's", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		_, err := fabrictest.Subscribe(parityCtx(t), m.pair, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{attrPath(0, unsupportedCluster, 2), {Endpoint: unsupportedEndpoint, HasEndpoint: true}},
			Events: []im.ConcreteEventPath{
				{Endpoint: 0, Cluster: unsupportedCluster, Event: 2, HasEndpoint: true, HasCluster: true, HasEvent: true},
				{Endpoint: unsupportedEndpoint, HasEndpoint: true},
			},
		})
		var se *interaction.StatusError
		if !errors.As(err, &se) || se.Status != contract.StatusInvalidAction {
			t.Fatalf("subscribe: %v, want a StatusResponse of INVALID_ACTION", err)
		}
	})

	// InteractionProtocolTest.ts:1429-1440 with WRITE_REQUEST and WRITE_RESPONSE (:558-623): one
	// write, a status per path — unsupported attribute, cluster, endpoint;
	// NodeLabel at the current version succeeds; Location at a stale
	// version is DATA_VERSION_MISMATCH; the read-only ProductName is
	// UNSUPPORTED_WRITE.
	t.Run("write values and return errors on invalid values", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		ctx := parityCtx(t)
		cur, err := fabrictest.Read(ctx, m.pair, biAttr(basicinfo.AttrNodeLabel))
		if err != nil {
			t.Fatal(err)
		}
		version, stale := *cur.DataVersion, *cur.DataVersion+15
		u8 := spec.Uint8(3)
		writes := []interaction.WriteRequest{
			{Path: biAttr(100), Value: u8},
			{Path: attrPath(0, unsupportedCluster, 4), Value: u8},
			{Path: attrPath(unsupportedEndpoint, basicinfo.ClusterID, 4), Value: u8, DataVersion: &version},
			{Path: biAttr(basicinfo.AttrNodeLabel), Value: spec.String("test"), DataVersion: &version},
			{Path: biAttr(basicinfo.AttrLocation), Value: spec.String("AB"), DataVersion: &stale},
			{Path: biAttr(basicinfo.AttrProductName), Value: spec.String("test"), DataVersion: &version},
		}
		statuses := writeBatch(t, m, writes, interaction.WriteOptions{})
		want := []contract.Status{
			contract.StatusUnsupportedAttribute, contract.StatusUnsupportedCluster, contract.StatusUnsupportedEndpoint,
			contract.StatusSuccess, contract.StatusDataVersionMismatch, contract.StatusUnsupportedWrite,
		}
		if len(statuses) != len(want) {
			t.Fatalf("statuses %+v, want %v", statuses, want)
		}
		for i := range want {
			if statuses[i].Status != want[i] {
				t.Errorf("path %+v: %v, want %v", statuses[i].Path, statuses[i].Status, want[i])
			}
		}
		label, err := fabrictest.Read(ctx, m.pair, biAttr(basicinfo.AttrNodeLabel))
		if err != nil || label.Value.El.String != "test" {
			t.Fatalf("NodeLabel %+v (%v), want test", label.Value.El, err)
		}
	})

	// InteractionProtocolTest.ts:1456-1493 with CHUNKED_ARRAY_WRITE_REQUEST (:715-771)
	// and CHUNKED_ARRAY_WRITE_RESPONSE (:773-812): an empty ACL, then one append
	// per entry — CASE without a FabricIndex, PASE with FabricIndex.NO_FABRIC,
	// Group with FabricIndex 2. The PASE entry (authMode 1, :738-752) is refused
	// with CONSTRAINT_ERROR (status 135, :792-800;
	// AccessControlEntryAuthMode.Pase, AccessControlServer.ts:200-202); the others
	// are stored under the session's fabric index, whatever the request said.
	// The CASE entry grants Administer here, View in matter.js: after a refused
	// entry the next one is authorized again, by the ACL written so far
	// (BD-Matter-ChunkedWriteAuthorizedOnce), and the writer needs its access.
	t.Run("write chunked array values with Fabric Index handling", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		admin := writtenEntry{privilege: acldef.AccessControlEntryPrivilegeAdminister, mode: acldef.AccessControlEntryAuthModeCase}
		statuses := writeACL(t, m, admin,
			writtenEntry{privilege: acldef.AccessControlEntryPrivilegeView, mode: acldef.AccessControlEntryAuthModePase, fabric: new(uint64(0))},
			writtenEntry{privilege: acldef.AccessControlEntryPrivilegeView, mode: acldef.AccessControlEntryAuthModeGroup, fabric: new(uint64(2))})
		if want := []contract.Status{contract.StatusSuccess, contract.StatusSuccess, contract.StatusConstraintError, contract.StatusSuccess}; !slices.Equal(statuses, want) {
			t.Errorf("statuses %v, want %v", statuses, want)
		}
		wantACL(t, m, datatype.AuthModeCASE, datatype.AuthModeGroup)
	})

	// Not a case of matter.js: FabricIndex 0 in an entry that is stored is
	// replaced by the session's index like any other. The PASE entry above
	// is refused for its AuthMode, which hides it.
	t.Run("an entry written with FabricIndex 0 is the session's fabric's", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		statuses := writeACL(t, m, writtenEntry{privilege: acldef.AccessControlEntryPrivilegeAdminister, mode: acldef.AccessControlEntryAuthModeCase, fabric: new(uint64(0))})
		if want := []contract.Status{contract.StatusSuccess, contract.StatusSuccess}; !slices.Equal(statuses, want) {
			t.Errorf("statuses %v, want %v", statuses, want)
		}
		wantACL(t, m, datatype.AuthModeCASE)
	})

	// InteractionProtocolTest.ts:2065-2083 and :2165-2182: a write inside a timed interaction
	// succeeds. The second case sends all of WRITE_REQUEST and checks its
	// refused paths too; here both write NodeLabel alone.
	for _, name := range []string{
		"write values and return errors on invalid values timed interaction required by attribute success",
		"write values and return errors on invalid values in timed interaction",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMockPair(t, mockOptions{})
			ctx := parityCtx(t)
			if err := fabrictest.WriteTimed(ctx, m.pair, biAttr(basicinfo.AttrNodeLabel), spec.String("test")); err != nil {
				t.Fatal(err)
			}
			label, err := fabrictest.Read(ctx, m.pair, biAttr(basicinfo.AttrNodeLabel))
			if err != nil || label.Value.El.String != "test" {
				t.Fatalf("NodeLabel %+v (%v), want test", label.Value.El, err)
			}
		})
	}

	onOffOf := func(t *testing.T, m *mockPair) bool {
		t.Helper()
		v, err := fabrictest.Read(parityCtx(t), m.pair, attrPath(m.lightEP, onoff.ClusterID, onoff.AttrOnOff))
		if err != nil {
			t.Fatal(err)
		}
		return v.Value.El.Bool
	}

	// InteractionProtocolTest.ts:2209-2221: On with empty arguments turns the light on.
	t.Run("invoke command with empty args", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{light: true})
		if _, err := fabrictest.Invoke(parityCtx(t), m.pair, cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Endpoint, spec.CustomRequest{Cluster: cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Cluster, Command: cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Command}); err != nil {
			t.Fatal(err)
		}
		if !onOffOf(t, m) {
			t.Fatal("OnOff false after On")
		}
	})

	// InteractionProtocolTest.ts:2256-2268: a command the cluster does not have is
	// UNSUPPORTED_COMMAND and changes nothing.
	t.Run("invalid invoke command", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{light: true})
		_, err := fabrictest.Invoke(parityCtx(t), m.pair, cmdPath(m.lightEP, onoff.ClusterID, 0x10).Endpoint, spec.CustomRequest{Cluster: cmdPath(m.lightEP, onoff.ClusterID, 0x10).Cluster, Command: cmdPath(m.lightEP, onoff.ClusterID, 0x10).Command})
		var se *interaction.StatusError
		if !errors.As(err, &se) || se.Status != contract.StatusUnsupportedCommand {
			t.Fatalf("invoke: %v, want UNSUPPORTED_COMMAND", err)
		}
		if onOffOf(t, m) {
			t.Fatal("OnOff true after an unsupported command")
		}
	})

	// InteractionProtocolTest.ts:2309-2328: On and Off in one InvokeRequest, both run, Off last.
	t.Run("multi invoke commands are ok", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{light: true})
		results := invokeBatch(t, m, []interaction.CommandRequest{
			{Endpoint: m.lightEP, Request: onoff.OnRequest{}},
			{Endpoint: m.lightEP, Request: onoff.OffRequest{}},
		})
		if len(results) != 2 || results[0].Status != contract.StatusSuccess || results[1].Status != contract.StatusSuccess {
			t.Fatalf("results %+v, want two successes", results)
		}
		if onOffOf(t, m) {
			t.Fatal("OnOff true after On, Off")
		}
	})

	// InteractionProtocolTest.ts:2833-2849: a timed invoke succeeds.
	t.Run("invoke command with with timed interaction success", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{light: true})
		if _, err := fabrictest.InvokeTimed(parityCtx(t), m.pair, cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Endpoint, spec.CustomRequest{Cluster: cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Cluster, Command: cmdPath(m.lightEP, onoff.ClusterID, onoff.CmdOn).Command}); err != nil {
			t.Fatal(err)
		}
		if !onOffOf(t, m) {
			t.Fatal("OnOff false after a timed On")
		}
	})

	// InteractionProtocolTest.ts:2870-2887 with INVOKE_COMMAND_REQUEST_TIMED_REQUIRED (:829-845): a
	// command with the timed access flag succeeds inside a timed interaction.
	// The test's root is built with the Basic feature and opens a basic
	// window (InteractionProtocolTest.ts:1162); this node's root has the
	// feature only with Commissioning.BasicCommissioning, unset here, so the
	// port revokes a window the node opened — RevokeCommissioning requires
	// a timed interaction as well.
	t.Run("invoke command with timed interaction required by command success", func(t *testing.T) {
		t.Parallel()
		m := newMockPair(t, mockOptions{})
		ctx := parityCtx(t)
		if err := m.pair.Device.Act(func(n *node.Node) error { return n.OpenOwnWindow(ctx, 3*time.Minute) }); err != nil {
			t.Fatal(err)
		}
		if _, err := fabrictest.InvokeTimed(ctx, m.pair, cmdPath(0, admincomm.ClusterID, admincomm.CmdRevokeCommissioning).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, admincomm.ClusterID, admincomm.CmdRevokeCommissioning).Cluster, Command: cmdPath(0, admincomm.ClusterID, admincomm.CmdRevokeCommissioning).Command}); err != nil {
			t.Fatal(err)
		}
	})
}

// writeBatch writes several attributes in one WriteRequest through the
// pair's client node.
func writeBatch(t *testing.T, m *mockPair, writes []interaction.WriteRequest, opts interaction.WriteOptions) interaction.WriteStatuses {
	t.Helper()
	n, err := m.pair.Node()
	if err != nil {
		t.Fatal(err)
	}
	var out interaction.WriteStatuses
	if err := m.site.Run(parityCtx(t), func(ctx context.Context) error {
		var err error
		out, err = n.Write(ctx, writes, opts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// invokeBatch invokes several commands in one InvokeRequest.
func invokeBatch(t *testing.T, m *mockPair, cmds []interaction.CommandRequest) []interaction.Result {
	t.Helper()
	n, err := m.pair.Node()
	if err != nil {
		t.Fatal(err)
	}
	var out []interaction.Result
	if err := m.site.Run(parityCtx(t), func(ctx context.Context) error {
		var err error
		out, err = n.InvokeBatch(ctx, cmds, interaction.InvokeOptions{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// wantACL checks that the ACL of the pair's fabric is one entry of each of
// modes, in their order, each under the fabric's own index.
func wantACL(t *testing.T, m *mockPair, modes ...datatype.AuthMode) {
	t.Helper()
	fabrics, err := m.pair.Device.Node().FabricInfos(parityCtx(t))
	if err != nil || len(fabrics) != 1 {
		t.Fatalf("fabrics %+v (%v)", fabrics, err)
	}
	entries, err := m.pair.Device.Node().Store().ListACL(parityCtx(t), fabrics[0].FabricIndex)
	if err != nil || len(entries) != len(modes) {
		t.Fatalf("ACL %+v (%v), want the auth modes %v", entries, err, modes)
	}
	for i, e := range entries {
		if e.AuthMode != modes[i] || e.FabricIndex != fabrics[0].FabricIndex {
			t.Errorf("entry %d: %+v, want auth mode %v on fabric %d", i, e, modes[i], fabrics[0].FabricIndex)
		}
	}
}

// writtenEntry is an ACL entry for any subject on any target,
// written with FabricIndex fabric, or without the field when nil: a generated
// struct always writes it.
type writtenEntry struct {
	privilege acldef.AccessControlEntryPrivilegeEnum
	mode      acldef.AccessControlEntryAuthModeEnum
	fabric    *uint64
}

// EncodeTLV implements [spec.Encodable].
func (w writtenEntry) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) {
	e.StartStruct(tag)
	e.PutUint(tlv.ContextTag(1), uint64(w.privilege))
	e.PutUint(tlv.ContextTag(2), uint64(w.mode))
	e.PutNull(tlv.ContextTag(3))
	e.PutNull(tlv.ContextTag(4))
	if w.fabric != nil {
		e.PutUint(tlv.ContextTag(254), *w.fabric)
	}
	_ = e.EndContainer()
}

// writeACL writes the root's ACL as an empty list and one append per entry, in
// one WriteRequest, and returns the statuses the device answered. The client
// has no such write of an ACL: it sends the list whole
// ([interaction.ListChunked]) and leaves every FabricIndex out
// ([spec.EncodeWritten]).
func writeACL(t *testing.T, m *mockPair, entries ...writtenEntry) []contract.Status {
	t.Helper()
	path := attrPath(0, acldef.ClusterID, acldef.AttrAcl)
	req := im.WriteRequest{Writes: []im.AttributeWrite{{Path: path, Value: im.AttributeValue{Value: spec.List[acldef.AccessControlEntryStruct]{}}}}}
	path.HasListIndex, path.ListAppend = true, true
	for _, e := range entries {
		req.Writes = append(req.Writes, im.AttributeWrite{Path: path, Value: im.AttributeValue{Value: e}})
	}
	body := encodeRequest(t, func(enc *tlv.Encoder) {
		if err := req.MarshalTLV(enc, versiontest.IM(), func(enc *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
			v.Value.(spec.Encodable).EncodeTLV(enc, tag)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	n, err := m.pair.Node()
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := n.PeerAddress()
	var resp im.WriteResponse
	converse(t, m.site, fabrictestseam.ControllerOf(m.pair.Controller).Peers().Get(addr), func(ctx context.Context, c conversation) {
		msg := c.say(ctx, im.OpcodeWriteRequest, body)
		if resp, err = im.UnmarshalWriteResponseTLV(tlv.NewDecoder(msg.Payload)); msg.Opcode != im.OpcodeWriteResponse || err != nil {
			t.Errorf("opcode %#x, %v; want a WriteResponse", msg.Opcode, err)
		}
	})
	statuses := make([]contract.Status, 0, len(resp.Responses))
	for _, r := range resp.Responses {
		statuses = append(statuses, r.Status.Status)
	}
	return statuses
}
