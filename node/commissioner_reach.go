// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp (connectedhomeip) — the protocol fixes its steps.

package node

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// commissionerReach is the node's [jfadef.CommissionerReach]: it
// reaches the commissioner that announced itself over the node's client
// stack — a CASE session to the invoking peer ([Node.Peers]), the reads
// of its AdministratorFabricIndex and of OperationalCredentials' Fabrics,
// TrustedRootCertificates and NOCs unfiltered, and the
// SignVIDVerificationRequest with that session's attestation challenge.
// connectedhomeip's JCMCommissionee reads over the invoking session itself
// (JCMCommissionee.cpp:46-69, :304-329 at 043d5633) and its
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

var _ jfadef.CommissionerReach = commissionerReach{}

// errNoClientStack is a reach of a peer without the node's client stack:
// the commissioner reach's, or the time client's.
var errNoClientStack = errors.New("node: reaching a peer needs Config.Client")

// interaction opens the interaction with the peer, connecting first.
func (r commissionerReach) interaction(ctx context.Context, p jfadef.Peer) (*interaction.Interaction, error) {
	return r.n.peerInteraction(ctx, p.FabricIndex, p.NodeID)
}

// read reads one attribute unfiltered and returns its value; a status in
// its place is an error.
func (r commissionerReach) read(ctx context.Context, p jfadef.Peer, path im.ConcreteAttributePath) (spec.Node, error) {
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
func (r commissionerReach) readReport(ctx context.Context, p jfadef.Peer, path im.ConcreteAttributePath) (*interaction.Report, error) {
	ia, err := r.interaction(ctx, p)
	if err != nil {
		return nil, err
	}
	return ia.Read(ctx, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{path}, NoFabricFilter: true})
}

// commissionerPath is the concrete request path of an attribute the reach
// reads: every Has* flag set, as connectedhomeip's JCMCommissionee reads
// each attribute by its type on one endpoint (ReadAttribute<…>,
// JCMCommissionee.cpp:46-69 at 043d5633). A path without them is a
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
func (r commissionerReach) ReadAdministratorFabricIndex(ctx context.Context, p jfadef.Peer, endpointID datatype.EndpointNumber) (fabricIndex datatype.FabricIndex, null bool, err error) {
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

// ReadFabrics reads the commissioner's Fabrics
// (JCMCommissionee.cpp:226-268).
func (r commissionerReach) ReadFabrics(ctx context.Context, p jfadef.Peer) ([]opcreds.FabricDescriptorStruct, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrFabrics))
	if err != nil {
		return nil, err
	}
	return commissionerFabrics(v)
}

// The lengths of the certificates and of a root public key in the generated
// NOCStruct and FabricDescriptorStruct, in bytes.
const (
	maxReportedCertificate = 400
	rootPublicKeyLength    = 65
)

// commissionerFabrics decodes a commissioner's Fabrics. The trust verification
// finds the administrator's fabric in them by its index and takes the root
// public key every certificate is judged by, so both are checked here: the
// decoder does not hold what a peer reports to its constraints
// ([spec.Received]).
func commissionerFabrics(v spec.Node) ([]opcreds.FabricDescriptorStruct, error) {
	list, err := fabricEntries[opcreds.FabricDescriptorStruct](v)
	if err != nil {
		return nil, err
	}
	for i, f := range list {
		if len(f.RootPublicKey) != rootPublicKeyLength {
			return nil, fmt.Errorf("node: entry %d of a commissioner's Fabrics: a root public key of %d bytes", i, len(f.RootPublicKey))
		}
	}
	return list, nil
}

// commissionerNOCs is [commissionerFabrics] for the NOCs: the index and the
// length of the certificates.
func commissionerNOCs(v spec.Node) ([]opcreds.NOCStruct, error) {
	list, err := fabricEntries[opcreds.NOCStruct](v)
	if err != nil {
		return nil, err
	}
	for i, c := range list {
		if l := max(len(c.Noc), len(c.Icac.Value)); l > maxReportedCertificate {
			return nil, fmt.Errorf("node: entry %d of a commissioner's NOCs: a certificate of %d bytes", i, l)
		}
	}
	return list, nil
}

// fabricEntries decodes a reported fabric-scoped list, each entry of a fabric
// ([spec.RequireFabricIndex]).
func fabricEntries[T any, P interface {
	*T
	DecodeTLV(spec.Node) error
}](v spec.Node) ([]T, error) {
	list, err := spec.DecodeList(spec.DecodeStruct[T, P])(v)
	if err != nil {
		return nil, err
	}
	for i, c := range v.Children {
		if err := spec.RequireFabricIndex(c); err != nil {
			return nil, fmt.Errorf("node: entry %d of a commissioner's list: %w", i, err)
		}
	}
	return list, nil
}

// ReadTrustedRootCertificates reads the commissioner's
// TrustedRootCertificates (JCMCommissionee.cpp:349-415).
func (r commissionerReach) ReadTrustedRootCertificates(ctx context.Context, p jfadef.Peer) ([][]byte, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrTrustedRootCertificates))
	if err != nil {
		return nil, err
	}
	return spec.DecodeList(spec.DecodeBytes)(v)
}

// ReadNOCs reads the commissioner's NOCs (JCMCommissionee.cpp:417-486).
func (r commissionerReach) ReadNOCs(ctx context.Context, p jfadef.Peer) ([]opcreds.NOCStruct, error) {
	v, err := r.read(ctx, p, opCredsPath(opcreds.AttrNocs))
	if err != nil {
		return nil, err
	}
	return commissionerNOCs(v)
}

// SignVIDVerification sends SignVIDVerificationRequest to the commissioner
// and returns its response with the attestation challenge of the session
// it went over (VendorIdVerificationClient.cpp:127-187). The invoke is
// bound to one session, the peer's newest when it starts, and the
// challenge is that session's: the peer's newest after the invoke may be
// another one, whose challenge the commissioner did not sign.
func (r commissionerReach) SignVIDVerification(ctx context.Context, p jfadef.Peer, fabricIndex datatype.FabricIndex, clientChallenge []byte) (opcreds.SignVidVerificationResponse, []byte, error) {
	pr, err := r.n.connectedPeer(ctx, p.FabricIndex, p.NodeID)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	sess := pr.NewestSession()
	if sess == nil {
		return opcreds.SignVidVerificationResponse{}, nil, errors.New("node: the commissioner's session closed")
	}
	ia := interaction.Bind(interaction.SessionProvider(pr.Exchanges(), sess), interaction.Config{Logger: r.n.logger, Clock: r.n.cfg.Clock})
	res, err := ia.Invoke(ctx, 0, opcreds.SignVidVerificationRequestRequest{FabricIndex: fabricIndex, ClientChallenge: clientChallenge}, interaction.InvokeOptions{})
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	if res.Status != contract.StatusSuccess || !res.HasFields {
		return opcreds.SignVidVerificationResponse{}, nil, fmt.Errorf("node: SignVIDVerificationRequest answered %v", res.Status)
	}
	resp, err := jcm.DecodeSignVIDVerificationResponse(res.Fields)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	return resp, sess.AttestationChallenge(), nil
}

// commissionerReachParticipant is a server that takes the node's reach
// when it has none of its own (the Joint Fabric Administrator).
type commissionerReachParticipant interface {
	AttachCommissionerReach(r jfadef.CommissionerReach)
}
