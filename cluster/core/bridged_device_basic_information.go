// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Parts of this file are ported from matter.js:
//   - packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts: an error text.

// BridgedDeviceBasicInformation implements the Matter cluster
// (0x0039) per Matter Core Specification 1.5.1 §9.13. Mandatory on
// every bridged endpoint. It mirrors the relevant subset of
// BasicInformation (vendor/product/version metadata) plus the
// bridge-specific Reachable + ReachableChanged event surface.
//
// One server serves a bridged device for as long as it is part of the
// topology, and it holds the device's state itself: Reachable, the
// NodeLabel and the ConfigurationVersion. Mirrors matter.js, where
// reachable is the state of the bridged server
// (BridgedDeviceBasicInformationServer.ts:129-132 at effbe2151, default
// true; here [BridgedConfig].Reachable states the first value). A change of
// that state emits what matter.js emits —
// ReachableChanged from the server itself (:37, :100-102) — and is
// reported to the [contract.AttributeChangeNotifier] listeners, which the
// bridge subscribes to advance the cluster's DataVersion and mark the
// attribute for the subscriptions (review E17, finding 133).
//
// Compared to BasicInformation:
//
//   - No DataModelRevision / SpecificationVersion / CapabilityMinima
//     (they live on the root endpoint only).
//   - Reachable is mutable based on bridged-device availability.
//   - UniqueID is mandatory (vs. optional on BasicInformation).
type BridgedDeviceBasicInformation struct {
	// log is the cluster's logger ([BridgedConfig.Logger]; slog.Default() when nil).
	log *slog.Logger
	// mu guards every field below it but the ones with a lock of their own.
	mu sync.RWMutex
	// def is the generated definition bound to the optional attributes
	// this instance serves (see instanceOptions); rebound under mu when
	// the set changes.
	def *specserver.Elements
	// configVersion is the ConfigurationVersion; 0 is not enabled.
	configVersion uint32
	// reachMu orders SetReachable calls from the compare through the
	// event: the last ReachableChanged emitted carries the value
	// Reachable holds (review II, R4-conc-4156). Taken before mu.
	reachMu sync.Mutex

	// dataVersion tracks a per-cluster counter for callers that read the
	// server alone; on a bridged endpoint the endpoint keeps the version
	// the dispatcher reports (endpoint.ClusterDataVersion).
	dataVersion contract.DataVersionTracker

	saveNodeLabel func(context.Context, string) error
	// writeMu serialises the NodeLabel's writes — a controller's and the
	// host's — from the comparison through the store and the set, so the
	// label served is the label stored last (R2-P5-apidev-16, decision
	// 226, F-db021da0-43). Taken before mu.
	writeMu sync.Mutex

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
	uniqueID          string
	// name is the label served while none is written and the host gave
	// no name (BridgedConfig.NodeLabel); nodeLabelStated that the host
	// stated NodeLabel, an empty label included.
	name            string
	nodeLabelStated bool

	// Mutable state.
	// written is the NodeLabel a controller or the host wrote (or the
	// host restored); hostName the host's current name, served while none
	// is written. nil: none.
	written   *string
	hostName  *string
	reachable bool

	// endpoint and emitter are wired by the bridge ([SetMatterEventEmitter],
	// [SetEndpoint]) so [SetReachable] can fire the ReachableChanged event
	// at the right (endpoint, cluster, event) triple.
	endpoint datatype.EndpointNumber
	emitter  contract.EventEmitter

	// listenMu guards listeners and nextListener.
	listenMu     sync.Mutex
	listeners    map[uint64]func(context.Context, contract.Change)
	nextListener uint64
}

