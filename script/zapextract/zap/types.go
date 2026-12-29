// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"fmt"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/parity/preview"
)

// typeNames maps the XML's name of a type to the snapshot's. A name that is
// neither here nor a data type of the cluster or of the snapshot's global ones
// is an error. An entry no element uses fails
// TestChipDataModelPreviewReproducible.
var typeNames = map[string]string{
	"amperage_ma":       "amperage-mA",
	"array":             "list",
	"attrib_id":         "attrib-id",
	"bitmap16":          "map16",
	"boolean":           "bool",
	"char_string":       "string",
	"cluster_id":        "cluster-id",
	"devtype_id":        "devtype-id",
	"double":            "double",
	"elapsed_s":         "elapsed-s",
	"endpoint_no":       "endpoint-no",
	"energy_mvah":       "energy-mVAh",
	"energy_mvarh":      "energy-mVARh",
	"energy_mwh":        "energy-mWh",
	"enum16":            "enum16",
	"enum8":             "enum8",
	"epoch_s":           "epoch-s",
	"epoch_us":          "epoch-us",
	"fabric_id":         "fabric-id",
	"fabric_idx":        "fabric-idx",
	"group_id":          "group-id",
	"int16s":            "int16",
	"int16u":            "uint16",
	"int24u":            "uint24",
	"int32s":            "int32",
	"int32u":            "uint32",
	"int64s":            "int64",
	"int64u":            "uint64",
	"int8s":             "int8",
	"int8u":             "uint8",
	"long_char_string":  "string",
	"long_octet_string": "octstr",
	"money":             "money",
	"node_id":           "node-id",
	"octet_string":      "octstr",
	"percent":           "percent",
	"percent100ths":     "percent100ths",
	"posix_ms":          "posix-ms",
	"power_mva":         "power-mVA",
	"power_mvar":        "power-mVAR",
	"power_mw":          "power-mW",
	"single":            "single",
	"status":            "status",
	"systime_ms":        "systime-ms",
	"systime_us":        "systime-us",
	"temperature":       "temperature",
	"vendor_id":         "vendor-id",
	"voltage_mv":        "voltage-mV",

	// Structs the snapshot has as global types under the specification's name.
	"CurrencyStruct":           "currency",
	"LocationDescriptorStruct": "locationdesc",
	"SemanticTagStruct":        "semtag",
}

// clusterTypes are the data types the XML of a cluster has under another name than
// the snapshot, as "<cluster>.<name>".
var clusterTypes = map[string]string{ //nolint:gosec // G101: names of types, no credentials
	"Channel.AdditionalInfoStruct":            "ContentLauncher.AdditionalInfoStruct",
	"ContentLauncher.CharacteristicEnum":      "MediaPlayback.CharacteristicEnum",
	"DoorLock.DlLockState":                    "LockStateEnum",
	"DoorLock.DlLockType":                     "LockTypeEnum",
	"DoorLock.DlStatus":                       "status",
	"DoorLock.DlCredentialRuleMask":           "CredentialRulesBitmap",
	"DoorLock.DaysMaskMap":                    "DaysMaskBitmap",
	"DoorLock.DlSupportedOperatingModes":      "OperatingModesBitmap",
	"DoorLock.DlDefaultConfigurationRegister": "ConfigurationRegisterBitmap",
	"DoorLock.DlLocalProgrammingFeatures":     "LocalProgrammingFeaturesBitmap",
	"WindowCovering.Type":                     "TypeEnum",
	"WindowCovering.EndProductType":           "EndProductTypeEnum",
	"WindowCovering.Mode":                     "ModeBitmap",
	"WindowCovering.ConfigStatus":             "ConfigStatusBitmap",
	"WindowCovering.OperationalStatus":        "OperationalStatusBitmap",
	"WindowCovering.SafetyStatus":             "SafetyStatusBitmap",
}

// typeName is the snapshot's name of a type the XML names in a cluster, or the
// XML's where the tables have none.
func typeName(cluster, name string) string {
	if n, ok := clusterTypes[cluster+"."+name]; ok {
		return n
	}
	if n, ok := typeNames[name]; ok {
		return n
	}
	return name
}

// enum16 is the one base type no value of the base has by itself: ModeBase's tags
// are enum16 in the XML and the cluster's ModeTag, of the primitive uint16, in the
// base.
var enum16 = preview.Value{Type: "enum16", Metatype: "enum", Primitive: "uint16"}

// typeOf resolves a type name to the snapshot's description of it.
func (x *extractor) typeOf(c *preview.Cluster, name string) (preview.Value, error) {
	known, ok := clusterTypes[c.Name+"."+name]
	if ok {
		x.usedTypes[c.Name+"."+name] = true
		name = known
	}
	if known, ok = typeNames[name]; ok {
		x.usedTypes[name] = true
		if known == enum16.Type {
			return enum16, nil
		}
		if v, ok := x.builtin[known]; ok {
			return v, nil
		}
		return preview.Value{}, fmt.Errorf("type %s: the base has no %s", name, known)
	}
	for _, d := range c.Datatypes {
		if canonical(d.Name) == canonical(name) {
			return preview.Value{Type: d.Name, Metatype: d.Metatype, Primitive: d.Primitive, Scope: "cluster"}, nil
		}
	}
	if v, ok := x.global[canonical(name)]; ok {
		return v, nil
	}
	return preview.Value{}, fmt.Errorf("type %q of %s is not mapped", name, c.Name)
}

// sameType reports whether the XML's type is the base's: the same, or the type
// the base's builds on (the XML writes "enum16" for a mode's tag and "int8u" for a
// fabric index).
func sameType(base *preview.Value, zap preview.Value) bool {
	if canonical(base.Type) == canonical(zap.Type) || base.Primitive == zap.Type {
		return true
	}
	return base.Metatype == "enum" && strings.HasPrefix(zap.Type, "enum") && base.Primitive == zap.Primitive
}

// unusedTypes are the entries of the tables no element needed.
func (x *extractor) unusedTypes() []string {
	var out []string
	for _, table := range []map[string]string{typeNames, clusterTypes} {
		for name := range table {
			if !x.usedTypes[name] {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}
