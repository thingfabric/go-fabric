// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"encoding/json"
	"slices"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"

	"thingfabric.dev/go-fabric/datatype"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// The tests here compare the clusters of parityCases and a list of
// device-type revisions with parity/schema.json, the snapshot of
// matter.js's model at the pinned commit: a cluster under the ID, the
// mandatory attributes, no attribute the model lacks.
//
// `make generate-matter-schema` regenerates the snapshot from a matter.js
// checkout; this file reads it through parity.SchemaJSON(). It is checked
// in, so the tests run offline.

type matterAttr struct {
	ID          uint32 `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Conformance string `json:"conformance"`
	Access      string `json:"access"`
	Constraint  string `json:"constraint"`
	Quality     string `json:"quality"`
}

type matterCluster struct {
	ID         uint32       `json:"id"`
	Name       string       `json:"name"`
	Revision   uint16       `json:"revision"`
	FeatureMap uint32       `json:"featureMap"`
	Attributes []matterAttr `json:"attributes"`
}

type matterDeviceType struct {
	ID       uint32 `json:"id"`
	Name     string `json:"name"`
	Revision uint16 `json:"revision"`
}

type matterSchema struct {
	DeviceTypes []matterDeviceType `json:"deviceTypes"`
	Clusters    []matterCluster    `json:"clusters"`
}

func loadMatterSchemaT(t *testing.T) *matterSchema {
	t.Helper()
	var s matterSchema
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal embedded parity/schema.json: %v", err)
	}
	if len(s.Clusters) == 0 || len(s.DeviceTypes) == 0 {
		t.Fatalf("parity/schema.json appears empty: %d clusters, %d deviceTypes",
			len(s.Clusters), len(s.DeviceTypes))
	}
	return &s
}

func clusterByID(s *matterSchema, id uint32) (matterCluster, bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c, true
		}
	}
	return matterCluster{}, false
}

// mandatoryAttrIDs returns the IDs of a cluster's attributes with
// conformance "M" or "P, M" (provisional, as ThreadNetworkDiagnostics'
// ExtAddress). A conformance bound to a revision ("Rev >= v6", as
// BasicInformation's ConfigurationVersion) is not among them.
// Global attributes (FeatureMap, ClusterRevision, AttributeList,
// AcceptedCommandList, GeneratedCommandList, EventList) are filtered;
// they ride on the global cluster contract and are checked separately.
func mandatoryAttrIDs(c matterCluster) []uint32 {
	out := make([]uint32, 0, len(c.Attributes))
	for _, a := range c.Attributes {
		if a.ID >= 0xFFF8 { // global attribute span
			continue
		}
		switch a.Conformance {
		case "M", "P, M":
			out = append(out, a.ID)
		}
	}
	slices.Sort(out)
	return out
}

// parityCase holds a cluster's in-tree constants: the ID its snapshot
// entry is looked up by, and the attributes compared with that entry.
// jsID is written from the same constant as codeClusterID, not from
// matter.js. The revision a server answers
// is read off the constructed server by node's
// TestServedClusterRevisionAndFeatureMap.
type parityCase struct {
	jsID             uint32
	codeClusterID    datatype.ClusterID
	codeAttrIDs      []datatype.AttributeID // attribute IDs implemented in MatterRead
	skipMandatoryIDs []uint32               // matter.js IDs we explicitly do not expose
	rationale        string
}

// parityCases lists system clusters of the root and the bridged endpoints,
// not every cluster the module serves. `codeAttrIDs` is written by hand
// from what each server's MatterRead answers; optional attributes may be
// missing from it.
func parityCases() []parityCase {
	return []parityCase{
		{
			jsID:          uint32(basicInfoClusterID), // 0x0028
			codeClusterID: basicInfoClusterID,
			codeAttrIDs: []datatype.AttributeID{
				basicInfoAttrDataModelRevision, basicInfoAttrVendorName, basicInfoAttrVendorID,
				basicInfoAttrProductName, basicInfoAttrProductID, basicInfoAttrNodeLabel,
				basicInfoAttrLocation, basicInfoAttrHardwareVersion, basicInfoAttrHardwareVersionStr,
				basicInfoAttrSoftwareVersion, basicInfoAttrSoftwareVersionStr,
				basicInfoAttrManufacturingDate, basicInfoAttrPartNumber, basicInfoAttrProductURL,
				basicInfoAttrProductLabel, basicInfoAttrSerialNumber,
				basicInfoAttrLocalConfigDisabled, basicInfoAttrReachable, basicInfoAttrUniqueID,
				basicInfoAttrCapabilityMinima, basicInfoAttrProductAppearance,
				basicInfoAttrSpecificationVersion, basicInfoAttrMaxPathsPerInvoke,
				basicInfoAttrConfigurationVersion,
			},
		},
		{
			jsID:          uint32(bridgedBasicInfoClusterID), // 0x0039
			codeClusterID: bridgedBasicInfoClusterID,
			// ConfigurationVersion (0x0018) is optional
			// (bridged-device-basic-information.element.ts:48, conformance
			// "[Rev >= v6]"); the server serves it once the host enabled it
			// (BridgedConfig.ConfigurationVersion).
			codeAttrIDs: []datatype.AttributeID{
				bdbidef.AttrVendorName, bdbidef.AttrVendorId,
				bdbidef.AttrProductName, bdbidef.AttrProductId,
				bridgedBasicInfoAttrNodeLabel,
				bdbidef.AttrHardwareVersion, bdbidef.AttrHardwareVersionString,
				bdbidef.AttrSoftwareVersion, bdbidef.AttrSoftwareVersionString,
				bdbidef.AttrManufacturingDate, bdbidef.AttrPartNumber,
				bdbidef.AttrProductUrl, bdbidef.AttrProductLabel,
				bdbidef.AttrSerialNumber, bridgedBasicInfoAttrReachable,
				bridgedBasicInfoAttrUniqueID, bridgedBasicInfoAttrConfigurationVersion,
			},
		},
		{
			jsID:          uint32(descriptorClusterID), // 0x001D
			codeClusterID: descriptorClusterID,
			codeAttrIDs: []datatype.AttributeID{
				descriptorAttrDeviceTypeList, descriptorAttrServerList,
				descriptorAttrClientList, descriptorAttrPartsList,
			},
			skipMandatoryIDs: []uint32{
				// TagList (0x04) has conformance TAGLIST: it is served
				// only on a Descriptor with that feature
				// (Descriptor.EnableTagList).
				0x04,
			},
			rationale: "Descriptor.TagList — served only with the TAGLIST feature.",
		},
		{
			jsID:          uint32(gencommClusterID), // 0x0030
			codeClusterID: gencommClusterID,
			codeAttrIDs: []datatype.AttributeID{
				gencommAttrBreadcrumb, gencommAttrBasicCommissioningInfo,
				gencommAttrRegulatoryConfig, gencommAttrLocationCapability,
				gencommAttrSupportsConcurrentConnection,
			},
		},
		{
			jsID:          uint32(opcredsClusterID), // 0x003E
			codeClusterID: opcredsClusterID,
			codeAttrIDs: []datatype.AttributeID{
				opcredsAttrNOCs, opcredsAttrFabrics, opcredsAttrSupportedFabrics,
				opcredsAttrCommissionedFabrics, opcredsAttrTrustedRootCertificates,
				opcredsAttrCurrentFabricIndex,
			},
		},
		{
			jsID:          uint32(acldef.ClusterID), // 0x001F
			codeClusterID: acldef.ClusterID,
			codeAttrIDs: []datatype.AttributeID{
				acldef.AttrAcl, acldef.AttrExtension,
				acldef.AttrSubjectsPerAccessControlEntry,
				acldef.AttrTargetsPerAccessControlEntry,
				acldef.AttrAccessControlEntriesPerFabric,
				acldef.AttrAuxiliaryAcl, // AUX, with Groupcast mounted
			},
		},
		{
			jsID:          uint32(GroupcastClusterID), // 0x0065
			codeClusterID: GroupcastClusterID,
			codeAttrIDs: []datatype.AttributeID{
				groupcastAttrMembership, groupcastAttrMaxMembershipCount, groupcastAttrMaxMcastAddrCount,
				groupcastAttrUsedMcastAddrCount, groupcastAttrFabricUnderTest,
			},
		},
		{
			jsID:          uint32(identifyClusterID), // 0x0003
			codeClusterID: identifyClusterID,
			codeAttrIDs: []datatype.AttributeID{
				identifyAttrTime, identifyAttrType,
			},
		},
		{
			jsID:          uint32(groupKeyMgmtClusterID), // 0x003F
			codeClusterID: groupKeyMgmtClusterID,
			codeAttrIDs: []datatype.AttributeID{
				groupKeyMgmtAttrGroupKeyMap, groupKeyMgmtAttrGroupTable,
				groupKeyMgmtAttrMaxGroupsPerFabric, groupKeyMgmtAttrMaxGroupKeysPerFabric,
			},
		},
		{
			jsID:          uint32(netcommClusterID), // 0x0031
			codeClusterID: netcommClusterID,
			// ScanMaxTimeSeconds (0x0002) and ConnectMaxTimeSeconds (0x0003) have
			// conformance "WI | TH": the Ethernet server leaves them out, the
			// Wi-Fi one serves them.
			codeAttrIDs: []datatype.AttributeID{
				netcommAttrMaxNetworks, netcommAttrNetworks,
				netcommAttrInterfaceEnabled,
				netcommAttrLastNetworkingStatus, netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue,
			},
		},
		{
			jsID:          uint32(gendiagClusterID), // 0x0033
			codeClusterID: gendiagClusterID,
			// TotalOperationalHours (0x0003), BootReason (0x0004) and fault
			// list attrs (0x0005–0x0007) are conformance "O" in matter.js HEAD;
			// only NetworkInterfaces, RebootCount, UpTime and
			// TestEventTriggersEnabled carry conformance "M".
			codeAttrIDs: []datatype.AttributeID{
				gendiagAttrNetworkInterfaces, gendiagAttrRebootCount,
				gendiagAttrUpTime, gendiagAttrTestEventTriggersEnabled,
			},
		},
		{
			// DiagnosticLogs (0x0032) has no cluster-specific attributes with
			// conformance "M" in matter.js HEAD — only commands. The cluster
			// exposes no readable attributes beyond the globals (FeatureMap +
			// ClusterRevision). Without codeAttrIDs the attribute tests skip
			// the case; its cluster ID is still looked up in the snapshot.
			jsID:             uint32(diaglogsClusterID), // 0x0032
			codeClusterID:    diaglogsClusterID,
			skipMandatoryIDs: []uint32{},
			rationale:        "DiagnosticLogs has no cluster-specific mandatory attributes; all are commands only.",
		},
		{
			jsID:          uint32(timeSyncClusterID), // 0x0038
			codeClusterID: timeSyncClusterID,
			// All other attrs (TimeSource, TrustedTimeSource, DefaultNtp, etc.)
			// are conformance "O", "TSC", "NTPC", "TZ" or "NTPS" — feature-conditional.
			codeAttrIDs: []datatype.AttributeID{
				timeSyncAttrUTCTime, timeSyncAttrGranularity,
			},
		},
		{
			jsID:          uint32(icddef.ClusterID), // 0x0046
			codeClusterID: icddef.ClusterID,
			// All other attrs (RegisteredClients, IcdCounter, etc.) are
			// conformance "CIP", "UAT", "LITS" or "desc" — conditional.
			codeAttrIDs: []datatype.AttributeID{
				0x0000, 0x0001, 0x0002, // IdleModeDuration, ActiveModeDuration, ActiveModeThreshold
			},
		},
		{
			jsID:          uint32(otaRequestorClusterID), // 0x002A — matter.js HEAD ota-software-update-requestor.element.ts:20
			codeClusterID: otaRequestorClusterID,
			codeAttrIDs: []datatype.AttributeID{
				otaRequestorAttrDefaultOTAProviders, otaRequestorAttrUpdatePossible,
				otaRequestorAttrUpdateState, otaRequestorAttrUpdateStateProgress,
			},
		},
		{
			jsID:          uint32(bindingClusterID), // 0x001E
			codeClusterID: bindingClusterID,
			codeAttrIDs: []datatype.AttributeID{
				bindingAttrBinding,
			},
		},
	}
}

// TestParityMatterJS_ClusterIDs asserts that the snapshot has a cluster
// under each ID of parityCases. It does not compare names: a subtest is
// named by the snapshot's. The revision is read off the constructed
// servers by node's TestServedClusterRevisionAndFeatureMap.
func TestParityMatterJS_ClusterIDs(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	for _, p := range parityCases() {
		js, ok := clusterByID(schema, p.jsID)
		if !ok {
			t.Errorf("matter-schema snapshot has no cluster 0x%04X — refresh the snapshot or remove the case", p.jsID)
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			if p.codeClusterID != datatype.ClusterID(p.jsID) {
				t.Errorf("code cluster ID 0x%04X != matter.js 0x%04X", p.codeClusterID, p.jsID)
			}
		})
	}
}

// TestParityMatterJS_MandatoryAttributeCoverage asserts that every
// matter.js-mandatory attribute (conformance "M" or "P, M") for a
// cluster is in the case's hand-written codeAttrIDs; no server is read.
func TestParityMatterJS_MandatoryAttributeCoverage(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	for _, p := range parityCases() {
		js, ok := clusterByID(schema, p.jsID)
		if !ok {
			continue // reported by TestParityMatterJS_ClusterIDs
		}
		// A case without codeAttrIDs has no attribute to check
		// (DiagnosticLogs).
		if len(p.codeAttrIDs) == 0 {
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			impl := make(map[uint32]bool, len(p.codeAttrIDs))
			for _, id := range p.codeAttrIDs {
				impl[uint32(id)] = true
			}
			skip := make(map[uint32]bool, len(p.skipMandatoryIDs))
			for _, id := range p.skipMandatoryIDs {
				skip[id] = true
			}
			missing := make([]uint32, 0)
			for _, id := range mandatoryAttrIDs(js) {
				if skip[id] || impl[id] {
					continue
				}
				missing = append(missing, id)
			}
			if len(missing) > 0 {
				names := make(map[uint32]string)
				for _, a := range js.Attributes {
					names[a.ID] = a.Name
				}
				for _, id := range missing {
					t.Errorf("missing mandatory attribute 0x%04X (%s) on cluster %s 0x%04X",
						id, names[id], js.Name, js.ID)
				}
				if p.rationale != "" {
					t.Logf("cluster %s rationale: %s", js.Name, p.rationale)
				}
			}
		})
	}
}

// TestParityMatterJS_NoSpuriousAttributes asserts that a case's
// hand-written codeAttrIDs hold no attribute ID that matter.js's
// MatterDefinition doesn't know about for the cluster; no server is read.
func TestParityMatterJS_NoSpuriousAttributes(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	for _, p := range parityCases() {
		js, ok := clusterByID(schema, p.jsID)
		if !ok || len(p.codeAttrIDs) == 0 {
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			known := make(map[datatype.AttributeID]bool, len(js.Attributes))
			for _, a := range js.Attributes {
				known[datatype.AttributeID(a.ID)] = true
			}
			for _, id := range p.codeAttrIDs {
				if id >= 0xFFF8 {
					continue // global attributes are universal
				}
				if !known[id] {
					t.Errorf("code exposes attr 0x%04X on cluster %s 0x%04X but matter.js does not define it",
						id, js.Name, js.ID)
				}
			}
		})
	}
}

// TestParityMatterJS_DeviceTypeRevisions holds a hand-written list of
// device-type revisions to the matter.js snapshot, so a regeneration that
// moves one is noticed. The module advertises the snapshot's revision
// itself (schema.DeviceTypeRevision, through deviceTypeRevision in
// endpoint/helpers.go and node/root.go).
func TestParityMatterJS_DeviceTypeRevisions(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	jsByID := make(map[uint32]matterDeviceType, len(schema.DeviceTypes))
	for _, dt := range schema.DeviceTypes {
		jsByID[dt.ID] = dt
	}
	cases := []struct {
		id       uint32
		name     string
		revision uint16
	}{
		// The root's type and the Aggregator's.
		{0x0016, "RootNode", 5},
		{0x000E, "Aggregator", 2},
		// Device types of bridged endpoints.
		{0x0013, "BridgedNode", 3},
		{0x0015, "ContactSensor", 2},
		{0x0043, "WaterLeakDetector", 2},
		{0x002C, "AirQualitySensor", 1},
		{0x0076, "SmokeCoAlarm", 2},
		{0x0106, "LightSensor", 4},
		{0x0107, "OccupancySensor", 4},
		{0x0302, "TemperatureSensor", 3},
		{0x0305, "PressureSensor", 3},
		{0x0307, "HumiditySensor", 3},
		{0x000F, "GenericSwitch", 3},
		{0x0100, "OnOffLight", 4},
		{0x0101, "DimmableLight", 4},
		{0x010A, "OnOffPlugInUnit", 5},
		{0x010C, "ColorTemperatureLight", 5},
		{0x010D, "ExtendedColorLight", 5},
		{0x0202, "WindowCovering", 7},
		{0x0301, "Thermostat", 7},
		{0x000A, "DoorLock", 4},
	}
	for _, c := range cases {
		js, ok := jsByID[c.id]
		if !ok {
			t.Errorf("matter.js schema has no device-type 0x%04X (%s)", c.id, c.name)
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			if c.revision != js.Revision {
				t.Errorf("code revision %d != matter.js %d for %s (0x%04X)", c.revision, js.Revision, js.Name, js.ID)
			}
		})
	}
}
