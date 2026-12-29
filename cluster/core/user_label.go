// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// DefaultUserLabelMaxLabels is the LabelList length a UserLabel server
// accepts when its config names none: matter.js UserLabelServer.State
// maxLabels = 255 (packages/node/src/behaviors/user-label/
// UserLabelServer.ts:39); the specification asks for at least 4 (:37).
const DefaultUserLabelMaxLabels = 255

// ErrUserLabelConfig rejects a UserLabel configuration whose initial
// labels exceed MaxLabels.
var ErrUserLabelConfig = errors.New("core: UserLabel: labels exceed MaxLabels")

// UserLabelConfig carries the construction parameters of a UserLabel
// server.
type UserLabelConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Labels is the LabelList the server starts with — what the host
	// persisted from an earlier write.
	Labels []userlabeldef.LabelStruct
	// MaxLabels caps the LabelList length a write may set; 0 is
	// [DefaultUserLabelMaxLabels].
	MaxLabels int
	// OnWrite, when set, is handed every LabelList a controller wrote
	// that passed the checks, before it is stored — the host persists it
	// here. An error refuses the write (FAILURE, or the status the error
	// carries) and leaves LabelList as it was.
	OnWrite func(ctx context.Context, labels []userlabeldef.LabelStruct) error
}

// NewUserLabel builds a UserLabel (0x0041) server on the generated
// definition (cluster/spec/userlabel, ADR 0013).
//
// Mirrors matter.js packages/node/src/behaviors/user-label/
// UserLabelServer.ts: a LabelList longer than maxLabels is refused with
// RESOURCE_EXHAUSTED (#validateLabelListLength, UserLabelServer.ts:24-31), checked as the
// labelList$Changing reaction (UserLabelServer.ts:21) — after the value decoded against
// the attribute's schema, so a label or value longer than 16 characters
// is CONSTRAINT_ERROR first, as connectedhomeip answers it too
// (src/app/clusters/user-label-server/UserLabelCluster.cpp IsValidLabelEntry
// UserLabelCluster.cpp:47-51, UserLabelCluster.cpp:70, UserLabelCluster.cpp:84 at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9). A list-append write reaches
// the server as the whole list with the entry appended
// (endpoint.appendListValue), so the cap holds for it too, the status
// chip answers an append beyond its capacity with (UserLabelCluster.cpp:87-91).
func NewUserLabel(cfg UserLabelConfig) (*specserver.Server, error) {
	if err := versiondef.Check(cfg.Version, "core.UserLabelConfig"); err != nil {
		return nil, err
	}
	limit := cfg.MaxLabels
	if limit <= 0 {
		limit = DefaultUserLabelMaxLabels
	}
	if len(cfg.Labels) > limit {
		return nil, fmt.Errorf("%w: %d labels, at most %d", ErrUserLabelConfig, len(cfg.Labels), limit)
	}
	srv, err := specserver.New(userlabeldef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Sink: userLabelSink{limit: limit, onWrite: cfg.OnWrite},
		Initial: map[datatype.AttributeID]any{
			userlabeldef.AttrLabelList: spec.List[userlabeldef.LabelStruct](slices.Clone(cfg.Labels)),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: UserLabel: %w", err)
	}
	return srv, nil
}

// userLabelSink applies the maxLabels rule and hands the accepted list to
// the host.
type userLabelSink struct {
	limit   int
	onWrite func(ctx context.Context, labels []userlabeldef.LabelStruct) error
}

// MatterWriteAttribute implements [specserver.Sink].
func (s userLabelSink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	// The bridge decodes a LabelList write into the generated list type
	// (bridge/attribute_value_reader.go), the type the server reads back
	// and encodes; any other shape would be stored unencodable.
	labels, ok := value.(spec.List[userlabeldef.LabelStruct])
	if !ok {
		return spec.Errorf(contract.StatusConstraintError, "UserLabel: LabelList %T is not a list of LabelStruct", value)
	}
	if len(labels) > s.limit {
		// matter.js UserLabelServer.ts:25-30.
		return spec.Errorf(contract.StatusResourceExhausted, "UserLabel: a LabelList of %d labels, this node keeps %d", len(labels), s.limit)
	}
	if s.onWrite != nil {
		if err := s.onWrite(ctx, slices.Clone(labels)); err != nil {
			return fmt.Errorf("core: UserLabel: %w", err)
		}
	}
	return nil
}
