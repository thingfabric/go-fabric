// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package filter_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/filter"
	carbon "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestTypedSetRefusalsAndFixedValues: an attribute the server does not
// serve is refused, and the configured DegradationDirection is accepted as
// its own value.
func TestTypedSetRefusalsAndFixedValues(t *testing.T) {
	t.Parallel()
	srv := full(t, &host{})
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	s := wrapseam.Wrap[hepa.Server](srv)
	own := s.Get(context.Background()).DegradationDirection
	if err := s.Set(context.Background(), hepa.Patch{DegradationDirection: &own}); err != nil {
		t.Errorf("the configured DegradationDirection itself: %v", err)
	}
	list := s.Get(context.Background()).ReplacementProductList
	if len(list) == 0 {
		t.Fatal("no ReplacementProductList configured")
	}
	if err := s.Set(context.Background(), hepa.Patch{ReplacementProductList: &list}); err != nil {
		t.Errorf("the configured ReplacementProductList itself: %v", err)
	}
}

// TestTypedChangeIndicationNeedsItsFeature: Warning is a ChangeIndication
// of the WRN feature; without it the host's Set of Warning is refused.
func TestTypedChangeIndicationNeedsItsFeature(t *testing.T) {
	t.Parallel()
	srv, err := filter.NewHepaFilterMonitoring(filter.Config{Version: versiontest.Profile(), DegradationDirection: hepa.DegradationDirectionDown})
	if err != nil {
		t.Fatal(err)
	}
	if err := wrapseam.Wrap[hepa.Server](srv).Set(context.Background(), hepa.Patch{ChangeIndication: ptrOf(hepa.ChangeIndicationWarning)}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("Warning without WRN: %v", err)
	}
}

// TestTypedReplacementProductList: the configured list is the
// configuration's in every form it arrives in — the stored list, either
// cluster's generated entries — and any other list is refused.
func TestTypedReplacementProductList(t *testing.T) {
	t.Parallel()
	srv := full(t, &host{})
	stored, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrReplacementProductList)
	if err := srv.SetAttributes(context.Background(), specbase.Values{hepa.AttrReplacementProductList: stored}); err != nil {
		t.Errorf("the stored list: %v", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{hepa.AttrReplacementProductList: slices.Clone(products)}); err != nil {
		t.Errorf("the stored list as a plain slice: %v", err)
	}
	other := []hepa.ReplacementProductStruct{{ProductIdentifierType: hepa.ProductIdentifierTypeUpc, ProductIdentifierValue: "000000000000"}}
	if err := wrapseam.Wrap[hepa.Server](srv).Set(context.Background(), hepa.Patch{ReplacementProductList: &other}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("another list: %v", err)
	}

	carbonSrv, err := filter.NewActivatedCarbonFilterMonitoring(filter.Config{
		Version:              versiontest.Profile(),
		Features:             hepa.FeatureReplacementProductList,
		DegradationDirection: hepa.DegradationDirectionDown, ReplacementProducts: products,
	})
	if err != nil {
		t.Fatal(err)
	}
	same := make([]carbon.ReplacementProductStruct, len(products))
	for i, p := range products {
		same[i] = carbon.ReplacementProductStruct{ProductIdentifierType: carbon.ProductIdentifierTypeEnum(p.ProductIdentifierType), ProductIdentifierValue: p.ProductIdentifierValue}
	}
	if err := wrapseam.Wrap[carbon.Server](carbonSrv).Set(context.Background(), carbon.Patch{ReplacementProductList: &same}); err != nil {
		t.Errorf("ActivatedCarbon's own list: %v", err)
	}
	// The plain slice a host's untyped Set hands over is the same list.
	if err := carbonSrv.SetAttributes(context.Background(), specbase.Values{carbon.AttrReplacementProductList: same}); err != nil {
		t.Errorf("ActivatedCarbon's own list as a plain slice: %v", err)
	}
}

// TestTypedReplacementProductListOfAnotherForm: a list the definition
// accepts in a form the server does not compare (untyped entries) is
// refused as not the configuration's rather than stored.
func TestTypedReplacementProductListOfAnotherForm(t *testing.T) {
	t.Parallel()
	srv := full(t, &host{})
	untyped := []any{products[0], products[1]}
	if err := srv.SetAttributes(context.Background(), specbase.Values{hepa.AttrReplacementProductList: untyped}); err == nil {
		t.Error("an untyped list was taken as the configured one")
	}
}
