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
)

// The NOCResponse of the NOC commands. A refusal says why in DebugText, for
// whoever reads the commissioner's log; what a store or a keystore says of
// its own failure is the node's and goes to the node's log.

// nocDebugTextMax is the length the definition bounds DebugText to, in
// bytes.
var nocDebugTextMax = func() int {
	for _, f := range opcredsdef.Definition.Command(opcredsdef.CmdNocResponse, spec.Response).Fields {
		if f.Name == "DebugText" {
			return int(f.Constraint.Max.Int)
		}
	}
	panic("core: NOCResponse has no DebugText")
}()

// acceptNOC is the success of a NOC command on fabric.
func acceptNOC(fabric datatype.FabricIndex) NOCResponse {
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: fabric}
}

// refuseNOC is the refusal of a NOC command with status, for the reason
// text names: a fact of the request or its certificates. A text the
// response cannot hold is cut.
func refuseNOC(status opcredsdef.NodeOperationalCertStatusEnum, text string) *NOCResponse {
	return &NOCResponse{StatusCode: status, DebugText: cutText(text, nocDebugTextMax)}
}

// failNOC is the refusal of a NOC command this node could not carry out:
// the controller learns the step, the log the failure err.
func (o *OperationalCredentials) failNOC(ctx context.Context, status opcredsdef.NodeOperationalCertStatusEnum, step string, err error) *NOCResponse {
	o.logger().WarnContext(ctx, "matter.opcreds.noc.failed", slog.String("step", step), slog.Any("err", err))
	return refuseNOC(status, step)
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
