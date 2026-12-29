// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// AppBasicState is the ApplicationBasic attribute state
// (application-basic.element.ts:20-44). The optional VendorName, VendorId
// and ProductId are served when the configuration lists them.
// Application and AllowedVendorList are mandatory and have no default: nil
// refuses construction ([ErrMissingState]).
type AppBasicState struct {
	VendorName         string
	VendorID           datatype.VendorID
	ApplicationName    string
	ProductID          uint16
	Application        *basicdef.ApplicationStruct
	Status             basicdef.ApplicationStatusEnum
	ApplicationVersion string
	AllowedVendorList  []datatype.VendorID
}

func (st AppBasicState) values() map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		basicdef.AttrVendorName:         st.VendorName,
		basicdef.AttrVendorId:           st.VendorID,
		basicdef.AttrApplicationName:    st.ApplicationName,
		basicdef.AttrProductId:          st.ProductID,
		basicdef.AttrApplication:        structOr(st.Application),
		basicdef.AttrStatus:             st.Status,
		basicdef.AttrApplicationVersion: st.ApplicationVersion,
		basicdef.AttrAllowedVendorList:  uintsOr(st.AllowedVendorList),
	}
}

// clone is a deep copy of st: the generated ApplicationStruct holds two
// values and has no Clone, so a copy of it shares nothing; a snapshot that
// gives it a list fails appBasicClone's CheckClone guard.
func (st AppBasicState) clone() AppBasicState {
	if st.Application != nil {
		a := *st.Application
		st.Application = &a
	}
	st.AllowedVendorList = slices.Clone(st.AllowedVendorList)
	return st
}

// AppBasicConfig carries the construction parameters of an
// ApplicationBasic server. The cluster has no commands: its state is the
// host's, set with SetAttributes (the content app's Status as it starts, hides
// and stops).
type AppBasicConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Attributes lists the optional attributes served: AttrVendorName,
	// AttrVendorId, AttrProductId.
	Attributes []datatype.AttributeID
	// Initial is the state the server starts with.
	Initial AppBasicState
}

// AppBasicServer is an ApplicationBasic (0x050D) server.
type AppBasicServer struct {
	*specserver.Server
	stateful[AppBasicState]
}

// NewAppBasic builds an ApplicationBasic server.
func NewAppBasic(cfg AppBasicConfig) (*AppBasicServer, error) {
	if err := versiondef.Check(cfg.Version, "media.AppBasicConfig"); err != nil {
		return nil, err
	}
	srv, err := specserver.New(basicdef.Definition(cfg.Version), specserver.Selection{Attributes: cfg.Attributes},
		specserver.Config{})
	if err != nil {
		return nil, fmt.Errorf("media: ApplicationBasic: %w", err)
	}
	s := &AppBasicServer{Server: srv}
	if err := s.init(srv, cfg.Initial, AppBasicState.values, AppBasicState.clone, readAppBasic); err != nil {
		return nil, fmt.Errorf("media: ApplicationBasic: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// readAppBasic is the AppBasicState the store holds: its generated State
// converted field by field ([spec.Convert]; VendorID is VendorId, the
// Application the struct it points to), read under ctx.
func readAppBasic(ctx context.Context, srv *specserver.Server) AppBasicState {
	c, _ := spec.Convert(specserver.StateOf[basicdef.State](ctx, srv), reflect.TypeFor[AppBasicState]())
	st, _ := c.Interface().(AppBasicState)
	return st
}
