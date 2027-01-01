// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"
)

// The expectation a generator writes beside the database. The fields are the
// ones the upgrade tests read (node/upgrade_fixtures_test.go); every value
// comes from what the release stored or served.

type origin struct {
	Tag     string `json:"tag"`
	Commit  string `json:"commit"`
	Command string `json:"command"`
	Date    string `json:"date"`
	Variant string `json:"variant"`
}

type fabricState struct {
	Index         uint8  `json:"index"`
	FabricID      uint64 `json:"fabricId"`
	NodeID        uint64 `json:"nodeId"`
	VendorID      uint16 `json:"vendorId"`
	Label         string `json:"label"`
	RootPublicKey []byte `json:"rootPublicKey"`
	RootCert      []byte `json:"rootCert"`
	CompressedID  []byte `json:"compressedId"`
	NOC           []byte `json:"noc"`
	ICAC          []byte `json:"icac,omitempty"`
}

type aclTarget struct {
	Cluster    *uint32 `json:"cluster,omitempty"`
	Endpoint   *uint16 `json:"endpoint,omitempty"`
	DeviceType *uint32 `json:"deviceType,omitempty"`
}

type aclEntry struct {
	Fabric    uint8       `json:"fabric"`
	Privilege uint8       `json:"privilege"`
	AuthMode  uint8       `json:"authMode"`
	Subjects  []uint64    `json:"subjects"`
	Targets   []aclTarget `json:"targets,omitempty"`
}

type keySet struct {
	Fabric uint8     `json:"fabric"`
	ID     uint16    `json:"id"`
	Policy uint8     `json:"policy"`
	Starts [3]uint64 `json:"starts"`
}

type keyMapping struct {
	Fabric uint8  `json:"fabric"`
	Group  uint16 `json:"group"`
	KeySet uint16 `json:"keySet"`
}

type groupEntry struct {
	Fabric    uint8    `json:"fabric"`
	Group     uint16   `json:"group"`
	Name      string   `json:"name"`
	Endpoints []uint16 `json:"endpoints"`
}

type subscriptionRow struct {
	ID     uint32 `json:"id"`
	Fabric uint8  `json:"fabric"`
	Peer   uint64 `json:"peer"`
}

type bridged struct {
	Endpoint uint16 `json:"endpoint"`
	UniqueID string `json:"uniqueId"`
	Label    string `json:"label,omitempty"`
}

type expectation struct {
	Origin    origin             `json:"origin"`
	LeftOut   []string           `json:"leftOut"`
	Fabrics   []fabricState      `json:"fabrics"`
	ACL       []aclEntry         `json:"acl"`
	KeySets   []keySet           `json:"keySets"`
	KeyMap    []keyMapping       `json:"keyMap"`
	Groups    []groupEntry       `json:"groups,omitempty"`
	Bridged   map[string]bridged `json:"bridged"`
	FreedEP   uint16             `json:"freedEndpoint"`
	FreedKey  string             `json:"freedKey"`
	UniqueID  string             `json:"uniqueId"`
	NodeLabel string             `json:"nodeLabel"`
	Location  string             `json:"location"`
	// ConfigurationVersion is the node's, 0 when the release keeps none.
	ConfigurationVersion uint32 `json:"configurationVersion,omitempty"`
	// Counters are the stored counters by their key.
	Counters map[string]uint64 `json:"counters"`
	// Diagnostics is the row of matter_diagnostics, for a host that kept its
	// counters there.
	Diagnostics *diagnosticsRow `json:"diagnostics,omitempty"`
	// NonVolatile is attribute values by "key/cluster/attribute" (decimal).
	NonVolatile   map[string]any    `json:"nonVolatile,omitempty"`
	Settings      map[string]string `json:"settings"`
	Subscriptions []subscriptionRow `json:"subscriptions,omitempty"`
	OTAProviders  []otaProvider     `json:"otaProviders,omitempty"`
	OTAState      []byte            `json:"otaState,omitempty"`
	TLS           *tlsEndpoint      `json:"tls,omitempty"`
	LockKey       string            `json:"lockKey,omitempty"`
	LockUser      string            `json:"lockUser,omitempty"`
	PresetsKey    string            `json:"presetsKey,omitempty"`
	Presets       []byte            `json:"presets,omitempty"`
	ActivePreset  []byte            `json:"activePreset,omitempty"`
	ICD           []icdRegistration `json:"icd,omitempty"`
	// PendingFabric is a fabric whose commissioning never completed, OwedFabric
	// one rolled back whose removal nobody was told of; 0 for none.
	PendingFabric uint8    `json:"pendingFabric,omitempty"`
	OwedFabric    uint8    `json:"owedFabric,omitempty"`
	VID           *vidData `json:"vid,omitempty"`
}

