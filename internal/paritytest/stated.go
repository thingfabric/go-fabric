// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// stated says what a change leaves out of an attribute's values.
type stated uint8

const (
	// noValue: the change has no entry for the attribute.
	noValue stated = iota + 1
	// noOld: the entry has the new value alone, though the attribute was read
	// before.
	noOld
	// otherForm: the entry has the values in another Go type than a read
	// answers.
	otherForm
)

// notYet is the reason of a server that tells its changes by the id-only
// forms of cluster.AttributeChanges.
const notYet = "the server does not state its values yet"

// withSource is the reason of a server whose generated runtime has a Source.
const withSource = "the server has a specserver.Source, which may have answered the attribute until now, so the runtime states no old value"

// notStated are the attributes of a server, by its type as %T prints it, that
// a change of a host set does not state in full, with the reason.
// [SetIsOneCommit] holds the entries both ways: an attribute that is listed
// and stated fails too.
var notStated = map[string]map[datatype.AttributeID]struct {
	what   stated
	reason string
}{
	"*camera.Chime":                    {0x0001: {noOld, withSource}, 0x0002: {noOld, withSource}},
	"*closure.ControlServer":           {0x0001: {noValue, notYet}, 0x0002: {noValue, notYet}},
	"*closure.DimensionServer":         {0x0005: {noValue, notYet}, 0x0006: {noValue, notYet}},
	"*core.Binding":                    {0x0000: {noValue, notYet}},
	"*cover.WindowCoveringServer":      {0x000B: {noValue, notYet}, 0x000E: {noValue, notYet}},
	"*energy.CommodityTariffServer":    {0x0003: {otherForm, commodityForm}, 0x0004: {otherForm, commodityForm}, 0x0005: {otherForm, commodityForm}, 0x000D: {otherForm, commodityForm}, 0x000E: {otherForm, commodityForm}, 0x000F: {otherForm, commodityForm}, 0x0010: {otherForm, commodityForm}},
	"*energy.GridConditionsServer":     {0x0002: {otherForm, commodityForm}},
	"*levelcontrol.Server":             {0x0000: {noValue, notYet}, 0x0011: {noValue, notYet}, 0x4000: {noValue, notYet}},
	"*light.ColorControlServer":        {0x0003: {noValue, notYet}, 0x000F: {noValue, notYet}},
	"*modebase.Server":                 {0x0001: {noValue, notYet}},
	"*opstate.Server":                  {0x0000: {noValue, notYet}, 0x0001: {noValue, notYet}, 0x0002: {noValue, notYet}, 0x0004: {noValue, notYet}, 0x0005: {noValue, notYet}},
	"*sensing.AmbientContext":          {0x0008: {noValue, "SimultaneousDetectionLimit is the Source's, reported with MarkChanged"}, 0x0009: {noOld, withSource}},
	"*sensing.Occupancy":               {0x0000: {noOld, withSource}, 0x0003: {noOld, withSource}},
	"*servicearea.Server":              {0x0002: {noValue, notYet}, 0x0003: {noValue, notYet}, 0x0004: {noValue, notYet}},
	"*switchserver.Server":             {0x0001: {noValue, "CurrentPosition is the Source's, reported with MarkChanged"}},
	"*thermo.TemperatureControlServer": {0x0000: {noValue, notYet}},
	"*thermo.ThermostatServer":         {0x0012: {noValue, notYet}, 0x001C: {noValue, notYet}, 0x004E: {noValue, notYet}, 0x0050: {noValue, notYet}},
}

// commodityForm is the reason of the commodity servers.
const commodityForm = "the server stores the plain slice and its MatterRead answers a spec.List of it (cluster/energy commodityRead)"

// checkStated holds the values c, the change of one host set, states to
// [contract.Change].Values and to notStated. before are the values a local
// actor read before the set, had which of them it could read. Nothing but the
// set changes srv meanwhile, so a value captured with the store equals the
// read made here, on the goroutine of the set.
func checkStated(ctx context.Context, tb testing.TB, name string, srv OneCommitSetter, c contract.Change, before map[datatype.AttributeID]any, had map[datatype.AttributeID]bool) {
	tb.Helper()
	for i, v := range c.Values {
		if i > 0 && c.Values[i-1].ID >= v.ID || !slices.Contains(c.Attributes, v.ID) {
			tb.Errorf("%s: the change of %04X states 0x%04X as its value %d: want attributes of the change, ascending", name, c.Attributes, v.ID, i)
		}
	}
	ctx = contract.WithSubject(ctx, contract.InternalSubject())
	for _, id := range slices.Sorted(maps.Keys(before)) {
		if !slices.Contains(c.Attributes, id) {
			continue // reported by the caller
		}
		var is stated
		now, _ := srv.MatterRead(ctx, id)
		v, ok := c.Value(id)
		old, hasOld := c.Old(id)
		switch {
		case !ok:
			is = noValue
		case !reflect.DeepEqual(v, now) || hasOld && !reflect.DeepEqual(old, before[id]):
			is = otherForm
		case had[id] && !hasOld:
			is = noOld
		}
		listed := notStated[name][id]
		switch is {
		case listed.what:
		case 0:
			tb.Errorf("%s: the change states 0x%04X in full: remove it from notStated (internal/paritytest/stated.go)", name, id)
		case noValue:
			tb.Errorf("%s: the change of 0x%04X states no value; capture it where it is stored (cluster.AttributeChanges)", name, id)
		case noOld:
			tb.Errorf("%s: the change states 0x%04X without the value it replaced, %#v", name, id, before[id])
		default:
			tb.Errorf("%s: the change states 0x%04X from %#v to %#v; a read answered %#v before and answers %#v", name, id, old, v, before[id], now)
		}
	}
}
