// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/spec"
	applauncherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	contentlauncherdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	jfdsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	pscdef "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	tnddef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	tlscertdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tlsclientdef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	wifimgmtdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// nonVolatileKeyRoot prefixes the settings key a nonvolatile attribute's
// value is kept under ([nvID.setting]).
const nonVolatileKeyRoot = "nonvolatile."

// nvSlot is a cluster's place on an endpoint: one server holds it at a
// time. at is the endpoint's stable key, or "@" and its number when it has
// none (as bindingKey).
type nvSlot struct {
	at      string
	cluster datatype.ClusterID
}

// nvSlotOf is clusterID's place on ep.
func nvSlotOf(ep *endpoint.Endpoint, clusterID datatype.ClusterID) nvSlot {
	at, ok := keyString(ep.SourceKey)
	if !ok {
		at = "@" + strconv.FormatUint(uint64(ep.ID), 10)
	}
	return nvSlot{at: at, cluster: clusterID}
}

// nvID names one value the persister keeps: an attribute of the server in a
// slot, or, with timed, a duration: its timed state's ([contract.TimedStateKeeper])
// or, with lockout as well, its lockout's ([contract.LockoutKeeper]); or, with state,
// its kept state ([contract.StateKeeper]).
type nvID struct {
	slot      nvSlot
	attribute datatype.AttributeID
	timed     bool
	lockout   bool
	state     bool
}

// bridgedLabelID names the UserLabel list of the bridged endpoint with the
// stable key at.
func bridgedLabelID(at string) nvID {
	return nvID{slot: nvSlot{at, userlabeldef.ClusterID}, attribute: userlabeldef.AttrLabelList}
}

// label reports a bridged endpoint's UserLabel list, which is stored in
// persistUserLabels' form under a root of its own.
func (id nvID) label() bool {
	return id.slot.cluster == userlabeldef.ClusterID && id.attribute == userlabeldef.AttrLabelList
}

// setting is the settings key the value is stored under.
func (id nvID) setting() string {
	if id.label() {
		return bridgedUserLabelKeyRoot + id.slot.at
	}
	if id.lockout {
		return fmt.Sprintf("%s%s.%04x.lockout", nonVolatileKeyRoot, id.slot.at, id.slot.cluster)
	}
	if id.timed {
		return fmt.Sprintf("%s%s.%04x.timed", nonVolatileKeyRoot, id.slot.at, id.slot.cluster)
	}
	if id.state {
		return fmt.Sprintf("%s%s.%04x.state", nonVolatileKeyRoot, id.slot.at, id.slot.cluster)
	}
	return fmt.Sprintf("%s%s.%04x.%04x", nonVolatileKeyRoot, id.slot.at, id.slot.cluster, id.attribute)
}

// clusterAttribute names an attribute of a cluster.
type clusterAttribute struct {
	cluster   datatype.ClusterID
	attribute datatype.AttributeID
}

// keptElsewhere are the nonvolatile attributes the persister leaves alone
// because something else states them at every start:
//
//   - a store of their own: the root's NodeLabel and Location
//     (restoreRoot) and ConfigurationVersion, a bridged NodeLabel
//     (EndpointState.SaveNodeLabel) and ConfigurationVersion
//     (RestoreConfigurationVersion), Binding (bindingConfig), UserLabel
//     (buildLabels, persistUserLabels), GroupKeyMap and
//     DefaultOTAProviders (store), the Thermostat's Presets (a declared
//     PresetStore) and Schedules (written in an atomic write that a
//     command commits, not by the write itself), the
//     ThreadNetworkDirectory's PreferredExtendedPanId and ThreadNetworks
//     (a declared store), RebootCount and TotalOperationalHours (the
//     node's counters), the ICD counter, ZoneManagement's Zones and
//     Triggers (the ZonePort, the zone and trigger store), and every
//     attribute of the clusters in keptElsewhereClusters;
//   - the kept state of their server ([contract.StateKeeper]): what the
//     commands of EnergyEvse allowed, the instants and currents of keptBefore;
//   - the node's configuration or topology, which a stored value of an
//     earlier start would contradict: FixedLabel's LabelList, a
//     PowerSource's Order, PowerSourceConfiguration's Sources,
//     PowerTopology's ActiveEndpoints, and the launchers' declared
//     AcceptHeader, SupportedStreamingProtocols and CatalogList (see
//     notes/parity/by_design.md BD-Matter-NonVolatile-ConfigurationOverStore).
var keptElsewhere = map[clusterAttribute]bool{
	{basicdef.ClusterID, basicdef.AttrNodeLabel}:                                       true,
	{basicdef.ClusterID, basicdef.AttrLocation}:                                        true,
	{basicdef.ClusterID, basicdef.AttrConfigurationVersion}:                            true,
	{bdbidef.ClusterID, bdbidef.AttrNodeLabel}:                                         true,
	{bdbidef.ClusterID, bdbidef.AttrConfigurationVersion}:                              true,
	{bindingdef.ClusterID, bindingdef.AttrBinding}:                                     true,
	{userlabeldef.ClusterID, userlabeldef.AttrLabelList}:                               true,
	{gkmdef.ClusterID, gkmdef.AttrGroupKeyMap}:                                         true,
	{otadef.ClusterID, otadef.AttrDefaultOtaProviders}:                                 true,
	{thermostatdef.ClusterID, thermostatdef.AttrPresets}:                               true,
	{thermostatdef.ClusterID, thermostatdef.AttrSchedules}:                             true,
	{tnddef.ClusterID, tnddef.AttrPreferredExtendedPanId}:                              true,
	{tnddef.ClusterID, tnddef.AttrThreadNetworks}:                                      true,
	{gendiagdef.ClusterID, gendiagdef.AttrRebootCount}:                                 true,
	{gendiagdef.ClusterID, gendiagdef.AttrTotalOperationalHours}:                       true,
	{zmdef.ClusterID, zmdef.AttrZones}:                                                 true,
	{zmdef.ClusterID, zmdef.AttrTriggers}:                                              true,
	{icddef.ClusterID, icddef.AttrIcdCounter}:                                          true,
	{fixedlabeldef.ClusterID, fixedlabeldef.AttrLabelList}:                             true,
	{psdef.ClusterID, psdef.AttrOrder}:                                                 true,
	{pscdef.ClusterID, pscdef.AttrSources}:                                             true,
	{ptdef.ClusterID, ptdef.AttrActiveEndpoints}:                                       true,
	{contentlauncherdef.ClusterID, contentlauncherdef.AttrAcceptHeader}:                true,
	{contentlauncherdef.ClusterID, contentlauncherdef.AttrSupportedStreamingProtocols}: true,
	{applauncherdef.ClusterID, applauncherdef.AttrCatalogList}:                         true,
	{evsedef.ClusterID, evsedef.AttrChargingEnabledUntil}:                              true,
	{evsedef.ClusterID, evsedef.AttrDischargingEnabledUntil}:                           true,
	{evsedef.ClusterID, evsedef.AttrMinimumChargeCurrent}:                              true,
	{evsedef.ClusterID, evsedef.AttrMaximumChargeCurrent}:                              true,
	{evsedef.ClusterID, evsedef.AttrMaximumDischargeCurrent}:                           true,
}

