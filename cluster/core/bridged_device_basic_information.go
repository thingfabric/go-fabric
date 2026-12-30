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
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
// (BridgedDeviceBasicInformationServer.ts:129-132 at 2fc8945be, default
// true; here [BridgedConfig].Reachable states the first value). A change of
// that state emits what matter.js emits —
// ReachableChanged from the server itself (:37, :100-102) — and is
// reported to the [contract.AttributeChangeNotifier] listeners, which the
// bridge subscribes to advance the cluster's DataVersion and mark the
// attribute for the subscriptions.
//
// Compared to BasicInformation:
//
//   - No DataModelRevision / SpecificationVersion / CapabilityMinima
//     (they live on the root endpoint only).
//   - Reachable is mutable based on bridged-device availability.
//   - UniqueID is mandatory (vs. optional on BasicInformation).
type BridgedDeviceBasicInformation struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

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
	// the last event carries the value Reachable holds. Taken before mu, by
	// [BridgedDeviceBasicInformation.emitFlips] only.
	emitMu sync.Mutex
	flips  []reachableFlip

	// dataVersion tracks a per-cluster counter for callers that read the
	// server alone; on a bridged endpoint the endpoint keeps the version
	// the dispatcher reports (endpoint.ClusterDataVersion).
	dataVersion contract.DataVersionTracker

	saveNodeLabel func(context.Context, string) error
	// writeMu serialises the NodeLabel's writes — a controller's and the
	// host's — from the comparison through the store and the set, so the
	// label served is the label stored last. Taken before mu.
	writeMu sync.Mutex

	// described are the attributes served as the host stated them
	// (bridgedDescribed); uniqueID is the UniqueID, stated or not.
	described map[datatype.AttributeID]any
	uniqueID  string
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
	bridgedBasicInfoClusterID = bdbidef.ClusterID

	bridgedBasicInfoAttrNodeLabel = bdbidef.AttrNodeLabel
	bridgedBasicInfoAttrReachable = bdbidef.AttrReachable
	bridgedBasicInfoAttrUniqueID  = bdbidef.AttrUniqueId
	// ConfigurationVersion, conformance "[Rev >= v6]".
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

// BridgedConfig carries the bridged device's description: what the host
// states of it, and what is served where it states nothing. Reachable is the
// one attribute the schema makes mandatory at every revision
// (bridged-device-basic-information.element.ts:42 at 2fc8945be); a UniqueID
// must be there too, stated or not.
type BridgedConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Stated is what the host states of the device. An attribute it sets is
	// served with that value, 0 and the empty string included; one it leaves
	// nil is not served, but for UniqueId and NodeLabel, which fall back on
	// the fields below. Mirrors matter.js
	// packages/node/src/behavior/cluster/ValidatedElements.ts:252-278 at
	// 2fc8945be (an attribute is there when its state is not undefined). Its
	// Reachable and ConfigurationVersion, and the attributes the schema
	// disallows on a bridged device, are not read.
	Stated bdbidef.Patch
	// UniqueID is served where Stated has none.
	UniqueID string
	// NodeLabel is the label served while none is written
	// ([BridgedDeviceBasicInformation.SetNodeLabel], a controller's write,
	// [BridgedDeviceBasicInformation.RestoreNodeLabel]) and the host gave
	// no name ([BridgedDeviceBasicInformation.SetHostName]); empty is
	// Stated's. The attribute is served when that label is not empty or
	// Stated has one, an empty one included; otherwise it is not listed,
	// not read, and a write answers UNSUPPORTED_ATTRIBUTE.
	NodeLabel string
	// Reachable is the first value of the attribute.
	Reachable bool
	// ConfigurationVersion enables the attribute with this value; zero
	// leaves it disabled — not served, and
	// [BridgedDeviceBasicInformation.IncreaseConfigurationVersion] refuses
	// with [ErrConfigurationVersionNotEnabled]. Mirrors matter.js, where a
	// bridged device's ConfigurationVersion is enabled "by providing an
	// initial value" (BridgedDeviceBasicInformationServer.ts:22-23 at
	// 2fc8945be) and the increase throws when it is not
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