// Cluster ID + revision per Matter §9.13.
// Cluster ID, revision, attribute and event ids: the generated
// definition's (cluster/spec/bridgeddevicebasicinformation, ADR 0013,
// from matter.js bridged-device-basic-information.element.ts). The
// attribute and event lists, the ReachableChanged priority, the write
// privilege and the statuses of a refused write come from it as well.
const (
	bridgedBasicInfoClusterID       = bdbidef.ClusterID
	bridgedBasicInfoClusterRevision = bdbidef.Revision

	bridgedBasicInfoAttrVendorName         = bdbidef.AttrVendorName
	bridgedBasicInfoAttrVendorID           = bdbidef.AttrVendorId
	bridgedBasicInfoAttrProductName        = bdbidef.AttrProductName
	bridgedBasicInfoAttrProductID          = bdbidef.AttrProductId
	bridgedBasicInfoAttrNodeLabel          = bdbidef.AttrNodeLabel
	bridgedBasicInfoAttrHardwareVersion    = bdbidef.AttrHardwareVersion
	bridgedBasicInfoAttrHardwareVersionStr = bdbidef.AttrHardwareVersionString
	bridgedBasicInfoAttrSoftwareVersion    = bdbidef.AttrSoftwareVersion
	bridgedBasicInfoAttrSoftwareVersionStr = bdbidef.AttrSoftwareVersionString
	bridgedBasicInfoAttrManufacturingDate  = bdbidef.AttrManufacturingDate
	bridgedBasicInfoAttrPartNumber         = bdbidef.AttrPartNumber
	bridgedBasicInfoAttrProductURL         = bdbidef.AttrProductUrl
	bridgedBasicInfoAttrProductLabel       = bdbidef.AttrProductLabel
	bridgedBasicInfoAttrSerialNumber       = bdbidef.AttrSerialNumber
	bridgedBasicInfoAttrReachable          = bdbidef.AttrReachable
	bridgedBasicInfoAttrUniqueID           = bdbidef.AttrUniqueId
	bridgedBasicInfoAttrProductAppearance  = bdbidef.AttrProductAppearance
	// ConfigurationVersion, conformance "[Rev >= v6]". Apple iOS 18.4+
	// probes for it via HMHome's bridge-validator and surfaces an
	// "Outdated configuration" warning when absent.
	bridgedBasicInfoAttrConfigurationVersion = bdbidef.AttrConfigurationVersion

	// bridgedBasicInfoEventReachableChanged is the event (0x03, info,
	// "M") that fires when [SetReachable] flips the reachable flag.
	bridgedBasicInfoEventReachableChanged = bdbidef.EventReachableChanged
)

// Exported cluster / event identifiers.
const (
	// BridgedDeviceBasicInformationClusterID is the cluster ID (0x0039).
	BridgedDeviceBasicInformationClusterID = bridgedBasicInfoClusterID
	// EventReachableChanged is the §9.13.6 ReachableChanged event ID
	// (0x0003).
	EventReachableChanged = bridgedBasicInfoEventReachableChanged
)

// errBridgedBasicInfoUnknown is returned for unsupported writes /
// unknown attributes.
var errBridgedBasicInfoUnknown = spec.Errorf(contract.StatusUnsupportedWrite, "core: BridgedDeviceBasicInformation unknown / read-only attribute")