// keptBefore are attributes an earlier release stored as values of their own, and never
// gave back: an erasure still deletes them.
var keptBefore = map[clusterAttribute]bool{
	{evsedef.ClusterID, evsedef.AttrChargingEnabledUntil}:    true,
	{evsedef.ClusterID, evsedef.AttrDischargingEnabledUntil}: true,
	{evsedef.ClusterID, evsedef.AttrMinimumChargeCurrent}:    true,
	{evsedef.ClusterID, evsedef.AttrMaximumChargeCurrent}:    true,
	{evsedef.ClusterID, evsedef.AttrMaximumDischargeCurrent}: true,
}

// keptElsewhereClusters are the clusters every nonvolatile attribute of
// which a store or a port of its own keeps: GeneralCommissioning (the
// terms and conditions, the recovery identifier), OperationalCredentials
// (the fabrics), the TLS clusters and the JointFabricDatastore (their
// stores), WiFiNetworkManagement (the credentials) and
// ThreadBorderRouterManagement (the border router).
var keptElsewhereClusters = map[datatype.ClusterID]bool{
	gcdef.ClusterID:        true,
	opcredsdef.ClusterID:   true,
	tlscertdef.ClusterID:   true,
	tlsclientdef.ClusterID: true,
	jfdsdef.ClusterID:      true,
	wifimgmtdef.ClusterID:  true,
	tbrmdef.ClusterID:      true,
}

// attributeHolder is the endpoint source that says which attributes its
// own servers hold: device.Device.HoldsAttribute.
type attributeHolder interface {
	HoldsAttribute(clusterID datatype.ClusterID, attrID datatype.AttributeID) bool
}

// nonVolatile is the node's one persister of the nonvolatile attributes
// the module holds: every attribute whose generated definition carries the
// N quality, writable or not — the camera's allocated streams as much as a
// StartUpOnOff —, not fabric-scoped and not kept elsewhere
// (keptElsewhere), of a server the module built and holds the state of —
// the root's own servers (not one the host mounts there,
// Config.RootServers), and on a bridged endpoint a server its device built
// itself and no host port takes the attribute's writes of
// (device.Device.HoldsAttribute). Every change of such an attribute is
// stored, whatever made it: a controller's write before the server takes
// it ([endpoint.WritePersister]), a command, a companion the server moves
// or the host's Set after the server committed it, from the server's own
// change notification (specserver.Changes), as the value the server then
// holds. The stored value is restored before the bridge serves the
// endpoint, over the declaration's Initial, once per server, through the
// server's [specserver.Restorer] where it has one and its setter
// otherwise. matter.js persists every member with the nonvolatile quality
// and every writable or fabric-scoped attribute (RootSupervisor.ts:166-169
// at 2fc8945be, persistentKeys), each changed one whoever changed it
// (Datasource.ts:1662-1667, #computeStoredChanges).
//
// Beside the attributes it keeps the duration of a timed state
// ([contract.TimedStateKeeper]) of any server of a bridged endpoint that has one,
// the host's own among them: the timer is the server's, whoever holds the
// attributes. It is given to a server whose slot no other had in this run; one
// that replaces another gets the running time from the bridge. The duration of a
// running lockout ([contract.LockoutKeeper]) is kept in the same way, and so is the
// kept state of a [contract.StateKeeper] (kept_state.go).
type nonVolatile struct {
	n *Node
	// mu guards the maps and stopped; it is never held across a store
	// call or a server's code.
	mu sync.Mutex
	// keys are the state of each value the persister wrote or restored. An entry
	// goes at the assembly after its endpoint was forgotten (dropForgotten): a hook
	// of a server let go that still has its pointer stores nothing with it.
	keys map[nvID]*nvKey
	// forgotten are the entries whose erasure is stored.
	forgotten []nvID
	// servers are the servers met, each restored once: one met again
	// after it left the topology keeps its state and its subscription.
	servers map[contract.ClusterServer]*nvServer
	// slots are the server met last in each slot: another server in its
	// place releases it.
	slots   map[nvSlot]contract.ClusterServer
	stopped bool
}

// nvKey is the persister's state of one value it keeps.
type nvKey struct {
	// setting is the value's settings key and form what a stored value of
	// its kind is; neither changes.
	setting string
	form    nvForm
	// write serialises a controller's writes of the attribute: the store
	// write, the server's write (the host's veto included) and the
	// settlement ([endpoint.WritePersister]); a write of another
	// attribute does not wait for it.
	write sync.Mutex
	// store guards the fields below and each store call of the key; it
	// is held across no server write and no host code.
	store sync.Mutex
	// unsettled counts the writes and restores of the value under way: what
	// the server holds is final once the last one ended. changed: the server
	// reported a change that is not stored yet ([nonVolatile.settle]).
	unsettled int
	changed   bool
	// stored is what the store holds for the key, when known; owed: the
	// store refused the held value, written again at the next change
	// and when the node stops.
	stored      string
	known, owed bool
	// srv is where the held value is read: an attribute's server restore met
	// last in the slot, a label list's server that was written or changed
	// last; nil before and once forgotten.
	srv contract.ClusterServer
}

// nvForm is what the two kinds of value the persister keeps differ in.
type nvForm interface {
	// holds reports whether srv is the server whose value k stores.
	holds(k *nvKey, srv contract.ClusterServer) bool
	// read is the value srv holds; false when it answers none.
	read(srv contract.ClusterServer) (any, bool)
	// encode is value as the store keeps it.
	encode(value any) (string, error)
	// storesHeld reports whether a write of the value the server holds is
	// stored under a key the store never held.
	storesHeld() bool
}

