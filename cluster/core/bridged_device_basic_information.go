// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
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
	// flips are the changes of Reachable whose ReachableChanged is not
	// emitted yet, in the order they were made; emitMu emits them in it, so
	// the last event carries the value Reachable holds (review II,
	// R4-conc-4156). Taken before mu, by [BridgedDeviceBasicInformation.emitFlips]
	// only.
	emitMu sync.Mutex
	flips  []reachableFlip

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

	// changes tells the listeners; always called with no lock held.
	changes cluster.AttributeChanges
}

// reachableFlip is one change of Reachable, its event still to be emitted.
type reachableFlip struct {
	ctx       context.Context
	reachable bool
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
// matter.js names Reachable alone as mandatory
// (BridgedDeviceBasicInformationServer.ts:20 at effbe2151, a comment). The unique id is "Rev >= v4, O", mandatory at the cluster's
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
var ErrConfigurationVersionNotEnabled = errors.New("core: this bridged device serves no ConfigurationVersion")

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
	if err := CheckBridgedUniqueID(cfg.UniqueID, true); err != nil {
		return err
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
	b.configVersion = max(b.configVersion, cfg.ConfigurationVersion)
	b.describeLocked(cfg)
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

// bridgedOptional is an optional attribute the server serves only while it
// has a value for it: value answers it, and whether there is one. Called
// with b.mu held.
type bridgedOptional struct {
	id    datatype.AttributeID
	value func(b *BridgedDeviceBasicInformation) (any, bool)
}

// stated is the optional attribute of a description field: served when the
// host set it to something but the zero value.
func stated[T comparable](id datatype.AttributeID, field func(b *BridgedDeviceBasicInformation) T) bridgedOptional {
	return bridgedOptional{id: id, value: func(b *BridgedDeviceBasicInformation) (any, bool) {
		var unset T
		v := field(b)
		return v, v != unset
	}}
}

// bridgedOptionals are the optional attributes served on a condition; an
// attribute whose condition does not hold is not listed, answers no read and
// refuses a write with UNSUPPORTED_ATTRIBUTE. matter.js lists an optional
// attribute likewise only when the application gave its state a value; its
// bridge example (examples/device-bridge-onoff/src/BridgedDevicesNode.ts:91-99)
// sets no VendorName, VendorID or ProductID. Two consequences of serving an
// empty one, seen with Apple Home:
//
//   - A value outside the attribute's constraint (ManufacturingDate min 8)
//     made it reject the cluster and remove its fabric.
//   - A VendorID of 0xFFF1 (a CSA test vendor) on a bridged endpoint kept the
//     endpoint out of its device cache.
var bridgedOptionals = []bridgedOptional{
	// raised by IncreaseConfigurationVersion once enabled.
	stated(bridgedBasicInfoAttrConfigurationVersion, func(b *BridgedDeviceBasicInformation) uint32 { return b.configVersion }),
	{bridgedBasicInfoAttrNodeLabel, func(b *BridgedDeviceBasicInformation) (any, bool) {
		return b.labelLocked(), b.nodeLabelServedLocked()
	}},
	stated(bridgedBasicInfoAttrVendorName, func(b *BridgedDeviceBasicInformation) string { return b.vendorName }),
	stated(bridgedBasicInfoAttrVendorID, func(b *BridgedDeviceBasicInformation) datatype.VendorID { return b.vendorID }),
	stated(bridgedBasicInfoAttrProductName, func(b *BridgedDeviceBasicInformation) string { return b.productName }),
	stated(bridgedBasicInfoAttrProductID, func(b *BridgedDeviceBasicInformation) uint16 { return b.productID }),
	stated(bridgedBasicInfoAttrHardwareVersion, func(b *BridgedDeviceBasicInformation) uint16 { return b.hardwareVersion }),
	stated(bridgedBasicInfoAttrHardwareVersionStr, func(b *BridgedDeviceBasicInformation) string { return b.hardwareString }),
	stated(bridgedBasicInfoAttrSoftwareVersion, func(b *BridgedDeviceBasicInformation) uint32 { return b.softwareVersion }),
	stated(bridgedBasicInfoAttrSoftwareVersionStr, func(b *BridgedDeviceBasicInformation) string { return b.softwareString }),
	stated(bridgedBasicInfoAttrManufacturingDate, func(b *BridgedDeviceBasicInformation) string { return b.manufacturingDate }),
	stated(bridgedBasicInfoAttrPartNumber, func(b *BridgedDeviceBasicInformation) string { return b.partNumber }),
	stated(bridgedBasicInfoAttrProductURL, func(b *BridgedDeviceBasicInformation) string { return b.productURL }),
	stated(bridgedBasicInfoAttrProductLabel, func(b *BridgedDeviceBasicInformation) string { return b.productLabel }),
	stated(bridgedBasicInfoAttrSerialNumber, func(b *BridgedDeviceBasicInformation) string { return b.serialNumber }),
	{bridgedBasicInfoAttrProductAppearance, func(b *BridgedDeviceBasicInformation) (any, bool) {
		if b.productAppearance == nil {
			return nil, false
		}
		return *b.productAppearance, true
	}},
}

// instanceOptions declares the optional attributes this instance serves:
// UniqueID ("Rev >= v4, O": mandatory at the cluster's revision 6)
// always, and those of [bridgedOptionals] that have a value. b.mu is held.
func (b *BridgedDeviceBasicInformation) instanceOptions() specserver.Selection {
	opts := specserver.Selection{Attributes: []datatype.AttributeID{bridgedBasicInfoAttrUniqueID}}
	for _, o := range bridgedOptionals {
		if _, served := o.value(b); served {
			opts.Attributes = append(opts.Attributes, o.id)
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

// ErrBridgedIdentity is the refusal of a VendorID, ProductID or UniqueID
// that is no device identity ([CheckBridgedVendorID],
// [CheckBridgedProductID], [CheckBridgedUniqueID]).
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

// CheckBridgedUniqueID refuses a stated UniqueID that is empty: it names no
// device. matter.js serves an empty one
// (packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:39-43
// at effbe2151 creates one only for undefined).
func CheckBridgedUniqueID(id string, stated bool) error {
	if stated && id == "" {
		return fmt.Errorf("%w: UniqueID is empty", ErrBridgedIdentity)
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
// Returns the server's own counter, advanced with every change it reports
// to its listeners.
func (b *BridgedDeviceBasicInformation) MatterDataVersion() datatype.DataVersion {
	return b.dataVersion.Current()
}

// MatterRead implements [contract.ClusterServer].
func (b *BridgedDeviceBasicInformation) MatterRead(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return b.inst().ReadGlobal(attrID)
	case bridgedBasicInfoAttrReachable:
		return b.Reachable(), true
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if attrID == bridgedBasicInfoAttrUniqueID {
		return b.uniqueID, true
	}
	for _, o := range bridgedOptionals {
		if o.id != attrID {
			continue
		}
		v, served := o.value(b)
		if !served {
			return nil, false
		}
		return v, true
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
	changed, err = b.storeLabel(ctx, label, always)
	if changed {
		b.changed(ctx, contract.OriginFrom(ctx), bridgedBasicInfoAttrNodeLabel)
	}
	return changed, err
}

// storeLabel is writeLabel up to the report: writeMu is held from the
// comparison through the store and the set, and released before a listener
// is told.
func (b *BridgedDeviceBasicInformation) storeLabel(ctx context.Context, label string, always bool) (changed bool, err error) {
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
	served, moved := b.holdHostName(name)
	if moved {
		b.changed(ctx, contract.OriginHostSet, bridgedBasicInfoAttrNodeLabel)
	}
	return served
}

// holdHostName is SetHostName up to the report.
func (b *BridgedDeviceBasicInformation) holdHostName(name string) (served, moved bool) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	before, wasServed := b.labelLocked(), b.nodeLabelServedLocked()
	b.hostName = &name
	if b.nodeLabelServedLocked() != wasServed {
		b.rebindLocked()
	}
	return b.written == nil, b.labelLocked() != before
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
// server's held, so it may call the server, its setters included.
//
// cb gets the context of the change — a controller's write or the host's
// entered call — without its cancellation.
func (b *BridgedDeviceBasicInformation) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	return b.changes.OnAttributeChange(cb)
}

// changed advances the version and tells every listener that attr moved;
// no lock is held.
func (b *BridgedDeviceBasicInformation) changed(ctx context.Context, origin contract.Origin, attr datatype.AttributeID) {
	b.dataVersion.Bump()
	b.changes.NotifyFrom(ctx, origin, attr)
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
// The events follow the order of the changes, so the last one carries the
// value the attribute holds, also when a listener calls SetReachable; the
// emitter must not call it.
//
// ctx is the host's, entered as [BridgedDeviceBasicInformation.SetNodeLabel]
// enters it; the listeners and the event emitter see it.
func (b *BridgedDeviceBasicInformation) SetReachable(ctx context.Context, reachable bool) (changed bool) {
	ctx = hostcall.Enter(ctx)
	b.mu.Lock()
	changed = b.reachable != reachable
	if changed {
		b.reachable = reachable
		b.flips = append(b.flips, reachableFlip{ctx, reachable})
	}
	b.mu.Unlock()
	if changed {
		b.changed(ctx, contract.OriginHostSet, bridgedBasicInfoAttrReachable)
		b.emitFlips()
	}
	return changed
}

// emitFlips emits ReachableChanged for every change of Reachable that has
// none yet, oldest first. When it returns, the event of every change made
// before the call is emitted, by it or by the call it waited for. The
// priority is the definition's, INFO: an interface that goes down flips
// every bridged device at once, and critical events would push the boot
// events out of the log.
func (b *BridgedDeviceBasicInformation) emitFlips() {
	b.emitMu.Lock()
	defer b.emitMu.Unlock()
	b.mu.Lock()
	flips, emitter, endpoint := b.flips, b.emitter, b.endpoint
	b.flips = nil
	b.mu.Unlock()
	if emitter == nil {
		return
	}
	priority := b.inst().EventPriority(bridgedBasicInfoEventReachableChanged)
	for _, f := range flips {
		emitter.MatterEmitEvent(f.ctx, endpoint, bridgedBasicInfoClusterID, bridgedBasicInfoEventReachableChanged,
			bdbidef.ReachableChangedEvent{ReachableNewValue: f.reachable}, priority)
	}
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