// BridgedConfig carries the bridged device's description. Reachable +
// UniqueID are mandatory; the rest, NodeLabel included, are optional —
// matter.js: "All attributes are optional except for the "reachable"
// attribute" (BridgedDeviceBasicInformationServer.ts:20 at effbe2151, a
// comment). The unique id is "Rev >= v4, O", mandatory at the cluster's
// revision 6 (bridged-device-basic-information.element.ts:20, :43), the
// node label's conformance "O" (:30). An empty NodeLabel is served as the empty string;
// a controller may write its own.
type BridgedConfig struct {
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
	ManufacturingDate  string
	PartNumber         string
	SerialNumber       string
	UniqueID           string
	// NodeLabel is the label served while none is written
	// ([BridgedDeviceBasicInformation.SetNodeLabel], a controller's write,
	// [BridgedDeviceBasicInformation.RestoreNodeLabel]) and the host gave
	// no name ([BridgedDeviceBasicInformation.SetHostName]).
	NodeLabel string
	// NodeLabelStated reports that the host stated NodeLabel, an empty
	// label included. NodeLabel is served when the label served is not
	// empty or the host stated it; otherwise the attribute is not served —
	// not listed, not read, a write answers UNSUPPORTED_ATTRIBUTE (review
	// II, F-db021da0-28, decision 143).
	NodeLabelStated bool
	Reachable       bool
	// ConfigurationVersion enables the attribute with this value; zero
	// leaves it disabled — not served, and
	// [BridgedDeviceBasicInformation.IncreaseConfigurationVersion] refuses
	// with [ErrConfigurationVersionNotEnabled]. Mirrors matter.js, where a
	// bridged device's ConfigurationVersion is enabled "by providing an
	// initial value" (BridgedDeviceBasicInformationServer.ts:22-23 at
	// effbe2151) and the increase throws when it is not
	// (:65-70).
	ConfigurationVersion uint32
	// SaveNodeLabel, when set, stores a NodeLabel before the server holds
	// it — a controller's write that passed validation and differs from
	// the label served, or the host's [BridgedDeviceBasicInformation.SetNodeLabel].
	// Its error refuses the write: a controller's write fails (FAILURE)
	// and the server keeps serving the label it held. The store-error rule
	// of store/doc.go. It runs under the server's write lock: a
	// SaveNodeLabel that writes the NodeLabel of this server deadlocks.
	SaveNodeLabel func(ctx context.Context, label string) error
	// Logger receives the cluster's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// ErrConfigurationVersionNotEnabled is the refusal of
// [BridgedDeviceBasicInformation.IncreaseConfigurationVersion] on a server
// whose ConfigurationVersion is not enabled ([BridgedConfig.ConfigurationVersion]).
var ErrConfigurationVersionNotEnabled = errors.New("core: ConfigurationVersion is not enabled on this bridged device")

// NewBridgedDeviceBasicInformation constructs the cluster from cfg.
// UniqueID is mandatory, and a VendorID above 0xFFF4 is refused
// ([CheckBridgedVendorID]).
//
// SerialNumber and NodeLabel are served only when the host stated them. Mirrors matter.js
// packages/node/src/behavior/cluster/ValidatedElements.ts:252-278 (an optional attribute is listed only
// when its state holds a value) and BridgedDeviceBasicInformationServer.ts:39-43 (only uniqueId is
// backfilled). A SerialNumber equal to UniqueID is what matter.js warns about
// (basic-information-validators.ts:42-44), so none is derived from it.
func NewBridgedDeviceBasicInformation(cfg BridgedConfig) (*BridgedDeviceBasicInformation, error) {
	if err := checkBridgedConfig(cfg); err != nil {
		return nil, err
	}
	b := &BridgedDeviceBasicInformation{
		log:           cmp.Or(cfg.Logger, slog.Default()),
		reachable:     cfg.Reachable,
		configVersion: cfg.ConfigurationVersion,
	}
	b.describeLocked(cfg)
	validateBridgedBasicInfoAttributes(cfg, b.log)
	return b, nil
}

// checkBridgedConfig refuses a description the server cannot serve.
func checkBridgedConfig(cfg BridgedConfig) error {
	if cfg.UniqueID == "" {
		return errors.New("core: BridgedDeviceBasicInformation Config.UniqueID must be non-empty")
	}
	return CheckBridgedVendorID(cfg.VendorID, cfg.VendorID != 0)
}

// Describe replaces the server's description with cfg's — the attributes
// the host states, the label served while none is written, the UniqueID
// and the store — and keeps its state: Reachable, a written label, the
// host's name and the ConfigurationVersion. cfg.Reachable is not read; a
// cfg.ConfigurationVersion above the current one is restored
// ([BridgedDeviceBasicInformation.RestoreConfigurationVersion]). The
// endpoint describes the server again when a reassembly states the device
// anew. A description the server cannot serve is refused and changes
// nothing.
func (b *BridgedDeviceBasicInformation) Describe(cfg BridgedConfig) error {
	if err := checkBridgedConfig(cfg); err != nil {
		return err
	}
	b.mu.Lock()
	b.describeLocked(cfg)
	b.configVersion = max(b.configVersion, cfg.ConfigurationVersion)
	b.rebindLocked()
	b.mu.Unlock()
	return nil
}

// describeLocked takes cfg's description; b.mu is held or b is new.
func (b *BridgedDeviceBasicInformation) describeLocked(cfg BridgedConfig) {
	b.vendorName = cfg.VendorName
	b.vendorID = cfg.VendorID
	b.productName = cfg.ProductName
	b.productID = cfg.ProductID
	b.productLabel = cfg.ProductLabel
	b.productURL = cfg.ProductURL
	b.productAppearance = clonePtr(cfg.ProductAppearance)
	b.hardwareVersion = cfg.HardwareVersion
	b.hardwareString = cfg.HardwareVersionStr
	b.softwareVersion = cfg.SoftwareVersion
	b.softwareString = cfg.SoftwareVersionStr
	b.manufacturingDate = cfg.ManufacturingDate
	b.partNumber = cfg.PartNumber
	b.serialNumber = cfg.SerialNumber
	b.uniqueID = cfg.UniqueID
	b.name = cfg.NodeLabel
	b.nodeLabelStated = cfg.NodeLabelStated
	b.saveNodeLabel = cfg.SaveNodeLabel
	b.rebindLocked()
}

// rebindLocked binds the definition to the optional attributes served
// now; b.mu is held.
func (b *BridgedDeviceBasicInformation) rebindLocked() {
	b.def = mustInstance(bdbidef.Definition, b.instanceOptions())
}

// labelLocked is the NodeLabel served: the written label, else the host's
// name, else the description's; b.mu is held.
func (b *BridgedDeviceBasicInformation) labelLocked() string {
	switch {
	case b.written != nil:
		return *b.written
	case b.hostName != nil:
		return *b.hostName
	}
	return b.name
}

// nodeLabelServedLocked reports whether NodeLabel is served: the host
// stated it, or the label served is not empty; b.mu is held.
func (b *BridgedDeviceBasicInformation) nodeLabelServedLocked() bool {
	return b.nodeLabelStated || b.labelLocked() != ""
}

// instanceOptions declares the optional attributes this instance serves:
// UniqueID ("Rev >= v4, O": mandatory at the cluster's revision 6)
// always, ConfigurationVersion ("[Rev >= v6]") when enabled, NodeLabel
// (writable) and every other optional one only when the host set it —
// Apple Home's HAP service mapper validates per-attribute constraints
// (e.g. ManufacturingDate min=8) against every attribute the cluster
// advertises, even if it would surface as the empty string; matter.js's
// bridged sample owns an attribute only when the application set it.
// b.mu is held.
func (b *BridgedDeviceBasicInformation) instanceOptions() specserver.Selection {
	opts := specserver.Selection{Attributes: []datatype.AttributeID{bridgedBasicInfoAttrUniqueID}}
	for _, o := range []struct {
		set  bool
		attr datatype.AttributeID
	}{
		{b.configVersion != 0, bridgedBasicInfoAttrConfigurationVersion},
		{b.nodeLabelServedLocked(), bridgedBasicInfoAttrNodeLabel},
		{b.vendorName != "", bridgedBasicInfoAttrVendorName},
		{b.vendorID != 0, bridgedBasicInfoAttrVendorID},
		{b.productName != "", bridgedBasicInfoAttrProductName},
		{b.productID != 0, bridgedBasicInfoAttrProductID},
		{b.hardwareVersion != 0, bridgedBasicInfoAttrHardwareVersion},
		{b.hardwareString != "", bridgedBasicInfoAttrHardwareVersionStr},
		{b.softwareVersion != 0, bridgedBasicInfoAttrSoftwareVersion},
		{b.softwareString != "", bridgedBasicInfoAttrSoftwareVersionStr},
		{b.manufacturingDate != "", bridgedBasicInfoAttrManufacturingDate},
		{b.partNumber != "", bridgedBasicInfoAttrPartNumber},
		{b.productURL != "", bridgedBasicInfoAttrProductURL},
		{b.productLabel != "", bridgedBasicInfoAttrProductLabel},
		{b.serialNumber != "", bridgedBasicInfoAttrSerialNumber},
		{b.productAppearance != nil, bridgedBasicInfoAttrProductAppearance},
	} {
		if o.set {
			opts.Attributes = append(opts.Attributes, o.attr)
		}
	}
	return opts
}

// inst returns the bound definition; an instance not built by
// NewBridgedDeviceBasicInformation binds it on first use. b.mu is not held.
func (b *BridgedDeviceBasicInformation) inst() *specserver.Elements {
	b.mu.RLock()
	def := b.def
	b.mu.RUnlock()
	if def != nil {
		return def
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.def == nil {
		b.rebindLocked()
	}
	return b.def
}

// validateBridgedBasicInfoAttributes emits slog warnings for suspicious
// BridgedConfig values caught at construction time. All checks are
// defensive diagnostics; none block construction.
func validateBridgedBasicInfoAttributes(cfg BridgedConfig, log *slog.Logger) {
	// Warn when a stated SerialNumber equals UniqueID, so operators can
	// identify over-reused identifiers in multi-device setups.
	if cfg.SerialNumber != "" && cfg.SerialNumber == cfg.UniqueID {
		log.Warn(
			"matter.bridged_device_basic_information.validate",
			slog.String("field", "SerialNumber"),
			slog.String("reason", "SerialNumber equals UniqueID — they should differ for controller caches"),
			slog.String("value", cfg.UniqueID),
		)
	}
}

// ErrBridgedIdentity is the refusal of a VendorID or ProductID that is
// no device identity ([CheckBridgedVendorID], [CheckBridgedProductID]).
var ErrBridgedIdentity = errors.New("core: BridgedDeviceBasicInformation identity")

// CheckBridgedVendorID refuses a stated VendorID of 0 or above 0xFFF4 —
// stated, because 0 is also the unset value of [BridgedConfig.VendorID].
// Mirrors matter.js basic-information-validators.ts:32-36 at effbe2151
// (validateBasicInfoAttributes throws ImplementationError when vendorId is
// set and 0 or above 0xfff4, for the bridged server as for the root, W2-D5c).
func CheckBridgedVendorID(id datatype.VendorID, stated bool) error {
	if stated && (id == 0 || id > 0xFFF4) {
		return fmt.Errorf("%w: VendorID 0x%04X is outside 0x0001-0xFFF4", ErrBridgedIdentity, uint16(id))
	}
	return nil
}

// CheckBridgedProductID refuses a stated ProductID of 0. Mirrors matter.js
// basic-information-validators.ts:38-40 at effbe2151 (W2-D5c).
func CheckBridgedProductID(id uint16, stated bool) error {
	if stated && id == 0 {
		return fmt.Errorf("%w: ProductID 0", ErrBridgedIdentity)
	}
	return nil
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*BridgedDeviceBasicInformation)(nil)
	_ contract.ClusterDataVersion      = (*BridgedDeviceBasicInformation)(nil)
	_ contract.AttributeChangeNotifier = (*BridgedDeviceBasicInformation)(nil)
)

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter bumped after every
// successful Reachable flip or NodeLabel write. Mirrors matter.js
// Datasource.ts:1672-1673 at effbe2151, which advances a cluster's
// version when a commit changed its state.
func (b *BridgedDeviceBasicInformation) MatterDataVersion() datatype.DataVersion {
	return b.dataVersion.Current()
}

// MatterRead implements [contract.ClusterServer].
func (b *BridgedDeviceBasicInformation) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) { //nolint:gocyclo,funlen // wire/dispatch table over many attribute/opcode cases
	if attrID == spec.AttrFeatureMap || attrID == spec.AttrClusterRevision {
		return b.inst().ReadGlobal(attrID)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	switch attrID {
	// VendorName / VendorID / ProductName / ProductID and the
	// hardware/software version attributes are all OPTIONAL on
	// BridgedDeviceBasicInformation (Matter Core §9.13.6 — mandatory is
	// only Reachable + UniqueID + the global metadata attributes;
	// NodeLabel is mandatory-writable). matter.js's bridge sample
	// (`examples/device-bridge-onoff/src/BridgedDevicesNode.ts:91-99`)
	// only sets nodeLabel + productName + productLabel + serialNumber +
	// reachable on each bridged endpoint and leaves vendorName / vendorId
	// / productId undefined → matter.js does not put them on the wire.
	// Apple Home's HAP-service mapper treats VendorID=0xFFF1 (CSA Test
	// Vendor) on a bridged endpoint as "test hardware" and quietly
	// excludes the endpoint from its persistent MTRDevice cache — surfaces
	// as `Storing cluster information count: 3` (vs. the 30+ records a
	// fully accepted bridge produces). Mirror matter.js: when the field
	// is zero/empty, treat the attribute as unimplemented.
	case bridgedBasicInfoAttrVendorName:
		if b.vendorName == "" {
			return nil, false
		}
		return b.vendorName, true
	case bridgedBasicInfoAttrVendorID:
		if b.vendorID == 0 {
			return nil, false
		}
		return b.vendorID, true
	case bridgedBasicInfoAttrProductName:
		if b.productName == "" {
			return nil, false
		}
		return b.productName, true
	case bridgedBasicInfoAttrProductID:
		if b.productID == 0 {
			return nil, false
		}
		return b.productID, true
	case bridgedBasicInfoAttrNodeLabel:
		if !b.nodeLabelServedLocked() {
			return nil, false
		}
		return b.labelLocked(), true
	case bridgedBasicInfoAttrHardwareVersion:
		if b.hardwareVersion == 0 {
			return nil, false
		}
		return b.hardwareVersion, true
	case bridgedBasicInfoAttrHardwareVersionStr:
		if b.hardwareString == "" {
			return nil, false
		}
		return b.hardwareString, true
	case bridgedBasicInfoAttrSoftwareVersion:
		if b.softwareVersion == 0 {
			return nil, false
		}
		return b.softwareVersion, true
	case bridgedBasicInfoAttrSoftwareVersionStr:
		if b.softwareString == "" {
			return nil, false
		}
		return b.softwareString, true
	// Optional attributes are advertised conditionally — exposing them
	// with an empty value violates matter.js's per-attribute constraint
	// (e.g. ManufacturingDate min=8) and Apple Home's HAP service mapper
	// rejects the cluster, sending RemoveFabric. matter.js's
	// home-assistant-matter-bridge only emits these when the underlying
	// device registry has a real value; we mirror that by returning
	// (nil, false) for empty values, which surfaces as
	// `UnsupportedAttribute` to the controller — exactly the spec's
	// signal for "this optional attribute is not implemented".
	case bridgedBasicInfoAttrManufacturingDate:
		if b.manufacturingDate == "" {
			return nil, false
		}
		return b.manufacturingDate, true
	case bridgedBasicInfoAttrPartNumber:
		if b.partNumber == "" {
			return nil, false
		}
		return b.partNumber, true
	case bridgedBasicInfoAttrProductURL:
		if b.productURL == "" {
			return nil, false
		}
		return b.productURL, true
	case bridgedBasicInfoAttrProductLabel:
		if b.productLabel == "" {
			return nil, false
		}
		return b.productLabel, true
	case bridgedBasicInfoAttrSerialNumber:
		if b.serialNumber == "" {
			return nil, false
		}
		return b.serialNumber, true
	case bridgedBasicInfoAttrReachable:
		return b.reachable, true
	case bridgedBasicInfoAttrUniqueID:
		return b.uniqueID, true
	case bridgedBasicInfoAttrProductAppearance:
		if b.productAppearance == nil {
			return nil, false
		}
		return *b.productAppearance, true
	case bridgedBasicInfoAttrConfigurationVersion:
		// Served when enabled; raised by IncreaseConfigurationVersion
		// when the bridged device's functionality changes.
		if b.configVersion == 0 {
			return nil, false
		}
		return b.configVersion, true
	}
	return nil, false
}

// MatterWrite accepts NodeLabel only; Reachable is the host's
// ([BridgedDeviceBasicInformation.SetReachable]).
//
// It names the written attribute when the NodeLabel differs from the one
// served — the comparison, made under the lock that stores it, that
// advances the server's own version (matter.js Datasource.ts:1672-1673,
// :1695 at effbe2151) — and reports it to the change listeners with the
// request's origin. A label equal to the one served is not stored and
// reaches no listener (matter.js observes no equal field,
// Datasource.ts:1406-1407 and :1695).
func (b *BridgedDeviceBasicInformation) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	b.mu.RLock()
	served := b.nodeLabelServedLocked()
	b.mu.RUnlock()
	if attrID != bridgedBasicInfoAttrNodeLabel || !served {
		// UNSUPPORTED_WRITE for a served read-only attribute,
		// UNSUPPORTED_ATTRIBUTE otherwise — a NodeLabel the host did not
		// state included — as the definition judges them.
		_, err := b.inst().ValidateWrite(attrID, value, nil)
		return nil, refusedWrite(fmt.Errorf("%w: 0x%04X", errBridgedBasicInfoUnknown, attrID), err)
	}
	s, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("core: NodeLabel write expected string, got %T", value)
	}
	// NodeLabel is BasicInformation's by reference
	// (bridged-device-basic-information.element.ts:30 at effbe2151), "max
	// 32" (basic-information.element.ts:36); a longer label is refused
	// with CONSTRAINT_ERROR as the root cluster's checkLabelWrite refuses
	// it. Mirrors matter.js
	// packages/node/src/behavior/state/validation/constraint.ts:204-215 at
	// effbe2151 (ConstraintError, "String length of … is not within
	// bounds"); the refusal used to surface as FAILURE.
	if _, err := b.inst().CheckValue(attrID, s, nil); err != nil {
		return nil, refusedWrite(fmt.Errorf("core: BridgedDeviceBasicInformation NodeLabel write of %d bytes", len(s)), err)
	}
	changed, err := b.writeLabel(ctx, s, false)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// SetNodeLabel is the host's rename: label is stored