// attributeForm is an attribute under a key of the persister's own: its TLV in
// hex. The value is the server's that restore met last in the slot: one
// released since — of a Device the host replaced or forgot, answering on the
// topology a write was resolved on — stores nothing.
type attributeForm struct{ attribute datatype.AttributeID }

func (attributeForm) holds(k *nvKey, srv contract.ClusterServer) bool { return k.srv == srv }

func (f attributeForm) read(srv contract.ClusterServer) (any, bool) {
	return srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), f.attribute)
}

func (attributeForm) encode(value any) (string, error) {
	b, err := bridge.AttributeValueTLV(value)
	return hex.EncodeToString(b), err
}

// storesHeld: a write of the held value changes nothing, which matter.js
// neither notes nor stores (Datasource.ts:1662-1668, :1692-1697 at
// 2fc8945be); a restart serves the same value from the declaration.
func (attributeForm) storesHeld() bool { return false }

// labelForm is a bridged endpoint's UserLabel list in the JSON
// persistUserLabels restores, which also says whose lists are kept.
type labelForm struct{ kept *userLabelSync }

func (f labelForm) holds(_ *nvKey, srv contract.ClusterServer) bool { return f.kept.tracks(srv) }

func (labelForm) read(srv contract.ClusterServer) (any, bool) {
	return specserver.StateOf[userlabeldef.State](context.Background(), srv).LabelList, true
}

func (labelForm) encode(value any) (string, error) {
	b, err := json.Marshal(value)
	return string(b), err
}

// storesHeld: a list a controller wrote is the controller's from then on, also
// when the host declared the same one and declares another at the next start.
func (labelForm) storesHeld() bool { return true }

// timedForm is the duration of a timed state, or of a lockout, as [time.Duration]
// prints it, empty for none.
type timedForm struct{ lockout bool }

// keptDuration is how the persister reads, follows and gives back a duration.
type keptDuration struct {
	read     func() time.Duration
	onChange func(cb func(ctx context.Context)) (unsubscribe func())
	resume   func(ctx context.Context, d time.Duration)
}

// of is srv's duration; false for a server that keeps none of the kind.
func (f timedForm) of(srv contract.ClusterServer) (keptDuration, bool) {
	if f.lockout {
		k, ok := srv.(contract.LockoutKeeper)
		if !ok {
			return keptDuration{}, false
		}
		return keptDuration{k.MatterKeptLockout, k.OnMatterKeptLockout, k.MatterResumeLockout}, true
	}
	k, ok := srv.(contract.TimedStateKeeper)
	if !ok {
		return keptDuration{}, false
	}
	return keptDuration{k.MatterKeptDuration, k.OnMatterKeptDuration, func(ctx context.Context, d time.Duration) {
		k.MatterContinueTimedState(ctx, contract.TimedState{Duration: d})
	}}, true
}

func (timedForm) holds(k *nvKey, srv contract.ClusterServer) bool { return k.srv == srv }

func (f timedForm) read(srv contract.ClusterServer) (any, bool) {
	s, ok := f.of(srv)
	if !ok {
		return nil, false
	}
	return s.read(), true
}

func (timedForm) encode(value any) (string, error) {
	d, ok := value.(time.Duration)
	if !ok {
		return "", fmt.Errorf("node: a duration kept as %T", value)
	}
	if d <= 0 {
		return "", nil
	}
	return d.String(), nil
}

func (timedForm) storesHeld() bool { return false }

// nvServer is a server met: its change subscription.
type nvServer struct {
	unsubscribe func()
}

// keyState is id's state, made on first use.
func (v *nonVolatile) keyState(id nvID) *nvKey {
	v.mu.Lock()
	defer v.mu.Unlock()
	k := v.keys[id]
	if k == nil {
		if v.keys == nil {
			v.keys = map[nvID]*nvKey{}
		}
		k = &nvKey{setting: id.setting(), form: attributeForm{id.attribute}}
		switch {
		case id.label():
			k.form = labelForm{&v.n.userLabels}
		case id.timed:
			k.form = timedForm{id.lockout}
		case id.state:
			k.form = stateForm{}
		}
		v.keys[id] = k
	}
	return k
}

var _ endpoint.WritePersister = (*nonVolatile)(nil)

// keeps reports whether the persister keeps attrID of srv on ep.
func (v *nonVolatile) keeps(ep *endpoint.Endpoint, srv contract.ClusterServer, attrID datatype.AttributeID) bool {
	clusterID := srv.MatterDescribe().ID
	if !nonVolatileKept(v.definitions(), clusterID, attrID) || !comparableServer(srv) {
		return false
	}
	// Nothing could restore a value the server takes neither a restore
	// nor a setter for.
	if !restorable(srv) {
		return false
	}
	switch {
	case ep.IsRoot():
		// The node's own: a server the host mounts there is the host's.
		return slices.Contains(v.n.root.servers, srv) && !slices.Contains(v.n.cfg.RootServers, srv)
	case ep.IsAggregator():
		// The Aggregator's own servers hold no such attribute but its
		// UserLabel (buildLabels); the rest are the host's.
		return false
	default:
		h, ok := ep.Source.(attributeHolder)
		return ok && h.HoldsAttribute(clusterID, attrID)
	}
}

// comparableServer reports whether srv is a value that can be compared:
// the persister keeps a server by its value (a map key, a Contains),
// which a host server that is a value that cannot be compared cannot be —
// such a server keeps its state in memory only, as one without a setter
// does, rather than panic on the assembly.
func comparableServer(srv contract.ClusterServer) bool {
	return comparableValue(srv)
}

// restorable reports a server the persister can give its kept values
// back to: a [specserver.Restorer] or a [specserver.AttributeSetter].
func restorable(srv contract.ClusterServer) bool {
	if _, ok := srv.(specserver.Restorer); ok {
		return true
	}
	_, ok := srv.(specserver.AttributeSetter)
	return ok
}

// definitions are the cluster definitions of the node's Matter version.
func (v *nonVolatile) definitions() *spec.Definitions { return spec.DefinitionsOf(v.n.version) }

// nonVolatileKept reports an attribute of the generated definition with
// the N quality, writable or not, not fabric-scoped and not kept by a
// store of its own.
func nonVolatileKept(defs *spec.Definitions, clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	def := defs.Cluster(clusterID)
	if def == nil {
		return false
	}
	a := def.Attribute(attrID)
	if a == nil || !a.Quality.NonVolatile || a.Access.Fabric == spec.FabricScoped {
		return false
	}
	return !keptElsewhere[clusterAttribute{clusterID, attrID}] && !keptElsewhereClusters[clusterID]
}

