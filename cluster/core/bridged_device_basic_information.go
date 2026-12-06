// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// BridgedDeviceBasicInformation implements the Matter cluster
// (0x0039) per Matter Core Specification 1.5.1 §9.13. Mandatory on
// every bridged endpoint. It mirrors the relevant subset of
// BasicInformation (vendor/product/version metadata) plus the
// bridge-specific Reachable + ReachableChanged event surface.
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
	// def is the generated definition bound to the optional attributes
	// this instance serves (see instanceOptions).
	def           *specserver.Elements
	configVersion uint32
	// mu guards emitter, endpoint, nodeLabel and reachable.
	mu sync.RWMutex
	// reachMu orders SetReachable calls from the compare through the
	// event: the last ReachableChanged emitted carries the value
	// Reachable holds (review II, R4-conc-4156). Taken before mu.
	reachMu sync.Mutex

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §10.6.5. Bumped after every successful state mutation (Reachable
	// flip, NodeLabel write) so DataVersionFilter evaluation works.
	// Satisfies [contract.ClusterDataVersion].
	dataVersion cluster.DataVersionTracker

	onNodeLabelWrite func(string)
	saveNodeLabel    func(context.Context, string) error
	holdNodeLabel    func() (string, func())
	// writeMu serialises controller NodeLabel writes: the comparison, the
	// save, the store and the OnNodeLabelWrite call are one step, so the
	// hooks hear the labels in the order they are stored. It is never held with mu
	// taken first; the hook runs under writeMu, not mu, so it may read the
	// server.
	writeMu sync.Mutex

	vendorName        string
	vendorID          datatype.VendorID
	productName       string
	productID         uint16
	productLabel      string
	productURL        string
	productAppearance *bdbidef.ProductAppearanceStruct
	hardwareVersion   uint16
	hardwareString    string
	softwareVersion   uint32
	softwareString    string
	manufacturingDate string
	partNumber        string
	serialNumber      string
	uniqueID          string
	// nodeLabelServed is whether NodeLabel is served: the host stated it
	// (BridgedConfig.NodeLabelStated) or gave a label.
	nodeLabelServed bool

	// Mutable.
	nodeLabel string
	reachable bool

	// Event surface — wired by the bridge during topology assembly via
	// [SetMatterEventEmitter] + [SetEndpoint] so [SetReachable] can fire
	// the spec-mandated ReachableChanged event (Matter §9.13.6, event id
	// 0x3, priority Critical) without holding a reference to the bridge.
	// Mirrors matter.js packages/node/src/behaviors/bridged-device-basic-
	// information/BridgedDeviceBasicInformationServer.ts (state.reachable
	// setter → events.reachableChanged.emit).
	endpoint datatype.EndpointNumber
	emitter  contract.EventEmitter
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

// Exported cluster / event identifiers so the bridge can address the
// §9.13.6 ReachableChanged event when it fires the flip from the
// device-availability subscription (the cluster server itself is
// reconstructed per dispatch and cannot retain the emitter wiring).
const (
	// BridgedDeviceBasicInformationClusterID is the cluster ID (0x0039).
	BridgedDeviceBasicInformationClusterID = bridgedBasicInfoClusterID
	// EventReachableChanged is the §9.13.6 ReachableChanged event ID
	// (0x0003).
	EventReachableChanged = bridgedBasicInfoEventReachableChanged
)

// ReachableChangedEvent is the payload of ReachableChanged (0x03) on both
// BridgedDeviceBasicInformation and BasicInformation: the generated
// payload, ReachableNewValue as a TLV bool at tag 0.
type ReachableChangedEvent = bdbidef.ReachableChangedEvent

// errBridgedBasicInfoUnknown is returned for unsupported writes /
// unknown attributes.
var errBridgedBasicInfoUnknown = spec.Errorf(im.StatusUnsupportedWrite, "core: BridgedDeviceBasicInformation unknown / read-only attribute")

// BridgedConfig carries the bridged device's static metadata. Reachable +
// UniqueID are mandatory; the rest, NodeLabel included, are optional —
// matter.js: "All attributes are optional except for the "reachable"
// attribute" (BridgedDeviceBasicInformationServer.ts:20 at db91886c),
// NodeLabel conformance "O" (bridged-device-basic-information.element.ts:30).
// An empty NodeLabel is served as the empty string; a controller may write
// its own.
type BridgedConfig struct {
	VendorName   string
	VendorID     datatype.VendorID
	ProductName  string
	ProductID    uint16
	ProductLabel string
	ProductURL   string
	// ProductAppearance is served when not nil (an optional attribute,
	// Rev >= v2); a null PrimaryColor is served as null.
	ProductAppearance  *bdbidef.ProductAppearanceStruct
	HardwareVersion    uint16
	HardwareVersionStr string
	SoftwareVersion    uint32
	SoftwareVersionStr string
	ManufacturingDate  string
	PartNumber         string
	SerialNumber       string
	UniqueID           string
	NodeLabel          string
	// NodeLabelStated reports that the host stated NodeLabel, an empty
	// label included. NodeLabel is served when it is not empty or the host
	// stated it; otherwise the attribute is not served — not listed, not
	// read, a write answers UNSUPPORTED_ATTRIBUTE (review II,
	// F-db021da0-28, decision 143).
	NodeLabelStated bool
	Reachable       bool
	// ConfigurationVersion is the bridged device's ConfigurationVersion;
	// zero serves 1, the seed matter.js gives the root's
	// (BasicInformationServer.ts:75 at db91886c,
	// setDefault("configurationVersion", 1)). matter.js gives a bridged
	// device none and serves the attribute only with a configured value
	// (BridgedDeviceBasicInformationServer.ts:22-23, :58-59); serving it
	// always is the divergence notes/parity/by_design.md
	// BD-Matter-BridgedDevice-ConfigurationVersionAlwaysServed records.
	ConfigurationVersion uint32
	// OnNodeLabelWrite, when set, receives a NodeLabel a controller
	// writes, after validation, when it differs from the one the server
	// holds, in the order the server stores them — where the owner of the
	// endpoint keeps it (a server rebuilt per dispatch cannot keep it
	// itself). The held label reaches no hook.
	OnNodeLabelWrite func(label string)
	// SaveNodeLabel, when set, stores a NodeLabel a controller writes
	// before the server holds it — a label that passed validation and
	// differs from the one held, as OnNodeLabelWrite hears it. Its error
	// refuses the write: the write fails (FAILURE) and the server keeps
	// serving the label it held, and OnNodeLabelWrite does not run. The
	// store-error rule of store/doc.go.
	SaveNodeLabel func(ctx context.Context, label string) error
	// HoldNodeLabel, when set, locks the NodeLabel of the endpoint this
	// server serves, across every server instance built for it (a server
	// rebuilt per dispatch cannot hold the label itself), and returns the
	// label the endpoint serves now with the unlock. A controller's
	// NodeLabel write holds it across the comparison, SaveNodeLabel and
	// OnNodeLabelWrite, and compares with the label it returns, not the
	// NodeLabel this instance was built with — so two writes on two
	// instances compare one after the other against one label. Mirrors
	// matter.js, where a write locks the endpoint's datasource for its
	// transaction and the commit compares with the held values
	// (packages/node/src/behavior/state/managed/Datasource.ts:1345-1350,
	// :1446-1457, :1476-1481; packages/general/src/transaction/ResourceSet.ts:82-98
	// at db021da0); a second write waits here where matter.js's
	// synchronous path refuses it, the label being the same either way
	// (F-db021da0-43). The hooks run under it: a hook that renames the
	// endpoint deadlocks.
	HoldNodeLabel func() (label string, unlock func())
	// Logger receives the cluster's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// NewBridgedDeviceBasicInformation constructs the cluster from cfg.
// UniqueID is mandatory.
//
// SerialNumber and NodeLabel are served only when the host stated them. Mirrors matter.js
// packages/node/src/behavior/cluster/ValidatedElements.ts:252-278 (an optional attribute is listed only
// when its state holds a value) and BridgedDeviceBasicInformationServer.ts:39-43 (only uniqueId is
// backfilled). A SerialNumber equal to UniqueID is what matter.js warns about
// (basic-information-validators.ts:42-44), so none is derived from it.
func NewBridgedDeviceBasicInformation(cfg BridgedConfig) (*BridgedDeviceBasicInformation, error) {
	if cfg.UniqueID == "" {
		return nil, errors.New("core: BridgedDeviceBasicInformation Config.UniqueID must be non-empty")
	}
	serialNumber := cfg.SerialNumber
	// Reachable is taken from cfg so the bridge can advertise the
	// underlying host device's live availability at construction time
	// (endpoint/materialize.go reads ep.Availability()). A dead device
	// must surface Reachable=false immediately, not after a deferred
	// SetReachable(false) call that — because cluster servers are
	// reconstructed per dispatch — would never persist. Mirrors matter.js
	// BridgedDeviceBasicInformationServer where `reachable` is a plain
	// state field initialised from the caller-supplied value.
	reachable := cfg.Reachable
	b := &BridgedDeviceBasicInformation{
		log:               cmp.Or(cfg.Logger, slog.Default()),
		vendorName:        cfg.VendorName,
		vendorID:          cfg.VendorID,
		productName:       cfg.ProductName,
		productID:         cfg.ProductID,
		productLabel:      cfg.ProductLabel,
		productURL:        cfg.ProductURL,
		productAppearance: clonePtr(cfg.ProductAppearance),
		hardwareVersion:   cfg.HardwareVersion,
		hardwareString:    cfg.HardwareVersionStr,
		softwareVersion:   cfg.SoftwareVersion,
		softwareString:    cfg.SoftwareVersionStr,
		manufacturingDate: cfg.ManufacturingDate,
		partNumber:        cfg.PartNumber,
		serialNumber:      serialNumber,
		uniqueID:          cfg.UniqueID,
		nodeLabel:         cfg.NodeLabel,
		nodeLabelServed:   cfg.NodeLabel != "" || cfg.NodeLabelStated,
		reachable:         reachable,
		onNodeLabelWrite:  cfg.OnNodeLabelWrite,
		saveNodeLabel:     cfg.SaveNodeLabel,
		holdNodeLabel:     cfg.HoldNodeLabel,
		configVersion:     max(cfg.ConfigurationVersion, 1),
	}
	validateBridgedBasicInfoAttributes(cfg, b.log)
	b.def = mustInstance(bdbidef.Definition, b.instanceOptions())
	return b, nil
}

// instanceOptions declares the optional attributes this instance serves:
// UniqueID ("Rev >= v4, O") and ConfigurationVersion ("[Rev >= v6]")
// always, NodeLabel (writable, persisted through OnNodeLabelWrite) and
// every other optional one only when the host set it — Apple
// Home's HAP service mapper validates per-attribute constraints (e.g.
// ManufacturingDate min=8) against every attribute the cluster
// advertises, even if it would surface as the empty string; matter.js's
// bridged sample owns an attribute only when the application set it.
func (b *BridgedDeviceBasicInformation) instanceOptions() specserver.Selection {
	opts := specserver.Selection{Attributes: []datatype.AttributeID{bridgedBasicInfoAttrUniqueID, bridgedBasicInfoAttrConfigurationVersion}}
	for _, o := range []struct {
		set  bool
		attr datatype.AttributeID
	}{
		{b.nodeLabelServed, bridgedBasicInfoAttrNodeLabel},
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
// NewBridgedDeviceBasicInformation binds it on first use.
func (b *BridgedDeviceBasicInformation) inst() *specserver.Elements {
	if b.def == nil {
		return mustInstance(bdbidef.Definition, b.instanceOptions())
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
	// VendorID is optional on bridged devices, but when supplied it must be a
	// valid device identity. Mirrors matter.js basic-information-validators.ts:32
	// (`vendorId > 0xfff4`); 0xFFF5-0xFFFF are reserved test/anchor IDs. Warn
	// rather than block — bridged metadata is advisory, not a commissioned
	// identity.
	if cfg.VendorID != 0 && cfg.VendorID > 0xFFF4 {
		log.Warn(
			"matter.bridged_device_basic_information.validate",
			slog.String("field", "VendorID"),
			slog.String("reason", "VendorID outside 0x0001-0xFFF4 is not a valid device identity"),
			slog.String("value", fmt.Sprintf("0x%04X", cfg.VendorID)),
		)
	}
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*BridgedDeviceBasicInformation)(nil)
	_ contract.ClusterDataVersion = (*BridgedDeviceBasicInformation)(nil)
	_ contract.ClusterEventLister = (*BridgedDeviceBasicInformation)(nil)
)

// MatterClusterID implements [contract.ClusterServer].
func (b *BridgedDeviceBasicInformation) MatterClusterID() datatype.ClusterID {
	return bridgedBasicInfoClusterID
}

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter bumped after every
// successful Reachable flip or NodeLabel write. Mirrors matter.js
// BridgedDeviceBasicInformationServer.ts DataVersion tracking.
func (b *BridgedDeviceBasicInformation) MatterDataVersion() datatype.DataVersion {
	return b.dataVersion.Current()
}

// MatterRead implements [contract.ClusterServer].
func (b *BridgedDeviceBasicInformation) MatterRead(attrID datatype.AttributeID) (any, bool) { //nolint:gocyclo,funlen // wire/dispatch table over many attribute/opcode cases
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
		if !b.nodeLabelServed {
			return nil, false
		}
		return b.nodeLabel, true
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
		// The owner raises it when the bridged device's functionality
		// changes (endpoint.Endpoint.IncreaseConfigurationVersion), as
		// matter.js's increaseConfigurationVersion does.
		return b.configVersion, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return b.inst().ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite accepts NodeLabel only; Reachable updates flow through
// [BridgedDeviceBasicInformation.SetReachable] from the bridge core.
func (b *BridgedDeviceBasicInformation) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	_, err := b.MatterWriteChanged(ctx, attrID, value)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// write of [BridgedDeviceBasicInformation.MatterWrite], changed when the
// NodeLabel differs from the one held — the comparison, made under the
// lock that stores it, that advances the server's own version (matter.js
// Datasource.ts:1456-1457, :1479 at db021da0). OnNodeLabelWrite receives
// a NodeLabel that differs from the one held, in the order the labels are
// stored; the held label reaches no hook (matter.js observes no equal
// field, Datasource.ts:1406-1407 and :1479). A hook that writes NodeLabel
// to this server again deadlocks, and so does one that renames the
// endpoint under [BridgedConfig.HoldNodeLabel].
func (b *BridgedDeviceBasicInformation) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != bridgedBasicInfoAttrNodeLabel || !b.nodeLabelServed {
		// UNSUPPORTED_WRITE for a served read-only attribute,
		// UNSUPPORTED_ATTRIBUTE otherwise — a NodeLabel the host did not
		// state included — as the definition judges them.
		_, err := b.inst().ValidateWrite(attrID, value, nil)
		return false, refusedWrite{sentinel: fmt.Errorf("%w: 0x%04X", errBridgedBasicInfoUnknown, attrID), status: err}
	}
	s, ok := value.(string)
	if !ok {
		return false, fmt.Errorf("core: NodeLabel write expected string, got %T", value)
	}
	// NodeLabel is BasicInformation's by reference
	// (bridged-device-basic-information.element.ts:30 at db91886c), "max
	// 32" (basic-information.element.ts:36); a longer label is refused
	// with CONSTRAINT_ERROR as the root cluster's checkLabelWrite refuses
	// it. Mirrors matter.js
	// packages/node/src/behavior/state/validation/constraint.ts:200-211 at
	// db021da0 (ConstraintError, "String length of … is not within
	// bounds"); the refusal used to surface as FAILURE.
	if _, err := b.inst().CheckValue(attrID, s, nil); err != nil {
		return false, refusedWrite{sentinel: fmt.Errorf("core: BridgedDeviceBasicInformation NodeLabel write of %d bytes", len(s)), status: err}
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	held := b.nodeLabel
	hook, save, hold := b.onNodeLabelWrite, b.saveNodeLabel, b.holdNodeLabel
	b.mu.Unlock()
	if hold != nil {
		label, unlock := hold()
		defer unlock()
		held = label
	}
	changed := held != s
	if !changed {
		return false, nil
	}
	// Stored before it is held: a refused store answers FAILURE and the
	// label held stays served (SaveNodeLabel).
	if save != nil {
		if err := save(ctx, s); err != nil {
			return false, fmt.Errorf("core: BridgedDeviceBasicInformation: store NodeLabel: %w", err)
		}
	}
	b.mu.Lock()
	b.nodeLabel = s
	b.mu.Unlock()
	if hook != nil {
		hook(s)
	}
	// A changed NodeLabel advances DataVersion so DataVersionFilter
	// evaluation detects the cluster changed.
	b.dataVersion.Bump()
	return true, nil
}

// MatterInvoke always rejects — BridgedDeviceBasicInformation has no
// commands.
func (b *BridgedDeviceBasicInformation) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: BridgedDeviceBasicInformation has no commands (got 0x%02X)", cmdID)
}

// MatterReportable returns the list of subscribe-able attributes.
// Reachable is the primary one — controllers watch it to gate UX.
func (b *BridgedDeviceBasicInformation) MatterReportable() []datatype.AttributeID {
	if !b.nodeLabelServed {
		return []datatype.AttributeID{bridgedBasicInfoAttrReachable}
	}
	return []datatype.AttributeID{bridgedBasicInfoAttrReachable, bridgedBasicInfoAttrNodeLabel}
}

// MatterEvents implements [contract.ClusterEventLister] so the
// dispatcher synthesises the global EventList (0xFFFA) attribute correctly
// for this cluster. ReachableChanged (0x0003) is the only event in this cluster.
func (b *BridgedDeviceBasicInformation) MatterEvents() []datatype.EventID {
	return b.inst().MatterEvents()
}

// MatterAttributes implements [contract.ClusterAttributeLister]
// so wildcard subscribe / read enumerates every attribute the cluster
// exposes (see instanceOptions). Apple Home reads this set on every
// bridged endpoint to build its HAP service map; missing attributes leave
// Apple's MTRDevice with VID/PID Unknown and abort pairing.
func (b *BridgedDeviceBasicInformation) MatterAttributes() []datatype.AttributeID {
	return b.inst().MatterAttributes()
}

// SetReachable updates the reachable flag. Returns true when the
// value changed. Emits the Matter §9.13.6 ReachableChanged event (id
// 0x0003, priority Info) on the bridge's [contract.EventEmitter]
// when it has been wired via [SetMatterEventEmitter] — mirrors
// matter.js BridgedDeviceBasicInformationServer.ts:37, :100-102 at
// b25ed960, where a change of reachable emits events.reachableChanged
// (reactTo(reachable$Changed, #emitReachableChange)). Without
// the event, Apple Home's HAP-service mapper never learns about
// availability flips and silently caches the boot-time value, so
// ongoing device drop-outs never surface to the user.
//
// Concurrent calls are ordered from the compare through the event, so the
// last event carries the value the attribute holds; the emitter must not
// call SetReachable.
func (b *BridgedDeviceBasicInformation) SetReachable(reachable bool) (changed bool) {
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
		if emitter != nil {
			// Priority INFO per matter.js HEAD
			// packages/model/src/standard/elements/bridged-device-basic-information.element.ts:55
			// (`Event({ name: "ReachableChanged", id: 0x3, priority: "info" })`).
			// Critical here also starved the event log: a host interface
			// flap flips every bridged device at once, and the buffer's
			// critical class is where the boot-once StartUp / BootReason
			// events live.
			emitter.MatterEmitEvent(endpoint, bridgedBasicInfoClusterID,
				bridgedBasicInfoEventReachableChanged,
				ReachableChangedEvent{ReachableNewValue: reachable},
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