// ([BridgedConfig.SaveNodeLabel]) and then served as the written NodeLabel,
// which a later [BridgedDeviceBasicInformation.SetHostName] does not
// replace — as a controller's write of it is, in one locked step with
// those writes (R2-P5-apidev-16, decision 226). A refused store serves
// nothing and is returned. changed reports whether the label served
// changed; the change is reported to the listeners.
//
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the store and the listeners see it.
func (b *BridgedDeviceBasicInformation) SetNodeLabel(ctx context.Context, label string) (changed bool, err error) {
	return b.writeLabel(hostcall.Enter(ctx), label, true)
}

// writeLabel stores label and holds it as the written NodeLabel; always
// writes it even when it equals the label served (the host's rename), else
// only a label that differs (a controller's write).
func (b *BridgedDeviceBasicInformation) writeLabel(ctx context.Context, label string, always bool) (changed bool, err error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.RLock()
	held, save := b.labelLocked(), b.saveNodeLabel
	b.mu.RUnlock()
	changed = held != label
	if !changed && !always {
		return false, nil
	}
	// Stored before it is held: a refused store answers FAILURE and the
	// label held stays served (SaveNodeLabel).
	if save != nil {
		if err := save(ctx, label); err != nil {
			return false, fmt.Errorf("core: BridgedDeviceBasicInformation: store NodeLabel: %w", err)
		}
	}
	b.mu.Lock()
	wasServed := b.nodeLabelServedLocked()
	b.written = &label
	if b.nodeLabelServedLocked() != wasServed {
		b.rebindLocked()
	}
	b.mu.Unlock()
	if changed {
		b.dataVersion.Bump()
		b.changed(ctx, contract.OriginFrom(ctx), bridgedBasicInfoAttrNodeLabel)
	}
	return changed, nil
}

