// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/route"
)

// crossConn hands what one exchange manager sends to the other.
type crossConn struct {
	to   func() *exchange.Manager
	from route.Route
}

func (c crossConn) Send(_ *net.UDPAddr, payload []byte) error {
	b := slices.Clone(payload)
	go c.to().HandleMessage(b, c.from)
	return nil
}

// unowned is a list as a node would report it that leaves out the FabricIndex
// of every entry.
type unowned struct{ spec.Encodable }

func (l unowned) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	_ = spec.EncodeWritten(enc, tag, l.Encodable)
}

// listPeer is a node that reports lists as they are, its ACL on endpoint 0 and
// its Binding on endpoint 1, at the data version it names, and keeps every
// write, which changes nothing. A device of the module does not report an entry without its
// FabricIndex.
type listPeer struct {
	lists   map[datatype.ClusterID]spec.Encodable
	version datatype.DataVersion

	mu     sync.Mutex
	writes []im.AttributeWrite
}

func (p *listPeer) written() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.writes)
}

// serve answers a ReadRequest, or every WriteRequest of a write.
func (p *listPeer) serve(ctx context.Context, x *exchange.Exchange, opcode uint8, payload []byte) error {
	enc := tlv.NewEncoder()
	more := false
	answer := im.OpcodeReportData
	if opcode == im.OpcodeWriteRequest {
		req, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(payload), func(_ im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
			n, err := spec.ReadContainer(dec, el) // a list, or an entry of one
			return im.AttributeValue{Value: n}, err
		})
		if err != nil {
			return err
		}
		var res im.WriteResponse
		p.mu.Lock()
		for _, w := range req.Writes {
			p.writes = append(p.writes, w)
			res.Responses = append(res.Responses, im.AttributeStatus{Path: w.Path})
		}
		p.mu.Unlock()
		res.MarshalTLV(enc, versiontest.IM())
		answer, more = im.OpcodeWriteResponse, req.MoreChunkedMessages
	} else {
		req, err := im.UnmarshalReadRequestTLV(tlv.NewDecoder(payload))
		if err != nil {
			return err
		}
		data := im.ReportData{SuppressResponse: true}
		for _, a := range req.AttributeRequests {
			list := p.lists[a.Cluster]
			if list == nil || a.Attribute != acldef.AttrAcl && a.Cluster == acldef.ClusterID {
				continue
			}
			if a.Cluster == bindingdef.ClusterID {
				a.Endpoint, a.HasEndpoint = 1, true
			}
			data.Reports = append(data.Reports, im.AttributeReport{Path: a, DataVersion: p.version, Value: im.AttributeValue{Value: list}})
		}
		data.MarshalTLV(enc, versiontest.IM(), wire.AttributeValueWriter)
	}
	b, err := enc.Bytes()
	if err != nil {
		return err
	}
	if err := x.Send(ctx, answer, b, exchange.SendOptions{}); err != nil || !more {
		return err
	}
	next, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		return err
	}
	return p.serve(ctx, x, next.Opcode, next.Payload)
}

