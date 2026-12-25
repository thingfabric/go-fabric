// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	descriptordef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// Read reads from the nodes what q names and returns it as a [State],
// reporting each step to progress (nil: none). A node the controller does
// not hold is no error: it is [NodeState].Unknown in the State, and a plan
// that needs it refuses. So is every such node a list read names. A target
// that does not report a limit gets zero for it ([Limits]); one without an
// ACL is client.ErrNoList.
//
// The ACLs are read first. A read from a sleeping node takes as long as a
// write to it: a LIT node is waited for ([StepAwaitWake], bounded by
// client.WithICDAwaitTimeout on ctx).
func (o *Operator) Read(ctx context.Context, q Query, progress func(Step)) (State, error) {
	s, _, err := o.read(ctx, q, orNone(progress))
	return s, err
}

func orNone(progress func(Step)) func(Step) {
	if progress == nil {
		return func(Step) {}
	}
	return progress
}

// read is Read; failed is the node an error is from.
func (o *Operator) read(ctx context.Context, q Query, progress func(Step)) (s State, failed datatype.NodeID, err error) {
	s = State{Nodes: map[datatype.NodeID]NodeState{}}
	for _, id := range q.ACLs {
		if st := s.Nodes[id]; st.Unknown || st.ACL != nil {
			continue
		}
		n, err := o.node(id)
		if err != nil {
			s.Nodes[id] = NodeState{Unknown: true}
			continue
		}
		acl, err := o.readACL(ctx, id, n, progress)
		if err != nil {
			return State{}, id, err
		}
		s.Nodes[id] = NodeState{ACL: &acl}
	}
	for _, id := range q.Bindings {
		st := s.Nodes[id]
		if st.Unknown || st.Bindings != nil {
			continue
		}
		n, err := o.node(id)
		if err != nil {
			s.Nodes[id] = NodeState{Unknown: true}
			continue
		}
		if st.Bindings, st.UnreadBindings, err = o.readBindings(ctx, id, n, progress); err != nil {
			return State{}, id, err
		}
		s.Nodes[id] = st
	}
	o.markUnknown(s)
	return s, 0, nil
}

// markUnknown adds to s, as Unknown, the nodes its lists name and the
// controller does not hold: the targets of the bindings and the subjects of
// the entries of the operation's shape. A held node s does not carry stays
// absent.
func (o *Operator) markUnknown(s State) {
	var named []datatype.NodeID
	for _, st := range s.Nodes {
		for _, list := range st.Bindings {
			for _, b := range list {
				if l, ok := linkOf(Endpoint{}, b); ok {
					named = append(named, l.Target.Node)
				}
			}
		}
		if st.ACL == nil {
			continue
		}
		for _, e := range st.ACL.Entries {
			if id, ok := subjectOf(e); ok {
				named = append(named, id)
			}
		}
	}
	for _, id := range named {
		if _, have := s.Nodes[id]; have {
			continue
		}
		if _, err := o.node(id); err != nil {
			s.Nodes[id] = NodeState{Unknown: true}
		}
	}
}