// NodeLabel returns the NodeLabel served: the written label, else the
// host's name, else the description's.
func (b *BridgedDeviceBasicInformation) NodeLabel() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.labelLocked()
}

// SetHostName sets the name the host gives the device: the NodeLabel
// served while none is written. It is a host statement, not a write —
// nothing is stored. served reports whether no label is written, so the
// NodeLabel served is name; a change of it is reported to the listeners.
// ctx is the host's, entered as [BridgedDeviceBasicInformation.SetNodeLabel]
// enters it; the listeners see it.
func (b *BridgedDeviceBasicInformation) SetHostName(ctx context.Context, name string) (served bool) {
	ctx = hostcall.Enter(ctx)
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	before, wasServed := b.labelLocked(), b.nodeLabelServedLocked()
	b.hostName = &name
	served = b.written == nil
	moved := b.labelLocked() != before
	if b.nodeLabelServedLocked() != wasServed {
		b.rebindLocked()
	}
	b.mu.Unlock()
	if moved {
		b.dataVersion.Bump()
		b.changed(ctx, contract.OriginHostSet, bridgedBasicInfoAttrNodeLabel)
	}
	return served
}

// ClearHostName drops the host's name, so the description's label is
// served again while none is written. Nothing is reported: the endpoint
// clears it when a reassembly states the device anew.
func (b *BridgedDeviceBasicInformation) ClearHostName() {
	b.mu.Lock()
	b.hostName = nil
	b.rebindLocked()
	b.mu.Unlock()
}

