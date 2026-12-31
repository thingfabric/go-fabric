// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/tlv"
)

// BasicInformation implements the Matter BasicInformation cluster
// (0x0028) per Matter Core Specification 1.6.1 §11.1. Mandatory on
// the Root endpoint (0). Identifies the bridge to commissioners:
// vendor / product / hardware / firmware metadata, plus user-writable
// NodeLabel and Location.
//
// Two new mandatory attributes since the Matter 1.3 baseline:
//
//   - SpecificationVersion (1.0+ but value bumped per spec release) —
//     the Matter version's ([BasicInformationConfig].Version).
//   - ConfigurationVersion (1.5 mandatory) — opaque uint32 the
//     manufacturer increments when the meta-state of the device
//     changes meaningfully (e.g. firmware update changes endpoint
//     topology).
type BasicInformation struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	// mu guards the fields that change after construction: nodeLabel,
	// location, softwareVersion, softwareString, onPersistentWrite, endpoint
	// and emitter. ReadAttribute reads the fixed fields under it as well.
	mu sync.RWMutex
	// writeMu serialises the NodeLabel and Location writes and restores
	// across compare, store and set, so the store keeps the label the
	// cluster serves when writers race (commitLabel); matter.js serialises
	// them through its transaction. It is taken before mu, never under it.
	writeMu sync.Mutex

	// log is the cluster's logger ([Config.Logger]; slog.Default() when nil).
	log *slog.Logger

	// def is the generated definition bound to the optional attributes
	// this instance serves (see instanceOptions).
	def *specserver.Elements

	dataModelRevision uint16
	specVersion       uint32
	vendorName        string
	vendorID          datatype.VendorID
	productName       string
	productID         uint16
	productLabel      string
	productURL        string
	productAppearance *bidef.ProductAppearanceStruct
	hardwareVersion   uint16
	hardwareString    string
	softwareVersion   uint32
	softwareString    string
	manufacturingDate string
	partNumber        string
	serialNumber      string

	// Mutable.
	nodeLabel string
	location  string
	// factoryLocation is the Location the server was built with
	// ([BasicInformation.ResetLocation]).
	factoryLocation string
	// identityLabel is the NodeLabel the cluster was constructed with.
	// It feeds [BasicInformation.uniqueID] instead of the live
	// nodeLabel: UniqueID carries quality F (fixed for the lifetime of
	// the device, Matter §11.1.5.19) — deriving it from a value a
	// controller can write means renaming the bridge in Apple or Google
	// Home silently changes the node's identity under the controller's
	// cache.
	identityLabel string
	// pinnedUniqueID holds a UniqueID the caller persisted on an earlier
	// boot ([Config.UniqueID]). Empty means the value is derived from the
	// construction-time identity. A pinned value is what makes the
	// attribute survive a config edit to the label: the derivation is
	// stable only for as long as its inputs are.
	pinnedUniqueID string
	// onPersistentWrite, when non-nil, stores the values a write to a
	// non-volatile attribute (NodeLabel / Location) is about to serve,
	// before they are served; its error fails the write. See
	// [BasicInformation.SetOnPersistentWrite].
	onPersistentWrite func(ctx context.Context, nodeLabel, location string) error

	// Capability metadata.
	capabilityMinima     CapabilityMinimaStruct
	configurationVersion uint32
	maxPathsPerInvoke    uint16

	// Event emitter + endpoint; wired by the bridge topology assembler
	// via [SetMatterEventEmitter] + [SetEndpoint] so [EmitStartUp],
	// [EmitShutDown], and [EmitLeave] can fire their respective events.
	endpoint datatype.EndpointNumber
	emitter  contract.EventEmitter

	// dataVersion tracks the per-cluster monotonic counter (Matter
	// §7.10.3). Bumped on every successful NodeLabel / Location write so
	// subscribers see the change. Without
	// the bump, controllers that cache via DataVersionFilter never
	// re-read post-write.
	dataVersion contract.DataVersionTracker

	// changes tells the bridge and the host of a NodeLabel or Location
	// write, a controller's or the host's ([BasicInformation.SetNodeLabel]),
	// after the DataVersion advanced and the persistence hook ran
	// ([BasicInformation.OnAttributeChange]).
	changes cluster.AttributeChanges
}

// CapabilityMinimaStruct mirrors Matter §11.1.4.4.
//
// The four fields after SubscriptionsPerFabric carry conformance
// "Rev >= v6" (basic-information.element.ts:173-184), so at the revision
// this module advertises (6) they are mandatory; zero takes matter.js's
// default of 20 (BasicInformationServer.ts:27-30, initialize).
type CapabilityMinimaStruct struct {
	CaseSessionsPerFabric            uint16
	SubscriptionsPerFabric           uint16
	SimultaneousInvocationsSupported uint16
	SimultaneousWritesSupported      uint16
	ReadPathsSupported               uint16
	SubscribePathsSupported          uint16
}

// Cluster ID, revision, attribute and event ids: the generated
// definition's (cluster/spec/basicinformation, ADR 0013, from matter.js
// basic-information.element.ts). The attribute and event lists, the event
// priorities, the write privileges and the statuses of a refused write
// come from it as well; the node's identity and its persistence hooks are
// this server's.
const (
	basicInfoClusterID = bidef.ClusterID

	basicInfoAttrDataModelRevision    = bidef.AttrDataModelRevision
	basicInfoAttrVendorName           = bidef.AttrVendorName
	basicInfoAttrVendorID             = bidef.AttrVendorId
	basicInfoAttrProductName          = bidef.AttrProductName
	basicInfoAttrProductID            = bidef.AttrProductId
	basicInfoAttrNodeLabel            = bidef.AttrNodeLabel
	basicInfoAttrLocation             = bidef.AttrLocation
	basicInfoAttrHardwareVersion      = bidef.AttrHardwareVersion
	basicInfoAttrHardwareVersionStr   = bidef.AttrHardwareVersionString
	basicInfoAttrSoftwareVersion      = bidef.AttrSoftwareVersion
	basicInfoAttrSoftwareVersionStr   = bidef.AttrSoftwareVersionString
	basicInfoAttrManufacturingDate    = bidef.AttrManufacturingDate
	basicInfoAttrPartNumber           = bidef.AttrPartNumber
	basicInfoAttrProductURL           = bidef.AttrProductUrl
	basicInfoAttrProductLabel         = bidef.AttrProductLabel
	basicInfoAttrSerialNumber         = bidef.AttrSerialNumber
	basicInfoAttrLocalConfigDisabled  = bidef.AttrLocalConfigDisabled
	basicInfoAttrReachable            = bidef.AttrReachable
	basicInfoAttrUniqueID             = bidef.AttrUniqueId
	basicInfoAttrCapabilityMinima     = bidef.AttrCapabilityMinima
	basicInfoAttrProductAppearance    = bidef.AttrProductAppearance
	basicInfoAttrSpecificationVersion = bidef.AttrSpecificationVersion
	basicInfoAttrMaxPathsPerInvoke    = bidef.AttrMaxPathsPerInvoke
	basicInfoAttrConfigurationVersion = bidef.AttrConfigurationVersion // Matter 1.5
)

