// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/ecosystem-information-server/ecosystem-information-server.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file have the behaviour of connectedhomeip:
//   - src/app/clusters/ecosystem-information-server/ecosystem-information-server.cpp: the checks of a device entry.

// The bounds connectedhomeip holds an EcosystemInformation entry to
// before it accepts it
// (src/app/clusters/ecosystem-information-server/
// ecosystem-information-server.cpp:32-35 at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9).
const (
	ecoDeviceNameMaxSize             = 64  // kDeviceNameMaxSize
	ecoUniqueLocationIDMaxSize       = 64  // kUniqueLocationIdMaxSize
	ecoUniqueLocationIDsListMaxSize  = 64  // kUniqueLocationIdsListMaxSize
	ecoLocationDescriptorNameMaxSize = 128 // kLocationDescriptorNameMaxSize
	ecoMinFabricIndex                = 1   // kMinValidFabricIndex
	ecoMaxFabricIndex                = 254 // kMaxValidFabricIndex
)

// EcosystemDirectory is the host port of an EcosystemInformation server:
// the devices and locations the ecosystem behind this bridged endpoint
// knows, each entry carrying the FabricIndex of the fabric it belongs to.
// Both are asked on every read. The server filters them by the reading
// fabric; the host returns every fabric's entries.
type EcosystemDirectory interface {
	// EcosystemDevices is the DeviceDirectory, in the order the host
	// added the devices (connectedhomeip keeps them in a vector,
	// ecosystem-information-server.h:248).
	EcosystemDevices(ctx context.Context) []ecodef.EcosystemDeviceStruct
	// EcosystemLocations is the LocationDirectory, in any order.
	EcosystemLocations(ctx context.Context) []ecodef.EcosystemLocationStruct
}

// EcosystemInformation is an EcosystemInformation (0x0750) server for one
// bridged endpoint.
//
// Mirrors matter.js packages/node/src/behaviors/ecosystem-information/
// EcosystemInformationServer.ts:14, `export class
// EcosystemInformationServer extends EcosystemInformationBehavior {}`: no
// server logic. The rules are connectedhomeip's at the harness pin:
//
//   - An entry its builders refuse never reaches a directory
//     (EcosystemDeviceStruct::Builder::Build ecosystem-information-server.cpp:135-157,
//     EcosystemLocationStruct::Builder::Build ecosystem-information-server.cpp:215-229, AddLocationInfo
//     ecosystem-information-server.cpp:271-288); this server leaves such a host entry out of the read.
//   - A second location with the same UniqueLocationId and FabricIndex is
//     refused (ecosystem-information-server.cpp:282-284): the first one stays. Locations read in the
//     order of that key (std::map over EcosystemLocationKey,
//     ecosystem-information-server.h:235-249).
//   - DeviceNameLastEdit is sent only with a DeviceName (Encode ecosystem-information-server.cpp:162-167).
//   - Both attributes are fabric-scoped lists: a fabric-filtered read
//     sees the reading fabric's entries only, an unfiltered one every
//     fabric's, another fabric's with its fabric-sensitive fields (all of
//     them) left out — connectedhomeip's AttributeValueEncoder
//     ListEncodeHelper::Encode (src/app/AttributeValueEncoder.h:97-107),
//     which skips a foreign entry on a filtered read and encodes it for
//     the accessing fabric otherwise.
//
// Reading needs Manage ("R F M"), which the embedded definition instance
// answers through [contract.ClusterDescription].
type EcosystemInformation struct {
	*specserver.Elements
	changes cluster.AttributeChanges

	dv  contract.DataVersionTracker
	dir EcosystemDirectory

	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (e *EcosystemInformation) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return e.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (e *EcosystemInformation) SettleChanges(ctx context.Context) { e.changes.SettleChanges(ctx) }

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*EcosystemInformation)(nil)
	_ contract.ClusterDataVersion      = (*EcosystemInformation)(nil)
	_ contract.AttributeChangeNotifier = (*EcosystemInformation)(nil)
	_ contract.EventReceiver           = (*EcosystemInformation)(nil)
	_ specserver.AttributeSetter       = (*EcosystemInformation)(nil)
	_ specserver.CommandRegistrar      = (*EcosystemInformation)(nil)
	_ specserver.EventEmitting         = (*EcosystemInformation)(nil)
	_ specserver.BeforeWriteSetter     = (*EcosystemInformation)(nil)
)

// ecoInst is the definition bound: no features, both attributes
// mandatory, no commands or events.
var ecoInst = derived(ecodef.Definition, specserver.Selection{})