// PersistWrite implements [endpoint.WritePersister]: the value in its stored
// form ([nvForm]) under the attribute's key. Only the writes of the same
// attribute wait for one another. After the server applied the write, done
// stores the value the server holds when it differs (a server may commit a
// normalised form: WindowCovering clears CalibrationMode under
// MaintenanceMode), or one a change reported meanwhile. A write that reaches a
// server no longer in the key's place is not stored.
func (v *nonVolatile) PersistWrite(ctx context.Context, ep *endpoint.Endpoint, srv contract.ClusterServer, attrID datatype.AttributeID, value im.AttributeValue) (func(applied bool), error) {
	id, ok := v.keptID(ep, srv, attrID)
	if !ok {
		return nil, nil
	}
	ctx = context.WithoutCancel(ctx)
	k := v.keyState(id)
	written := value.Value
	if value.IsNull {
		written = nil
	}
	stored, err := k.form.encode(written)
	if err != nil {
		// Not a value the server takes either; it refuses the write.
		v.n.logger.WarnContext(ctx, "nonvolatile.persist", slog.String("key", k.setting), slog.Any("err", err))
		return nil, nil
	}
	k.write.Lock()
	k.store.Lock()
	defer k.store.Unlock()
	if !k.form.holds(k, srv) {
		k.write.Unlock()
		return nil, nil
	}
	k.srv = srv
	prev, had, err := v.n.persisted.st.GetSetting(ctx, store.Setting(k.setting))
	// A value the store holds already is not written again: the write
	// changes nothing stored. Nor is an attribute's value the server holds
	// under a key never stored ([nvForm]). An owed key is not skipped: the
	// server holds a change the store refused, which a restart would not
	// serve.
	wrote := !had || prev != stored
	if err == nil && !had && !k.owed && !k.form.storesHeld() {
		if held, ok := v.heldForm(k); ok && held == stored {
			wrote = false
		}
	}
	if err == nil && wrote {
		err = v.n.persisted.st.SetSetting(ctx, store.Setting(k.setting), stored)
	}
	if err != nil {
		k.write.Unlock()
		v.n.logger.WarnContext(ctx, "nonvolatile.persist", slog.String("key", k.setting), slog.Any("err", err))
		return nil, fmt.Errorf("node: persist %s: %w", k.setting, err)
	}
	k.stored, k.known, k.owed = stored, true, false
	k.unsettled++
	return func(applied bool) {
		defer k.write.Unlock()
		k.store.Lock()
		defer k.store.Unlock()
		k.unsettled--
		if applied {
			k.changed = true // to what the server made of it
		}
		if k.changed && v.settle(ctx, k) || applied {
			return
		}
		// The server refused the value, and no change of the host's is
		// stored in its place: none was made, or the server left with it.
		// The store holds what it held before, unless the key was erased
		// meanwhile ([nonVolatile.erase]). An absent key is put back as the
		// empty value, which reads as none; a value that was not written has
		// nothing to put back.
		if k.stored != stored {
			return
		}
		if !had && wrote {
			prev = ""
		}
		if wrote && !v.set(ctx, k, prev) {
			return
		}
		k.stored = prev
	}, nil
}

// keptID names the value of a write the persister keeps; false for one it does
// not. A bridged endpoint's LabelList is one, stored before the write answers
// as the root's list is (buildLabels), unless the endpoint has no stable key:
// the store does not keep its list.
func (v *nonVolatile) keptID(ep *endpoint.Endpoint, srv contract.ClusterServer, attrID datatype.AttributeID) (nvID, bool) {
	id := nvID{slot: nvSlotOf(ep, srv.MatterDescribe().ID), attribute: attrID}
	if id.label() && !ep.IsRoot() && !ep.IsAggregator() {
		_, keyed := keyString(ep.SourceKey)
		return id, keyed
	}
	return id, v.keeps(ep, srv, attrID)
}

// heldForm is the stored form of the value k's server holds; false without a
// server, for an attribute it serves no value of, and for a value the form
// does not take (logged).
func (v *nonVolatile) heldForm(k *nvKey) (string, bool) {
	if k.srv == nil {
		return "", false
	}
	val, ok := k.form.read(k.srv)
	if !ok {
		return "", false
	}
	held, err := k.form.encode(val)
	if err != nil {
		v.n.logger.Debug("nonvolatile.persist", slog.String("key", k.setting), slog.Any("err", err))
		return "", false
	}
	return held, true
}

// settle stores the value k's server holds after a change of it, once no write
// and no restore of the value is under way: the last of them settles instead.
// false when the server holds no value to store ([nonVolatile.storeHeld]). The
// caller holds k.store.
func (v *nonVolatile) settle(ctx context.Context, k *nvKey) bool {
	if k.unsettled > 0 || !k.changed {
		return true
	}
	k.changed = false
	return v.storeHeld(ctx, k)
}

// storeHeld stores the value k's server holds when the store does not hold it
// already. A server whose value is not k's any more (its endpoint left the
// topology) takes the key's debt with it, and the one in its place stores its
// own. false without a held value to store: what the store holds then stays. The
// caller holds k.store. A crash before it ran leaves the value stored before the
// change.
func (v *nonVolatile) storeHeld(ctx context.Context, k *nvKey) bool {
	if k.srv != nil && !k.form.holds(k, k.srv) {
		k.srv, k.owed = nil, false
	}
	held, ok := v.heldForm(k)
	if !ok {
		return false
	}
	if !k.known || k.owed || held != k.stored {
		v.set(ctx, k, held)
	}
	return true
}

// set stores value under k. A store that refuses it is logged and the key owed:
// the held value is written again at the next change, while the node runs
// ([Node.tryLater]) and when it stops.
// The caller holds k.store.
func (v *nonVolatile) set(ctx context.Context, k *nvKey, value string) bool {
	if err := v.n.persisted.st.SetSetting(ctx, store.Setting(k.setting), value); err != nil {
		level := slog.LevelWarn
		if k.owed { // said when it was first refused
			level = slog.LevelDebug
		}
		v.n.logger.Log(ctx, level, "nonvolatile.persist", slog.String("key", k.setting), slog.Any("err", err))
		k.owed = true
		v.n.tryLater("nonvolatile", v.writeOwed)
		return false
	}
	k.stored, k.known, k.owed = value, true, false
	return true
}