// Events, the definition's.
const (
	basicInfoEventStartUp          = bidef.EventStartUp
	basicInfoEventShutDown         = bidef.EventShutDown
	basicInfoEventLeave            = bidef.EventLeave
	basicInfoEventReachableChanged = bidef.EventReachableChanged
)

// errBasicInfoUnknown is returned when a write hits an unwritable or
// unknown attribute.
var errBasicInfoUnknown = spec.Errorf(contract.StatusUnsupportedWrite, "core: BasicInformation unknown / read-only attribute")

// BasicInformationConfig carries the bridge's static identity. The fields map 1:1 to
// the Matter BasicInformation attributes; non-empty values pass
// through to the cluster as-is.
type BasicInformationConfig struct {
	// Version is the profile of the Matter version the node is built at;
	// required. DataModelRevision and SpecificationVersion are its.
	Version      *schema.VersionProfile
	VendorName   string
	VendorID     datatype.VendorID
	ProductName  string
	ProductID    uint16
	ProductLabel string
	ProductURL   string
	// ProductAppearance is served when not nil (an optional attribute,
	// Rev >= v2); a null PrimaryColor is served as null.
	ProductAppearance  *bidef.ProductAppearanceStruct
	HardwareVersion    uint16
	HardwareVersionStr string
	SoftwareVersion    uint32
	SoftwareVersionStr string
	ManufacturingDate  string // ISO 8601 YYYYMMDD
	PartNumber         string
	SerialNumber       string
	NodeLabel          string // user-writable; empty is the ProductName, as matter.js
	Location           string // user-writable; "XX" for unset per spec
	// UniqueID pins the UniqueID attribute (Matter §11.1.5.19) to a
	// previously persisted value. Empty means "derive one"
	// ([DeriveUniqueID]); a caller that persists the derived value on
	// first boot and passes it back on every later boot gives the
	// attribute the quality-F lifetime the spec asks for, independent of
	// any later config edit. Mirrors matter.js
	// packages/node/src/behaviors/basic-information/BasicInformationServer.ts
	// (`uniqueId` carries quality "FN": created once, then restored from
	// persisted state).
	UniqueID             string
	CapabilityMinima     CapabilityMinimaStruct
	ConfigurationVersion uint32
	MaxPathsPerInvoke    uint16
	// Logger receives the cluster's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// NewBasicInformation constructs the cluster from cfg. Returns an
// error when the mandatory fields (Version, VendorID, ProductID) are missing
// or zero-valued; an empty NodeLabel is the ProductName.
func NewBasicInformation(cfg BasicInformationConfig) (*BasicInformation, error) {
	if err := versiondef.Check(cfg.Version, "core.BasicInformationConfig"); err != nil {
		return nil, err
	}
	if cfg.Version == nil {
		return nil, errors.New("core: BasicInformationConfig.Version is required")
	}
	// VendorID must be a valid device identity: non-zero and within the
	// CSA-assignable range. Mirrors matter.js
	// packages/node/src/behaviors/basic-information/basic-information-validators.ts:32
	// (`vendorId === 0 || vendorId > 0xfff4` → ImplementationError); 0xFFF5-0xFFFF
	// are reserved test/anchor IDs that are not valid product identities.
	if cfg.VendorID == 0 || cfg.VendorID > 0xFFF4 {
		return nil, fmt.Errorf("core: BasicInformationConfig.VendorID 0x%04X names no vendor a device can have, 0x0001 to 0xFFF4", cfg.VendorID)
	}
	if cfg.ProductID == 0 {
		return nil, errors.New("core: BasicInformationConfig.ProductID must be non-zero")
	}
	// A pinned UniqueID goes on the wire verbatim, so it has to satisfy
	// the attribute's own constraint: Matter §11.1.5.19 caps UniqueID at
	// 32 UTF-8 bytes. (UniqueID == SerialNumber is a separate, softer
	// concern — matter.js only warns about it in
	// packages/node/src/behaviors/basic-information/basic-information-validators.ts:42-44,
	// and so does validateBasicInfoAttributes below.)
	if len(cfg.UniqueID) > 32 {
		return nil, fmt.Errorf("core: BasicInformationConfig.UniqueID exceeds 32 utf-8 bytes (got %d)", len(cfg.UniqueID))
	}
	loc := cfg.Location
	if loc == "" {
		loc = locationUnset
	}
	maxPaths := cfg.MaxPathsPerInvoke
	if maxPaths == 0 {
		// matter.js HEAD `packages/types/src/protocol/definitions/
		// interaction.ts:13` `DEFAULT_MAX_PATHS_PER_INVOKE = 10`.
		// matter.js parity lets a commissioner batch its invokes (Matter Spec
		// §11.1.5.23 allows 1..65535).
		// im.DefaultMaxPathsPerInvoke is the single source of truth so
		// this advertisement and im.ValidateInvokeBatch's enforcement
		// ceiling cannot drift apart.
		maxPaths = im.DefaultMaxPathsPerInvoke
	}
	// ConfigurationVersion is mandatory from cluster revision 6
	// (basic-information.element.ts:104, conformance "Rev >= v6"); zero
	// serves 1, matter.js's default (BasicInformationServer.ts:75
	// setDefault("configurationVersion", 1)). A host that raised it
	// (IncreaseConfigurationVersion) hands the persisted value back here.
	cfgVer := max(cfg.ConfigurationVersion, 1)
	// matter.js basic-information.element.ts: HardwareVersionString +
	// SoftwareVersionString carry `constraint: "1 to 64"` — empty
	// strings violate the spec's lower bound. The default is the decimal
	// rendering of the numeric version, one byte even for 0. Mirrors matter.js
	// packages/node/src/behaviors/basic-information/BasicInformationServer.ts:70
	// at 2fc8945be — setDefault("hardwareVersionString",
	// state.hardwareVersion.toString()).
	hwStr := cfg.HardwareVersionStr
	if hwStr == "" {
		hwStr = strconv.FormatUint(uint64(cfg.HardwareVersion), 10)
	}
	// ProductLabel defaults to the ProductName, and is then served. Mirrors
	// matter.js BasicInformationServer.ts:67 at 2fc8945be —
	// setDefault("productLabel", state.productName).
	productLabel := cmp.Or(cfg.ProductLabel, cfg.ProductName)
	// NodeLabel defaults to the ProductName as well. Mirrors matter.js
	// BasicInformationServer.ts:68 at 2fc8945be —
	// setDefault("nodeLabel", state.productName).
	nodeLabel := cmp.Or(cfg.NodeLabel, cfg.ProductName)
	// SoftwareVersion (0x0009) and SoftwareVersionString (0x000A) must
	// describe the same release. matter.js holds that invariant by
	// deriving the string from the numeric value —
	// BasicInformationServer.ts:71
	// `setDefault("softwareVersionString", state.softwareVersion.toString())`
	// — so the pair can never diverge. This bridge's authoritative
	// version is the human-readable build string, so when the caller
	// supplies only the string the derivation runs in the opposite
	// direction via [SoftwareVersionFromString]. A divergent pair (a
	// hard-coded numeric 1 next to string "0.32.1") crashes at least one
	// ecosystem hub (Aqara) during bridge synchronisation.
	swVersion := cfg.SoftwareVersion
	swStr := cfg.SoftwareVersionStr
	if swVersion == 0 && swStr != "" {
		swVersion = SoftwareVersionFromString(swStr)
	}
	if swStr == "" {
		// Mirrors matter.js BasicInformationServer.ts:71 — the string
		// default is the decimal rendering of the numeric value. Even 0
		// renders as one byte, so the SoftwareVersionString constraint
		// "1 to 64" (basic-information.element.ts) always holds.
		swStr = strconv.FormatUint(uint64(swVersion), 10)
	}
	bi := &BasicInformation{
		profile:           cfg.Version,
		log:               cmp.Or(cfg.Logger, slog.Default()),
		dataModelRevision: cfg.Version.DataModelRevision(),
		// The version's; a test stands in for an older release through
		// internal/coreseam.SetSpecificationVersion.
		specVersion:          cfg.Version.SpecificationVersion(),
		vendorName:           cfg.VendorName,
		vendorID:             cfg.VendorID,
		productName:          cfg.ProductName,
		productID:            cfg.ProductID,
		productLabel:         productLabel,
		productURL:           cfg.ProductURL,
		productAppearance:    clonePtr(cfg.ProductAppearance),
		hardwareVersion:      cfg.HardwareVersion,
		hardwareString:       hwStr,
		softwareVersion:      swVersion,
		softwareString:       swStr,
		manufacturingDate:    cfg.ManufacturingDate,
		partNumber:           cfg.PartNumber,
		serialNumber:         cfg.SerialNumber,
		nodeLabel:            nodeLabel,
		identityLabel:        nodeLabel,
		pinnedUniqueID:       cfg.UniqueID,
		location:             loc,
		factoryLocation:      loc,
		capabilityMinima:     defaultCapabilityMinima(cfg.CapabilityMinima),
		configurationVersion: cfgVer,
		maxPathsPerInvoke:    maxPaths,
	}
	validateBasicInfoAttributes(cfg, bi.log)
	bi.def = mustInstance(bidef.Definition(cfg.Version), bi.instanceOptions())
	return bi, nil
}

// instanceOptions declares the optional elements this instance serves: the
// revision-gated attributes, Reachable (served for Apple Home, see the note at
// its read), SerialNumber, the four optional strings and ProductAppearance when
// the host set them (ProductLabel defaulted to the ProductName), and the
// ShutDown, Leave and ReachableChanged events the server emits.
// LocalConfigDisabled is not listed — matter.js's bridge sample does not emit
// it — so a write to it is refused with the definition's status,
// UNSUPPORTED_ATTRIBUTE.
func (b *BasicInformation) instanceOptions() specserver.Selection {
	opts := specserver.Selection{
		// UniqueID ("Rev >= v4, O"), SpecificationVersion and
		// MaxPathsPerInvoke ("Rev >= v3") and ConfigurationVersion
		// ("Rev >= v6") are mandatory at the revision served, which
		// cluster/spec resolves; they are declared as well, to keep the
		// list explicit.
		Attributes: []datatype.AttributeID{
			basicInfoAttrReachable, basicInfoAttrUniqueID,
			basicInfoAttrSpecificationVersion, basicInfoAttrMaxPathsPerInvoke, basicInfoAttrConfigurationVersion,
		},
		Events: []datatype.EventID{basicInfoEventShutDown, basicInfoEventLeave, basicInfoEventReachableChanged},
	}
	for _, o := range []struct {
		set  bool
		attr datatype.AttributeID
	}{
		{b.serialNumber != "", basicInfoAttrSerialNumber},
		{b.manufacturingDate != "", basicInfoAttrManufacturingDate},
		{b.partNumber != "", basicInfoAttrPartNumber},
		{b.productURL != "", basicInfoAttrProductURL},
		{b.productLabel != "", basicInfoAttrProductLabel},
		{b.productAppearance != nil, basicInfoAttrProductAppearance},
	} {
		if o.set {
			opts.Attributes = append(opts.Attributes, o.attr)
		}
	}
	return opts
}

// inst returns the bound definition; an instance not built by
// NewBasicInformation binds it on first use.
func (b *BasicInformation) inst() *specserver.Elements {
	if b.def == nil {
		return mustInstance(bidef.Definition(b.profile), b.instanceOptions())
	}
	return b.def
}

// SoftwareVersionFromString derives the numeric SoftwareVersion
// attribute (Matter §11.1.5.10, uint32) from a human-readable
// semver-style version string so both version attributes advertise the
// same release.
//
// matter.js has no string-to-numeric path — its default flow derives
// the string FROM the numeric value (matter.js packages/node/src/
// behaviors/basic-information/BasicInformationServer.ts:71
// `setDefault("softwareVersionString", state.softwareVersion.toString())`)
// so the pair can never diverge. This bridge's authoritative version is
// the build string, so the same "one release, two renderings" invariant
// is held by deriving in the opposite direction with a stable encoding:
//
//	numeric = major*1_000_000 + minor*1_000 + patch
//
// with each component clamped to 999 ("0.32.1" → 32_001, "1.2.3" →
// 1_002_003). The encoding is monotonic only inside the domain 0-999 per
// component: past it distinct versions collapse onto one number
// ("0.999.0" and "0.1000.0" both 999_000), so a release whose component
// passes 999 advertises no newer SoftwareVersion; a clamp is logged. Semver pre-release
// / build-metadata suffixes are dropped before parsing ("0.32.0-rc.1" → 32_000): a
// uint32 cannot express pre-release ordering and controllers only compare the numeric
// for update detection. A leading "v"/"V" is tolerated. Strings without a leading
// numeric major component ("dev", "") map deterministically to 1, and the result is
// floored at 1: SoftwareVersion is mandatory on the Root endpoint, and 0 is matter.js's
// development default (BasicInformationServer.ts:59) that its initializer warns about —
// a production bridge never advertises it.
func SoftwareVersionFromString(version string) uint32 {
	v := strings.TrimSpace(version)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	// Drop semver pre-release ("-rc.1") and build metadata ("+g4ad313").
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	var parts [3]uint32
	majorParsed := false
	for i, p := range strings.SplitN(v, ".", 4) {
		if i > 2 {
			break
		}
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil {
			// Stop at the first non-numeric component; what parsed so
			// far keeps the derivation deterministic ("0.32.x" → 32_000).
			break
		}
		if n > 999 {
			slog.Default().Warn("matter.basic_information.software_version_clamped", //nolint:forbidigo // a package function without a component logger
				slog.String("version", version), slog.Uint64("value", n))
			n = 999
		}
		parts[i] = uint32(n)
		majorParsed = true
	}
	if !majorParsed {
		return 1
	}
	n := parts[0]*1_000_000 + parts[1]*1_000 + parts[2]
	if n == 0 {
		return 1
	}
	return n
}

// validateBasicInfoAttributes emits slog debug diagnostics for suspicious
// configurations caught at construction time. All checks are defensive and
// advisory — none block construction, and each has a printable fallback, so
// they log at debug rather than warn to avoid operational noise.
func validateBasicInfoAttributes(cfg BasicInformationConfig, log *slog.Logger) {
	if cfg.UniqueID != "" && cfg.UniqueID == cfg.SerialNumber {
		log.Debug("matter.basic_information.validate",
			slog.String("field", "UniqueID/SerialNumber"),
			slog.String("reason", "pinned UniqueID equals SerialNumber — controller caches key on the pair, so they should differ"))
	}
	if cfg.SerialNumber != "" && cfg.SerialNumber == fmt.Sprintf("%04X-%04X", cfg.VendorID, cfg.ProductID) {
		// The check compares SerialNumber with the VendorID-ProductID
		// class identifier, not with UniqueID: a serial number that names
		// the product class is the same for every unit.
		log.Debug("matter.basic_information.validate",
			slog.String("field", "SerialNumber"),
			slog.String("reason", "SerialNumber looks like a class identifier (VendorID-ProductID) — it should name the unit"))
	}
	if strings.TrimSpace(cfg.VendorName) == "" {
		log.Debug("matter.basic_information.validate",
			slog.String("field", "VendorName"),
			slog.String("reason", "VendorName is empty — controllers may display an unknown vendor"))
	}
	if strings.TrimSpace(cfg.ProductName) == "" {
		log.Debug("matter.basic_information.validate",
			slog.String("field", "ProductName"),
			slog.String("reason", "ProductName is empty — controllers may display an unknown product"))
	}
	if cfg.HardwareVersionStr == "" {
		log.Debug("matter.basic_information.validate",
			slog.String("field", "HardwareVersionStr"),
			slog.String("reason", "HardwareVersionStr is empty — a fallback will be generated but callers should supply a real version string"))
	}
}

// defaultCapabilityMinima floors CaseSessionsPerFabric and
// SubscriptionsPerFabric at the Matter §11.1.5.20 minimum of 3, as matter.js
// packages/model/src/standard/elements/basic-information.element.ts:164-171
// at 2fc8945be constrains them (default 3), and gives the four revision-6
// minima their default. Without the floor, the zero value `{0, 0}` reaches the
// wire: a node that states it holds no session and no subscription.
func defaultCapabilityMinima(in CapabilityMinimaStruct) CapabilityMinimaStruct {
	out := in
	if out.CaseSessionsPerFabric < 3 {
		out.CaseSessionsPerFabric = 3
	}
	if out.SubscriptionsPerFabric < 3 {
		out.SubscriptionsPerFabric = 3
	}
	// matter.js BasicInformationServer.ts:27-30 / :78-87: each of the
	// rev-6 minima defaults to 20 when the node sets none. Found missing
	// by the CHIP Python harness (TC-IDM-2.3 reads ReadPathsSupported).
	for _, f := range []*uint16{
		&out.SimultaneousInvocationsSupported, &out.SimultaneousWritesSupported,
		&out.ReadPathsSupported, &out.SubscribePathsSupported,
	} {
		if *f == 0 {
			*f = capabilityMinimaRev6Default
		}
	}
	return out
}

// EncodeTLV implements spec.Encodable with the generated codec of
// basic-information.element.ts; a zero rev-6 field is left out, as the
// bridge's encoder did.
func (c CapabilityMinimaStruct) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	opt := func(v uint16) *uint16 {
		if v == 0 {
			return nil
		}
		return &v
	}
	bidef.CapabilityMinimaStruct{
		CaseSessionsPerFabric:            c.CaseSessionsPerFabric,
		SubscriptionsPerFabric:           c.SubscriptionsPerFabric,
		SimultaneousInvocationsSupported: opt(c.SimultaneousInvocationsSupported),
		SimultaneousWritesSupported:      opt(c.SimultaneousWritesSupported),
		ReadPathsSupported:               opt(c.ReadPathsSupported),
		SubscribePathsSupported:          opt(c.SubscribePathsSupported),
	}.EncodeTLV(enc, tag)
}

