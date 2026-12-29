// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// answering is a cluster server of cluster id answering every command with
// resp: a hand-written cluster/core server as the dispatcher sees it.
type answering struct {
	id   uint32
	resp any
}

func (answering) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (answering) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s answering) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(datatype.ClusterID(s.id))
	return d
}

func (s answering) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return s.resp, nil
}

// answeringSource serves the servers on its endpoint.
type answeringSource struct{ srvs []contract.ClusterServer }

func (answeringSource) MatterDeviceType() datatype.DeviceTypeID          { return 0x0016 }
func (s answeringSource) MatterClusterServers() []contract.ClusterServer { return s.srvs }

// handWritten is a response type of a host's own server: it encodes itself
// and names its command, and is no generated type.
type handWritten struct{ spec.ResponsePayload }

// handResponses are such responses, each with a request command it answers
// and in a complete form: a successful ViewSceneResponse carries its scene, a
// successful GetSceneMembershipResponse its SceneList (conformance "Status ==
// Success").
var handResponses = []struct {
	cluster datatype.ClusterID
	request string
	resp    any
}{
	{0x0004, "AddGroup", handWritten{groupsdef.AddGroupResponse{}}},
	{0x0004, "ViewGroup", handWritten{groupsdef.ViewGroupResponse{}}},
	{0x0004, "GetGroupMembership", handWritten{groupsdef.GetGroupMembershipResponse{}}},
	{0x0004, "RemoveGroup", handWritten{groupsdef.RemoveGroupResponse{}}},
	{0x0062, "AddScene", handWritten{scenesdef.AddSceneResponse{}}},
	{0x0062, "ViewScene", handWritten{scenesdef.ViewSceneResponse{TransitionTime: new(uint32), SceneName: new(string), ExtensionFieldSetStructs: new([]scenesdef.ExtensionFieldSetStruct)}}},
	{0x0062, "RemoveScene", handWritten{scenesdef.RemoveSceneResponse{}}},
	{0x0062, "RemoveAllScenes", handWritten{scenesdef.RemoveAllScenesResponse{}}},
	{0x0062, "StoreScene", handWritten{scenesdef.StoreSceneResponse{}}},
	{0x0062, "GetSceneMembership", handWritten{scenesdef.GetSceneMembershipResponse{SceneList: new([]uint8)}}},
	{0x0062, "CopyScene", handWritten{scenesdef.CopySceneResponse{}}},
	{0x0065, "LeaveGroup", handWritten{groupcastdef.LeaveGroupResponse{}}},
}

// dropFirstMandatory is the bridge's response writer with the first field
// the response definition makes mandatory left out of what it writes.
func dropFirstMandatory(resp *spec.Command) im.CommandFieldsWriter {
	return func(enc *tlv.Encoder, tag tlv.Tag, v any) {
		inner := tlv.NewEncoder()
		defaultCommandFieldsWriter(inner, tlv.AnonymousTag(), v)
		raw, _ := inner.Bytes()
		dec := tlv.NewDecoder(raw)
		open, _ := dec.Next()
		n, _ := spec.ReadContainer(dec, open)
		for fi := range resp.Fields {
			if resp.Fields[fi].Conformance.Op != schema.ConfMandatory {
				continue
			}
			kept := n.Children[:0:0]
			for _, c := range n.Children {
				if c.El.Tag.Kind != tlv.TagKindContext || c.El.Tag.Number != resp.Fields[fi].ID {
					kept = append(kept, c)
				}
			}
			n.Children = kept
			break
		}
		n.EncodeTLV(enc, tag)
	}
}

// TestHandWrittenResponseIsJudgedAsTheBridgeWritesIt: the bridge sets its
// response writer on the dispatcher, and the response check after the server
// (specserver.CheckResponseAsWritten) judges a server's hand-written response as
// the InvokeResponse carries it: complete, it passes; lacking a field its
// definition makes mandatory, it is FAILURE (matter.js validates every response
// in completeResponse,
// packages/node/src/node/integration/ProtocolService.ts:710-726 at 2fc8945be).
// Without a writer — a host's own dispatcher — the hand form is not judged.
func TestHandWrittenResponseIsJudgedAsTheBridgeWritesIt(t *testing.T) {
	t.Parallel()
	for _, c := range handResponses {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(c.cluster)
		req := def.CommandByName(c.request)
		if req == nil || req.Direction != spec.Request {
			t.Fatalf("%s has no request %s", def.Name, c.request)
		}
		resp := def.CommandByName(req.Response)
		if resp == nil {
			t.Fatalf("%s.%s has no response command", def.Name, req.Name)
		}
		t.Run(def.Name+"."+req.Name, func(t *testing.T) {
			t.Parallel()
			// A request the gate passes on: the generated form of a
			// payload carrying every mandatory field (synthStruct).
			enc := tlv.NewEncoder()
			synthStruct(enc, tlv.AnonymousTag(), req.Fields)
			raw, _ := enc.Bytes()
			dec := tlv.NewDecoder(raw)
			open, _ := dec.Next()
			n, _ := spec.ReadContainer(dec, open)
			generated, err := req.Decode(n)
			if err != nil {
				t.Fatalf("synthesised request: %v", err)
			}
			invoke := func(write im.CommandFieldsWriter, set bool) contract.Status {
				d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{
					{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 2, Source: answeringSource{srvs: []contract.ClusterServer{answering{uint32(c.cluster), c.resp}}}},
				}})
				if set {
					d.SetResponseWriter(write)
				}
				path := im.ConcreteCommandPath{Endpoint: 2, Cluster: c.cluster, Command: req.ID}
				return d.Invoke(context.Background(), contract.InternalSubject(), path, generated).Status
			}
			if st := invoke(defaultCommandFieldsWriter, true); st != contract.StatusSuccess {
				t.Errorf("complete, as the bridge writes it: %v, want Success", st)
			}
			if st := invoke(dropFirstMandatory(resp), true); st != contract.StatusFailure {
				t.Errorf("a mandatory field missing from the written response: %v, want FAILURE", st)
			}
			if st := invoke(dropFirstMandatory(resp), false); st != contract.StatusSuccess {
				t.Errorf("no writer set: %v, want Success (not judged)", st)
			}
		})
	}
}
