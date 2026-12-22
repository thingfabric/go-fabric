// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"regexp"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/datatype"
)

// Mode is the storage mode of an image — OtaStorageMode
// (DclOtaUpdateService.ts:41 at effbe2151): "prod" and "test" images came
// from the production and test-net ledgers, "local" ones from the host.
type Mode string

// The modes.
const (
	ModeProd  Mode = "prod"
	ModeTest  Mode = "test"
	ModeLocal Mode = "local"
)

// ModeSet is a set of storage modes, which selects stored images. The zero
// value holds no mode and stands for no choice; what that means is said
// where a set is taken ([FindOptions].Modes, [DeleteOptions].Modes,
// [CheckOptions].Stored). A ModeSet is comparable.
type ModeSet uint8

// The bits of a ModeSet.
const (
	modeSetProd ModeSet = 1 << iota
	modeSetTest
	modeSetLocal
)

// ModesOf is the set of the given modes; a value other than the three
// modes adds nothing.
func ModesOf(modes ...Mode) ModeSet {
	var s ModeSet
	for _, m := range modes {
		s |= modeBit(m)
	}
	return s
}

// StoredModes is the set of prod and the given modes, as an update check
// considers stored images ([CheckOptions].Stored).
func StoredModes(modes ...Mode) ModeSet { return modeSetProd | ModesOf(modes...) }

// modeBit is the bit of m in a ModeSet, 0 for no mode.
func modeBit(m Mode) ModeSet {
	switch m {
	case ModeProd:
		return modeSetProd
	case ModeTest:
		return modeSetTest
	case ModeLocal:
		return modeSetLocal
	}
	return 0
}

// Has reports whether the set holds m; the zero value holds none.
func (s ModeSet) Has(m Mode) bool { return s&modeBit(m) != 0 }

// Modes are the modes of the set, in the order prod, test, local; none
// for the zero value.
func (s ModeSet) Modes() []Mode {
	var out []Mode
	for _, m := range []Mode{ModeProd, ModeTest, ModeLocal} {
		if s.Has(m) {
			out = append(out, m)
		}
	}
	return out
}

// String names the modes of the set, "{}" for the zero value.
func (s ModeSet) String() string {
	names := make([]string, 0, 3)
	for _, m := range s.Modes() {
		names = append(names, string(m))
	}
	return "{" + strings.Join(names, ",") + "}"
}

// Products selects images by whom they are for: the zero value is every
// product, [VendorProducts] one vendor's, [OneProduct] one. Products are
// comparable.
type Products struct {
	scope   productScope
	vendor  datatype.VendorID
	product uint16
}

type productScope uint8

const (
	everyProduct productScope = iota
	oneVendor
	oneProduct
)

// VendorProducts are the products of a vendor.
func VendorProducts(vendor datatype.VendorID) Products {
	return Products{scope: oneVendor, vendor: vendor}
}

// OneProduct is one product of a vendor.
func OneProduct(vendor datatype.VendorID, product uint16) Products {
	return Products{scope: oneProduct, vendor: vendor, product: product}
}

// has reports whether the image n is of the selected products.
func (p Products) has(n imageName) bool {
	return (p.scope == everyProduct || n.vendor == uint64(p.vendor)) && (p.scope != oneProduct || n.product == uint64(p.product))
}

// Ledgers names the ledgers an update check asks.
type Ledgers uint8

// The ledgers: both, which is the zero value, or one of them.
const (
	BothLedgers Ledgers = iota
	ProductionLedger
	TestLedger
)

// imageName is the identity of a stored image, which its file name spells
// "<vendor hex>.<product hex>.<mode>.<version>" (#fileName,
// DclOtaUpdateService.ts:555-557 at effbe2151).
type imageName struct {
	vendor, product uint64
	mode            Mode
	version         uint64
}

// nameOf is the name of an image with the header h, stored under mode.
func nameOf(h otaimage.Header, mode Mode) imageName {
	return imageName{vendor: uint64(h.VendorID), product: uint64(h.ProductID), mode: mode, version: uint64(h.SoftwareVersion)}
}

// String is the file name.
func (n imageName) String() string {
	return strconv.FormatUint(n.vendor, 16) + "." + strconv.FormatUint(n.product, 16) + "." + string(n.mode) + "." + strconv.FormatUint(n.version, 10)
}

// filenamePattern is OTA_FILENAME_REGEX (DclOtaUpdateService.ts:61 at effbe2151),
// case-insensitive as its `i` flag makes it (W4-ctlint-08).
var filenamePattern = regexp.MustCompile(`(?i)^[0-9a-f]+[./][0-9a-f]+[./](?:prod|test|local)[./]\d+$`)

// parseImageName reads the name of a stored image's file; false for the
// store's other files, and for a name the pattern admits with slashes,
// which the store writes none of. A file the host named "FFF1.8000.PROD.3"
// is the prod image: the pattern admits any case. A number past its field
// reads as one no image has.
func parseImageName(file string) (imageName, bool) {
	parts := strings.Split(file, ".")
	if len(parts) != 4 || !filenamePattern.MatchString(file) {
		return imageName{}, false
	}
	// The pattern leaves ParseUint the range error alone, and with it the
	// largest number.
	vendor, _ := strconv.ParseUint(parts[0], 16, 64)
	product, _ := strconv.ParseUint(parts[1], 16, 64)
	version, _ := strconv.ParseUint(parts[3], 10, 64)
	return imageName{vendor: vendor, product: product, mode: Mode(strings.ToLower(parts[2])), version: version}, true
}