// RestoreNodeLabel installs a label the host restored from its storage as
// the written NodeLabel, unless one is written already. Nothing is stored
// or reported.
func (b *BridgedDeviceBasicInformation) RestoreNodeLabel(label string) {
	b.mu.Lock()
	if b.written == nil {
		b.written = &label
		b.rebindLocked()
	}
	b.mu.Unlock()
}

// ConfigurationVersion returns the ConfigurationVersion; 0 when it is not
// enabled.
func (b *BridgedDeviceBasicInformation) ConfigurationVersion() uint32 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.configVersion
}

// RestoreConfigurationVersion installs a host-persisted version, enabling
// the attribute when v is not 0; it never lowers the current one.
func (b *BridgedDeviceBasicInformation) RestoreConfigurationVersion(v uint32) {
	b.mu.Lock()
	if v > b.configVersion {
		enable := b.configVersion == 0
		b.configVersion = v
		if enable {
			b.rebindLocked()
		}
	}
	b.mu.Unlock()
}

// IncreaseConfigurationVersion raises the ConfigurationVersion by one and
// returns it; past 0xFFFFFFFF it goes to 1, never to 0. A server whose
// version is not enabled refuses with [ErrConfigurationVersionNotEnabled]
// and raises nothing. The change is reported to the listeners. Mirrors
// matter.js BridgedDeviceBasicInformationServer.increaseConfigurationVersion
// (BridgedDeviceBasicInformationServer.ts:65-70 at effbe2151: not enabled is
// an error, checked before the change) and
// BasicInformationServer.nextConfigurationVersion (BasicInformationServer.ts:144-146:
// overflow from 0xffffffff to 1). Raising the bridge's version with it is
// the caller's (bridge.Bridge.IncreaseConfigurationVersion, :79-88).
// ctx is the host's, entered as [BridgedDeviceBasicInformation.SetNodeLabel]
// enters it; the listeners see it.
func (b *BridgedDeviceBasicInformation) IncreaseConfigurationVersion(ctx context.Context) (uint32, error) {
	ctx = hostcall.Enter(ctx)
	b.mu.Lock()
	if b.configVersion == 0 {
		b.mu.Unlock()
		return 0, ErrConfigurationVersionNotEnabled
	}
	next := b.configVersion + 1
	if b.configVersion == math.MaxUint32 {
		next = 1
	}
	b.configVersion = next
	b.mu.Unlock()
	b.dataVersion.Bump()
	b.changed(ctx, contract.OriginHostSet, bridgedBasicInfoAttrConfigurationVersion)
	return next, nil
}