// capabilityMinimaRev6Default is matter.js's default for the four rev-6
// CapabilityMinima fields (DEFAULT_SIMULTANEOUS_INVOCATIONS_SUPPORTED …
// DEFAULT_SUBSCRIBE_PATHS_SUPPORTED, all 20).
const capabilityMinimaRev6Default uint16 = 20

// Compile-time assertions.
var (
	_ contract.ClusterServer              = (*BasicInformation)(nil)
	_ contract.ConfigurationVersionServer = (*BasicInformation)(nil)
	_ contract.EventReceiver              = (*BasicInformation)(nil)
	_ contract.ClusterDataVersion         = (*BasicInformation)(nil)
	_ contract.AttributeChangeNotifier    = (*BasicInformation)(nil)
)

// MatterRead implements [contract.ClusterServer].
func (b *BasicInformation) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.readLocked(attrID)
}

// valueLocked is what a read answers for attrID; b.mu is held.
func (b *BasicInformation) valueLocked(attrID datatype.AttributeID) any {
	v, _ := b.readLocked(attrID)
	return v
}

// readLocked is MatterRead with b.mu held.
func (b *BasicInformation) readLocked(attrID datatype.AttributeID) (any, bool) { //nolint:gocyclo,funlen // wire/dispatch table over many attribute/opcode cases
	switch attrID {
	case basicInfoAttrDataModelRevision:
		return b.dataModelRevision, true
	case basicInfoAttrVendorName:
		// matter.js basic-information.element.ts: VendorName constraint "max 32".
		return tlv.BoundedString{Value: b.vendorName, MaxBytes: 32}, true
	case basicInfoAttrVendorID:
		return b.vendorID, true
	case basicInfoAttrProductName:
		// matter.js basic-information.element.ts: ProductName constraint "max 32".
		return tlv.BoundedString{Value: b.productName, MaxBytes: 32}, true
	case basicInfoAttrProductID:
		return b.productID, true
	case basicInfoAttrNodeLabel:
		// matter.js basic-information.element.ts: NodeLabel constraint "max 32".
		return tlv.BoundedString{Value: b.nodeLabel, MaxBytes: 32}, true
	case basicInfoAttrLocation:
		// matter.js basic-information.element.ts: Location constraint "2".
		return tlv.BoundedString{Value: b.location, MaxBytes: 2}, true
	case basicInfoAttrHardwareVersion:
		return b.hardwareVersion, true
	case basicInfoAttrHardwareVersionStr:
		// matter.js basic-information.element.ts: HardwareVersionString constraint "1 to 64".
		return tlv.BoundedString{Value: b.hardwareString, MaxBytes: 64}, true
	case basicInfoAttrSoftwareVersion:
		return b.softwareVersion, true
	case basicInfoAttrSoftwareVersionStr:
		// matter.js basic-information.element.ts: SoftwareVersionString constraint "1 to 64".
		return tlv.BoundedString{Value: b.softwareString, MaxBytes: 64}, true
	// Optional attributes — return UnsupportedAttribute when unset so a
	// controller doesn't see a constraint-violating empty string
	// (ManufacturingDate has min=8). On a bridged endpoint, empty fields were
	// observed to fail Apple Home's service build with HAPErrorDomain Code=24
	// (docs/matter-ecosystem-observations.md).
	case basicInfoAttrManufacturingDate:
		if b.manufacturingDate == "" {
			return nil, false
		}
		return b.manufacturingDate, true
	case basicInfoAttrPartNumber:
		if b.partNumber == "" {
			return nil, false
		}
		return b.partNumber, true
	case basicInfoAttrProductURL:
		if b.productURL == "" {
			return nil, false
		}
		return b.productURL, true
	case basicInfoAttrProductLabel:
		if b.productLabel == "" {
			return nil, false
		}
		return b.productLabel, true
	case basicInfoAttrSerialNumber:
		// Served only when the host stated it: matter.js's
		// BasicInformationServer defaults no serialNumber
		// (BasicInformationServer.ts:54-75, :89-91 at 2fc8945be), and an
		// unset optional attribute is not listed (ValidatedElements.ts:252,
		// :270-278). No value is derived from UniqueID.
		if b.serialNumber == "" {
			return nil, false
		}
		return b.serialNumber, true
	// LocalConfigDisabled (0x10) is optional
	// (basic-information.element.ts:79) and matter.js's
	// BasicInformationServer sets no value for it
	// (BasicInformationServer.ts:41-118 at 2fc8945be), so the root serves
	// none. Reachable (0x11) is optional too (basic-information.element.ts:82)
	// and matter.js's BasicInformationServer gives it no value of its own
	// (setDefault, BasicInformationServer.ts:54-75; it reacts to one the
	// device set, reachable$Changed, :97-116). The root serves the constant true: the root is the node that
	// answers the read (notes/parity/by_design.md L3-PFAD-2). What Apple Home
	// showed without it stands in docs/matter-ecosystem-observations.md.
	case basicInfoAttrLocalConfigDisabled:
		return nil, false
	case basicInfoAttrReachable:
		return true, true
	case basicInfoAttrUniqueID:
		return b.uniqueID(), true
	case basicInfoAttrCapabilityMinima:
		return b.capabilityMinima, true
	case basicInfoAttrProductAppearance:
		if b.productAppearance == nil {
			return nil, false
		}
		return *b.productAppearance, true
	case basicInfoAttrSpecificationVersion:
		return b.specVersion, true
	case basicInfoAttrMaxPathsPerInvoke:
		return b.maxPathsPerInvoke, true
	case basicInfoAttrConfigurationVersion:
		return b.configurationVersion, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return b.inst().ReadGlobal(attrID)
	}
	return nil, false
}

