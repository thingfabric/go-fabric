// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// createOtaImage is dcl-ota-test-helpers.ts createOtaImage, as the image
// store's tests build it (controller/softwareupdate).
func createOtaImage(t *testing.T, vid datatype.VendorID, pid uint16, version uint32) []byte {
	t.Helper()
	b, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: vid, ProductID: pid, SoftwareVersion: version, SoftwareVersionString: fmt.Sprintf("v%d.0.0", version),
		Payload: bytes.Repeat([]byte{0xA5}, 256),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// fileName is the name the image store keeps an image under
// (imageName.String, controller/softwareupdate/selection.go).
func fileName(vid datatype.VendorID, pid uint16, mode softwareupdate.Mode, version uint32) string {
	return strconv.FormatUint(uint64(vid), 16) + "." + strconv.FormatUint(uint64(pid), 16) + "." + string(mode) + "." + strconv.FormatUint(uint64(version), 10)
}

// findAll lists the stored images opts selects from a store that must be read
// whole.
func findAll(t *testing.T, imgs *softwareupdate.Images, opts softwareupdate.FindOptions) []softwareupdate.StoredImage {
	t.Helper()
	stored, err := imgs.Find(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}
