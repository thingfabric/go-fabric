// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

// The OperationalCredentials surface the registry uses: the generated
// definition's ids and payloads (cluster/spec/operationalcredentials, ADR
// 0013), but for the entries of the Fabrics list, fabricDescriptor.

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// OperationalCredentials ids, the generated definition's.
const (
	opCredsCluster                = operationalcredentials.ClusterID
	opCredsAttrFabrics            = operationalcredentials.AttrFabrics
	opCredsAttrCurrentFabricIndex = operationalcredentials.AttrCurrentFabricIndex
	opCredsCmdNOCResponse         = operationalcredentials.CmdNocResponse
)

// fabricDescriptor is one FabricDescriptorStruct of the peer's Fabrics, read
// without the lengths and the range the generated struct asks for. That one
// would refuse an entry that breaks one of them, and the entry would be
// missing where the registry looks for another administrator of the peer or
// for its own fabric.
type fabricDescriptor struct {
	RootPublicKey []byte
	VendorID      datatype.VendorID
	FabricID      datatype.FabricID
	NodeID        datatype.NodeID
	Label         string
	FabricIndex   datatype.FabricIndex
}

func decodeFabricDescriptor(n spec.Node) (fabricDescriptor, error) {
	var f fabricDescriptor
	err := spec.DecodeFields(n, "FabricDescriptorStruct",
		spec.Bind(1, "RootPublicKey", true, &f.RootPublicKey, spec.DecodeBytes),
		spec.Bind(2, "VendorId", true, &f.VendorID, spec.DecodeUint[datatype.VendorID](16)),
		spec.Bind(3, "FabricId", true, &f.FabricID, spec.DecodeUint[datatype.FabricID](64)),
		spec.Bind(4, "NodeId", true, &f.NodeID, spec.DecodeUint[datatype.NodeID](64)),
		spec.Bind(5, "Label", true, &f.Label, spec.DecodeString),
		spec.Bind(0xFE, "FabricIndex", false, &f.FabricIndex, spec.DecodeUint[datatype.FabricIndex](8)))
	return f, err
}

// opCreds is the image's OperationalCredentials cluster on endpoint 0,
// nil when the image has none — matter.js
// node.behaviors.has(OperationalCredentialsClient).
func (n *Node) opCreds() *Cluster {
	root := n.Endpoint(0)
	if root == nil {
		return nil
	}
	return root.Cluster(opCredsCluster)
}

// backfillFabricIndexOnPeer recovers a commissioned node's missing
// FabricIndexOnPeer from the image's CurrentFabricIndex — a node stored
// before the field existed, or one whose field was cleared. It runs when
// the node is loaded and after each report, until the field is filled.
// Mirrors matter.js CommissioningClient.#backfillFabricIndexOnPeer and its
// currentFabricIndex$Changed reaction
// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts:698-723
// at effbe2151).
func (n *Node) backfillFabricIndexOnPeer() {
	n.mu.RLock()
	missing := n.record.PeerAddress != nil && n.record.FabricIndexOnPeer == 0 && !n.erased
	n.mu.RUnlock()
	if !missing {
		return
	}
	idx := currentFabricIndex(n.opCreds())
	if idx == 0 {
		return
	}
	n.warnUnsaved(n.updateRecord(context.Background(), func(r *Record) {
		if r.PeerAddress != nil && r.FabricIndexOnPeer == 0 {
			r.FabricIndexOnPeer = idx
		}
	}))
}

// currentFabricIndex is the image's CurrentFabricIndex, 0 when absent.
func currentFabricIndex(c *Cluster) datatype.FabricIndex {
	if c == nil {
		return 0
	}
	v, ok := c.Value(opCredsAttrCurrentFabricIndex)
	if !ok {
		return 0
	}
	idx, err := decodeFabricIndex(v)
	if err != nil {
		return 0
	}
	return idx
}

func decodeFabricIndex(v spec.Node) (datatype.FabricIndex, error) {
	return spec.DecodeUint[datatype.FabricIndex](8)(v)
}

// peerFabrics is the image's Fabrics; an entry that does not decode is
// skipped.
func peerFabrics(c *Cluster) []fabricDescriptor {
	if c == nil {
		return nil
	}
	v, ok := c.Value(opCredsAttrFabrics)
	if !ok || v.El.Type != tlv.TypeArray {
		return nil
	}
	out := make([]fabricDescriptor, 0, len(v.Children))
	for _, e := range v.Children {
		if f, err := decodeFabricDescriptor(e); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// sameFabric is FabricManager.forDescriptor's match (D5 of brief AL): the
// root public key and the fabric id.
func sameFabric(rootPublicKey []byte, fabricID datatype.FabricID, f fabricDescriptor) bool {
	return f.FabricID == fabricID && bytes.Equal(f.RootPublicKey, rootPublicKey)
}

// errNoNOCResponse: the command was answered without a NocResponse.
var errNoNOCResponse = errors.New("client: no NocResponse")

func nocResponseOf(res Result) (operationalcredentials.NocResponse, error) {
	if !res.HasFields || res.Command != opCredsCmdNOCResponse {
		return operationalcredentials.NocResponse{}, errNoNOCResponse
	}
	r, err := spec.DecodeStruct[operationalcredentials.NocResponse](res.Fields)
	if err != nil {
		return r, fmt.Errorf("client: NocResponse: %w", err)
	}
	return r, nil
}
