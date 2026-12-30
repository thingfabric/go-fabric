// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"log/slog"
	"strings"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// What OperationalCredentials answers, in the generated types: the entries of
// NOCs and Fabrics, and the NOCResponse of the NOC commands. A field the
// store holds empty is absent, or null where the definition has it always.
//
// A refusal of a NOC command says why in DebugText, for
// whoever reads the commissioner's log; what a store or a keystore says of
// its own failure is the node's and goes to the node's log.

// nocEntry is the NOCs entry of the fabric f with the identity id.
func nocEntry(f *store.FabricRecord, id store.IdentityRecord) opcredsdef.NOCStruct {
	e := opcredsdef.NOCStruct{Noc: id.NOC, Icac: spec.NullOf[[]byte](), Vvsc: presentOctets(f.VVSC), FabricIndex: f.FabricIndex}
	if len(id.ICAC) > 0 {
		e.Icac = spec.ValueOf(id.ICAC)
	}
	return e
}

// fabricEntry is the Fabrics entry of f.
func fabricEntry(f *store.FabricRecord) opcredsdef.FabricDescriptorStruct {
	return opcredsdef.FabricDescriptorStruct{
		RootPublicKey: f.RootPublicKey, VendorId: f.VendorID, FabricId: f.FabricID, NodeId: f.NodeID, Label: f.Label,
		VidVerificationStatement: presentOctets(f.VIDVerificationStatement), FabricIndex: f.FabricIndex,
	}
}

// presentOctets is the optional octet string b, absent when empty.
func presentOctets(b []byte) *[]byte {
	if len(b) == 0 {
		return nil
	}
	return &b
}

// acceptNOC is the success of a NOC command on fabric.
func acceptNOC(fabric datatype.FabricIndex) opcredsdef.NocResponse {
	return opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: &fabric}
}

// refuseNOC is the refusal of a NOC command with status, for the reason
// text names: a fact of the request or its certificates. A text the
// response cannot hold is cut where the command answers ([OperationalCredentials.fitted]).
func refuseNOC(status opcredsdef.NodeOperationalCertStatusEnum, text string) *opcredsdef.NocResponse {
	return &opcredsdef.NocResponse{StatusCode: status, DebugText: debugText(text)}
}

// failNOC is the refusal of a NOC command this node could not carry out:
// the controller learns the step, the log the failure err.
func (o *OperationalCredentials) failNOC(ctx context.Context, status opcredsdef.NodeOperationalCertStatusEnum, step string, err error) *opcredsdef.NocResponse {
	o.logger().WarnContext(ctx, "matter.opcreds.noc.failed", slog.String("step", step), slog.Any("err", err))
	return refuseNOC(status, step)
}

// fitted is a command's answer with a NOCResponse's DebugText cut to the
// length the definition of the server's version bounds it to.
func (o *OperationalCredentials) fitted(resp any) any {
	r, ok := resp.(opcredsdef.NocResponse)
	if p, isPointer := resp.(*opcredsdef.NocResponse); isPointer && p != nil {
		r, ok = *p, true
	}
	if ok && r.DebugText != nil {
		r.DebugText = debugText(cutText(*r.DebugText, o.debugTextMax))
		return r
	}
	return resp
}

// cutText is s as valid UTF-8 of at most limit bytes, cut between two
// characters.
func cutText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