// readBindings reads the Binding list of every endpoint of a node, and the
// ServerLists, which tell of a list the node did not report.
func (o *Operator) readBindings(ctx context.Context, id datatype.NodeID, n *client.Node, progress func(Step)) (lists map[datatype.EndpointNumber][]bindingdef.TargetStruct, unread []datatype.EndpointNumber, err error) {
	o.await(ctx, id, n, 1, progress)
	progress(Step{Kind: StepRead, Node: id})
	rep, err := n.Read(ctx, client.ReadRequest{
		Attributes: []client.AttributePath{
			{Cluster: bindingdef.ClusterID, Attribute: bindingdef.AttrBinding, HasCluster: true, HasAttribute: true},
			{Cluster: descriptordef.ClusterID, Attribute: descriptordef.AttrServerList, HasCluster: true, HasAttribute: true},
		},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return nil, nil, err
	}
	lists = map[datatype.EndpointNumber][]bindingdef.TargetStruct{}
	var serving []datatype.EndpointNumber
	for i := range rep.Attributes {
		switch a := &rep.Attributes[i]; {
		case a.Path.Cluster == bindingdef.ClusterID && a.Path.Attribute == bindingdef.AttrBinding:
			list, err := decodeList[bindingdef.TargetStruct](a.Value)
			if err != nil {
				return nil, nil, fmt.Errorf("link: the Binding of node 0x%016X endpoint %d: %w", uint64(id), a.Path.Endpoint, err)
			}
			lists[a.Path.Endpoint] = list
		case a.Path.Cluster == descriptordef.ClusterID && a.Path.Attribute == descriptordef.AttrServerList && servesBinding(a.Value):
			serving = append(serving, a.Path.Endpoint)
		}
	}
	for _, ep := range serving {
		if _, ok := lists[ep]; !ok {
			unread = append(unread, ep)
		}
	}
	return lists, unread, nil
}

// servesBinding reports Binding in a ServerList.
func servesBinding(v spec.Node) bool {
	return slices.ContainsFunc(v.Children, func(c spec.Node) bool { return c.El.Uint == uint64(bindingdef.ClusterID) })
}

func (o *Operator) readACL(ctx context.Context, id datatype.NodeID, n *client.Node, progress func(Step)) (NodeACL, error) {
	o.await(ctx, id, n, 1, progress)
	progress(Step{Kind: StepRead, Node: id})
	attr := func(a datatype.AttributeID) client.AttributePath { return client.AttributeAt(0, acldef.ClusterID, a) }
	rep, err := n.Read(ctx, client.ReadRequest{
		Attributes: []client.AttributePath{
			attr(acldef.AttrAcl), attr(acldef.AttrSubjectsPerAccessControlEntry),
			attr(acldef.AttrTargetsPerAccessControlEntry), attr(acldef.AttrAccessControlEntriesPerFabric),
		},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return NodeACL{}, err
	}
	acl, err := aclOf(rep.Values(0, acldef.ClusterID))
	if err != nil {
		return NodeACL{}, fmt.Errorf("link: the ACL of node 0x%016X: %w", uint64(id), err)
	}
	return acl, nil
}

// aclOf is the ACL with its limits in a node's AccessControl values.
func aclOf(values spec.Values) (NodeACL, error) {
	v, ok := values.Value(acldef.AttrAcl)
	if !ok {
		return NodeACL{}, client.ErrNoList
	}
	entries, err := decodeList[acldef.AccessControlEntryStruct](v)
	if err != nil {
		return NodeACL{}, err
	}
	st, _ := acldef.StateFrom(values)
	return NodeACL{Entries: entries, Limits: Limits{
		SubjectsPerEntry: st.SubjectsPerAccessControlEntry,
		TargetsPerEntry:  st.TargetsPerAccessControlEntry,
		EntriesPerFabric: st.AccessControlEntriesPerFabric,
	}}, nil
}

// decodeList decodes a fabric-scoped list attribute's entries in their
// generated type. An entry that does not say its fabric is an error.
func decodeList[T any, P interface {
	*T
	DecodeTLV(spec.Node) error
}](v spec.Node) ([]T, error) {
	if !v.El.IsContainer || v.El.Type != tlv.TypeArray {
		return nil, client.ErrNoList
	}
	out := make([]T, 0, len(v.Children))
	for i, c := range v.Children {
		e, err := spec.DecodeStruct[T, P](c)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		if err := spec.RequireFabricIndex(c); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// Image is the [State] of every node of [Config].List as the controller's
// images of them have it, marked FromImage. It sends nothing, so it lists
// the links of a fabric whose switches sleep.
//
// An image is what the node's default subscription and the controller's
// reads brought in; it may be behind the node, and lack what the node did not
// report. A list it lacks is not known in the State, never empty: the
// Binding lists of a node whose structure is not known yet
// (client.Node.Seeded), the list of an endpoint that serves Binding or whose
// ServerList is missing, an ACL. Of a list that holds other fabrics'
// entries, as a default subscription without the fabric filter brings it in,
// the State has the accessing fabric's, by the CurrentFabricIndex in the same
// image; a list whose entries cannot be told apart is not known.
func (o *Operator) Image() State {
	s := State{Nodes: map[datatype.NodeID]NodeState{}, FromImage: true}
	if o.list != nil {
		for _, id := range o.list() {
			if n, err := o.node(id); err == nil {
				s.Nodes[id] = imageOf(n)
			}
		}
	}
	o.markUnknown(s)
	return s
}

// imageOf is what the image of n holds.
func imageOf(n *client.Node) NodeState {
	var st NodeState
	root := n.Endpoint(0)
	if root == nil {
		return st
	}
	creds, _ := opcredsdef.StateFrom(root.Cluster(opcredsdef.ClusterID))
	own := creds.CurrentFabricIndex
	if acl, err := aclOf(root.Cluster(acldef.ClusterID)); err == nil {
		var ok bool
		if acl.Entries, ok = ofFabric(acl.Entries, own, func(e acldef.AccessControlEntryStruct) datatype.FabricIndex { return e.FabricIndex }); ok {
			st.ACL = &acl
		}
	}
	if !n.Seeded() {
		return st
	}
	st.Bindings = map[datatype.EndpointNumber][]bindingdef.TargetStruct{}
	for _, ep := range n.Endpoints() {
		servers, listed := ep.Cluster(descriptordef.ClusterID).Value(descriptordef.AttrServerList)
		if listed && !servesBinding(servers) {
			continue
		}
		if v, ok := ep.Cluster(bindingdef.ClusterID).Value(bindingdef.AttrBinding); ok {
			if list, err := decodeList[bindingdef.TargetStruct](v); err == nil {
				if list, ok = ofFabric(list, own, func(b bindingdef.TargetStruct) datatype.FabricIndex { return b.FabricIndex }); ok {
					st.Bindings[ep.Number()] = list
					continue
				}
			}
		}
		st.UnreadBindings = append(st.UnreadBindings, ep.Number())
	}
	return st
}

// ofFabric is the entries of the fabric own; false when an entry, or own,
// does not say its fabric.
func ofFabric[T any](list []T, own datatype.FabricIndex, index func(T) datatype.FabricIndex) ([]T, bool) {
	out := make([]T, 0, len(list))
	for _, e := range list {
		switch i := index(e); {
		case i == 0 || own == 0:
			return nil, false
		case i == own:
			out = append(out, e)
		}
	}
	return out, true
}
