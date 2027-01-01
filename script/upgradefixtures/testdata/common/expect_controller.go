// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

// The expectation of a controller's database (controller/upgrade_fixtures_test.go
// reads it).

type controllerExpectation struct {
	Origin   origin   `json:"origin"`
	LeftOut  []string `json:"leftOut"`
	RootCert []byte   `json:"rootCert"`
	ICAC     []byte   `json:"icac,omitempty"`
	FabricID uint64   `json:"fabricId"`
	NodeID   uint64   `json:"nodeId"`
	VendorID uint16   `json:"vendorId"`
	Label    string   `json:"label"`
	NOC      []byte   `json:"noc"`
	// NextCertificate is the serial number the release would have given next.
	NextCertificate uint64            `json:"nextCertificate"`
	Nodes           []controlledNode  `json:"nodes"`
	GroupKeySets    []keySet          `json:"groupKeySets,omitempty"`
	KeyMap          []keyMapping      `json:"keyMap,omitempty"`
	Counters        map[string]uint64 `json:"counters"`
	// ConsentVersion is the software version the first node may update to.
	ConsentVersion uint32 `json:"consentVersion,omitempty"`
}

type controlledNode struct {
	ID           string `json:"id"`
	NodeID       uint64 `json:"nodeId"`
	Disabled     bool   `json:"disabled,omitempty"`
	NodeLabel    string `json:"nodeLabel"`
	SerialNumber string `json:"serialNumber"`
	// Light is the endpoint of the node's light.
	Light  uint16 `json:"light"`
	Values int    `json:"values"`
	ICD    bool   `json:"icd,omitempty"`
}

// controllerSecrets stand in the compressed file. The nodes' images are there
// too, for their size.
type controllerSecrets struct {
	PrivateKey []byte                     `json:"privateKey"`
	IPK        []byte                     `json:"ipk"`
	SealerKey  []byte                     `json:"sealerKey,omitempty"`
	Codes      map[string]string          `json:"codes,omitempty"`
	ICDKeys    map[string][]byte          `json:"icdKeys,omitempty"`
	GroupKeys  map[string][][]byte        `json:"groupKeys,omitempty"`
	Images     map[string][]storedCluster `json:"images"`
}

type storedCluster struct {
	Endpoint uint16            `json:"endpoint"`
	Cluster  uint32            `json:"cluster"`
	Version  *uint32           `json:"version,omitempty"`
	Values   map[uint32][]byte `json:"values"`
}