// DeriveUniqueID computes the deterministic 32-character hex UniqueID
// for a bridge identity: VendorID + ProductID + label + SerialNumber.
// The value is a function of the identity alone. The derivation keeps the
// slot of a 16-byte salt, all zero, so the value stays byte-identical to
// the one earlier releases derived; the development rotation of UniqueIDs
// is the node's (node.Config.RotateUniqueIDs), which pins its own value
// through [BasicInformationConfig].UniqueID.
//
// Mirrors matter.js `BasicInformationServer.createUniqueId()` (32-char
// random a–zA–Z0–9 persisted with Quality "FN") in length and shape, but
// derives instead of randomising so a caller without a persistence layer
// still gets the same value on every boot. The previous
// `"%04X-%04X" % (vendorID, productID)` form (≤ 9 chars, identical across
// every go-fabric instance running the same test VendorID+ProductID) identified
// the product, not the device; that Apple Home refused the bridge for it is
// assumed. The hex output also satisfies the Matter Core Spec §11.1.5.19
// 32-byte UTF-8 ceiling.
//
// Exported so a caller that migrates to a persisted UniqueID
// ([Config.UniqueID]) can seed the store with the value the same
// identity produced before, instead of letting the attribute change
// underneath a controller that has already cached it.
func DeriveUniqueID(vendorID datatype.VendorID, productID uint16, label, serialNumber string) string {
	var salt [16]byte // the zero salt slot, see above
	h := sha256.Sum256(fmt.Appendf(nil, "%s|%04X|%04X|%s|%s",
		hex.EncodeToString(salt[:]), vendorID, productID, label, serialNumber))
	return hex.EncodeToString(h[:16])
}

