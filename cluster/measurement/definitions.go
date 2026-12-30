// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	flowdef "thingfabric.dev/go-fabric/cluster/spec/flowmeasurement"
	illdef "thingfabric.dev/go-fabric/cluster/spec/illuminancemeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	prsdef "thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement"
	rhdef "thingfabric.dev/go-fabric/cluster/spec/relativehumiditymeasurement"
	tmpdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// The servers' cluster identity is their generated definition
// (cluster/spec/<name>, ADR 0013): the FeatureMap and ClusterRevision they
// answer, the AttributeList and EventList, and the status a write
// answers. Each server here serves one fixed feature selection and one
// fixed set of optional attributes, so its definition is bound once. The
// projection of the host's readings onto the attributes' units stays in
// the servers.
var (
	// Tolerance (0x3, "O") is served as 0 by every single-value cluster.
	tempInst        = derived(tmpdef.Definition, specserver.Selection{Attributes: []datatype.AttributeID{tmpdef.AttrTolerance}})
	humidityInst    = derived(rhdef.Definition, specserver.Selection{Attributes: []datatype.AttributeID{rhdef.AttrTolerance}})
	illuminanceInst = derived(illdef.Definition, specserver.Selection{Attributes: []datatype.AttributeID{illdef.AttrTolerance}})
	pressureInst    = derived(prsdef.Definition, specserver.Selection{Attributes: []datatype.AttributeID{prsdef.AttrTolerance}})
	flowInst        = derived(flowdef.Definition, specserver.Selection{Attributes: []datatype.AttributeID{flowdef.AttrTolerance}})

	// BAT; BatPercentRemaining ("[BAT]") only with a percentage source.
	powerSourceInst      = derived(psdef.Definition, specserver.Selection{Features: pwrFeatureBAT})
	powerSourceFloatInst = derived(psdef.Definition, specserver.Selection{Features: pwrFeatureBAT, Attributes: []datatype.AttributeID{psdef.AttrBatPercentRemaining}})
	// WIRED: a mains-powered device's source (contract.PowerSourceSelection).
	powerSourceWiredInst = derived(psdef.Definition, specserver.Selection{Features: uint32(psdef.FeatureWired)})

	// NODE: the cluster's whole surface is its globals.
	powerTopologyInst = derived(ptdef.Definition, specserver.Selection{Features: powerTopologyFeatureNode})

	// ALTC with the optional Voltage and ActiveCurrent and the "[ALTC]"
	// Frequency, which read as null without a readings surface.
	electricalPowerInst = derived(epmdef.Definition, specserver.Selection{
		Features:   elPwrFeatureAltC,
		Attributes: []datatype.AttributeID{epmdef.AttrVoltage, epmdef.AttrActiveCurrent, epmdef.AttrFrequency},
	})

	// DIRC, a direct-current meter's (contract.ElectricalCurrentSource):
	// Voltage and ActiveCurrent; Frequency is "[ALTC]".
	electricalPowerInstDC = derived(epmdef.Definition, specserver.Selection{
		Features:   elPwrFeatureDirC,
		Attributes: []datatype.AttributeID{epmdef.AttrVoltage, epmdef.AttrActiveCurrent},
	})

	// IMPE | CUME: Accuracy and CumulativeEnergyImported.
	electricalEnergyInst = derived(eemdef.Definition, specserver.Selection{Features: elEnFeatureIMPE | elEnFeatureCUME})
)

// elements is a definition bound to a server's fixed selection, once per
// Matter version.
type elements = *versiondef.Derived[spec.Cluster, *specserver.Elements]

func derived(define func(*schema.VersionProfile) *spec.Cluster, opts specserver.Selection) elements {
	return versiondef.Derive(define, func(def *spec.Cluster) (*specserver.Elements, error) {
		inst, err := specserver.NewElements(def, opts)
		if err != nil {
			return nil, fmt.Errorf("measurement: %w", err)
		}
		return inst, nil
	})
}

// writeRefusal is what MatterWrite answers: the definition's status — a
// served attribute is read-only, so UNSUPPORTED_WRITE, any other
// UNSUPPORTED_ATTRIBUTE (matter.js AttributeWriteResponse) — which still
// matches errReadOnly.
type writeRefusal struct{ err error }

func (e writeRefusal) Error() string   { return e.err.Error() }
func (e writeRefusal) Unwrap() []error { return []error{e.err, errReadOnly} }

// refuseWrite answers a write to a measurement cluster. Every attribute
// these servers serve carries access "R V", so the definition refuses
// every write.
func refuseWrite(inst *specserver.Elements, attrID datatype.AttributeID, value any) error {
	if _, err := inst.ValidateWrite(attrID, value, nil); err != nil {
		return writeRefusal{err}
	}
	return errReadOnly
}
