// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema_test

import (
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity"
)

// TestInvokeAccessSpotChecks pins a few rows of the generated command
// access tables by hand (TestFabricScopedInvokeMatchesSnapshot and
// TestInvokePrivilegeMatchesSnapshot hold the whole tables to
// parity/schema.json). The expectations are the effective access strings
// of the snapshot.
func TestInvokeAccessSpotChecks(t *testing.T) {
	t.Parallel()
	scoped := []struct {
		cluster datatype.ClusterID
		command datatype.CommandID
		want    bool
	}{
		{0x003E, 0x07, true},  // OperationalCredentials UpdateFabricLabel "F A"
		{0x003E, 0x0A, false}, // RemoveFabric "A", not fabric-scoped
		{0x0004, 0x00, true},  // Groups AddGroup "F M"
		{0x0062, 0x40, true},  // ScenesManagement CopyScene "F M"
		{0x0801, 0x00, true},  // TlsCertificateManagement ProvisionRootCertificate "F A"
		{0x0006, 0x00, false}, // OnOff Off — no fabric quality
		{0x9999, 0x00, false}, // an unknown cluster
	}
	for _, c := range scoped {
		if got := versiontest.Profile().IsFabricScopedInvoke(c.cluster, c.command); got != c.want {
			t.Errorf("IsFabricScopedInvoke(0x%04X, 0x%02X) = %v, want %v", c.cluster, c.command, got, c.want)
		}
	}
	privilege := []struct {
		cluster datatype.ClusterID
		command datatype.CommandID
		want    datatype.Privilege
	}{
		{0x003F, 0x00, datatype.PrivilegeAdminister}, // KeySetWrite "F A"
		{0x0062, 0x00, datatype.PrivilegeManage},     // AddScene "F M"
		{0x0101, 0x1A, datatype.PrivilegeAdminister}, // DoorLock SetUser "A T"
		{0x0752, 0x00, datatype.PrivilegeAdminister}, // JointFabricDatastore AddKeySet "A"
		{0x0006, 0x02, datatype.PrivilegeOperate},    // OnOff Toggle: the default
		{0x9999, 0x00, datatype.PrivilegeOperate},    // an unknown cluster
	}
	for _, c := range privilege {
		if got := versiontest.Profile().InvokePrivilege(c.cluster, c.command); got != c.want {
			t.Errorf("InvokePrivilege(0x%04X, 0x%02X) = %d, want %d", c.cluster, c.command, got, c.want)
		}
	}
}

// TestAttributeChangesOmitted pins the generated changesOmitted set against
// the quality strings of matter.js's element files.
func TestAttributeChangesOmitted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		want    bool
	}{
		{0x003F, 0x0000, true},  // GroupKeyManagement GroupKeyMap "N C"
		{0x003E, 0x0000, true},  // OperationalCredentials Nocs "N C"
		{0x003E, 0x0004, true},  // TrustedRootCertificates "N C"
		{0x0033, 0x0002, true},  // GeneralDiagnostics UpTime "C"
		{0x003F, 0x0001, false}, // GroupTable
		{0x001F, 0x0000, false}, // AccessControl Acl
		{0x9999, 0x0000, false}, // unknown cluster
	} {
		if got := versiontest.Profile().AttributeChangesOmitted(c.cluster, c.attr); got != c.want {
			t.Errorf("AttributeChangesOmitted(0x%04X, 0x%04X) = %v, want %v", c.cluster, c.attr, got, c.want)
		}
	}
	for _, c := range []struct {
		cluster datatype.ClusterID
		want    bool
	}{
		{0x003F, true},  // GroupKeyManagement
		{0x001F, true},  // AccessControl: AuxiliaryAcl "C"
		{0x0033, true},  // GeneralDiagnostics
		{0x0006, false}, // OnOff
		{0x9999, false}, // unknown cluster
	} {
		if got := versiontest.Profile().ClusterHasChangesOmittedAttribute(c.cluster); got != c.want {
			t.Errorf("ClusterHasChangesOmittedAttribute(0x%04X) = %v, want %v", c.cluster, got, c.want)
		}
	}
}

// TestAttributeChangesOmittedMatchesSnapshot holds the whole generated set
// to the effective quality of parity/schema.json: AttributeChangesOmitted
// answers true for exactly the attributes whose effective quality states
// changesOmitted, an inherited attribute without a quality string of its
// own included.
func TestAttributeChangesOmittedMatchesSnapshot(t *testing.T) {
	t.Parallel()
	var snap struct {
		Clusters []struct {
			ID         uint32 `json:"id"`
			Name       string `json:"name"`
			Attributes []struct {
				ID        uint32 `json:"id"`
				Name      string `json:"name"`
				Effective *struct {
					Quality struct {
						ChangesOmitted bool `json:"changesOmitted"`
					} `json:"quality"`
				} `json:"effective"`
			} `json:"attributes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	total := 0
	for _, c := range snap.Clusters {
		for _, a := range c.Attributes {
			if a.Effective == nil {
				t.Fatalf("%s.%s: attribute without an effective block", c.Name, a.Name)
			}
			want := a.Effective.Quality.ChangesOmitted
			if want {
				total++
			}
			if got := versiontest.Profile().AttributeChangesOmitted(datatype.ClusterID(c.ID), datatype.AttributeID(a.ID)); got != want {
				t.Errorf("%s.%s: AttributeChangesOmitted = %v, effective changesOmitted = %v", c.Name, a.Name, got, want)
			}
		}
	}
	if total == 0 {
		t.Fatal("snapshot carries no changesOmitted attribute: the extractor lost the effective quality")
	}
}
