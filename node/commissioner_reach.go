// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/jointfabric"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// commissionerReach is the node's [jointfabric.CommissionerReach]: it
// reaches the commissioner that announced itself over the node's client
// stack — a CASE session to the invoking peer ([Node.Peers]), the reads
// of its AdministratorFabricIndex and of OperationalCredentials' Fabrics,
// TrustedRootCertificates and NOCs unfiltered, and the
// SignVIDVerificationRequest with that session's attestation challenge.
// connectedhomeip's JCMCommissionee reads over the invoking session itself
// (JCMCommissionee.cpp:46-69, :297-322 at 6170af84) and its
// VendorIdVerificationClient takes the challenge of the session it sends
// on (VendorIdVerificationClient.cpp:145-162); here the node opens its own
// CASE session to the peer, whose challenge the signature covers. The
// node mounts it on every Administrator whose declaration names no reach
// ([jointfabric.Administrator.AttachCommissionerReach]) while
// [Config].Client is on.
type commissionerReach struct {
	n *Node
	// observe, when set, sees the report of every read — the test seam
	// (export_test.go) that holds the reads to one attribute each.
	observe func(*interaction.Report)
}

var _ jointfabric.CommissionerReach = commissionerReach{}

// errNoClientStack is a reach of a peer without the node's client stack:
// the commissioner reach's, or the time client's.
var errNoClientStack = errors.New("node: reaching a peer needs Config.Client")

// interaction opens the interaction with the peer, connecting first.
func (r commissionerReach) interaction(ctx context.Context, p jointfabric.CommissionerPeer) (*interaction.Interaction, error) {
	return r.n.peerInteraction(ctx, p.FabricIndex, p.NodeID)
}

// read reads one attribute unfiltered and returns its value; a status in
// its place is an error.
func (r commissionerReach) read(ctx context.Context, p jointfabric.CommissionerPeer, path im.ConcreteAttributePath) (spec.Node, error) {
	rep, err := r.readReport(ctx, p, path)
	if err != nil {
		return spec.Node{}, err
	}
	if r.observe != nil {
		r.observe(rep)
	}
	if v, ok := rep.Value(path.Endpoint, path.Cluster, path.Attribute); ok {
		return v, nil
	}
	for _, s := range rep.Statuses {
		if s.Path.Attribute == path.Attribute {
			return spec.Node{}, fmt.Errorf("node: commissioner read of 0x%04X/0x%04X: %v", path.Cluster, path.Attribute, s.Status)
		}
	}
	return spec.Node{}, fmt.Errorf("node: commissioner read of 0x%04X/0x%04X carried no value", path.Cluster, path.Attribute)
}

// readReport is read's Read of path, unfiltered: its report.
func (r commissionerReach) readReport(ctx context.Context, p jointfabric.CommissionerPeer, path im.ConcreteAttributePath) (*interaction.Report, error) {
	ia, err := r.interaction(ctx, p)
	if err != nil {
		return nil, err
	}
	return ia.ReadWith(ctx, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{path}, NoFabricFilter: true})
}

// commissionerPath is the concrete request path of an attribute the reach
// reads: every Has* flag set, as connectedhomeip's JCMCommissionee reads
// each attribute by its type on one endpoint (ReadAttribute<…>,
// JCMCommissionee.cpp:46-69 at 6170af84). A path without them is a
// wildcard on the wire — the whole node in the report (#429).
func commissionerPath(endpointID datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: endpointID, Cluster: clusterID, Attribute: attrID,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
}

func opCredsPath(attr datatype.AttributeID) im.ConcreteAttributePath {
	return commissionerPath(0, opcreds.ClusterID, attr)
}

func administratorFabricIndexPath(endpointID datatype.EndpointNumber) im.ConcreteAttributePath {
	return commissionerPath(endpointID, jfadef.ClusterID, jfadef.AttrAdministratorFabricIndex)
}