// connect is a client node of p, over a session of two managers.
func (p *listPeer) connect(t *testing.T, id datatype.NodeID) *client.Node {
	t.Helper()
	const controller = datatype.NodeID(0x1111)
	keys := [2][]byte{bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 16)}
	nodes := [2]datatype.NodeID{controller, id}
	var managers [2]*exchange.Manager
	var sessions [2]*exchange.Session
	addr := func(side int) route.Route {
		return route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540 + side})
	}
	for side := range managers {
		m, err := exchange.NewManager(crossConn{to: func() *exchange.Manager { return managers[1-side] }, from: addr(side)}, exchange.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close(context.Background()) })
		managers[side] = m
	}
	for side, m := range managers {
		s, err := m.NewSecureSession(exchange.SecureSessionConfig{
			ID: datatype.SessionID(side + 1), Route: addr(1 - side), FabricIndex: 1, AuthMode: datatype.AuthModeCASE,
			Channel: channel.Config{
				EncryptKey: keys[side], DecryptKey: keys[1-side], LocalNodeID: nodes[side], PeerNodeID: nodes[1-side],
				PeerSessionID: datatype.SessionID(2 - side),
			},
			PeerParameters: exchange.PeerParameters(nil),
		})
		if err != nil {
			t.Fatal(err)
		}
		sessions[side] = s
	}
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{})
	t.Cleanup(func() { _ = reg.Close(context.Background()) })
	srv, err := interaction.NewServer(reg, interaction.ServerConfig{Serve: p.serve})
	if err != nil {
		t.Fatal(err)
	}
	srv.Register(managers[1])
	n, err := client.NewNode(context.Background(), client.NodeConfig{
		ID: "peer", Interaction: interaction.Bind(interaction.SessionProvider(managers[0], sessions[0]), interaction.Config{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close(context.Background()) })
	return n
}

// TestNoWriteOnAListThatDoesNotSayItsFabric: a list with an entry that does not
// say its fabric is not written, by [client.UpdateFabricScopedList] nor by an
// apply that rests on it: whose the entry is cannot be told, and the write
// would make it the controller's. The same lists with every fabric are written.
func TestNoWriteOnAListThatDoesNotSayItsFabric(t *testing.T) {
	t.Parallel()
	const (
		switchNode = datatype.NodeID(0x11)
		lightNode  = datatype.NodeID(0x22)
		onOff      = datatype.ClusterID(0x0006)
	)
	other := datatype.NodeID(0x99)
	operate := func(subject datatype.NodeID) acldef.AccessControlEntryStruct {
		return acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{uint64(subject)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1,
		}
	}
	source, light := link.Endpoint{Node: switchNode, Endpoint: 1}, link.Endpoint{Node: lightNode, Endpoint: 1}
	foreign, grant := operate(other), operate(switchNode)
	bindings := spec.List[bindingdef.TargetStruct]{{Node: &other, Endpoint: new(datatype.EndpointNumber), FabricIndex: 1}}
	for name, c := range map[string]struct {
		acl            spec.List[acldef.AccessControlEntryStruct]
		silentACL      bool
		silentBindings bool
		refused        bool
		stage          link.Stage // of the refusal
	}{
		"every entry says it":           {acl: spec.List[acldef.AccessControlEntryStruct]{foreign}},
		"an entry of the target's ACL":  {acl: spec.List[acldef.AccessControlEntryStruct]{foreign}, silentACL: true, refused: true, stage: link.StageACL},
		"an entry of the source's list": {acl: spec.List[acldef.AccessControlEntryStruct]{grant}, silentBindings: true, refused: true, stage: link.StageBinding},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			report := func(l spec.Encodable, silent bool) spec.Encodable {
				if silent {
					return unowned{l}
				}
				return l
			}
			lt := &listPeer{lists: map[datatype.ClusterID]spec.Encodable{acldef.ClusterID: report(c.acl, c.silentACL)}}
			sw := &listPeer{lists: map[datatype.ClusterID]spec.Encodable{bindingdef.ClusterID: report(bindings, c.silentBindings)}}
			nodes := map[datatype.NodeID]*client.Node{lightNode: lt.connect(t, lightNode), switchNode: sw.connect(t, switchNode)}
			op := link.New(link.Config{Nodes: func(id datatype.NodeID) (*client.Node, bool) { n, ok := nodes[id]; return n, ok }})
			plan, err := link.PlanLinks(link.State{Nodes: map[datatype.NodeID]link.NodeState{
				lightNode:  {ACL: &link.NodeACL{Entries: c.acl, Limits: link.Limits{SubjectsPerEntry: 4, TargetsPerEntry: 3, EntriesPerFabric: 4}}},
				switchNode: {Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{1: bindings}},
			}}, link.Request{Source: source, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}}}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = op.Apply(ctx, plan, nil)
			refused, _ := errors.AsType[*link.ApplyError](err)
			if !c.refused {
				if err != nil || lt.written() == 0 || sw.written() == 0 {
					t.Fatalf("apply: %v, %d writes on the target and %d on the source; want both written", err, lt.written(), sw.written())
				}
				return
			}
			if refused == nil || refused.Stage != c.stage || !strings.Contains(err.Error(), "FabricIndex missing") {
				t.Errorf("apply: %v, want it refused at %v for the missing FabricIndex", err, c.stage)
			}
			update := func() error {
				if c.silentACL {
					return client.UpdateFabricScopedList(ctx, nodes[lightNode], client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
						t.Error("update called with an entry of an unknown fabric")
						return es, nil
					})
				}
				return client.UpdateFabricScopedList(ctx, nodes[switchNode], client.AttributeAt(1, bindingdef.ClusterID, bindingdef.AttrBinding), func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
					t.Error("update called with an entry of an unknown fabric")
					return es, nil
				})
			}
			if err := update(); err == nil || !strings.Contains(err.Error(), "FabricIndex missing") {
				t.Errorf("UpdateFabricScopedList: %v, want the missing FabricIndex", err)
			}
			if a, b := lt.written(), sw.written(); a != 0 || b != 0 {
				t.Errorf("%d writes on the target and %d on the source, want none", a, b)
			}
		})
	}
}

// TestUpdateFabricScopedListAtDataVersionZero: data version 0 is a version
// like any other, reached by the wrap of the counter: the write of a list
// read at it is conditional on it.
func TestUpdateFabricScopedListAtDataVersionZero(t *testing.T) {
	t.Parallel()
	for _, version := range []datatype.DataVersion{0, 7} {
		p := &listPeer{version: version, lists: map[datatype.ClusterID]spec.Encodable{bindingdef.ClusterID: spec.List[bindingdef.TargetStruct]{}}}
		n := p.connect(t, 0x11)
		if err := client.UpdateFabricScopedList(t.Context(), n, client.AttributeAt(1, bindingdef.ClusterID, bindingdef.AttrBinding),
			func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
				return append(es, bindingdef.TargetStruct{Node: new(datatype.NodeID(0x22)), Endpoint: new(datatype.EndpointNumber(1))}), nil
			}); err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		if len(p.writes) == 0 || !p.writes[0].HasDataVersion || p.writes[0].DataVersion != version {
			t.Errorf("read at version %d, wrote %+v", version, p.writes)
		}
		p.mu.Unlock()
	}
}
