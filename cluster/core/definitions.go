// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// mustInstance binds a generated definition (cluster/spec/<name>, ADR
// 0013) to the fixed selection a server of this package serves. The
// selections are constants of the package, so an error is a programming
// error its tests catch at init.
func mustInstance(def *spec.Cluster, opts specserver.Selection) *specserver.Elements {
	inst, err := specserver.NewElements(def, opts)
	if err != nil {
		panic(fmt.Sprintf("core: %v", err))
	}
	return inst
}

// describeWithGlobals is the description of a fabric-filtering server that
// answers the global attributes itself ([readGlobal]): the definition's, with
// the global attributes after the served ones and reportable as what changes.
func describeWithGlobals(inst *specserver.Elements, reportable ...datatype.AttributeID) contract.ClusterDescription {
	d := inst.MatterDescribe()
	d.Attributes = slices.Concat(d.Attributes, []datatype.AttributeID{
		spec.AttrFeatureMap, spec.AttrClusterRevision,
		spec.AttrGeneratedCommandList, spec.AttrAcceptedCommandList, spec.AttrAttributeList,
	})
	d.FilteredRead = true
	d.Reportable = reportable
	return d
}

// readGlobal answers the global attributes of a server described by d.
func readGlobal(inst *specserver.Elements, d contract.ClusterDescription, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrGeneratedCommandList:
		return slices.Clone(d.GeneratedCommands), true
	case spec.AttrAcceptedCommandList:
		return slices.Clone(d.AcceptedCommands), true
	case spec.AttrAttributeList:
		return slices.Clone(d.Attributes), true
	}
	return inst.ReadGlobal(attrID)
}

// refusedWrite is a write the definition refuses (status: UNSUPPORTED_WRITE
// for a served read-only attribute, UNSUPPORTED_ATTRIBUTE otherwise, as
// matter.js answers them,
// packages/protocol/src/action/server/AttributeWriteResponse.ts:234-241 at
// 2fc8945be) with the server's own sentinel wrapped. A refusal the definition
// does not judge (no status) is the server's "read-only": UNSUPPORTED_WRITE,
// never FAILURE.
func refusedWrite(sentinel, status error) error {
	code := contract.StatusUnsupportedWrite
	if sce, ok := errors.AsType[im.StatusCodeError](status); ok {
		code = sce.MatterStatusCode()
	}
	if status == nil {
		return spec.Errorf(code, "%w", sentinel)
	}
	return spec.Errorf(code, "%w: %w", sentinel, status)
}

// wrongWrittenType is the refusal of an attribute write whose value is of
// another Go type than the attribute's: INVALID_DATA_TYPE for the path, the status
// of the DatatypeError matter.js's state validation throws
// (packages/protocol/src/action/errors.ts:55-72 at 2fc8945be). Only a host can
// write one: a controller's value of another TLV type does not reach the server.
func wrongWrittenType(attribute, want string, value any) error {
	return spec.Errorf(contract.StatusInvalidDataType, "core: %s write expected %s, got %T", attribute, want, value)
}
