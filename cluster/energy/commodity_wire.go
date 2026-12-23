// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"thingfabric.dev/go-fabric/cluster/spec"

	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"

	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"

	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
)

// commodityWireValue is what the four commodity servers' MatterRead hands
// the bridge for a stored value: a list attribute of structs as its
// generated [spec.List], which encodes itself as a TLV array. The servers
// keep plain slices internally (their validation and derivation compare
// and index them), but a plain slice carries no EncodeTLV, and the
// bridge's attribute writer wrote such a value as null (bridge/reply.go
// defaultAttributeValueWriter, the default arm after
// encodeApplicationValue) until its Encodable-slice rule (issue #388
// G-N4). That is how TC-SETRF-2.2 step 4, TC-SETRF-2.3,
// TC-SETRF-3.1 step 27 and TC-COMMTR-3.1 step 6 saw Null for a list the
// test event trigger had set (CI run 38114710064). The other servers
// return spec.List the same way (cluster/servicearea, cluster/core
// actions). A nil slice stays the attribute's null; any other value is
// returned as it is.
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

// commodityRead is a commodity server's MatterRead over its generated
// server's read.
func commodityRead(v any, ok bool) (any, bool) {
	if !ok {
		return v, ok
	}
	return commodityWireValue(v), true
}