// NewBridgedDeviceBasicInformation constructs the cluster from cfg. It
// refuses a VendorID, ProductID or UniqueID that is no device identity
// ([ErrBridgedIdentity]), and a stated value or a UniqueID beyond its
// attribute's constraint.
//
// No attribute is derived from another: a SerialNumber equal to UniqueID is
// what matter.js warns about (basic-information-validators.ts:42-44 at
// 2fc8945be), so none is taken from it.
func NewBridgedDeviceBasicInformation(cfg BridgedConfig) (*BridgedDeviceBasicInformation, error) {
	if err := versiondef.Check(cfg.Version, "core.BridgedConfig"); err != nil {
		return nil, err
	}
	if err := checkBridgedConfig(cfg); err != nil {
		return nil, err
	}
	b := &BridgedDeviceBasicInformation{
		profile:       cfg.Version,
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
	st := cfg.Stated
	if st.VendorId != nil {
		if err := CheckBridgedVendorID(*st.VendorId, true); err != nil {
			return err
		}
	}
	if st.ProductId != nil {
		if err := CheckBridgedProductID(*st.ProductId, true); err != nil {
			return err
		}
	}
	if err := CheckBridgedUniqueID(cfg.uniqueID(), true); err != nil {
		return err
	}
	// The served attributes, each to its constraint in the generated
	// definition, as a controller's write is held to it.
	values := st.AttributeValues()
	values[bridgedBasicInfoAttrUniqueID] = cfg.uniqueID()
	for _, id := range append([]datatype.AttributeID{bridgedBasicInfoAttrUniqueID, bridgedBasicInfoAttrNodeLabel}, bridgedDescribed...) {
		v, stated := values[id]
		if !stated {
			continue
		}
		if err := specserver.CheckWrite(bdbidef.Definition(cfg.Version), 0, id, v, nil); err != nil {
			return fmt.Errorf("core: BridgedDeviceBasicInformation %s: %w", bdbidef.Definition(cfg.Version).Attribute(id).Name, err)
		}
	}
	return nil
}

// uniqueID is the UniqueID cfg describes.
func (cfg BridgedConfig) uniqueID() string {
	if cfg.Stated.UniqueId != nil {
		return *cfg.Stated.UniqueId
	}
	return cfg.UniqueID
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
	b.described = cfg.Stated.AttributeValues()
	b.uniqueID = cfg.uniqueID()
	b.name, b.nodeLabelStated = cfg.NodeLabel, false
	if label := cfg.Stated.NodeLabel; label != nil {
		b.name, b.nodeLabelStated = cmp.Or(cfg.NodeLabel, *label), true
	}
	b.saveNodeLabel = cfg.SaveNodeLabel
	b.rebindLocked()
}

// rebindLocked binds the definition to the optional attributes served
// now; b.mu is held.
func (b *BridgedDeviceBasicInformation) rebindLocked() {
	b.def = mustInstance(bdbidef.Definition(b.profile), b.instanceOptions())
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

// bridgedDescribed are the optional attributes served with the value the
// host stated ([BridgedConfig.Stated]), and only where it stated one: another
// is not listed, answers no read and refuses a write with
// UNSUPPORTED_ATTRIBUTE. matter.js's bridge example
// (examples/device-bridge-onoff/src/BridgedDevicesNode.ts:91-99) sets no
// VendorName, VendorID or ProductID. Two values that were served without a
// statement did harm in Apple Home in this project's pairing runs (no public
// source; no log of them is in the repository):
//
//   - A value outside the attribute's constraint (ManufacturingDate min 8)
//     made it reject the cluster and remove its fabric.
//   - A VendorID of 0xFFF1 (a CSA test vendor) on a bridged endpoint kept the
//     endpoint out of its device cache.
var bridgedDescribed = []datatype.AttributeID{
	bdbidef.AttrVendorName, bdbidef.AttrVendorId, bdbidef.AttrProductName, bdbidef.AttrProductId,
	bdbidef.AttrHardwareVersion, bdbidef.AttrHardwareVersionString,
	bdbidef.AttrSoftwareVersion, bdbidef.AttrSoftwareVersionString,
	bdbidef.AttrManufacturingDate, bdbidef.AttrPartNumber, bdbidef.AttrProductUrl,
	bdbidef.AttrProductLabel, bdbidef.AttrSerialNumber, bdbidef.AttrProductAppearance,
}

// optionalLocked is the value of an optional attribute and whether it is
// served; b.mu is held.
func (b *BridgedDeviceBasicInformation) optionalLocked(id datatype.AttributeID) (any, bool) {
	switch id {
	case bridgedBasicInfoAttrUniqueID:
		return b.uniqueID, true
	case bridgedBasicInfoAttrNodeLabel:
		return b.labelLocked(), b.nodeLabelServedLocked()
	case bridgedBasicInfoAttrConfigurationVersion:
		// Raised by IncreaseConfigurationVersion once enabled.
		return b.configVersion, b.configVersion != 0
	}
	if !slices.Contains(bridgedDescribed, id) {
		return nil, false
	}
	v, stated := b.described[id]
	return v, stated
}

// instanceOptions declares the optional attributes this instance serves:
// UniqueID ("Rev >= v4, O": mandatory at the cluster's revision 6)
// always, the others while they have a value. b.mu is held.
func (b *BridgedDeviceBasicInformation) instanceOptions() specserver.Selection {
	var opts specserver.Selection
	for _, id := range append([]datatype.AttributeID{
		bridgedBasicInfoAttrUniqueID, bridgedBasicInfoAttrConfigurationVersion, bridgedBasicInfoAttrNodeLabel,
	}, bridgedDescribed...) {
		if _, served := b.optionalLocked(id); served {
			opts.Attributes = append(opts.Attributes, id)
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
	if sn := cfg.Stated.SerialNumber; sn != nil && *sn == cfg.uniqueID() {
		log.Warn(
			"matter.bridged_device_basic_information.validate",
			slog.String("field", "SerialNumber"),
			slog.String("reason", "SerialNumber equals UniqueID — they should differ for controller caches"),
			slog.String("value", cfg.uniqueID()),
		)
	}
}

// ErrBridgedIdentity is the refusal of a VendorID, ProductID or UniqueID
// that is no device identity ([CheckBridgedVendorID],
// [CheckBridgedProductID], [CheckBridgedUniqueID]).
var ErrBridgedIdentity = errors.New("core: BridgedDeviceBasicInformation identity")

// CheckBridgedVendorID refuses a stated VendorID of 0 or above 0xFFF4.
// Mirrors matter.js basic-information-validators.ts:32-36 at 2fc8945be
// (validateBasicInfoAttributes throws ImplementationError when vendorId is
// set and 0 or above 0xfff4, for the bridged server as for the root).
func CheckBridgedVendorID(id datatype.VendorID, stated bool) error {
	if stated && (id == 0 || id > 0xFFF4) {
		return fmt.Errorf("%w: VendorID 0x%04X is outside 0x0001-0xFFF4", ErrBridgedIdentity, uint16(id))
	}
	return nil
}

// CheckBridgedProductID refuses a stated ProductID of 0. Mirrors matter.js
// basic-information-validators.ts:38-40 at 2fc8945be.
func CheckBridgedProductID(id uint16, stated bool) error {
	if stated && id == 0 {
		return fmt.Errorf("%w: ProductID 0", ErrBridgedIdentity)
	}
	return nil
}

// CheckBridgedUniqueID refuses a stated UniqueID that is empty: it names no
// device. matter.js serves an empty one
// (packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:39-43
// at 2fc8945be creates one only for undefined).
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
	if v, served := b.optionalLocked(attrID); served {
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
// :1695 at 2fc8945be) — and reports it to the change listeners with the
// request's origin. A label equal to the one served is not stored and
// reaches no listener (matter.js observes no equal field,
// Datasource.ts:1404-1408 and :1695).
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
		return nil, wrongWrittenType("NodeLabel", "string", value)
	}
	// NodeLabel is BasicInformation's by reference
	// (bridged-device-basic-information.element.ts:30 at 2fc8945be), "max
	// 32" (basic-information.element.ts:36); a longer label is refused
	// with CONSTRAINT_ERROR as the root cluster's checkLabelWrite refuses
	// it. Mirrors matter.js
	// packages/node/src/behavior/state/validation/constraint.ts:204-215 at
	// 2fc8945be (ConstraintError, "String length of … is not within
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
// those writes. A refused store serves nothing and is returned. changed
// reports whether the label served changed; the change is reported to the
// listeners.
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
// (BridgedDeviceBasicInformationServer.ts:65-70 at 2fc8945be: not enabled is
// an error, checked before the change) and
// BasicInformationServer.nextConfigurationVersion (BasicInformationServer.ts:144-146:
// overflow from 0xffffffff to 1). Raising the bridge's version with it is
// the caller's (bridge.Bridge.IncreaseConfigurationVersion;
// BridgedDeviceBasicInformationServer.ts:78-88). ctx is the host's, entered as
// [BridgedDeviceBasicInformation.SetNodeLabel] enters it; the listeners see it.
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

// SettleChanges implements [contract.ChangeSettler].
func (b *BridgedDeviceBasicInformation) SettleChanges(ctx context.Context) {
	b.changes.SettleChanges(ctx)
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
// 2fc8945be: the server emits reachableChanged with { reachableNewValue }
// from the change of its own reachable state; the priority is the
// definition's (bridged-device-basic-information.element.ts:55, info), its
// conformance M.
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
