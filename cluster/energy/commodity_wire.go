// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"

	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"

	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"

	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
)

// commodityWireValue is the form the four commodity servers store a value in: a
// list attribute of structs as its generated [spec.List], which encodes itself as
// a TLV array. Their validation and derivation compute with plain slices
// ([listOf]). A nil slice is the attribute's null; any other value is returned as
// it is.
func commodityWireValue(v any) any {
	switch l := v.(type) {
	case []ct.DayEntryStruct:
		return wireList(l)
	case []ct.DayPatternStruct:
		return wireList(l)
	case []ct.TariffComponentStruct:
		return wireList(l)
	case []ct.TariffPeriodStruct:
		return wireList(l)
	case []ct.DayStruct:
		return wireList(l)
	case []ct.CalendarPeriodStruct:
		return wireList(l)
	case []commtr.MeteredQuantityStruct:
		return wireList(l)
	case []cp.CommodityPriceStruct:
		return wireList(l)
	case []egc.ElectricalGridConditionsStruct:
		return wireList(l)
	}
	return v
}

// wireList is l as a [spec.List]; nil for a nil l.
func wireList[T spec.Encodable](l []T) any {
	if l == nil {
		return nil
	}
	return spec.List[T](l)
}

// setStoredForm gives a server the form its values are stored in
// ([changetx.StoredForm]), also for a host that sets a plain slice on the embedded
// Server.
var setStoredForm = changetx.StoredForm.(func(*specserver.Server, func(value any) any)) //nolint:errcheck,forcetypeassert // a seam of the wrong type is a build defect: it panics at initialisation, by design

// wireValues are values in the form the servers store them in
// ([commodityWireValue]), so that a change states what a read answers.
func wireValues(values map[datatype.AttributeID]any) attrs {
	stored := make(attrs, len(values))
	for id, v := range values {
		stored[id] = commodityWireValue(v)
	}
	return stored
}