// ReadAdministratorFabricIndex reads the commissioner's
// AdministratorFabricIndex on endpointID (JCMCommissionee.cpp:183-224).
func (r commissionerReach) ReadAdministratorFabricIndex(ctx context.Context, p jointfabric.CommissionerPeer, endpointID datatype.EndpointNumber) (fabricIndex datatype.FabricIndex, null bool, err error) {
	v, err := r.read(ctx, p, administratorFabricIndexPath(endpointID))
	if err != nil {
		return 0, false, err
	}
	idx, err := spec.DecodeNullable(spec.DecodeUint[uint8](8))(v)
	if err != nil {
		return 0, false, err
	}
	return datatype.FabricIndex(idx.Value), idx.Null, nil
}

// ReadFabrics reads the commissioner's Fabrics (:226-261).
func (r commissionerReach) ReadFabrics(ctx context.Context, p jointfabric.CommissionerPeer) ([]opcreds.FabricDescriptorStruct, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrFabrics))
	if err != nil {
		return nil, err
	}
	return spec.DecodeList(spec.DecodeStruct[opcreds.FabricDescriptorStruct])(v)
}

// ReadTrustedRootCertificates reads the commissioner's
// TrustedRootCertificates (:342-408).
func (r commissionerReach) ReadTrustedRootCertificates(ctx context.Context, p jointfabric.CommissionerPeer) ([][]byte, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrTrustedRootCertificates))
	if err != nil {
		return nil, err
	}
	return spec.DecodeList(spec.DecodeBytes)(v)
}

// ReadNOCs reads the commissioner's NOCs (:410-479).
func (r commissionerReach) ReadNOCs(ctx context.Context, p jointfabric.CommissionerPeer) ([]opcreds.NOCStruct, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrNocs))
	if err != nil {
		return nil, err
	}
	return spec.DecodeList(spec.DecodeStruct[opcreds.NOCStruct])(v)
}

// SignVIDVerification sends SignVIDVerificationRequest to the commissioner
// and returns its response with the attestation challenge of the session
// it went over (VendorIdVerificationClient.cpp:127-187). The invoke is
// bound to one session, the peer's newest when it starts, and the
// challenge is that session's: the peer's newest after the invoke may be
// another one, whose challenge the commissioner did not sign (review II,
// R2-P6-conc-2451).
func (r commissionerReach) SignVIDVerification(ctx context.Context, p jointfabric.CommissionerPeer, fabricIndex datatype.FabricIndex, clientChallenge []byte) (opcreds.SignVidVerificationResponse, []byte, error) {
	pr, err := r.n.connectedPeer(ctx, p.FabricIndex, p.NodeID)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	sess := pr.NewestSession()
	if sess == nil {
		return opcreds.SignVidVerificationResponse{}, nil, errors.New("node: the commissioner's session closed")
	}
	ia := interaction.Bind(interaction.SessionProvider(pr.Exchanges(), sess), interaction.Config{Logger: r.n.logger, Clock: r.n.cfg.Clock})
	path := im.ConcreteCommandPath{Endpoint: 0, Cluster: opcreds.ClusterID, Command: opcreds.CmdSignVidVerificationRequest}
	res, err := ia.Invoke(ctx, path, opcreds.SignVidVerificationRequestRequest{FabricIndex: fabricIndex, ClientChallenge: clientChallenge}, interaction.InvokeOptions{})
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	if res.Status != im.StatusSuccess || !res.HasFields {
		return opcreds.SignVidVerificationResponse{}, nil, fmt.Errorf("node: SignVIDVerificationRequest answered %v", res.Status)
	}
	resp, err := spec.DecodeStruct[opcreds.SignVidVerificationResponse](res.Fields)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	return resp, sess.AttestationChallenge(), nil
}

// commissionerReachParticipant is a server that takes the node's reach
// when it has none of its own (the Joint Fabric Administrator).
type commissionerReachParticipant interface {
	AttachCommissionerReach(r jointfabric.CommissionerReach)
}
