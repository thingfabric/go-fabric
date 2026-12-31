// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
)

// TestImagesOfFormerProductsAreGivenUp: a node that reports another product at
// each check has the ledger's image of each downloaded; the store stays within
// its total size, and holds the image of the product the node reports now.
func TestImagesOfFormerProductsAreGivenUp(t *testing.T) {
	t.Parallel()
	const products = 6
	images := map[string][]byte{}
	for pid := range uint16(products) {
		images[fmt.Sprintf("/image/%d", pid)] = createOtaImage(t, 0xFFF1, pid, 2)
	}
	size := int64(len(images["/image/0"]))
	ledger := ledgerTransport(func(req *http.Request) (*http.Response, error) {
		body, ok := images[req.URL.Path]
		var vid, version int
		var pid uint16
		if n, _ := fmt.Sscanf(req.URL.Path, "/dcl/model/versions/%d/%d/%d", &vid, &pid, &version); n >= 2 {
			img := images[fmt.Sprintf("/image/%d", pid)]
			sum := sha256.Sum256(img)
			ok, body = true, fmt.Appendf(nil, `{"modelVersions":{"vid":%d,"pid":%d,"softwareVersions":[2],"schemaVersion":0}}`, vid, pid)
			if n == 3 {
				body = fmt.Appendf(nil, `{"modelVersion":{"vid":%d,"pid":%d,"softwareVersion":2,"softwareVersionString":"v2","cdVersionNumber":1,
					"softwareVersionValid":true,"otaUrl":"https://ledger.invalid/image/%d","otaFileSize":"%d","otaChecksum":"%s","otaChecksumType":1,
					"minApplicableSoftwareVersion":0,"maxApplicableSoftwareVersion":1,"schemaVersion":0}}`,
					vid, pid, pid, len(img), base64.StdEncoding.EncodeToString(sum[:]))
			}
		}
		if !ok {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
	})
	store := softwareupdate.NewImages(softwareupdate.ImagesConfig{
		Logger: quietLog(), MaxTotalSize: 2 * size,
		Ledger: &dcl.OTAVersions{Client: &dcl.Client{BaseURL: "https://ledger.invalid", HTTPClient: &http.Client{Transport: ledger}}},
	})
	r := newManagerRig(t, func(c *Config) { c.Images = store })
	for pid := range uint16(products) {
		r.m.seams().nodes = []prepared{productNode(testPeer, pid)}
		if err := r.m.CheckForUpdates(context.Background()); err != nil {
			t.Fatal(err)
		}
		total, current := int64(0), false
		for _, st := range store.Find(context.Background(), softwareupdate.FindOptions{}) {
			total += int64(st.Size)
			current = current || st.ProductID == pid
		}
		if total > 2*size {
			t.Errorf("after the check of product %d the store holds %d bytes, want at most %d", pid, total, 2*size)
		}
		if !current {
			t.Errorf("the image of product %d is not stored", pid)
		}
	}
}