// labelChanged stores the list a bridged UserLabel server holds after a
// change of it (persistUserLabels' subscription), id its [bridgedLabelID], as
// every other nonvolatile value's change: a host's change and a controller's
// write of the list are stored one after the other, each as the list the
// server holds then, so the older list is never stored last; a refused store
// owes the key. A server the node let go of meanwhile (a forgotten or
// replaced endpoint) stores nothing.
func (v *nonVolatile) labelChanged(ctx context.Context, id nvID, srv contract.ClusterServer) {
	k := v.keyState(id)
	k.store.Lock()
	defer k.store.Unlock()
	if k.form.holds(k, srv) {
		k.srv, k.changed = srv, true
		v.settle(ctx, k)
	}
}

// attributesChanged stores each attribute of keys that c reports, from the
// server's change notification.
func (v *nonVolatile) attributesChanged(ctx context.Context, keys map[datatype.AttributeID]*nvKey, c contract.Change) {
	for _, attrID := range c.Attributes {
		if k, ok := keys[attrID]; ok {
			k.store.Lock()
			k.changed = true
			v.settle(ctx, k)
			k.store.Unlock()
		}
	}
}

// timedKeys are the states of srv's kept durations on ep, none for a server without:
// of a bridged endpoint, where the servers with timed states are, and one with a
// stable key. Without it the number may be another device's in the next run.
func (v *nonVolatile) timedKeys(ep *endpoint.Endpoint, slot nvSlot, srv contract.ClusterServer) []*nvKey {
	if ep.IsRoot() || ep.IsAggregator() || !comparableServer(srv) {
		return nil
	}
	if _, keyed := keyString(ep.SourceKey); !keyed {
		return nil
	}
	var keys []*nvKey
	for _, lockout := range []bool{false, true} {
		if _, ok := (timedForm{lockout}).of(srv); ok {
			keys = append(keys, v.keyState(nvID{slot: slot, timed: true, lockout: lockout}))
		}
	}
	return keys
}

// keepTimed stores each change of srv's kept duration under k from now on, until
// the returned function is called, and, for the first server of the slot in this
// run, hands it the stored one.
func (v *nonVolatile) keepTimed(ctx context.Context, k *nvKey, srv contract.ClusterServer, first bool) (unsubscribe func()) {
	form, _ := k.form.(timedForm)
	keeper, ok := form.of(srv)
	if !ok {
		return func() {}
	}
	raw, _, err := v.n.persisted.st.GetSetting(ctx, store.Setting(k.setting))
	k.store.Lock()
	k.srv = srv
	if err == nil {
		k.stored, k.known = raw, true
	}
	k.store.Unlock()
	unsubscribe = keeper.onChange(func(context.Context) { v.heldChanged(ctx, k) })
	if err != nil {
		v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
		return unsubscribe
	}
	if raw == "" || !first {
		return unsubscribe
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.String("what", "the stored value is no duration"))
		return unsubscribe
	}
	keeper.resume(ctx, d)
	return unsubscribe
}

// heldChanged stores the duration, or the state, k's server keeps now.
func (v *nonVolatile) heldChanged(ctx context.Context, k *nvKey) {
	k.store.Lock()
	defer k.store.Unlock()
	k.changed = true
	v.settle(ctx, k)
}

// settleTimed stores what the servers in place after a reassembly keep: a duration, or
// a state, that a server dropped while the one to replace it was met already is still
// stored.
func (v *nonVolatile) settleTimed(ctx context.Context) {
	v.mu.Lock()
	var keys []*nvKey
	for id, k := range v.keys {
		if (id.timed || id.state) && !v.stopped {
			keys = append(keys, k)
		}
	}
	v.mu.Unlock()
	for _, k := range keys {
		v.heldChanged(ctx, k)
	}
}

// dropTimed has every server met let go of its timed state and its lockout, and end
// what it keeps for another ([contract.StateKeeper]), after a factory reset stopped the
// node: a device the host adds to the next one would bring it along, and the erased
// store says nothing of an appliance that is still paused.
func (v *nonVolatile) dropTimed(ctx context.Context) {
	v.mu.Lock()
	servers := slices.Collect(maps.Keys(v.servers))
	v.mu.Unlock()
	for _, srv := range servers {
		if s, ok := srv.(contract.TimedStateKeeper); ok {
			s.MatterTakeTimedState(ctx, func(context.Context, contract.TimedState) {})
		}
		if s, ok := srv.(contract.LockoutKeeper); ok {
			s.MatterShareLockoutRecord(ctx, nil)
		}
		if s, ok := srv.(contract.StateKeeper); ok {
			s.MatterHandOver(ctx, nil)
		}
	}
}

// restore sets every attribute of srv on ep the persister keeps to the
// value stored for it and stores each later change of them, once per
// server: a server met before — also one that left the topology and came
// back — keeps the state it holds. A different server in the place of one
// met before (the same endpoint key and cluster) releases that one.
func (v *nonVolatile) restore(ctx context.Context, ep *endpoint.Endpoint, srv contract.ClusterServer) {
	def := v.definitions().Cluster(srv.MatterDescribe().ID)
	if def == nil {
		return
	}
	slot := nvSlotOf(ep, def.ID)
	keys := map[datatype.AttributeID]*nvKey{}
	for i := range def.Attributes {
		if attrID := def.Attributes[i].ID; v.keeps(ep, srv, attrID) {
			keys[attrID] = v.keyState(nvID{slot: slot, attribute: attrID})
		}
	}
	timed := v.timedKeys(ep, slot, srv)
	state := v.stateKey(ep, slot, srv)
	if len(keys) == 0 && len(timed) == 0 && state == nil {
		return
	}
	v.mu.Lock()
	if _, met := v.servers[srv]; met || v.stopped {
		v.mu.Unlock()
		return
	}
	var release func()
	old, replaces := v.slots[slot]
	if replaces {
		release = v.servers[old].unsubscribe
		delete(v.servers, old)
	}
	rec := &nvServer{unsubscribe: func() {}}
	if v.servers == nil {
		v.servers, v.slots = map[contract.ClusterServer]*nvServer{}, map[nvSlot]contract.ClusterServer{}
	}
	v.servers[srv], v.slots[slot] = rec, srv
	v.mu.Unlock()
	if release != nil {
		release()
	}
	restored := v.storedValues(ctx, def, srv, keys)
	// Subscribed before the values are set, so a companion the restore
	// moves is stored as well — once every value is set: a value set on
	// the way, a companion moved before its own stored value is restored,
	// is never stored over that value.
	unsubscribe := specserver.Changes(srv, func(_ context.Context, c contract.Change) { v.attributesChanged(ctx, keys, c) })
	for _, k := range timed {
		changes := unsubscribe
		kept := v.keepTimed(ctx, k, srv, !replaces)
		unsubscribe = func() { changes(); kept() }
	}
	if state != nil {
		before := unsubscribe
		kept := v.keepState(ctx, state, srv, v.servesState(slot))
		unsubscribe = func() { before(); kept() }
	}
	v.mu.Lock()
	stopped := v.stopped
	if !stopped {
		rec.unsubscribe = unsubscribe
	}
	v.mu.Unlock()
	defer v.restored(ctx, keys, stopped)
	if stopped {
		unsubscribe()
		return
	}
	v.setRestored(ctx, srv, keys, restored)
}