// uniqueID returns the pinned [Config.UniqueID] when the caller supplied
// one and otherwise derives it via [DeriveUniqueID] from the identity
// fixed at construction — in particular the configured label, never the
// live [BasicInformation.nodeLabel] a controller can write, because
// UniqueID carries quality F (fixed for the lifetime of the device,
// Matter §11.1.5.19).
func (b *BasicInformation) uniqueID() string {
	if b.pinnedUniqueID != "" {
		return b.pinnedUniqueID
	}
	return DeriveUniqueID(b.vendorID, b.productID, b.identityLabel, b.serialNumber)
}

// writeChanged applies the write, changed when it committed a new
// NodeLabel or Location ([BasicInformation.commitLabel], whose comparison
// advances the server's own version).
func (b *BasicInformation) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	switch attrID {
	case basicInfoAttrNodeLabel:
		if err := b.checkLabelWrite(attrID, value); err != nil {
			return false, err
		}
		s, ok := value.(string)
		if !ok {
			return false, wrongWrittenType("NodeLabel", "string", value)
		}
		return b.commitLabel(ctx, attrID, s)
	case basicInfoAttrLocation:
		if err := b.checkLabelWrite(attrID, value); err != nil {
			return false, err
		}
		s, ok := value.(string)
		if !ok {
			return false, wrongWrittenType("Location", "string", value)
		}
		return b.commitLabel(ctx, attrID, s)
	}
	// Any other attribute: UNSUPPORTED_WRITE for a served read-only one,
	// UNSUPPORTED_ATTRIBUTE otherwise, as the definition judges them.
	_, err := b.inst().ValidateWrite(attrID, value, nil)
	return false, refusedWrite(fmt.Errorf("%w: 0x%04X", errBasicInfoUnknown, attrID), err)
}