// tlsEndpoint is a provisioned TLS endpoint with its count of users.
type tlsEndpoint struct {
	Fabric   uint8  `json:"fabric"`
	ID       uint16 `json:"id"`
	Hostname string `json:"hostname"`
	CAID     uint16 `json:"caid"`
	Count    uint8  `json:"count"`
}

type vidData struct {
	Fabric    uint8  `json:"fabric"`
	Statement []byte `json:"statement"`
	VVSC      []byte `json:"vvsc"`
}

type diagnosticsRow struct {
	RebootCount      uint16 `json:"rebootCount"`
	OperationalHours uint32 `json:"operationalHours"`
}

type otaProvider struct {
	Fabric   uint8  `json:"fabric"`
	Node     uint64 `json:"node"`
	Endpoint uint16 `json:"endpoint"`
}

type icdRegistration struct {
	Fabric  uint8  `json:"fabric"`
	CheckIn uint64 `json:"checkIn"`
	Subject uint64 `json:"subject"`
	Type    uint8  `json:"type"`
}

// secrets are the keys of the fixture. They stand in a file of their own,
// which the repository holds compressed only.
type secrets struct {
	// Identities is the node's side, by fabric index.
	Identities map[uint8]identity `json:"identities"`
	// Controllers is a controller's side of each fabric, which opens CASE
	// sessions to the node.
	Controllers map[uint8]controllerIdentity `json:"controllers"`
	EpochKeys   map[string][][]byte          `json:"epochKeys"`
	Resumptions []resumption                 `json:"resumptions"`
	LockPIN     string                       `json:"lockPin,omitempty"`
	ICDKeys     map[uint64][]byte            `json:"icdKeys,omitempty"`
	WiFi        string                       `json:"wifi,omitempty"`
	SealerKey   []byte                       `json:"sealerKey,omitempty"`
}

type identity struct {
	PrivateKey []byte `json:"privateKey"`
	IPK        []byte `json:"ipk"`
}

type controllerIdentity struct {
	NodeID         uint64 `json:"nodeId"`
	NOC            []byte `json:"noc"`
	ICAC           []byte `json:"icac,omitempty"`
	PrivateKey     []byte `json:"privateKey"`
	OperationalIPK []byte `json:"operationalIpk"`
}

type resumption struct {
	Fabric       uint8    `json:"fabric"`
	Peer         uint64   `json:"peer"`
	ResumptionID []byte   `json:"resumptionId"`
	SharedSecret []byte   `json:"sharedSecret"`
	CATs         []uint32 `json:"cats,omitempty"`
}

func must(err error) {
	if err != nil {
		log.Output(2, err.Error())
		os.Exit(1)
	}
}

func must1[T any](v T, err error) T {
	if err != nil {
		log.Output(2, err.Error())
		os.Exit(1)
	}
	return v
}

// The generate script passes the output directory, the release and how it was
// called in the environment.
func outPath(name string) string {
	return filepath.Join(os.Getenv("FIXTURE_OUT"), name)
}

func originOf() origin {
	return origin{
		Tag:     os.Getenv("FIXTURE_TAG"),
		Commit:  os.Getenv("FIXTURE_COMMIT"),
		Command: os.Getenv("FIXTURE_COMMAND"),
		Date:    time.Now().UTC().Format(time.DateOnly),
		Variant: variant(),
	}
}

func variant() string { return os.Getenv("FIXTURE_VARIANT") }

func writeJSON(name string, v any) {
	b := must1(json.MarshalIndent(v, "", "  "))
	must(os.WriteFile(outPath(name), append(b, '\n'), 0o600))
}

// issuedFabric is what the credentials program hands to an early release: a
// fabric the node is on, and a resumption record with its controller.
type issuedFabric struct {
	FabricID      uint64             `json:"fabricId"`
	NodeID        uint64             `json:"nodeId"`
	RootCert      []byte             `json:"rootCert"`
	RootPublicKey []byte             `json:"rootPublicKey"`
	CompressedID  []byte             `json:"compressedId"`
	IPK           []byte             `json:"ipk"`
	NOC           []byte             `json:"noc"`
	ICAC          []byte             `json:"icac,omitempty"`
	PrivateKey    []byte             `json:"privateKey"`
	Controller    controllerIdentity `json:"controller"`
	ResumptionID  []byte             `json:"resumptionId"`
	SharedSecret  []byte             `json:"sharedSecret"`
}

func bytesOf(b byte) []byte {
	out := make([]byte, 16)
	for i := range out {
		out[i] = b + byte(i)
	}
	return out
}

func must2[A, B any](a A, b B, err error) (A, B) {
	must(err)
	return a, b
}