// storedValues takes keys over for srv and returns what the store has for them, one
// it cannot read or decode left out and logged. A change the store still owes is the
// one of the server before.
func (v *nonVolatile) storedValues(ctx context.Context, def *spec.Cluster, srv contract.ClusterServer, keys map[datatype.AttributeID]*nvKey) map[datatype.AttributeID]any {
	restored := map[datatype.AttributeID]any{}
	for _, attrID := range slices.Sorted(maps.Keys(keys)) {
		k := keys[attrID]
		raw, found, err := v.takeStored(ctx, k, srv, true)
		if err != nil {
			v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
			continue
		}
		if !found || raw == "" {
			continue
		}
		val, cut, err := decodeNonVolatile(def.Attribute(attrID), raw)
		if cut > 0 {
			// The value is not logged: the generated model does not carry
			// matter.js's isSecret, so a secret container cannot be told
			// apart and redacted as matter.js redacts it (Datasource.ts:156-163).
			v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting),
				slog.String("what", "stored strings shortened to their bound in UTF-8 bytes"), slog.Int("count", cut))
		}
		if err != nil {
			v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
			continue
		}
		restored[attrID] = val
	}
	return restored
}

// setRestored gives restored back to srv. A [specserver.Restorer] takes
// them in one call; when it refuses that, and for a server with only a
// setter, each is set on its own, in attribute id order, so a value the
// server refuses — a stored value of an earlier model, say — costs only
// itself (logged). A value a host port holds ([specserver.ErrNotHeld]: a
// state source, a sink) is the port's: the server serves what the port
// says, and the refusal is logged at Debug only. ctx is the restore's;
// specserver enters it as a host call's (RestorePatch, SetPatch).
func (v *nonVolatile) setRestored(ctx context.Context, srv contract.ClusterServer, keys map[datatype.AttributeID]*nvKey, restored map[datatype.AttributeID]any) {
	if len(restored) == 0 {
		return
	}
	var set func(specserver.Patch) error
	handled, err := specserver.RestorePatch(ctx, srv, specbase.Values(restored))
	switch {
	case handled && err == nil:
		return
	case handled:
		set = func(p specserver.Patch) error {
			_, err := specserver.RestorePatch(ctx, srv, p)
			return err
		}
	default:
		if _, ok := srv.(specserver.AttributeSetter); !ok {
			return
		}
		set = func(p specserver.Patch) error { return specserver.SetPatch(ctx, srv, p) }
	}
	for _, id := range slices.Sorted(maps.Keys(restored)) {
		err := set(specbase.Values{id: restored[id]})
		switch {
		case err == nil:
		case errors.Is(err, specserver.ErrNotHeld):
			v.n.logger.DebugContext(ctx, "nonvolatile.restore", slog.String("key", keys[id].setting), slog.Any("err", err))
		default:
			v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", keys[id].setting), slog.Any("err", err))
		}
	}
}

// restored ends restore's setting of keys: each one a change was reported
// for meanwhile stores the value its server now holds, unless the node
// stopped.
func (v *nonVolatile) restored(ctx context.Context, keys map[datatype.AttributeID]*nvKey, stopped bool) {
	for _, attrID := range slices.Sorted(maps.Keys(keys)) {
		k := keys[attrID]
		k.store.Lock()
		k.unsettled--
		k.changed = k.changed && !stopped
		v.settle(ctx, k)
		k.store.Unlock()
	}
}

// forget lets go of the servers met at the endpoint keys of a forgotten
// endpoint ([Aggregator.Forget]), which has left for good, and erases
// what the store keeps for those keys: the servers' change subscriptions
// and their UserLabel lists' end, the persister references them no
// longer, and every nonvolatile value and every setting kept under one of
// the keys ([keyedSettingRoots]: the NodeLabel, ConfigurationVersion,
// scene table, Binding list, UserLabel list and surface) is erased, so a
// device Added under such a key afterwards starts as a new one would —
// from its declaration's Initial, label and lists. matter.js erases the
// persisted data of an endpoint it deletes
// (packages/node/src/endpoint/Endpoint.ts:958-966 at 2fc8945be). A write
// that reaches a released server is not stored. A removed endpoint
// ([Aggregator.Remove]) is not forgotten: its servers keep their state,
// subscription and stored values for the Add that brings it back. The
// error is the store's; a refused erasure leaves every value stored.
func (v *nonVolatile) forget(ctx context.Context, endpointKeys []string) error {
	ctx = context.WithoutCancel(ctx)
	// Released before the keys are read: a label write that finds its
	// key's state only after this is not stored (PersistWrite).
	v.n.userLabels.release(endpointKeys)
	v.mu.Lock()
	var unsubscribes []func()
	for slot, srv := range v.slots {
		if !slices.Contains(endpointKeys, slot.at) {
			continue
		}
		if rec := v.servers[srv]; rec != nil {
			unsubscribes = append(unsubscribes, rec.unsubscribe)
		}
		delete(v.servers, srv)
		delete(v.slots, slot)
	}
	known := map[string]*nvKey{}
	var ids []nvID
	for id, k := range v.keys {
		if slices.Contains(endpointKeys, id.slot.at) {
			known[k.setting] = k
			ids = append(ids, id)
		}
	}
	v.mu.Unlock()
	for _, unsubscribe := range unsubscribes {
		unsubscribe()
	}
	if err := v.erase(ctx, slices.Concat(nonVolatileCandidates(endpointKeys), keyedSettingKeys(endpointKeys)), known); err != nil {
		return err
	}
	v.mu.Lock()
	v.forgotten = append(v.forgotten, ids...)
	v.mu.Unlock()
	return nil
}