// Reachable reports whether the device is reachable.
func (b *BridgedDeviceBasicInformation) Reachable() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.reachable
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb hears
// every change of Reachable, NodeLabel and ConfigurationVersion with the
// attribute that moved and its origin. It runs with no lock of the
// server's held.
//
// cb gets the context of the change — a controller's write or the host's
// entered call — without its cancellation.
func (b *BridgedDeviceBasicInformation) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	b.listenMu.Lock()
	if b.listeners == nil {
		b.listeners = map[uint64]func(context.Context, contract.Change){}
	}
	id := b.nextListener
	b.nextListener++
	b.listeners[id] = cb
	b.listenMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.listenMu.Lock()
			delete(b.listeners, id)
			b.listenMu.Unlock()
		})
	}
}

// changed tells every listener that attr moved.
func (b *BridgedDeviceBasicInformation) changed(ctx context.Context, origin contract.Origin, attr datatype.AttributeID) {
	ctx = committed(ctx) // a listener runs whatever becomes of the request
	b.listenMu.Lock()
	ids := slices.Sorted(maps.Keys(b.listeners))
	cbs := make([]func(context.Context, contract.Change), 0, len(ids))
	for _, id := range ids {
		cbs = append(cbs, b.listeners[id])
	}
	b.listenMu.Unlock()
	for _, cb := range cbs {
		cb(ctx, contract.Change{Attributes: []datatype.AttributeID{attr}, Origin: origin})
	}
}

// MatterInvoke always rejects — BridgedDeviceBasicInformation has no
// commands.
func (b *BridgedDeviceBasicInformation) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: BridgedDeviceBasicInformation has no commands (got 0x%02X)", cmdID)
}