// MatterWrite accepts NodeLabel and Location (Matter §11.1.5). Other
// attributes are read-only, and LocalConfigDisabled is not served (the
// bridge has no local configuration UI; matter.js's bridge sample leaves
// the optional attribute off the root as well, BasicInformationServer.ts
// sets no default for it) — a write answers UNSUPPORTED_ATTRIBUTE through
// the fall-through below, as the dispatcher answers it for an unlisted
// attribute before this method runs (the arm that accepted and discarded
// the value was unreachable).
//
// A write that moves the value is stored through the persistence hook,
// then served with its DataVersion advanced, and then reported to
// [BasicInformation.OnAttributeChange] with the origin the context
// carries (contract.OriginFrom): the dispatcher's OriginControllerWrite,
// or [BasicInformation.SetNodeLabel]'s OriginHostSet; an unchanged value
// and a store failure commit nothing (commitLabel). Mirrors matter.js's
// one commit path for a controller's write and a host's set of the
// behavior state, Datasource.ts at 2fc8945be: #computeStoredChanges
// (:1651-1686) collects the changed store fields (:1662-1670) and calls
// advanceVersion (:1672-1682), commit1 (:1444, store.set :1469) writes
// the store fields, and postCommit (:1494) emits the change events.
//
// It names the written attribute when [BasicInformation.writeChanged] reports a change.
func (b *BasicInformation) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := b.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// commitLabel sets NodeLabel or Location to s. An unchanged value commits
// nothing: no store write, no advance, no report — the write still
// succeeds. Mirrors matter.js Datasource.ts:1693-1711 at 2fc8945be
// (#noteIfChanged returns early when oldval === newval or
// isDeepEqual(newval, oldval)), so a commit without a change neither
// advances the version nor broadcasts (:1672-1682).
//
// A moved value is persisted first, through the persistence hook with
// the values the cluster is about to serve; only when the store accepted
// them does the cluster serve the value, advance its DataVersion and
// report the attribute with the context's origin. A store failure fails
// the write and changes nothing served: no advance, no report — the host
// gets the error, a controller's write FAILURE. Mirrors matter.js's
// commit order at 2fc8945be: commit1 (Datasource.ts:1424-1469) hands the
// changed store fields to store.set, commit2 (:1475-1489) makes the
// values canonical, postCommit (:1494-1532) emits the change events, and
// a failed store write rolls back (:1539-1550) to the canonical values
// with nothing emitted.
//
// writeMu holds from the compare through the store write to the set and
// the advance, so racing writers persist and serve in one order. The
// change takes its place among the others where the value is set, and is
// told after writeMu is released: a listener that writes the label does not
// deadlock on its own write.
func (b *BasicInformation) commitLabel(ctx context.Context, attrID datatype.AttributeID, s string) (changed bool, err error) {
	st, err := b.storeLabel(ctx, attrID, s)
	if st == nil {
		return false, err
	}
	st.Unlock()
	return true, nil
}