// dropForgotten lets go of the states of forgotten endpoints' keys, except one a
// server has again or a write still settles. An assembly calls it, the one that
// gives a key a server, so none is given to a state that has gone.
func (v *nonVolatile) dropForgotten() {
	v.mu.Lock()
	ids := v.forgotten
	v.forgotten = nil
	states := make([]*nvKey, len(ids))
	for i, id := range ids {
		states[i] = v.keys[id]
	}
	v.mu.Unlock()
	for i, k := range states {
		if k == nil {
			continue
		}
		k.store.Lock()
		idle := k.srv == nil && k.unsettled == 0 && !k.owed
		k.store.Unlock()
		if idle {
			v.mu.Lock()
			delete(v.keys, ids[i])
			v.mu.Unlock()
		}
	}
}

// erase deletes every key of candidates and of known in one store write
// (store.Settings DeleteSettings), reading none of them. known are the
// states of the forgotten keys the persister holds: each is held, and its
// server let go of, so no write or change stores it meanwhile.
func (v *nonVolatile) erase(ctx context.Context, candidates []string, known map[string]*nvKey) error {
	held := slices.Sorted(maps.Keys(known))
	for _, key := range held {
		k := known[key]
		k.store.Lock()
		k.srv, k.owed = nil, false
	}
	defer func() {
		for _, key := range held {
			known[key].store.Unlock()
		}
	}()
	keys := slices.Compact(slices.Sorted(slices.Values(slices.Concat(candidates, held))))
	if err := v.n.persisted.st.DeleteSettings(ctx, settingKeys(keys)...); err != nil {
		v.n.logger.WarnContext(ctx, "nonvolatile.forget", slog.Int("keys", len(keys)), slog.Any("err", err))
		return err
	}
	for _, key := range held {
		known[key].stored, known[key].known = "", true
	}
	return nil
}