// The description's Reportable returns the list of subscribe-able attributes.
// Reachable is the primary one — controllers watch it to gate UX.
func (b *BridgedDeviceBasicInformation) describeReportable() []datatype.AttributeID {
	b.mu.RLock()
	served := b.nodeLabelServedLocked()
	b.mu.RUnlock()
	if !served {
		return []datatype.AttributeID{bridgedBasicInfoAttrReachable}
	}
	return []datatype.AttributeID{bridgedBasicInfoAttrReachable, bridgedBasicInfoAttrNodeLabel}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable returns the list of subscribe-able attributes.
// Reachable is the primary one — controllers watch it to gate UX.
func (b *BridgedDeviceBasicInformation) MatterDescribe() contract.ClusterDescription {
	d := b.inst().MatterDescribe()
	d.ID = bridgedBasicInfoClusterID
	d.Reportable = b.describeReportable()
	return d
}

// SetReachable updates the reachable flag. Returns true when the
// value changed — and only then emits the Matter §9.13.6 ReachableChanged
// event ({ReachableNewValue}, priority info) on the bridge's
// [contract.EventEmitter] when it has been wired via
// [SetMatterEventEmitter], and reports Reachable to the change listeners.
// Mirrors matter.js BridgedDeviceBasicInformationServer.ts:37, :100-102 at
// effbe2151: the server emits reachableChanged with { reachableNewValue }
// from the change of its own reachable state; the priority is the
// definition's (bridged-device-basic-information.element.ts:55, info). Without
// the event, Apple Home's HAP-service mapper never learns about
// availability flips and silently caches the boot-time value, so
// ongoing device drop-outs never surface to the user.
//
// Concurrent calls are ordered from the compare through the event, so the
// last event carries the value the attribute holds; the emitter must not
// call SetReachable.
//
// ctx is the host's, entered as [BridgedDeviceBasicInformation.SetNodeLabel]
// enters it; the listeners and the event emitter see it.
func (b *BridgedDeviceBasicInformation) SetReachable(ctx context.Context, reachable bool) (changed bool) {
	ctx = hostcall.Enter(ctx)
	b.reachMu.Lock()
	defer b.reachMu.Unlock()
	b.mu.Lock()
	changed = b.reachable != reachable
	b.reachable = reachable
	emitter := b.emitter
	endpoint := b.endpoint
	b.mu.Unlock()
	if changed {
		// Bump DataVersion after a successful Reachable flip so
		// DataVersionFilter evaluation correctly detects the cluster
		// changed. Must happen after the state mutation succeeds.
		b.dataVersion.Bump()
		b.changed(ctx, contract.OriginHostSet, bridgedBasicInfoAttrReachable)
		if emitter != nil {
			// Priority INFO per matter.js HEAD
			// packages/model/src/standard/elements/bridged-device-basic-information.element.ts:55
			// (`Event({ name: "ReachableChanged", id: 0x3, priority: "info" })`).
			// Critical here also starved the event log: a host interface
			// flap flips every bridged device at once, and the buffer's
			// critical class is where the boot-once StartUp / BootReason
			// events live.
			emitter.MatterEmitEvent(ctx, endpoint, bridgedBasicInfoClusterID,
				bridgedBasicInfoEventReachableChanged,
				bdbidef.ReachableChangedEvent{ReachableNewValue: reachable},
				b.inst().EventPriority(bridgedBasicInfoEventReachableChanged))
		}
	}
	return changed
}

// SetMatterEventEmitter implements [contract.EventReceiver].
// Called by the bridge during topology assembly so [SetReachable] can
// fire the §9.13.6 ReachableChanged event without the cluster holding
// a direct reference to the bridge. Idempotent — re-wiring during
// topology rebuild replaces the emitter cleanly.
func (b *BridgedDeviceBasicInformation) SetMatterEventEmitter(emitter contract.EventEmitter) {
	b.mu.Lock()
	b.emitter = emitter
	b.mu.Unlock()
}

// SetEndpoint stamps the endpoint id this BDBI server is mounted on.
// Matter events carry the (endpoint, cluster, event) triple so the
// commissioner can fan them out to the right subscription path. The
// endpoint is captured here (not at construction) because the bridge
// assembles the topology after the cluster is built and a single BDBI
// instance is mounted on exactly one endpoint per bridged device.
func (b *BridgedDeviceBasicInformation) SetEndpoint(endpoint datatype.EndpointNumber) {
	b.mu.Lock()
	b.endpoint = endpoint
	b.mu.Unlock()
}

// Compile-time assertion: BDBI participates in the same emitter wiring
// as GenericSwitch, so the bridge's SetMatterEventEmitter loop in
// bridge.go (the topology-assembly walk) auto-injects the emitter.
var _ contract.EventReceiver = (*BridgedDeviceBasicInformation)(nil)
