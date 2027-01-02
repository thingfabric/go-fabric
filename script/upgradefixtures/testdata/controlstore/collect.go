// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"log"

	"thingfabric.dev/go-fabric/controller/ca"
)

// collect reads the closed database back with the release's stores.
func collect(path string, exp *controllerExpectation, sec *controllerSecrets) {
	ctx := context.Background()
	db := openDB(path)
	defer db.Close()
	st, images := openStores(ctx, db)
	authority, fabric := loadCA(ctx, ca.SettingStore{Settings: st})
	exp.RootCert, exp.NextCertificate = authority.RootCertBytes, uint64(authority.NextCertificateID)
	if authority.ICAC != nil {
		exp.ICAC = authority.ICAC.CertBytes
	}
	exp.FabricID, exp.NodeID, exp.VendorID = uint64(fabric.FabricID), uint64(fabric.RootNodeID), uint16(fabric.RootVendorID)
	exp.Label, exp.NOC = fabric.Label, fabric.NOC
	sec.IPK, sec.PrivateKey = fabric.IPK, fabric.KeyPair.PrivateKey
	for i := range exp.Nodes {
		n := &exp.Nodes[i]
		for _, ep := range loadImage(ctx, images, n.ID) {
			for _, cl := range ep.Clusters {
				out := storedCluster{Endpoint: uint16(ep.Number), Cluster: uint32(cl.ID), Values: map[uint32][]byte{}}
				if cl.Version != nil {
					v := uint32(*cl.Version)
					out.Version = &v
				}
				for attr, v := range cl.Values {
					out.Values[uint32(attr)] = v
				}
				// The clusters a release kept its own records under are not
				// the node's.
				if out.Cluster >= 0xFFFFFFFC {
					continue
				}
				n.Values += len(out.Values)
				if out.Endpoint == 0 && out.Cluster == 0x28 && !bytes.Contains(out.Values[5], []byte(n.NodeLabel)) {
					log.Fatalf("%s is another node than %s", n.ID, n.NodeLabel)
				}
				sec.Images[n.ID] = append(sec.Images[n.ID], out)
			}
		}
	}
	rows := must1(db.QueryContext(ctx, `SELECT key, value FROM matter_metadata ORDER BY key`))
	for rows.Next() {
		var k string
		var v sql.NullInt64
		must(rows.Scan(&k, &v))
		exp.Counters[k] = uint64(v.Int64)
	}
	must(rows.Err())
}