// nonVolatileCandidates are the settings keys the persister keeps a value
// under at endpointKeys: every attribute it keeps or kept in an earlier release
// (keptBefore), the durations of a timed state and of a lockout and the kept state, of
// every cluster this build defines, in every Matter version it serves — the node may have run at
// another one before: the keys an erasure deletes. A prefix delete would take the keys of a stable
// key that extends a forgotten one by a dot and a hex segment, so the
// erasure names its keys.
func nonVolatileCandidates(endpointKeys []string) []string {
	var keys []string
	for _, version := range schema.VersionProfiles() {
		defs := spec.DefinitionsOf(version)
		for clusterID := range version.Clusters() {
			def := defs.Cluster(clusterID)
			if def == nil {
				continue
			}
			for _, at := range endpointKeys {
				for _, lockout := range []bool{false, true} {
					keys = append(keys, nvID{slot: nvSlot{at, clusterID}, timed: true, lockout: lockout}.setting())
				}
				keys = append(keys, nvID{slot: nvSlot{at, clusterID}, state: true}.setting())
			}
			for i := range def.Attributes {
				if !nonVolatileKept(defs, clusterID, def.Attributes[i].ID) && !keptBefore[clusterAttribute{clusterID, def.Attributes[i].ID}] {
					continue
				}
				for _, at := range endpointKeys {
					keys = append(keys, nvID{slot: nvSlot{at, clusterID}, attribute: def.Attributes[i].ID}.setting())
				}
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// stop ends the persister: no change is stored from here on, and every
// key the store refused a change of is written once more.
func (v *nonVolatile) stop(ctx context.Context) {
	v.mu.Lock()
	v.stopped = true
	unsubscribes := make([]func(), 0, len(v.servers))
	for _, rec := range v.servers {
		unsubscribes = append(unsubscribes, rec.unsubscribe)
	}
	v.mu.Unlock()
	for _, unsubscribe := range unsubscribes {
		unsubscribe()
	}
	v.writeOwed(ctx)
}

// writeOwed writes every value the store refused once more and reports whether none
// is owed any longer. ctx's end cuts no write.
func (v *nonVolatile) writeOwed(ctx context.Context) (done bool) {
	ctx = context.WithoutCancel(ctx)
	v.mu.Lock()
	keys := slices.Collect(maps.Values(v.keys))
	v.mu.Unlock()
	done = true
	for _, k := range keys {
		k.store.Lock()
		if k.owed {
			v.storeHeld(ctx, k)
		}
		done = done && !k.owed
		k.store.Unlock()
	}
	return done
}

// persistNonVolatile makes t store a controller's write of a nonvolatile
// attribute the module holds before the server takes it, and restores the
// stored values of every server met for the first time before the bridge
// serves t: the root's (which the bridge mounts on t's root endpoint after
// this) and those of the bridged endpoints.
func (n *Node) persistNonVolatile(ctx context.Context, t *endpoint.Topology) {
	t.Persister = n.nonVolatile
	n.nonVolatile.dropForgotten()
	ctx = context.WithoutCancel(ctx)
	for _, ep := range t.Endpoints {
		var servers []contract.ClusterServer
		switch {
		case ep == nil || ep.IsAggregator():
		case ep.IsRoot():
			servers = n.root.servers
		default:
			servers = endpoint.ClusterServers(ep)
		}
		for _, srv := range servers {
			n.nonVolatile.restore(ctx, ep, srv)
		}
	}
}

// decodeNonVolatile reads a stored value the way the bridge decodes a
// controller's write of it: a container through the attribute's generated
// decoder (by its type, [spec.DecodeValue], where it has none), a
// primitive as its wire type (bridge attributeValueReader). An entry of a
// fabric-sensitive list that does not say its fabric is an error: it would be
// an entry no fabric can take away. The one such list kept here is
// PushAvStreamTransport's CurrentConnections; a fabric-scoped one is kept by
// its server's own store ([nonVolatileKept]).
// First every string in it longer than its numeric maximum in UTF-8 bytes
// is cut to it ([shortenStored]); cut counts them. The cut value is what
// the server is set to, and the store holds it once the restore or a later
// change stores the attribute's value; until then each restore cuts again.
func decodeNonVolatile(a *spec.Attribute, raw string) (val any, cut int, err error) {
	b, err := hex.DecodeString(raw)
	if err != nil {
		return nil, 0, err
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return nil, 0, err
	}
	n, cut = shortenStored(a.Type, a.Constraint, nil, n)
	el := n.El
	switch {
	case el.IsNull || el.Type == tlv.TypeNull:
		return nil, cut, nil
	case el.IsContainer:
		if a.Decode == nil {
			// A list of primitives — the camera's StreamUsagePriorities —
			// has no generated decoder: it is read by its type, and its
			// server's [specserver.Restorer] makes it the type it serves.
			val, err = spec.DecodeValue(a.Type, n)
			return val, cut, err
		}
		if a.Access.Fabric == spec.FabricSensitive {
			for _, entry := range n.Children {
				if err := spec.RequireFabricIndex(entry); err != nil {
					return nil, cut, err
				}
			}
		}
		val, err = a.Decode(n)
		return val, cut, err
	}
	switch el.Type {
	case tlv.TypeBoolTrue:
		return true, cut, nil
	case tlv.TypeBoolFalse:
		return false, cut, nil
	case tlv.TypeUTF8Str1, tlv.TypeUTF8Str2, tlv.TypeUTF8Str4, tlv.TypeUTF8Str8:
		return el.String, cut, nil
	case tlv.TypeOctetStr1, tlv.TypeOctetStr2, tlv.TypeOctetStr4, tlv.TypeOctetStr8:
		return slices.Clone(el.Octets), cut, nil
	case tlv.TypeSignedInt1, tlv.TypeSignedInt2, tlv.TypeSignedInt4, tlv.TypeSignedInt8:
		return el.Int, cut, nil
	case tlv.TypeFloat4, tlv.TypeFloat8:
		return el.Float, cut, nil
	default:
		return el.Uint, cut, nil
	}
}

// shortenStored cuts every character string in n, a stored value of type
// t under constraint c, that is longer than its numeric maximum in UTF-8
// bytes to that maximum, between two runes, and returns n with them cut
// and their number. A string's maximum is the smaller of its own and the
// entry maximum of the list that holds it (listMax, "max 10[max 32]");
// strings in lists and structs are cut too; a bound that is not a number
// cuts nothing. A value stored while the bound counted UTF-16 code units
// can be longer than it now is. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:134 at 2fc8945be
// (shortenStoredStrings, Bytes.truncateUtf8, #4995), applied to stored
// values at load (:657).
func shortenStored(t spec.Type, c spec.Constraint, listMax *spec.Bound, n spec.Node) (out spec.Node, cut int) {
	switch t.Kind { //nolint:exhaustive // only strings are cut; lists and structs are walked for them
	case spec.KindString:
		if n.El.IsContainer || n.El.Type < tlv.TypeUTF8Str1 || n.El.Type > tlv.TypeUTF8Str8 {
			return n, 0
		}
		limit := -1
		for _, b := range []*spec.Bound{c.Max, listMax} {
			if b.IsInt() && (limit < 0 || int(b.Int) < limit) {
				limit = int(b.Int)
			}
		}
		if limit < 0 || len(n.El.String) <= limit {
			return n, 0
		}
		end := limit
		for end > 0 && !utf8.RuneStart(n.El.String[end]) {
			end--
		}
		n.El.String, n.El.RawLength = n.El.String[:end], 0
		return n, 1
	case spec.KindList:
		if t.Entry == nil || !n.El.IsContainer {
			return n, 0
		}
		var entryMax *spec.Bound
		if c.Entry != nil {
			entryMax = c.Entry.Max
		}
		return shortenChildren(n, func(spec.Node) (spec.Type, spec.Constraint, *spec.Bound, bool) {
			return t.Entry.Type, t.Entry.Constraint, entryMax, true
		})
	case spec.KindStruct:
		if t.Struct == nil || !n.El.IsContainer {
			return n, 0
		}
		return shortenChildren(n, func(ch spec.Node) (spec.Type, spec.Constraint, *spec.Bound, bool) {
			if ch.El.Tag.Kind != tlv.TagKindContext {
				return spec.Type{}, spec.Constraint{}, nil, false
			}
			for i := range t.Struct.Fields {
				if f := &t.Struct.Fields[i]; f.ID == ch.El.Tag.Number {
					return f.Type, f.Constraint, nil, true
				}
			}
			return spec.Type{}, spec.Constraint{}, nil, false
		})
	}
	return n, 0
}

// shortenChildren is [shortenStored] over a container's children, each
// under the type, constraint and list maximum of returns; n's children are
// copied before the first one changes.
func shortenChildren(n spec.Node, of func(spec.Node) (spec.Type, spec.Constraint, *spec.Bound, bool)) (out spec.Node, cut int) {
	total := 0
	for i, ch := range n.Children {
		t, c, listMax, ok := of(ch)
		if !ok {
			continue
		}
		short, k := shortenStored(t, c, listMax, ch)
		if k == 0 {
			continue
		}
		if total == 0 {
			n.Children = slices.Clone(n.Children)
		}
		n.Children[i] = short
		total += k
	}
	return n, total
}

// shortenStoredLabels is [shortenStored] for a UserLabel LabelList a
// store of its own keeps as JSON (buildLabels, Node.userLabel): a Label or
// Value stored while "max 16" counted UTF-16 code units is cut to 16 bytes
// in UTF-8, so the list restores — a list over its bound would fail the
// server's construction or be refused by its setter. A list within its
// bounds comes back as it was; a cut is logged without the values (see
// decodeNonVolatile's caller).
func shortenStoredLabels(version *schema.VersionProfile, logger *slog.Logger, key string, labels []userlabeldef.LabelStruct) []userlabeldef.LabelStruct {
	a := userlabeldef.Definition(version).Attribute(userlabeldef.AttrLabelList)
	b, err := bridge.AttributeValueTLV(spec.List[userlabeldef.LabelStruct](labels))
	if err != nil {
		return labels
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return labels
	}
	n, cut := shortenStored(a.Type, a.Constraint, nil, n)
	if cut == 0 {
		return labels
	}
	v, err := a.Decode(n)
	list, ok := v.(spec.List[userlabeldef.LabelStruct])
	if err != nil || !ok {
		return labels
	}
	logger.Warn("label.restore", slog.String("key", key),
		slog.String("what", "stored strings shortened to their bound in UTF-8 bytes"), slog.Int("count", cut))
	return list
}