// EcosystemInformationConfig is an EcosystemInformation server's
// configuration.
type EcosystemInformationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Directory is the host's directory of devices and locations the
	// server serves; required.
	Directory EcosystemDirectory
}

// NewEcosystemInformation builds the server over cfg.Directory.
func NewEcosystemInformation(cfg EcosystemInformationConfig) (*EcosystemInformation, error) {
	if err := versiondef.Check(cfg.Version, "core.EcosystemInformationConfig"); err != nil {
		return nil, err
	}
	if cfg.Directory == nil {
		return nil, errors.New("core: EcosystemInformation: a directory is required")
	}
	inst, err := ecoInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	return &EcosystemInformation{profile: cfg.Version, Elements: inst, dir: cfg.Directory}, nil
}

// DirectoryChanged tells the server the host's directory moved: both
// attributes change, as connectedhomeip marks the attribute dirty on
// every AddDeviceInfo / AddLocationInfo (ecosystem-information-server.cpp:267, ecosystem-information-server.cpp:286). ctx is the host's,
// entered as every host call that changes module state is
// (internal/hostcall.Enter): not abortable, no module request value; the
// listeners see it.
func (e *EcosystemInformation) DirectoryChanged(ctx context.Context) {
	e.dv.Bump()
	e.changes.NotifyUnstated(hostcall.Enter(ctx), contract.OriginUnknown, ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (e *EcosystemInformation) MatterDataVersion() datatype.DataVersion { return e.dv.Current() }

// readPlain answers a read with no Interaction Model request behind it:
// every fabric's entries in full.
// ctx carries the directory's I/O only (#814).
func (e *EcosystemInformation) readPlain(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return e.read(ctx, attrID, false, 0, false)
}

// readScoped is MatterRead's read by its reader.
func (e *EcosystemInformation) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, request := subject.FabricView()
	if !request {
		return e.readPlain(ctx, attrID)
	}
	return e.read(ctx, attrID, filtered, fabric, true)
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (e *EcosystemInformation) MatterDescribe() contract.ClusterDescription {
	d := e.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [EcosystemInformation.readScoped] for a reader its value depends on, and
// [EcosystemInformation.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (e *EcosystemInformation) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := e.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, e.profile, e.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return e.readPlain(ctx, attrID)
}

// read projects the directory for one reader. scoped is false for a local
// read, which sees everything; otherwise filtered and fabric say whose
// entries are listed and whose are disclosed.
func (e *EcosystemInformation) read(ctx context.Context, attrID datatype.AttributeID, filtered bool, fabric datatype.FabricIndex, scoped bool) (any, bool) {
	switch attrID {
	case ecodef.AttrDeviceDirectory:
		out := spec.List[spec.Encodable]{}
		for _, d := range e.dir.EcosystemDevices(ctx) {
			if !validEcosystemDevice(d) {
				continue
			}
			d = normalizeEcosystemDevice(d)
			if v, ok := scopeEntry(d, d.FabricIndex, filtered, fabric, scoped); ok {
				out = append(out, v)
			}
		}
		return out, true
	case ecodef.AttrLocationDirectory:
		out := spec.List[spec.Encodable]{}
		for _, l := range ecosystemLocations(e.dir.EcosystemLocations(ctx)) {
			if v, ok := scopeEntry(l, l.FabricIndex, filtered, fabric, scoped); ok {
				out = append(out, v)
			}
		}
		return out, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return e.ReadGlobal(attrID)
	}
	return nil, false
}

// scopeEntry decides whether one entry owned by owner is listed: a
// fabric-filtered request lists the accessing fabric's entries alone,
// every other read lists the entry whole. The dispatcher withholds the
// fabric-sensitive fields of another fabric's entry from a request, as it
// scopes every fabric-scoped attribute of the model.
func scopeEntry(v spec.Encodable, owner datatype.FabricIndex, filtered bool, fabric datatype.FabricIndex, scoped bool) (spec.Encodable, bool) {
	if scoped && filtered && (owner != fabric || fabric == 0) {
		return nil, false
	}
	return v, true
}

// validEcosystemDevice holds a device entry to
// EcosystemDeviceStruct::Builder::Build (ecosystem-information-server.cpp:135-150).
func validEcosystemDevice(d ecodef.EcosystemDeviceStruct) bool {
	if d.DeviceName != nil && len(*d.DeviceName) > ecoDeviceNameMaxSize { // ecosystem-information-server.cpp:138
		return false
	}
	if d.OriginalEndpoint == nil || *d.OriginalEndpoint == 0xFFFF { // ecosystem-information-server.cpp:139, kInvalidEndpointId
		return false
	}
	if len(d.DeviceTypes) == 0 { // ecosystem-information-server.cpp:140
		return false
	}
	if len(d.UniqueLocationIds) > ecoUniqueLocationIDsListMaxSize { // ecosystem-information-server.cpp:141-142
		return false
	}
	if !validFabricIndex(d.FabricIndex) { // ecosystem-information-server.cpp:143-144
		return false
	}
	for _, id := range d.UniqueLocationIds { // ecosystem-information-server.cpp:146-149
		if len(id) > ecoUniqueLocationIDMaxSize {
			return false
		}
	}
	return true
}

// normalizeEcosystemDevice applies Encode's name rule (ecosystem-information-server.cpp:162-167): a
// DeviceName goes out only when it is not empty, and with it its
// DeviceNameLastEdit, which the builder defaults to 0
// (ecosystem-information-server.h:88); without a name neither is sent.
func normalizeEcosystemDevice(d ecodef.EcosystemDeviceStruct) ecodef.EcosystemDeviceStruct {
	if d.DeviceName == nil || *d.DeviceName == "" {
		d.DeviceName, d.DeviceNameLastEdit = nil, nil
		return d
	}
	if d.DeviceNameLastEdit == nil {
		zero := uint64(0)
		d.DeviceNameLastEdit = &zero
	}
	return d
}

// ecosystemLocations keeps the locations connectedhomeip would hold — a
// valid entry (EcosystemLocationStruct::Builder::Build ecosystem-information-server.cpp:215-222,
// AddLocationInfo ecosystem-information-server.cpp:276-279), the first of each (UniqueLocationId,
// FabricIndex) key (ecosystem-information-server.cpp:282-284) — ordered by that key.
func ecosystemLocations(in []ecodef.EcosystemLocationStruct) []ecodef.EcosystemLocationStruct {
	out := make([]ecodef.EcosystemLocationStruct, 0, len(in))
	for _, l := range in {
		if l.UniqueLocationId == "" || len(l.UniqueLocationId) > ecoUniqueLocationIDMaxSize ||
			!validFabricIndex(l.FabricIndex) ||
			l.LocationDescriptor.LocationName == "" || len(l.LocationDescriptor.LocationName) > ecoLocationDescriptorNameMaxSize {
			continue
		}
		if slices.ContainsFunc(out, func(o ecodef.EcosystemLocationStruct) bool {
			return o.UniqueLocationId == l.UniqueLocationId && o.FabricIndex == l.FabricIndex
		}) {
			continue
		}
		out = append(out, l)
	}
	slices.SortStableFunc(out, func(a, b ecodef.EcosystemLocationStruct) int {
		return cmp.Or(cmp.Compare(a.UniqueLocationId, b.UniqueLocationId), cmp.Compare(a.FabricIndex, b.FabricIndex))
	})
	return out
}

func validFabricIndex(f datatype.FabricIndex) bool {
	return f >= ecoMinFabricIndex && f <= ecoMaxFabricIndex
}

// MatterWrite refuses: both attributes are read-only (access "R F M").
func (e *EcosystemInformation) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := e.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke answers UNSUPPORTED_COMMAND: the cluster has no commands.
func (e *EcosystemInformation) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("EcosystemInformation: command 0x%02X is not supported", cmdID)
}

// SetAttributes implements [specserver.AttributeSetter]. The values are checked
// against the attributes' types first, all or nothing; neither attribute
// is then the server's to set: DeviceDirectory and LocationDirectory are
// read from the host's [EcosystemDirectory], which tells a change with
// [EcosystemInformation.DirectoryChanged]. Each refuses with
// [specserver.ErrNotHeld]; an empty map changes nothing.
func (e *EcosystemInformation) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	for _, id := range ids {
		if _, err := e.CheckSet(id, values[id], nil); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		return fmt.Errorf("%w: EcosystemInformation attribute 0x%04X is the EcosystemDirectory's", specserver.ErrNotHeld, ids[0])
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar]. EcosystemInformation has no
// command, so every handler is refused with [specserver.ErrNotAccepted].
func (e *EcosystemInformation) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return e.host.Register(e.Elements, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. EcosystemInformation defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (e *EcosystemInformation) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return e.events.EmitEvent(ctx, e.Elements, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (e *EcosystemInformation) SetMatterEventEmitter(emitter contract.EventEmitter) {
	e.events.SetEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]. Both attributes are
// read-only, so every controller write is refused before a veto would
// run; fn is kept and never called.
func (e *EcosystemInformation) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	e.veto.Set(fn)
}

// The host methods the typed server's Host returns.
var _ ecodef.Host = (*EcosystemInformation)(nil)