// storeLabel is commitLabel up to the telling: the hold it returns, whose
// locks are free, tells the change when it ends; nil when nothing changed.
func (b *BasicInformation) storeLabel(ctx context.Context, attrID datatype.AttributeID, s string) (*cluster.Storing, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.RLock()
	label, loc, persist := b.nodeLabel, b.location, b.onPersistentWrite
	b.mu.RUnlock()
	cur := &label
	if attrID == basicInfoAttrLocation {
		cur = &loc
	}
	if *cur == s {
		return nil, nil
	}
	*cur = s
	if persist != nil {
		if err := persist(ctx, label, loc); err != nil {
			return nil, fmt.Errorf("core: BasicInformation 0x%04X write not persisted: %w", attrID, err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.changes.Locked(&b.mu)
	before := changetx.Snapshot([]datatype.AttributeID{attrID}, b.valueLocked)
	if attrID == basicInfoAttrLocation {
		b.location = s
	} else {
		b.nodeLabel = s
	}
	b.dataVersion.Bump()
	st.NotifyValues(ctx, contract.OriginFrom(ctx), changetx.Changed(before, b.valueLocked))
	return st, nil
}

// checkLabelWrite holds a NodeLabel or Location write to the attribute's
// constraint — NodeLabel "max 32", Location "2"
// (packages/model/src/standard/elements/basic-information.element.ts:36,
// :40 at 2fc8945be) — and refuses a violation with CONSTRAINT_ERROR, as
// matter.js's string-length validator does. Mirrors matter.js
// packages/node/src/behavior/state/validation/constraint.ts:204-215 at
// 2fc8945be (ConstraintError, "String length of … is not within bounds");
// the refusal used to surface as FAILURE. A value that is no string — the
// bridge's stand-in for a string its schema refused, one too long before
// its IS1 among them — is CONSTRAINT_ERROR as well, the definition's
// verdict on a value of the wrong Go type.
func (b *BasicInformation) checkLabelWrite(attrID datatype.AttributeID, value any) error {
	if _, err := b.inst().CheckValue(attrID, value, nil); err != nil {
		return refusedWrite(fmt.Errorf("core: BasicInformation 0x%04X write of a %T", attrID, value), err)
	}
	return nil
}

// MatterInvoke always rejects — BasicInformation has no commands.
func (b *BasicInformation) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: BasicInformation has no commands (got 0x%02X)", cmdID)
}

// SetNodeLabel is the host's write of NodeLabel at run time — a rename
// that reaches controllers without a restart. It has a controller's write
// semantics, through [BasicInformation.MatterWrite]: the value is held to
// the attribute's constraint (refused with CONSTRAINT_ERROR as a
// controller's write is), set, the DataVersion advanced, the persistence
// hook run ([BasicInformation.SetOnPersistentWrite]) and the change
// reported to [BasicInformation.OnAttributeChange] with
// contract.OriginHostSet — whatever origin ctx carries, the host's write
// is the host's. A host reaches it as node.Node.SetNodeLabel.
// matter.js has no separate host API: a host assigns
// state.basicInformation.nodeLabel, which BasicInformationServer.ts:68 at
// 2fc8945be only defaults (setDefault to the productName), and the
// datasource persists the non-volatile attribute (quality N,
// basic-information.element.ts:35-38 at 2fc8945be, NodeLabel "max 32") and
// reports the change as it does a controller's write.
//
// [BasicInformation.RestoreNodeLabel] is the boot-time restore and stays
// distinct: it neither persists nor reports.
//
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the persistence hook and the listeners see it.
func (b *BasicInformation) SetNodeLabel(ctx context.Context, label string) error {
	_, err := b.MatterWrite(contract.WithOrigin(hostcall.Enter(ctx), contract.OriginHostSet), basicInfoAttrNodeLabel, label)
	return err
}

// RestoreNodeLabel is the boot-time restore of a persisted NodeLabel (a
// controller's or the host's earlier write, node.New reads it back before
// the node serves), as [BasicInformation.RestoreConfigurationVersion]
// restores its value. A label longer than its 32 bytes in UTF-8 — one
// stored while the bound counted UTF-16 code units — is first cut to them
// between two runes, with a warning, and the cut label is stored with the
// next write of NodeLabel or Location ([BasicInformation.SetOnPersistentWrite]
// stores both); until then each restore cuts it again. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:124-163 at
// 2fc8945be (shortenStoredStrings at load, #4995). Held to the
// attribute's constraint as the Matter write path is
// ([BasicInformation.checkLabelWrite], CONSTRAINT_ERROR).
// Does NOT fire the persistence hook — restores must not echo
// back into the store — and neither advances the DataVersion nor reports
// a change: nothing has been served yet. A run-time rename is
// [BasicInformation.SetNodeLabel].
func (b *BasicInformation) RestoreNodeLabel(s string) error {
	s = b.shortenStored(basicInfoAttrNodeLabel, s)
	if err := b.checkLabelWrite(basicInfoAttrNodeLabel, s); err != nil {
		return err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	b.nodeLabel = s
	b.mu.Unlock()
	return nil
}

// shortenStored cuts a stored string attribute's value to its numeric
// maximum in UTF-8 bytes, between two runes, and warns when it cut — as
// matter.js's datasource does with a stored value at load
// (Datasource.ts:149-165 at 2fc8945be; a bound that is not a numeric
// maximum leaves the value, :150-153). NodeLabel and Location are not
// secret in the model, so the warning shows both values, as matter.js's
// does for a value outside a secret container.
func (b *BasicInformation) shortenStored(attrID datatype.AttributeID, s string) string {
	a := bidef.Definition(b.profile).Attribute(attrID)
	if a == nil || !a.Constraint.Max.IsInt() {
		return s
	}
	limit := int(a.Constraint.Max.Int)
	cut := truncateUTF8(s, limit)
	if cut != s {
		b.logger().Warn("core: BasicInformation: shortened the stored value to its bound in UTF-8 bytes",
			slog.String("name", a.Name), slog.Int("max_bytes", limit), slog.String("stored", s), slog.String("value", cut))
	}
	return cut
}

// OTANodeInformation is what the OTA Software Update Requestor reads from
// the root's BasicInformation (matter.js OtaSoftwareUpdateRequestorServer.ts
// #basicInformationState, :1258-1264). LocalConfigDisabled reads false: the
// root does not serve it (see MatterRead).
func (b *BasicInformation) OTANodeInformation() OTANodeInformation {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OTANodeInformation{
		VendorID:              b.vendorID,
		ProductID:             b.productID,
		SoftwareVersion:       b.softwareVersion,
		SoftwareVersionString: b.softwareString,
		HardwareVersion:       b.hardwareVersion,
		Location:              b.location,
	}
}

// SetSoftwareVersion sets SoftwareVersion and SoftwareVersionString to the
// release the node now runs — after an applied OTA update. The string is
// held to its "1 to 64" (basic-information.element.ts). Each attribute
// whose value differs is reported to the server's change listeners with
// the host's origin, and the DataVersion advances once when one does; the
// values held change nothing. Mirrors matter.js: a change of the state is
// broadcast whoever makes it (ServerBehaviorBacking.ts:167-172, suppressed
// only for changesOmitted and quieter, :233-246; SoftwareVersion is
// neither, basic-information.element.ts:51-52), and a value equal to the
// held one advances nothing and names nothing (Datasource.ts:1672-1673,
// :1692-1697 at 2fc8945be). ctx is the host's, entered as
// [BasicInformation.SetNodeLabel] enters it; the listeners see it.
func (b *BasicInformation) SetSoftwareVersion(ctx context.Context, version uint32, versionString string) error {
	ctx = hostcall.Enter(ctx)
	if versionString == "" || len(versionString) > 64 {
		return fmt.Errorf("core: SoftwareVersionString must be 1 to 64 bytes (got %d)", len(versionString))
	}
	st := b.changes.Lock(&b.mu)
	defer st.Unlock()
	before := changetx.Snapshot([]datatype.AttributeID{basicInfoAttrSoftwareVersion, basicInfoAttrSoftwareVersionStr}, b.valueLocked)
	b.softwareVersion, b.softwareString = version, versionString
	changed := changetx.Changed(before, b.valueLocked)
	if len(changed) == 0 {
		return nil
	}
	b.dataVersion.Bump()
	st.NotifyValues(ctx, contract.OriginHostSet, changed)
	return nil
}

// locationUnset is the Location of a node whose country nobody stated.
const locationUnset = "XX"

// currentLocation is the Location the server serves.
func (b *BasicInformation) currentLocation() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.location
}

// ResetLocation returns Location to the value the server was built with, as
// a factory reset does, stored and reported as the host's write. ctx is the
// host's, entered as [BasicInformation.SetNodeLabel] enters it.
func (b *BasicInformation) ResetLocation(ctx context.Context) error {
	_, err := b.MatterWrite(contract.WithOrigin(hostcall.Enter(ctx), contract.OriginHostSet), basicInfoAttrLocation, b.factoryLocation)
	return err
}

// RestoreLocation is the boot-time restore of a persisted Location (a
// controller's earlier write). Held to the attribute's constraint as the
// Matter write path is ([BasicInformation.checkLabelWrite]); does NOT fire the persistence hook, advance the DataVersion or report a
// change.
func (b *BasicInformation) RestoreLocation(s string) error {
	s = b.shortenStored(basicInfoAttrLocation, s)
	if err := b.checkLabelWrite(basicInfoAttrLocation, s); err != nil {
		return err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	b.location = s
	b.mu.Unlock()
	return nil
}

// SetOnPersistentWrite wires the store of the non-volatile ("N"
// quality, Matter §11.1.6) attributes — NodeLabel and Location. A write
// that moves either calls fn with the values the cluster is about to
// serve, before it serves them; fn returns the store's error, and a
// non-nil one fails the write with nothing served changed (see
// commitLabel). The daemon persists them so a commissioner-set label
// survives a restart; matter.js gets the same via its persistent
// behavior state. Pass nil to detach. fn gets the write's context with
// its cancellation — a controller's write request, or the host's entered
// context of [BasicInformation.SetNodeLabel]: the store's error fails the
// write, so a store that gives up on a cancelled context fails it too.
func (b *BasicInformation) SetOnPersistentWrite(fn func(ctx context.Context, nodeLabel, location string) error) {
	b.mu.Lock()
	b.onPersistentWrite = fn
	b.mu.Unlock()
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the subscribe-able attributes.
func (b *BasicInformation) MatterDescribe() contract.ClusterDescription {
	d := b.inst().MatterDescribe()
	d.ID = basicInfoClusterID
	d.Reportable = []datatype.AttributeID{
		basicInfoAttrNodeLabel,
		basicInfoAttrLocation,
		basicInfoAttrReachable,
	}
	return d
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// NodeLabel or Location write, a controller's or the host's
// ([BasicInformation.SetNodeLabel]). The bridge marks the attribute for
// the subscriptions that cover it and tells the node's observers; the
// root's DataVersion this server advanced itself before it fired. cb gets
// the context of the write or of the host's call, without its
// cancellation.
func (b *BasicInformation) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return b.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (b *BasicInformation) SettleChanges(ctx context.Context) { b.changes.SettleChanges(ctx) }

// MatterDataVersion implements [contract.ClusterDataVersion].
// Bumped on every successful NodeLabel / Location write so
// DataVersionFilter evaluation correctly detects the cluster
// changed; controllers cache via this counter and skip the cluster on
// re-reads when it stays unchanged.
func (b *BasicInformation) MatterDataVersion() datatype.DataVersion {
	return b.dataVersion.Current()
}

// SetMatterEventEmitter implements [contract.EventReceiver].
// Called by the bridge during topology assembly so the emit methods can
// fire their events without the cluster holding a direct reference to
// the bridge. Idempotent — re-wiring during topology rebuild replaces
// the emitter cleanly.
func (b *BasicInformation) SetMatterEventEmitter(emitter contract.EventEmitter) {
	b.mu.Lock()
	b.emitter = emitter
	b.mu.Unlock()
}

// SetEndpoint stamps the endpoint id this BasicInformation server is
// mounted on. Matter events carry the (endpoint, cluster, event) triple
// so the commissioner can fan them out to the right subscription path.
// The root endpoint is always 0 in standard topologies, but the bridge
// injects the real value here so the cluster does not hard-code it.
func (b *BasicInformation) SetEndpoint(endpoint datatype.EndpointNumber) {
	b.mu.Lock()
	b.endpoint = endpoint
	b.mu.Unlock()
}

// EmitStartUp fires the Matter §11.1.6.1 StartUp event (id 0x0000,
// priority Critical) with the current SoftwareVersion. No-op when the
// emitter has not been wired yet — the daemon calls this once at startup
// after topology assembly. Mirrors matter.js
// packages/node/src/behaviors/basic-information/BasicInformationServer.ts
// where the startup event is emitted with the softwareVersion value.
//
// ctx is the host's, entered as [BasicInformation.SetNodeLabel] enters
// it; the event emitter sees it.
func (b *BasicInformation) EmitStartUp(ctx context.Context) {
	b.mu.RLock()
	emitter := b.emitter
	endpoint := b.endpoint
	swVersion := b.softwareVersion
	b.mu.RUnlock()
	if emitter == nil {
		b.logger().Warn("matter.basic_information.emit_startup_skipped",
			slog.String("reason", "emitter nil — wiring race"))
		return
	}
	b.logger().Info("matter.basic_information.emit_startup",
		slog.Any("endpoint", endpoint), slog.Any("sw_version", swVersion))
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, basicInfoClusterID, basicInfoEventStartUp,
		bidef.StartUpEvent{SoftwareVersion: swVersion},
		b.inst().EventPriority(basicInfoEventStartUp))
}

// EmitShutDown fires the Matter §11.1.6.2 ShutDown event (id 0x0001,
// priority Critical, no fields). No-op when the emitter has not been
// wired yet — the daemon calls this in its shutdown hook. Mirrors
// matter.js basic-information.element.ts:111 at 2fc8945be.
// ctx is the host's, entered as [BasicInformation.EmitStartUp] enters it.
func (b *BasicInformation) EmitShutDown(ctx context.Context) {
	b.mu.RLock()
	emitter := b.emitter
	endpoint := b.endpoint
	b.mu.RUnlock()
	if emitter == nil {
		return
	}
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, basicInfoClusterID, basicInfoEventShutDown,
		bidef.ShutDownEvent{},
		b.inst().EventPriority(basicInfoEventShutDown))
}

// EmitLeave fires the Matter §11.1.6.3 Leave event (id 0x0002, priority
// Info) with the given fabricIndex. Called by the OperationalCredentials
// cluster's RemoveFabric handler so subscribers learn which fabric
// departed. No-op when the emitter has not been wired yet.
// ctx is the caller's — the RemoveFabric command's — entered as
// [BasicInformation.EmitStartUp] enters it.
func (b *BasicInformation) EmitLeave(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.mu.RLock()
	emitter := b.emitter
	endpoint := b.endpoint
	b.mu.RUnlock()
	if emitter == nil {
		return
	}
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, basicInfoClusterID, basicInfoEventLeave,
		bidef.LeaveEvent{FabricIndex: fabricIndex},
		b.inst().EventPriority(basicInfoEventLeave))
}

// EmitReachableChanged fires the Matter §11.1.6.4 ReachableChanged event
// (id 0x0003, priority Info) when the Reachable attribute transitions.
// The event conformance is "Reachable", meaning it is defined whenever the
// Reachable attribute is present. For the Root endpoint and BDBI clusters
// Reachable is always exposed, so the host calls this at each change of the
// reachability of the bridge or of a bridged device.
// No-op when the emitter has not been wired yet.
// ctx is the host's, entered as [BasicInformation.EmitStartUp] enters it.
func (b *BasicInformation) EmitReachableChanged(ctx context.Context, reachable bool) {
	b.mu.RLock()
	emitter := b.emitter
	endpoint := b.endpoint
	b.mu.RUnlock()
	if emitter == nil {
		return
	}
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, basicInfoClusterID, basicInfoEventReachableChanged,
		bdbidef.ReachableChangedEvent{ReachableNewValue: reachable},
		b.inst().EventPriority(basicInfoEventReachableChanged))
}

// IncreaseConfigurationVersion raises ConfigurationVersion by one — call it
// when the node's functionality changes, e.g. a bridged device added or
// removed — and returns the new value for the host to persist and hand back
// as BasicInformationConfig.ConfigurationVersion: the version may never
// decrease. The uint32 wraps to 1, never 0. Mirrors matter.js
// BasicInformationServer.increaseConfigurationVersion /
// nextConfigurationVersion. Subscribers learn of it through the owner's
// attribute-change path (bridge.Bridge.IncreaseNodeConfigurationVersion),
// which reports it under the ctx it was handed; the server itself reports
// nothing and does not read ctx.
func (b *BasicInformation) IncreaseConfigurationVersion(context.Context) uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.configurationVersion++
	if b.configurationVersion == 0 {
		b.configurationVersion = 1
	}
	b.dataVersion.Bump()
	return b.configurationVersion
}

// RestoreConfigurationVersion installs a ConfigurationVersion the host
// persisted from an earlier IncreaseConfigurationVersion; it never lowers
// the current value, since the version may not decrease.
func (b *BasicInformation) RestoreConfigurationVersion(v uint32) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v > b.configurationVersion {
		b.configurationVersion = v
		b.dataVersion.Bump()
	}
}

// logger is the BasicInformation's logger; a value built without its constructor
// logs through slog.Default().
func (b *BasicInformation) logger() *slog.Logger {
	if b.log != nil {
		return b.log
	}
	return slog.Default()
}

// clonePtr is a copy of *p behind a new pointer, nil for nil: a config
// value the server keeps is not shared with the caller.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
