// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// EndpointSource is implemented by a host data source that materialises
// as its own bridged endpoint.
//
// The endpoint assembler walks the host's model and creates one Matter
// endpoint per implementer. The bridge owns no device-specific code — it
// iterates the model and dispatches via this interface and
// [ClusterServer]: the device model stays the host's, the wire format
// the module's.
type EndpointSource interface {
	// MatterDeviceType reports the Matter Device Type ID
	// (e.g., 0x010A OnOffPlugInUnit, 0x0301 Thermostat) the bridged
	// endpoint advertises.
	MatterDeviceType() datatype.DeviceTypeID

	// MatterClusterServers returns the cluster-server contributions
	// the DP exposes on its endpoint. Order does not matter; the
	// endpoint assembler deduplicates by cluster ID.
	MatterClusterServers() []ClusterServer
}

// ClusterServer is implemented by anything that contributes a
// Matter cluster — a host data point of its own, several data points
// grouped onto an endpoint, or a derived value exposed as an attribute.
//
// The bridge handles TLV encoding; implementations work in
// cluster-native Go types (bool, uint8, int16, ...) and rely on the
// bridge to type-assert based on the cluster spec's attribute /
// command schema. Use of `any` is justified here: Matter attribute
// and command payloads vary per (cluster, attribute) pair and cannot
// be expressed in a single Go type without fragmenting the interface
// into one method per cluster.
type ClusterServer interface {
	// MatterClusterID identifies the cluster
	// (e.g., 0x0006 OnOff, 0x0008 LevelControl, 0x0102 WindowCovering).
	MatterClusterID() datatype.ClusterID

	// MatterRead resolves an attribute value at read time:
	//
	//   - (value, true) serves the value;
	//   - (nil, true) serves the null of a nullable attribute — a value
	//     the server has not observed yet is a null when the attribute
	//     is nullable;
	//   - (nil, false) means the server does not serve the attribute: the
	//     read answers UNSUPPORTED_ATTRIBUTE (the dispatcher synthesises
	//     the global attributes only), so such an attribute must not be
	//     listed by [ClusterAttributeLister]. An attribute the server
	//     lists always answers ok.
	//
	// The value's Go type is the attribute's: bool; the unsigned or
	// signed integer of the attribute's width (uint8 … uint64,
	// int8 … int64) for integers, enums and bitmaps — FeatureMap is a
	// uint32 and ClusterRevision a uint16; float32 or float64; string
	// for a character string; []byte for an octet string; and for a
	// struct or a list a value with the method
	// EncodeTLV(*tlv.Encoder, tlv.Tag), as the generated types of
	// cluster/spec have. A value of another type is encoded as null.
	//
	// An EncodeTLV runs once for each report that carries the value, on an
	// encoder of its own (the bridge also runs it, the same way, when it
	// compares a value for change or logs one), so it may run more than
	// once for one value: it must be deterministic and free of side
	// effects. It writes exactly one element under the tag it is handed,
	// and it does not keep the *tlv.Encoder past its return: the encoder
	// may be reset and reused for the next value (tlv.Encoder.Reset), so a
	// write on a kept encoder lands in another value. One that
	// panics, leaves a container open, writes no element or more than
	// one, or tags a container's members against the container's rule — a
	// Structure's members carry a context or profile tag, an Array's are
	// anonymous — answers FAILURE (an AttributeStatusIB) for its own
	// path, logged at ERROR; the rest of the read, the priming report or the
	// subscription's report goes out, and the subscription stays.
	//
	// It takes no context on purpose: a read answers from memory —
	// the value the server holds or its source last observed — and
	// does not wait on a backend, so there is nothing to cancel. A
	// wildcard read or a subscription report calls it for every
	// attribute of every endpoint, on the request's goroutine. A read
	// that depends on who asks implements [FabricScopedReader], whose
	// MatterReadFiltered carries the request's context.
	MatterRead(attrID datatype.AttributeID) (value any, ok bool)

	// MatterWrite applies an attribute write. The bridge has already
	// decoded the TLV; `value` carries the cluster-native type.
	//
	// A write of a fabric-scoped list — an attribute the schema or the
	// server's [FabricScopeDeclarer] scopes — comes from a request with
	// an accessing fabric; one without is refused before the server is
	// called. The value the server receives is that fabric's entries
	// alone, each with its FabricIndex field set to the accessing fabric
	// by the dispatcher (the Go field named FabricIndex, of type uint8 or
	// *uint8, of a struct entry or a pointer to one — the name every
	// generated struct gives field 254; an entry type without such a field
	// is handed on as written), whatever the request wrote (for an append: the
	// fabric's current entries and the new one). It replaces that
	// fabric's entries; the other fabrics' entries are not in the value
	// and stay as the server holds them. The accessing fabric is also in
	// ctx ([AccessingFabric]).
	//
	// The southbound urgency is not a parameter: every write reaching
	// a cluster server comes from a controller acting on a user's
	// behalf, so implementations queue it at one fixed priority rather
	// than negotiating one per call.
	MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error

	// MatterInvoke dispatches a cluster command. `fields` is the
	// cluster-native struct (or nil for parameterless commands) for
	// the request payload; `response` is the cluster-native struct
	// for the response, or nil for status-only commands.
	//
	// The response is encoded for the answer once, on an encoder of its
	// own (a response checked against a hand-written form is written once
	// more for the check, in the same isolation), so its encoder must be
	// deterministic and free of side effects: one whose encoder panics,
	// leaves a container open, writes other than one element or tags a
	// container's members against the container's rule — a Structure's
	// members carry a context or profile tag, an Array's are anonymous —
	// answers FAILURE (a CommandStatusIB on the request's path) for that
	// command, logged at ERROR, the other commands of the
	// invoke unaffected. The command has run by then, and nothing undoes
	// what it did: a controller that retries runs it again.
	MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (response any, err error)

	// MatterReportable lists the attributes whose change the server
	// reports to subscribers itself (through the bridge's change
	// notification) when the host's value changes. Every attribute in
	// it is one [ClusterAttributeLister] lists. Empty slice = none.
	MatterReportable() []datatype.AttributeID
}

// StatefulServer is implemented by a cluster server that an endpoint
// materialises and that holds state of its own between reads —
// SoilMeasurement's last reading inside its limits is the case. The
// endpoint materialises its measurement and battery servers on every
// endpoint.ClusterServers call; a server that implements StatefulServer
// is built once and kept instead: the endpoint hands out the same
// instance on every later call, and across every endpoint
// Assembler.Assemble, for as long as the endpoint stays in the topology
// and its materialisation source is the same value. A removed endpoint
// drops it with the rest of its state; a new source (a different value
// under the same endpoint.SourceKey) gets a new instance, because the
// kept one reads the source it was built on (R2-C2-store-1453,
// decisions 526 and 540).
//
// Only the servers a measurement kind's materialiser builds are kept: an
// [EndpointSource]'s own servers are the source's to keep. A
// host-registered measurement kind opts in by implementing the method on
// the servers its materialiser returns.
type StatefulServer interface {
	ClusterServer
	// MatterKeepInstance marks the server as kept across
	// materialisations; it is never called.
	MatterKeepInstance()
}

// FabricScopedReader is the optional capability a [ClusterServer]
// can implement when one or more of its attributes are fabric-sensitive
// (Matter §7.5.2 — fabric-scoped fields). When a cluster server
// implements this interface the endpoint dispatcher calls
// MatterReadFiltered instead of MatterRead so that the FabricFiltered
// flag + the requesting FabricIndex (both carried by the request's
// context, read with [AccessingFabric]) can be honoured.
//
// Mirrors matter.js's OnlineContext.forFabricFilteredRead pattern in
// packages/protocol/src/interaction/InteractionServer.ts:startReadInteraction
// — the context carries the filter rather than propagating via a
// separate call-stack argument.
//
// The dispatcher scopes every fabric-scoped attribute of the model,
// whatever the server returns: on a request it filters a fabric-scoped
// list's entries and withholds another fabric's fabric-sensitive fields
// ([FabricScope]; for a cluster outside the model, [FabricScopeDeclarer]).
// A server returns every fabric's entries whole from MatterRead and from an
// unfiltered MatterReadFiltered, and the accessing fabric's entries alone
// from a filtered one; the dispatcher's scope applies on top of either.
// A list-append write of a fabric-scoped list appends to the accessing
// fabric's entries, and the dispatcher reads them with a filtered
// MatterReadFiltered: for an entry that encodes itself (an
// EncodeTLV(*tlv.Encoder, tlv.Tag) method, as every generated struct has)
// it keeps the entries whose FabricIndex names that fabric whatever the
// read returns; an entry that does not encode itself is taken as the
// filtered read returns it, and without a FabricScopedReader such an
// append answers FAILURE. FabricScopedReader is also for a value that
// depends on the reader in another way than that projection.
type FabricScopedReader interface {
	// MatterReadFiltered resolves an attribute value with awareness of
	// the FabricFiltered flag. ctx carries the filter, which
	// [AccessingFabric] reads; when filtered is true,
	// implementations return only the entries that belong to
	// fabricIndex — none for fabricIndex 0 — and when it is false every
	// fabric's entries.
	//
	// (nil, false) hands the attribute to MatterRead — except on an
	// Interaction Model request for an attribute whose access is
	// fabric-scoped ("F" or "S" in the cluster's schema): MatterRead has
	// no request behind it, so the dispatcher never lets it stand in for
	// one. There (nil, false) means the scoped read failed, and the
	// request answers FAILURE, or UNSUPPORTED_ATTRIBUTE for an attribute
	// the server's [ClusterAttributeLister] does not list.
	MatterReadFiltered(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool)
}

// ClusterAttributeLister is the optional capability a
// [ClusterServer] can implement to advertise its full
// attribute set. Used by the IM dispatcher to expand wildcard
// reads (Matter §8.4.3.1) — a Read with `HasAttribute=false` then
// returns one ReadResult per advertised attribute instead of just
// the two universal globals (FeatureMap + ClusterRevision).
//
// The returned list MUST contain every attribute the cluster
// surfaces via MatterRead, but MUST NOT contain the universal
// globals — the dispatcher always merges those in. Order matters
// for AttributeList (§10.4.1.4) responses; sort by attribute ID.
type ClusterAttributeLister interface {
	MatterAttributes() []datatype.AttributeID
}

// ClusterCommandLister is the optional capability a
// [ClusterServer] can implement to advertise the cluster's
// command surface. The IM dispatcher consults it to synthesise the
// global `AcceptedCommandList` (0xFFF9) and `GeneratedCommandList`
// (0xFFF8) attributes per Matter Core Spec §7.13.2.{2,3}. Apple Home's
// HAP service rebuild reads both lists to wire HomeKit characteristics
// to the cluster commands; clusters that don't implement this
// interface fall back to empty lists, which is spec-compliant for
// command-less clusters (e.g. measurement, BasicInformation).
type ClusterCommandLister interface {
	// MatterAcceptedCommands returns the cluster command IDs the
	// server handles via MatterInvoke. Order is irrelevant for the
	// wire protocol but stable ordering helps deterministic snapshots.
	MatterAcceptedCommands() []datatype.CommandID
	// MatterGeneratedCommands returns the cluster command IDs the
	// server may emit as InvokeResponse payloads (typically the
	// "Response" suffix variant of an Accepted command — e.g.
	// `ArmFailSafeResponse` for `ArmFailSafe`).
	MatterGeneratedCommands() []datatype.CommandID
}

// ClusterDataVersion is the optional capability a
// [ClusterServer] can implement to expose its current DataVersion.
// The IM read layer reads it once per cluster per request and stamps it
// on every AttributeDataIB returned for that cluster. Without this
// capability the endpoint keeps the cluster's version: every (endpoint,
// cluster) has one, which the stack advances on every change it sees — a
// write that changed a value ([ChangeReportingWriter]), a change the
// server reports, a command that moved an attribute.
// A server of the root or the Aggregator that implements it advances its
// own; a bridged endpoint's servers are versioned by the endpoint always.
//
// Mirrors matter.js packages/protocol/src/interaction/InteractionServer.ts
// startReadInteraction DataVersion stamping on AttributeReportPayload.
type ClusterDataVersion interface {
	// MatterDataVersion returns the current per-cluster monotonic counter.
	// Every value is a version, 0 included: a DataVersionFilter and a
	// write's DataVersion are compared with it whatever it is (review II,
	// decision 46). [DataVersionTracker] wraps past 0xFFFFFFFF to 0.
	MatterDataVersion() datatype.DataVersion
}

// ChangeReportingWriter is the optional capability a [ClusterServer]
// implements to say whether a controller's write changed anything. The
// endpoint dispatcher calls MatterWriteChanged instead of MatterWrite
// when a server implements it: a successful write that changed nothing
// advances no DataVersion and is reported to no subscriber, as matter.js
// advances a datasource's version only for a commit that changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1456-1457 at
// db021da0), tells no one of a commit that changed none (postCommit,
// :1287-1289) and holds an equal value as no change (:1479, oldval ===
// newval or isDeepEqual). A server without it is taken to have changed
// something with every successful write: its cluster's version advances
// and the written attribute is reported.
//
// "Unchanged" means this write stored nothing: the written value, in its
// stored form, equalled the one the server holds, so the server kept what
// it held and the host heard nothing of it — no setter of a state the
// host holds and no write port (a Sink) the host is told writes through
// was called. A write that stored, or one the server cannot tell, answers
// changed: an over-report costs a version and a report, a missed change a
// subscriber's view of the attribute. The verdict is the write's own: the
// read of the held value, the comparison and the store are one step under
// whatever serialises the server's writes, or the comparison comes first
// and an equal value is not stored, so a change another writer makes
// around the write — a host's Set, a second controller, a timer — is
// never undone by a write that answers unchanged, and a write that stored
// is never judged by what a host's state reads afterwards. A server with
// its own [ClusterDataVersion] advances that version exactly when it
// answers changed.
//
// A type that embeds a server implementing this and declares its own
// MatterWrite declares its own MatterWriteChanged as well: the promoted
// method would apply the write without the type's MatterWrite.
//
// The verdict is one for the cluster and is recorded under the written
// attribute; a server whose write moves another attribute names what it
// changed with [ChangeNamingWriter], which the dispatcher prefers.
type ChangeReportingWriter interface {
	// MatterWriteChanged applies the write as MatterWrite does and
	// reports whether it changed any attribute of the cluster — the
	// written one or another the write moves with it (FanMode moves
	// PercentSetting). A list written as the list the server holds is no
	// change; an appended element always is. changed is ignored with a
	// non-nil err: a refused write has changed nothing.
	MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (changed bool, err error)
}

// ClusterEventLister is the optional capability a
// [ClusterServer] can implement to advertise the cluster's
// event surface. The dispatcher consults it to synthesise the global
// `EventList` (0xFFFA) attribute per Matter Core Spec §7.13.2.5, and to
// decide which event paths exist on the cluster: a path that names an
// event the server does not list, and a path that names no event on a
// server that lists none, is UNSUPPORTED_EVENT. Clusters that don't
// implement this interface report an empty EventList and have no event
// path, which is spec-compliant for clusters that emit no events.
//
// The list gates existence only. An event a server emits through its
// [EventEmitter] is recorded and reported as emitted, so a server emits
// only events it lists — as the generated servers do (cluster/spec
// Server.Emit refuses an event outside EventList). matter.js gives a
// behavior an event that records and reports only for the cluster's
// conformant events it supports, so nothing else reaches a subscriber
// there
// (packages/node/src/behavior/internal/ClusterDerivation.ts:215-241 at
// db91886c, createDerivedEvents).
type ClusterEventLister interface {
	// MatterEvents returns the cluster event IDs the server may
	// surface via subscribed event reports.
	MatterEvents() []datatype.EventID
}

// The Matter privileges (Matter §9.10.4.4) the privilege capabilities
// below return.
const (
	// PrivilegeView reads (1).
	PrivilegeView = 1
	// PrivilegeOperate writes and invokes what an operator may (3).
	PrivilegeOperate = 3
	// PrivilegeManage writes and invokes what configures the device (4).
	PrivilegeManage = 4
	// PrivilegeAdminister administers the node (5).
	PrivilegeAdminister = 5
)

// ClusterAttributeReadPrivilege is the optional capability a
// [ClusterServer] can implement when one or more of its attributes
// require a read privilege higher than View (1). The IM read layer
// calls MinReadPrivilege for the attribute ID before calling Read; if
// the method returns a value > 1 the ACLChecker is consulted with that
// higher privilege, resulting in UnsupportedAccess (0x7e) for
// insufficiently privileged sessions. The dispatcher takes the data
// model's read privilege of the attribute as the floor (its
// MinReadPrivilege); a server's answer can only raise it, never lower it.
//
// Example: AccessControl (0x001F) attributes ACL (0x0000) and Extension
// (0x0001) require Administer (5) per Matter §9.10.5.3. The data model
// states it for both: matter.js
// packages/model/src/standard/elements/access-control.element.ts:31, :35
// at db021da0 (`access: "RW F A"`), and connectedhomeip carries it as
// attribute metadata, Administer for read and write
// (zzz_generated/app-common/clusters/AccessControl/Metadata.h:25-27,
// :30-32 at 6170af84; review II, R2-P6-doc-2901).
type ClusterAttributeReadPrivilege interface {
	// MinReadPrivilege returns the minimum Matter privilege level
	// required to read the given attribute. Return 1 (View) when the
	// attribute has no elevated requirement (which is the common case
	// and matches the default read behaviour). The privilege constants
	// mirror Matter §9.10.4.4: [PrivilegeView] (1), [PrivilegeOperate]
	// (3), [PrivilegeManage] (4), [PrivilegeAdminister] (5).
	MinReadPrivilege(attrID datatype.AttributeID) uint8
}

// ClusterAttributeWritePrivilege is the optional capability a
// [ClusterServer] can implement when one or more of its writable
// attributes require a write privilege higher than the Operate (3)
// default. The IM write layer calls MinWritePrivilege for the attribute
// ID before dispatching the write; the ACLChecker is consulted with the
// returned privilege, resulting in UnsupportedAccess (0x7e) for
// insufficiently privileged sessions. The dispatcher takes the data
// model's write privilege of the attribute as the floor; a server's
// answer can only raise it, never lower it.
//
// Example: AccessControl (0x001F) attributes ACL (0x0000) and Extension
// (0x0001) require Administer (5) per Matter §9.10.5.3 (access "RW … A");
// BasicInformation (0x0028) NodeLabel/Location require Manage (4) per
// access "RW VM". Mirrors matter.js
// packages/model/src/standard/elements/*.element.ts writeAccess bits.
type ClusterAttributeWritePrivilege interface {
	// MinWritePrivilege returns the minimum Matter privilege level
	// required to write the given attribute. Return 3 (Operate) when the
	// attribute has no elevated requirement (the common case, matching
	// the default write behaviour). Constants mirror Matter §9.10.4.4:
	// [PrivilegeView] (1), [PrivilegeOperate] (3), [PrivilegeManage] (4),
	// [PrivilegeAdminister] (5).
	MinWritePrivilege(attrID datatype.AttributeID) uint8
}

// ClusterCommandInvokePrivilege is the optional capability a
// [ClusterServer] can implement when one or more of its commands
// require an invoke privilege higher than the Operate (3) default. The
// IM invoke layer calls MinInvokePrivilege for the command ID before
// dispatching; the ACLChecker is consulted with the returned privilege,
// resulting in UnsupportedAccess (0x7e) for insufficiently privileged
// sessions. The dispatcher takes the data model's invoke privilege of
// the command as the floor; a server's answer can only raise it, never
// lower it.
//
// Example: OperationalCredentials (0x003E) commands (AddNOC, UpdateNOC,
// RemoveFabric, …) and AdministratorCommissioning (0x003C)
// OpenCommissioningWindow require Administer (5) per Matter §11.18 /
// §11.19 (access "A"). Mirrors matter.js
// packages/model/src/standard/elements/*.element.ts invokeAccess bits.
type ClusterCommandInvokePrivilege interface {
	// MinInvokePrivilege returns the minimum Matter privilege level
	// required to invoke the given command. Return 3 (Operate) when the
	// command has no elevated requirement (the common case, matching the
	// default invoke behaviour). Constants mirror Matter §9.10.4.4:
	// [PrivilegeView] (1), [PrivilegeOperate] (3), [PrivilegeManage] (4),
	// [PrivilegeAdminister] (5).
	MinInvokePrivilege(cmdID datatype.CommandID) uint8
}

// TimedCommander is the optional capability a [ClusterServer] implements
// to answer, from its own model, whether a request command needs a timed
// interaction (the "T" access quality). The IM invoke layer asks the
// resolved server before it falls back to the module's generated table
// (schema.IsTimedInvoke); a command it reports true for, invoked outside a
// timed interaction, answers NEEDS_TIMED_INTERACTION. Mirrors matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:292-295 at
// db021da0 (`limits.timed && !this.session.timed`), which reads the flag from the
// command's model for every cluster.
type TimedCommander interface {
	// IsTimedCommand reports whether the request command cmdID may only be
	// invoked inside a timed interaction.
	IsTimedCommand(cmdID datatype.CommandID) bool
}

// MeasurementClass classifies a host sensor — a scalar or a boolean
// measurement, observed or calculated — by the Matter cluster that
// serves it, without matching names at publish time. The host computes
// it once when it builds the source; the bridge consumes it.
//
// The set is open: the constants below are the kinds this library
// ships with, and [RegisterMeasurementKind] adds host-defined ones
// that the same lookups answer for. The type stays a plain integer
// because hosts compare and store class values.
type MeasurementClass int

// MeasurementClass values. Each constant corresponds to the
// Matter cluster the DP projects to. [MeasurementNone] opts the
// DP out of the Matter surface entirely (used for opaque-string
// sensors, weather data without a Matter cluster, etc.).
//
// The numeric values are part of the contract — hosts persist them —
// so a new built-in is appended, never inserted, and
// [RegisterMeasurementKind] hands out values above the whole block.
const (
	MeasurementNone            MeasurementClass = iota
	MeasurementTemperature                      // 0x0402 TemperatureMeasurement
	MeasurementHumidity                         // 0x0405 RelativeHumidityMeasurement
	MeasurementIlluminance                      // 0x0400 IlluminanceMeasurement
	MeasurementPressure                         // 0x0403 PressureMeasurement
	MeasurementCO2                              // 0x040D CarbonDioxideConcentrationMeasurement
	MeasurementPM25                             // 0x042A PM2_5ConcentrationMeasurement
	MeasurementPM10                             // 0x042D PM10ConcentrationMeasurement
	MeasurementOccupancy                        // 0x0406 OccupancySensing
	MeasurementContact                          // 0x0045 BooleanState (ContactSensor endpoint)
	MeasurementLeak                             // 0x0045 BooleanState (ContactSensor endpoint; see MeasurementClassDeviceType)
	MeasurementBattery                          // 0x002F PowerSource
	MeasurementPower                            // 0x0090 ElectricalPowerMeasurement
	MeasurementEnergy                           // 0x0091 ElectricalEnergyMeasurement
	MeasurementMomentarySwitch                  // 0x003B Switch (Generic Switch endpoint)
	MeasurementElectrical                       // 0x0090 + 0x0091 + 0x009C (ElectricalSensor endpoint)
	MeasurementFlow                             // 0x0404 FlowMeasurement (FlowSensor endpoint)
	MeasurementCO                               // 0x040C CarbonMonoxideConcentrationMeasurement
	MeasurementNO2                              // 0x0413 NitrogenDioxideConcentrationMeasurement
	MeasurementOzone                            // 0x0415 OzoneConcentrationMeasurement
	MeasurementFormaldehyde                     // 0x042B FormaldehydeConcentrationMeasurement
	MeasurementPM1                              // 0x042C Pm1ConcentrationMeasurement
	MeasurementTVOC                             // 0x042E TotalVolatileOrganicCompoundsConcentrationMeasurement
	MeasurementRadon                            // 0x042F RadonConcentrationMeasurement
	MeasurementSoilMoisture                     // 0x0430 SoilMeasurement (SoilSensor endpoint)
)

// measurementClassBuiltinEnd is one past the last built-in class, and
// the first class [RegisterMeasurementKind] hands out. Keeping the two
// ranges apart is what lets the constants above keep their numeric
// values while the set stays open.
const measurementClassBuiltinEnd = MeasurementSoilMoisture + 1

// MeasurementMaterializer builds the cluster server(s) that carry one
// source's readings for a measurement kind — the same job the library's
// own constructors do for the built-in classes.
//
// src is the source the endpoint was assembled from. It is untyped
// because each kind decides for itself which read surface it needs: the
// built-ins assert [FloatMeasurementSource], [BoolMeasurementSource] or
// a consolidated readings group, and a host kind asserts whatever its
// own model exposes. Returning nil is the honest answer for a src that
// is not the shape this kind reads; the assembler then mounts nothing
// for it rather than advertising an unreadable cluster.
//
// mc carries what the kind needs beyond the source — today the id of
// the endpoint the servers are being mounted on. A kind that does not
// care ignores it; the two built-in shapes that do are described on
// [MeasurementContext].
type MeasurementMaterializer func(src any, mc MeasurementContext) []ClusterServer

// MeasurementContext carries what a materialiser needs beyond the
// source. Today that is the endpoint id, and the two built-in kinds
// that need it need it at different moments: GenericSwitch captures it
// at construction, because its press events address a Matter path, and
// PowerSource takes it post-construction, because EndpointList
// (Matter §11.7.6.20) must name the endpoint the power source feeds.
// Both moments are available to a host kind, because the materialiser
// owns the construction.
//
// It is a struct rather than a bare uint16 on purpose: this is what a
// host binds to. A second thing a materialiser needs is then a new
// field, source-compatible with every materialiser already written
// against this type — where a second parameter would break all of them.
type MeasurementContext struct {
	// EndpointID is the id of the endpoint the returned cluster servers
	// are mounted on. It is the same value the assembler stamps onto
	// the endpoint-aware library clusters, so a server built here
	// addresses events to the endpoint it actually lives on.
	EndpointID datatype.EndpointNumber
}

// MeasurementKind describes what one measurement class materialises as.
// It carries exactly the two answers the bridge and the eligibility
// classifier ask of every class, the function that turns a source into
// the cluster surface behind those answers, and a name to render it by.
//
// Zero is a meaningful answer for both ids: DeviceType 0 means the kind
// has no standalone device type and rides on a host endpoint instead
// (the way PowerSource rides on the endpoint of the device it powers),
// and ClusterID 0 means it projects to no cluster at all, which the
// eligibility classifier reads as Unmappable.
type MeasurementKind struct {
	// Name is the operator-facing label for the kind. It is not an
	// identifier: the registry neither indexes nor deduplicates by it.
	Name string
	// DeviceType is the standalone Matter Device Type ID that wraps the
	// kind when it is materialised as its own sensor endpoint, or 0
	// when it has no standalone counterpart.
	DeviceType datatype.DeviceTypeID
	// ClusterID is the Matter cluster the kind projects to, or 0 when
	// it projects to none. A kind that mounts several clusters names
	// the headline one here, so a verdict has a single id to report.
	ClusterID datatype.ClusterID
	// Materialize builds the cluster surface this kind advertises.
	// [RegisterMeasurementKind] refuses a kind without one: a class the
	// registry can name but not build is reported as exposable by the
	// eligibility classifier and then quietly yields no endpoint, which
	// is a worse failure than never having been registerable at all.
	Materialize MeasurementMaterializer
}

// The measurement-kind registry. Seeded with the built-ins so that a
// lookup has one path for both halves of the open set, and guarded
// because registration may happen from several host init functions
// whose order nobody controls.
var (
	// measurementKindsMu guards measurementKinds and nextMeasurementClass.
	measurementKindsMu   sync.RWMutex
	measurementKinds     = builtinMeasurementKinds()
	nextMeasurementClass = measurementClassBuiltinEnd
)

// RegisterMeasurementKind adds a host-defined measurement kind and
// returns the [MeasurementClass] that stands for it. The class is
// allocated above the built-in range, so it can never collide with one
// of the constants above, and [MeasurementKindFor],
// [MeasurementClassDeviceType] and [MeasurementClassClusterID] answer
// for it from the moment this returns.
//
// Every call mints a new class, including one whose descriptor equals
// an already-registered one: the class is the identity, the descriptor
// only what that class answers with. Registering the same kind twice
// therefore yields two distinct classes that answer alike — not a
// shared class, not an error — so a host keeps the value it got back
// rather than re-deriving it from the descriptor.
//
// Registration is start-up-time state: the intended caller is a host's
// wiring, before the bridge serves its first read. Registering while
// the bridge runs is safe as far as the registry goes — this function
// and every lookup may be called concurrently — but a class that
// appears after materialisation reaches no endpoint, because
// materialisation has already run.
//
// A kind whose Materialize is nil panics rather than returning a class.
// The registry's answers are operator-facing — the eligibility
// classifier turns a registered kind into "this source is exposable" —
// so a kind that cannot build its clusters would advertise an exposure
// the bridge silently fails to deliver. That is a wiring mistake with a
// single call site, decidable the moment the host makes the call, which
// is the same category this module already panics for (tlv/encode.go's
// unsupported width, mdns/rotating_id.go's short unique id); an error
// return would let start-up continue with a registry that lies.
func RegisterMeasurementKind(kind MeasurementKind) MeasurementClass {
	if kind.Materialize == nil {
		panic("contract: RegisterMeasurementKind: kind " + kind.Name + " has no Materialize; a kind the registry can name but not build advertises an exposure the bridge cannot deliver")
	}
	measurementKindsMu.Lock()
	defer measurementKindsMu.Unlock()
	class := nextMeasurementClass
	nextMeasurementClass++
	measurementKinds[class] = kind
	return class
}

// MeasurementKindFor returns the descriptor registered for a class.
// ok is false for a class that is neither a built-in nor the result of
// a [RegisterMeasurementKind] call; callers that only want one of the
// ids read that as "no Matter projection" and use zero.
func MeasurementKindFor(class MeasurementClass) (kind MeasurementKind, ok bool) {
	measurementKindsMu.RLock()
	defer measurementKindsMu.RUnlock()
	kind, ok = measurementKinds[class]
	return kind, ok
}

// MeasurementMaterializerFor returns the materialiser a host registered
// for its class ([RegisterMeasurementKind]). ok is false for an
// unregistered class and for every built-in class: the built-ins'
// clusters are built by cluster/measurement (FromMeasurementClass),
// which owns their constructors — this package names no server type, so
// the boundary stays the standard library's alone (W5-api-12).
func MeasurementMaterializerFor(class MeasurementClass) (m MeasurementMaterializer, ok bool) {
	kind, found := MeasurementKindFor(class)
	if !found || kind.Materialize == nil {
		return nil, false
	}
	return kind.Materialize, true
}

// builtinMeasurementKinds is the library's own half of the registry:
// one entry per constant above, each reproducing the answer that class
// has always given.
func builtinMeasurementKinds() map[MeasurementClass]MeasurementKind {
	return map[MeasurementClass]MeasurementKind{
		// None opts the DP out entirely, so both ids stay zero and the
		// eligibility classifier stops before it ever asks.
		MeasurementNone:        {Name: "None"},
		MeasurementTemperature: {Name: "Temperature", DeviceType: 0x0302, ClusterID: 0x0402},
		MeasurementHumidity:    {Name: "Humidity", DeviceType: 0x0307, ClusterID: 0x0405},
		MeasurementIlluminance: {Name: "Illuminance", DeviceType: 0x0106, ClusterID: 0x0400},
		MeasurementPressure:    {Name: "Pressure", DeviceType: 0x0305, ClusterID: 0x0403},
		// The three concentration kinds share the AirQualitySensor
		// device type (0x002C) and differ only in their cluster.
		MeasurementCO2:       {Name: "Carbon Dioxide", DeviceType: 0x002C, ClusterID: 0x040D},
		MeasurementPM25:      {Name: "PM2.5", DeviceType: 0x002C, ClusterID: 0x042A},
		MeasurementPM10:      {Name: "PM10", DeviceType: 0x002C, ClusterID: 0x042D},
		MeasurementOccupancy: {Name: "Occupancy", DeviceType: 0x0107, ClusterID: 0x0406},
		MeasurementContact:   {Name: "Contact", DeviceType: 0x0015, ClusterID: 0x0045},
		// Leak deliberately materialises as ContactSensor (0x0015)
		// instead of the dedicated WaterLeakDetector (0x0043, a
		// Matter-1.3-introduced detector type; matter.js
		// packages/model/src/standard/elements/water-leak-detector.element.ts).
		// Ecosystem ceiling: Amazon Alexa's bridge support predates the
		// detector device types, and a single endpoint advertising
		// 0x0043 renders the whole bridged node unresponsive there.
		// Wire shape mirrors matter.js
		// packages/model/src/standard/elements/contact-sensor.element.ts
		// (device type 0x15, mandatory BooleanState 0x45 server).
		// Polarity is non-inverted alarm semantics: the model's boolean
		// passes through verbatim, so a detected leak reports
		// StateValue=true (which ContactSensor renders as
		// "closed/contact" per cluster §1.7.5.1, matter.js
		// packages/model/src/standard/resources/boolean-state.resource.ts)
		// and dry reports StateValue=false ("open/no contact").
		// Divergence from matter.js device-type selection is recorded
		// in notes/parity/by_design.md.
		MeasurementLeak: {Name: "Leak", DeviceType: 0x0015, ClusterID: 0x0045},
		// Battery, Power and Energy have no standalone device type:
		// PowerSource rides on the bridged endpoint of the device it
		// powers, which BridgedNode (0x0013) specifies for it, and the
		// per-parameter Power / Energy kinds are folded into an
		// ElectricalGroup before an endpoint is built.
		MeasurementBattery:         {Name: "Battery", ClusterID: 0x002F},
		MeasurementPower:           {Name: "Power", ClusterID: 0x0090},
		MeasurementEnergy:          {Name: "Energy", ClusterID: 0x0091},
		MeasurementMomentarySwitch: {Name: "Momentary Switch", DeviceType: 0x000F, ClusterID: 0x003B},
		// The Device Library's carrier for ElectricalPowerMeasurement +
		// ElectricalEnergyMeasurement, with PowerTopology mandatory
		// alongside them (matter.js electrical-sensor.element.ts). The
		// group mounts three clusters; ClusterID names the headline one
		// so a verdict has a single id to report, and the full set is
		// built by measurement.FromMeasurementClass.
		MeasurementElectrical: {Name: "Electrical", DeviceType: 0x0510, ClusterID: 0x0090},
		// FlowSensor (0x0306) mandates Identify plus FlowMeasurement
		// (0x0404) and nothing else (matter.js flow-sensor.element.ts).
		MeasurementFlow: {Name: "Flow", DeviceType: 0x0306, ClusterID: 0x0404},
		// The seven further concentration kinds share AirQualitySensor
		// (0x002C) with CO2 / PM2.5 / PM10 and differ only in their
		// cluster; the ids are the generated definitions'
		// (cluster/spec/<name>, from parity/schema.json).
		MeasurementCO:           {Name: "Carbon Monoxide", DeviceType: 0x002C, ClusterID: 0x040C},
		MeasurementNO2:          {Name: "Nitrogen Dioxide", DeviceType: 0x002C, ClusterID: 0x0413},
		MeasurementOzone:        {Name: "Ozone", DeviceType: 0x002C, ClusterID: 0x0415},
		MeasurementFormaldehyde: {Name: "Formaldehyde", DeviceType: 0x002C, ClusterID: 0x042B},
		MeasurementPM1:          {Name: "PM1", DeviceType: 0x002C, ClusterID: 0x042C},
		MeasurementTVOC:         {Name: "Total Volatile Organic Compounds", DeviceType: 0x002C, ClusterID: 0x042E},
		MeasurementRadon:        {Name: "Radon", DeviceType: 0x002C, ClusterID: 0x042F},
		// SoilSensor (0x0045) mandates Identify plus SoilMeasurement
		// (0x0430); the ids are schema/devicetypes.go's and the generated
		// definition's (cluster/spec/soilmeasurement). The source must
		// also carry the fixed measurement limits, which
		// measurement.SoilMoistureSource names.
		MeasurementSoilMoisture: {Name: "Soil Moisture", DeviceType: 0x0045, ClusterID: 0x0430},
	}
}

// ElectricalReadings is the typed read surface of a consolidated
// electrical measurement group. A host device may report power, voltage,
// current, frequency and an energy counter as separate values, while Matter
// groups the first four into ElectricalPowerMeasurement (0x0090) attributes
// and the fifth into ElectricalEnergyMeasurement (0x0091) — both on one
// ElectricalSensor endpoint. Implemented by the host's electrical
// meter.
//
// Every accessor returns (value, false) when the device does not report that
// parameter, which the cluster layer renders as a Matter null rather than as
// an unsupported attribute: the attribute is specified for the cluster, the
// reading simply is not there.
//
// Units are the ones the host reports, converted at the cluster boundary:
// watts, volts, milliamperes, hertz, watt-hours.
type ElectricalReadings interface {
	ActivePower() (value float64, observed bool)
	Voltage() (value float64, observed bool)
	Current() (value float64, observed bool)
	Frequency() (value float64, observed bool)
	Energy() (value float64, observed bool)

	// HasEnergy reports whether the source carries an energy counter at all.
	// The cluster layer decides the endpoint's ServerList from this, never
	// from Energy()'s observed flag: a Matter endpoint's cluster set is
	// quasi-static, so a cluster gated on a not-yet-reported value would
	// appear mid-session after controllers cached the list.
	HasEnergy() bool
}

// ElectricalCurrentSource is the optional capability of an
// [ElectricalReadings], or of the [FloatMeasurementSource] of a power
// reading, that states the kind of current the meter measures: the
// ElectricalPowerMeasurement cluster's PowerMode and its
// alternating-current or direct-current feature. A source without it is an
// alternating-current meter ([WiredCurrentAC], the zero value). The kind
// is part of the endpoint's surface: a host that changes it reassembles.
type ElectricalCurrentSource interface {
	MatterElectricalCurrent() WiredCurrent
}

// MeasurementSource is implemented by Generic / Calculated DPs
// that project to a single Matter measurement cluster. The endpoint
// assembler uses this to decide whether to build a standalone sensor
// endpoint or attach an extra cluster to an existing host endpoint.
type MeasurementSource interface {
	// MatterMeasurementClass keeps the Matter prefix the package name
	// already carries on the type: the method is implemented across the
	// model packages, where the bare name would say nothing about which
	// ecosystem the classification belongs to.
	MatterMeasurementClass() MeasurementClass
}

// FloatMeasurementSource is the typed read surface for scalar
// measurement classes (Temperature, Humidity, Illuminance, Pressure,
// Flow, SoilMoisture and the ten concentration classes). Implemented by
// a host's scalar sensor, observed or calculated.
//
// MatterFloatValue returns the current observed value in the model's
// native unit (°C for temperature, % RH for humidity, lux for
// illuminance, hPa for pressure, ppm for CO2, CO, NO2, ozone,
// formaldehyde and TVOC, µg/m³ for particulates (PM1, PM2.5, PM10),
// Bq/m³ for radon, m³/h for flow, % for soil moisture).
// `observed` is false when no measurement has been received yet — the
// bridge maps that to a Matter-spec NULL response (e.g. -32768 sentinel
// for nullable int16 attributes).
//
// Unit conversion to the Matter wire scale is done by the cluster
// server, not the model — the model's unit is the canonical one.
type FloatMeasurementSource interface {
	MeasurementSource
	MatterFloatValue() (value float64, observed bool)
}

// BoolMeasurementSource is the typed read surface for boolean
// measurement classes (Contact, Leak, Occupancy). Implemented by a
// host's binary sensor.
//
// MatterBoolValue returns the current observed boolean state.
// `observed` is false until the first event arrives.
//
// Polarity: per Matter spec, BooleanState.StateValue=true means
// "active" / "alarm" / "contact closed" depending on endpoint type;
// OccupancySensing.Occupancy bit 0 means "occupied". The classifier
// on the host side chose the parameter set so
// the boolean polarity matches Matter's expectation; cluster servers
// therefore pass the value through verbatim.
type BoolMeasurementSource interface {
	MeasurementSource
	MatterBoolValue() (value, observed bool)
}

// OccupancyDetector is a sensing technology of an occupancy sensor, one
// bit per technology; the bits are OccupancySensing's detector-type
// FeatureMap bits 0-7 (Other, PassiveInfrared, Ultrasonic,
// PhysicalContact, ActiveInfrared, Radar, RFSensing, Vision).
type OccupancyDetector uint8

// The occupancy sensing technologies.
const (
	OccupancyDetectorOther OccupancyDetector = 1 << iota
	OccupancyDetectorPassiveInfrared
	OccupancyDetectorUltrasonic
	OccupancyDetectorPhysicalContact
	OccupancyDetectorActiveInfrared
	OccupancyDetectorRadar
	OccupancyDetectorRFSensing
	OccupancyDetectorVision
)

// OccupancySelection is what an occupancy sensor serves of the
// OccupancySensing cluster: the sensing technologies it detects with and
// whether it reports each change as an OccupancyChanged event. The zero
// value is a passive-infrared sensor with the event.
type OccupancySelection struct {
	// Detectors are the sensing technologies; zero is PassiveInfrared.
	Detectors OccupancyDetector
	// NoOccupancyEvent leaves the OccupancyEvent feature clear: no
	// OccupancyChanged event.
	NoOccupancyEvent bool
}

// OccupancySelectionSource is the optional capability of a
// [BoolMeasurementSource] of class [MeasurementOccupancy] that states its
// sensor's [OccupancySelection]. A source without it is the zero
// selection. The selection is part of the endpoint's surface: a host
// that changes it reassembles.
type OccupancySelectionSource interface {
	MatterOccupancySelection() OccupancySelection
}

// WiredCurrent is the kind of current a mains-powered device draws.
type WiredCurrent uint8

// The wired current kinds; the zero value is alternating current.
const (
	WiredCurrentAC WiredCurrent = iota
	WiredCurrentDC
)

// BatteryReplaceability is how a battery-powered device's battery is
// replaced: the PowerSource cluster's BatReplaceability.
type BatteryReplaceability uint8

// The battery replaceabilities; the zero value is a battery the user
// replaces.
const (
	BatteryUserReplaceable BatteryReplaceability = iota
	BatteryNotReplaceable
	BatteryFactoryReplaceable
	// BatteryReplaceabilityUnspecified states that the device does not
	// say.
	BatteryReplaceabilityUnspecified
)

// PowerSourceSelection is what a device's power source serves of the
// PowerSource cluster. The zero value is a battery the user replaces, its
// reading the source's [BoolMeasurementSource] (low battery) or
// [FloatMeasurementSource] (percentage remaining).
type PowerSourceSelection struct {
	// Wired is a mains-powered device: the Wired feature in place of
	// Battery (the cluster serves one of the two), with no battery
	// reading.
	Wired bool
	// WiredCurrent is the current a wired source draws; zero is AC.
	WiredCurrent WiredCurrent
	// BatteryReplaceability is how a battery source's battery is
	// replaced; the zero value is [BatteryUserReplaceable]. A wired source
	// serves no battery attribute and ignores it.
	BatteryReplaceability BatteryReplaceability
}

// PowerSourceSelectionSource is the optional capability of a
// [MeasurementSource] of class [MeasurementBattery] that states its
// [PowerSourceSelection]. A source without it is the zero selection, a
// battery. The selection is part of the endpoint's surface: a host that
// changes it reassembles.
type PowerSourceSelectionSource interface {
	MatterPowerSourceSelection() PowerSourceSelection
}

// ConcentrationLevel is a concentration sensor's graded reading, the
// concentration measurement clusters' LevelValueEnum.
type ConcentrationLevel uint8

// The concentration levels. Medium is served only with
// [ConcentrationSelection.MediumLevel], Critical only with
// [ConcentrationSelection.CriticalLevel].
const (
	ConcentrationLevelUnknown ConcentrationLevel = iota
	ConcentrationLevelLow
	ConcentrationLevelMedium
	ConcentrationLevelHigh
	ConcentrationLevelCritical
)

// AirQualityLevels are the grades an air quality sensor's AirQuality
// cluster serves beyond the mandatory Unknown, Good and Poor, one bit per
// grade; the bits are AirQuality's FeatureMap bits 0-3 (Fair, Moderate,
// VeryPoor, ExtremelyPoor).
type AirQualityLevels uint8

// The optional air quality grades.
const (
	AirQualityFair AirQualityLevels = 1 << iota
	AirQualityModerate
	AirQualityVeryPoor
	AirQualityExtremelyPoor
)

// ConcentrationWindowMax is the longest peak or average window a
// concentration cluster serves, one week in seconds.
const ConcentrationWindowMax = 604800

// ConcentrationSelection is what a concentration sensor serves of its
// concentration measurement cluster beyond the numeric reading, and which
// grades the AirQuality cluster of its endpoint reports. The zero value is
// the numeric reading alone, graded Unknown, Good or Poor.
type ConcentrationSelection struct {
	// Level serves the LevelIndication feature: the graded reading
	// (LevelValue) of the source's [ConcentrationReadings].
	Level bool
	// MediumLevel and CriticalLevel add the Medium and Critical grades;
	// either implies Level.
	MediumLevel, CriticalLevel bool
	// Peak and Average serve the PeakMeasurement and AverageMeasurement
	// features: the peak and average readings of the source's
	// [ConcentrationReadings] over PeakWindow and AverageWindow seconds,
	// at most [ConcentrationWindowMax].
	Peak, Average             bool
	PeakWindow, AverageWindow uint32
	// AirQuality are the optional grades the endpoint's AirQuality
	// cluster grades the reading into.
	AirQuality AirQualityLevels
}

// ConcentrationSelectionSource is the optional capability of a
// [FloatMeasurementSource] of a concentration class ([MeasurementCO2] and
// the nine further ones) that states its sensor's
// [ConcentrationSelection]. A source without it is the zero selection. The
// selection is part of the endpoint's surface: a host that changes it
// reassembles.
type ConcentrationSelectionSource interface {
	MatterConcentrationSelection() ConcentrationSelection
}

// ConcentrationReadings are the readings a [ConcentrationSelection]
// serves beside the numeric one, in the unit of the source's
// MatterFloatValue. A reading not observed is null on the wire; a level
// the selection does not serve reads Unknown.
type ConcentrationReadings struct {
	Level                         ConcentrationLevel
	Peak, Average                 float64
	PeakObserved, AverageObserved bool
}

// ConcentrationReadingsSource is the optional capability of a
// [ConcentrationSelectionSource] that supplies its [ConcentrationReadings].
// A source that selects Level, Peak or Average without it reads Unknown
// and null.
type ConcentrationReadingsSource interface {
	MatterConcentrationReadings() ConcentrationReadings
}

// ChangeNotifier is the push-side complement to the read-side
// FloatMeasurementSource / BoolMeasurementSource pull
// interfaces. Implementations fire `cb` whenever their observable
// Matter value changes; the bridge wires this at endpoint-mount time
// so the Subscribe engine marks the corresponding attribute path
// dirty and the next tick ships a ReportData with the new value.
//
// Mirrors matter.js's reactor-style observation of
// `events.<attr>$Changed` (see matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:480-483 at
// db021da0 for the canonical `reactTo(...measuredValue$Changed, handler)` pattern).
// Without this push path the Subscribe engine emits only empty
// heartbeats and Apple Home shows bridged sensors as "not responding"
// shortly after the initial ReportData expires.
//
// Returns an unsubscribe closure; idempotent — calling it more than
// once is a no-op. The closure is the only safe way to detach the
// callback; do not retain `cb` references elsewhere.
//
// Locking: the bridge registers and unregisters with none of its locks
// held, so an implementation may invoke `cb` synchronously from inside
// OnMatterValueChanged (a replay of the current value), and its
// unsubscribe closure may wait for a `cb` in flight to return. `cb`
// itself may take the bridge's locks; do not call it, or wait for it,
// while holding a lock the bridge's readers of this source need. The
// same holds for [AttributeChangeNotifier] and [AttributeReportNotifier].
//
// A host's notifier does not re-wire from inside its registration or its
// unsubscribe closure (the bridge's Reassemble, AttachSubscriptionManager):
// the second wiring would wait for the first on the same goroutine.
type ChangeNotifier interface {
	OnMatterValueChanged(cb func()) (unsubscribe func())
}

// AttributeChangeNotifier is the optional capability of a [ClusterServer]
// that holds its attribute state itself, as a matter.js behavior does,
// and therefore knows exactly which of its attributes moved. It reports
// every change at once, whoever made it, as the matter.js Datasource
// queues a notification for each committed change
// (packages/node/src/behavior/state/managed/Datasource.ts:1487-1492 at
// db021da0; review II, R2-P6-doc-2906):
// the host's OnChanged is subscribed here. The bridge subscribes to it at
// reassembly for every bridged endpoint — to [AttributeReportNotifier]
// instead when the server implements that — and on a fire it advances
// the endpoint-hosted DataVersion of the server's cluster and marks the
// named attributes — and only those — dirty for every subscription that
// covers them. A controller's write is reported by the write path as
// well; the two mark the same attribute, and a subscription reports it
// once.
//
// Unlike [ChangeNotifier], which a host's source fires and which marks
// every reportable attribute of its cluster dirty, this one names the
// attributes that moved. Mirrors matter.js Datasource onChange, which
// reports the properties that changed.
//
// Each change carries the attributes that moved and where the change came
// from ([Change], [Origin]) — the session matter.js hands every change
// observer with the new and the old value
// (packages/node/src/behavior/state/managed/Datasource.ts:1488-1491);
// a server that cannot tell reports [OriginUnknown]. The ids are the
// listener's own.
//
// Returns an unsubscribe closure; calling it more than once is a no-op.
type AttributeChangeNotifier interface {
	OnAttributeChange(cb func(change Change)) (unsubscribe func())
}

// AttributeReportNotifier is the optional capability of an
// [AttributeChangeNotifier] whose changes do not all go on the wire as
// they happen: a server with a quieter ("Q") attribute — LevelControl
// CurrentLevel, ColorControl's current colour, OperationalState
// CountdownTime — reports such an attribute to subscribers by its
// throttle, at most once a second, while [AttributeChangeNotifier] tells
// the host of every change at once. OnAttributeReport delivers the
// changes that go on the wire: every change of the server's other
// attributes as it happens, a quieter attribute's when its throttle
// emits. The bridge marks a server's attributes dirty from here when a
// server implements it, and advances the cluster's DataVersion from
// [AttributeChangeNotifier.OnAttributeChange], when the change happens, as
// matter.js advances it at the commit
// (packages/node/src/behavior/state/managed/Datasource.ts:1456-1457 at
// db021da0). Mirrors matter.js's OnlineEvent.online — the observable "that
// emits only those events conveyed between nodes", the event itself
// normally and its QuietObservable for a server-side quieter element
// (packages/node/src/behavior/Events.ts:231-239, :269-300;
// internal/ClusterDerivation.ts:212-213, :223 at db91886c) — which
// ServerBehaviorBacking subscribes, as the event's `quiet`, for the report
// of a quieter property (internal/ServerBehaviorBacking.ts:253-261).
//
// A type that forwards OnAttributeChange to a server implementing this
// forwards OnAttributeReport too, or the bridge reports every change of
// a quieter attribute at once.
//
// Returns an unsubscribe closure; calling it more than once is a no-op.
type AttributeReportNotifier interface {
	OnAttributeReport(cb func(change Change)) (unsubscribe func())
}

// SelfReportedAttributeLister is the optional capability of an
// [AttributeChangeNotifier] that decides by itself when some of its
// attributes are reported: a quieter ("Q") attribute that changes while a
// transition runs, such as LevelControl CurrentLevel, or a value matter.js
// emits by hand, such as RemainingTime. The bridge reports a command's
// effect on a cluster by comparing the cluster's attributes before and
// after the command; it leaves the listed attributes out of that
// comparison, so their changes reach subscribers only through the
// server's own report ([AttributeReportNotifier]) — matter.js
// ServerBehaviorBacking reports a quieter property only when its
// QuietEvent emits.
//
// MatterSelfReportedAttributes may answer differently over a server's
// lifetime only where its configuration says so; the bridge asks per
// command.
type SelfReportedAttributeLister interface {
	MatterSelfReportedAttributes() []datatype.AttributeID
}

// ClusterQuiescer is the optional capability of a [ClusterServer] that
// runs timers of its own, such as an attribute transition. The bridge
// calls MatterQuiesce when the server leaves the topology — a reassembly
// that drops its endpoint or replaces the server — and when it stops, so
// no timer outlives the bridge's use of the server. MatterQuiesce ends
// that activity without reporting it; the server stays usable, and a
// later command starts it again.
//
// A quiesced server may be mounted again, and nothing tells it: what
// MatterQuiesce ended stays ended — an activity stops where it is, a
// value a cancelled timer was to store is not stored — until a later
// command, or a report of the server's source, moves it again. Identify's
// IdentifyTime is the exception: a quiesce that ends its countdown sets it
// to 0, unreported, since a non-zero IdentifyTime states that the endpoint
// is identifying, and no timer would end that.
//
// A server whose value cannot be compared — an uncomparable type, or a
// comparable one holding a slice in an interface field — is left out:
// the bridge cannot tell it from another server, so it never calls its
// MatterQuiesce, and the server's timers end only when it ends them
// (review II, R4-api-4753).
type ClusterQuiescer interface {
	MatterQuiesce()
}

// EventPriority mirrors the Matter §10.6.6.1 priority enum.
type EventPriority uint8

// EventPriority values.
const (
	// EventPriorityDebug — least important; controllers may drop.
	EventPriorityDebug EventPriority = 0
	// EventPriorityInfo — informational.
	EventPriorityInfo EventPriority = 1
	// EventPriorityCritical — must be delivered. The priority does not
	// decide when a subscriber is told: see [EventEmitter].
	EventPriorityCritical EventPriority = 2
)

// EventEmitter is the bridge-side hook a cluster server — the module's
// or a host's — calls when an event should surface to subscribers. The
// bridge records the event in its event log and fans it out to every
// subscription whose EventPaths cover the (endpoint, cluster, event)
// triple. MatterEmitEvent is safe for concurrent use and does not block
// on the network: it records the event and returns, and the reports go
// out on the subscriptions' own schedule.
//
// `data` is the cluster-native event payload (struct, scalar, …). It is
// encoded once on the caller's goroutine before the event is recorded —
// CPU only, no wait; a payload's EncodeTLV must therefore not take a lock
// the caller holds — and again for each report that carries it, so the
// encoder must be deterministic and free of side effects; like an
// attribute's, it does not keep the *tlv.Encoder past its return (the
// encoder may be reset and reused for the next value). A payload whose
// encoder panics, leaves a container open, writes other than one element
// or tags a container's members against the container's rule (a
// Structure's carry a context or profile tag, an Array's are anonymous)
// is not recorded (no event number is consumed, no subscriber hears of
// it) and is logged at ERROR; the call returns normally.
// `priority` is the priority the event is recorded and reported with. It
// does not decide when a subscriber is told: an event is reported with
// the subscription's next report, and it asks for one itself only when
// the subscriber marked a path that covers it urgent (isUrgent in the
// SubscribeRequest) — and then no sooner than the subscription's
// MinIntervalFloor after the last report, as an attribute change. An
// emitter cannot make an event jump that floor.
type EventEmitter interface {
	MatterEmitEvent(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, priority EventPriority)
}

// EventReceiver is implemented by cluster servers that emit
// events. The bridge calls SetMatterEventEmitter at endpoint-assembly
// time so the cluster can fire events at any later moment without
// holding a reference to the bridge, and withdraws it with
// SetMatterEventEmitter(nil) when the server leaves the served topology —
// a reassembly that drops its endpoint or replaces it — so an event the
// server emits afterwards reaches no event log.
type EventReceiver interface {
	SetMatterEventEmitter(emitter EventEmitter)
}

// EligibilityState classifies a model source as mappable, partially
// mappable or unmappable to Matter. The classification is the host's,
// stored on the source itself (rich model, dumb bridge); this module
// reads none of it, and how a host acts on it or presents it is the
// host's (review II, R2-P6-doc-2455).
type EligibilityState uint8

// EligibilityState values; `(EligibilityState).String()` returns a
// stable token for each (`mappable`, `partially_mappable`, `unmappable`).
const (
	// EligibilityUnmappable means no Matter cluster covers the source.
	EligibilityUnmappable EligibilityState = iota
	// EligibilityMappable means the source has a complete Matter
	// projection.
	EligibilityMappable
	// EligibilityPartial means a partial projection exists — some
	// clusters map, some features stay with the host's own interfaces
	// (e.g. siren tones, light effect playlists).
	EligibilityPartial
)

// String returns a stable lowercase token for a host's JSON and logs.
func (s EligibilityState) String() string {
	switch s {
	case EligibilityMappable:
		return "mappable"
	case EligibilityPartial:
		return "partially_mappable"
	case EligibilityUnmappable:
		return "unmappable"
	default:
		return "unknown"
	}
}

// EligibilityVerdict is the per-source classification result
// the UI renders. DeviceType + Clusters are zero / empty when
// State == Unmappable; Reason is non-empty for Partial / Unmappable
// (UI-renderable explanation).
type EligibilityVerdict struct {
	State      EligibilityState
	DeviceType datatype.DeviceTypeID
	Clusters   []datatype.ClusterID
	Reason     string
}

// EligibilitySource is implemented by every model DP whose
// Matter eligibility is known at construction time. The default
// implementation `DeriveMatterEligibility` (in
// eligibility) handles the common case for any
// type that already implements EndpointSource or
// MeasurementSource. DPs with caveats (Siren tone selection,
// EffectLight effect dispatch, FixedColorLight palette quantisation)
// override the method to return EligibilityPartial with a
// human-readable reason.
//
// Sources that do not implement this interface are treated as
// Unmappable by the eligibility classifier — the model then must
// either implement EndpointSource / MeasurementSource
// (and inherit the default) or surface explicitly as Unmappable
// (a text display or an irrigation valve, say).
type EligibilitySource interface {
	MatterEligibility() EligibilityVerdict
}

// MeasurementClassDeviceType returns the standalone Matter
// Device Type (uint16) that best wraps the given measurement class
// when the source is materialised as its own sensor endpoint. Zero
// for `MeasurementNone`, for any kind with no standalone device-type
// counterpart (Battery / Power / Energy roll up to a host endpoint
// instead), and for a class that was never registered.
//
// Single source of truth for the measurement-class → device-type
// mapping; both the assembler's standalone-endpoint path and the
// eligibility classifier's verdict-derivation read through here. The
// answers live in the registry [RegisterMeasurementKind] writes to, so
// a host-registered kind is answered for exactly like a built-in.
func MeasurementClassDeviceType(class MeasurementClass) datatype.DeviceTypeID {
	kind, ok := MeasurementKindFor(class)
	if !ok {
		return 0
	}
	return kind.DeviceType
}

// MeasurementClassClusterID returns the cluster ID the given
// measurement class projects to. Counterpart to
// [MeasurementClassDeviceType] for the cluster slot, reading the same
// registry, and zero for a class that projects to no cluster or was
// never registered.
func MeasurementClassClusterID(class MeasurementClass) datatype.ClusterID {
	kind, ok := MeasurementKindFor(class)
	if !ok {
		return 0
	}
	return kind.ClusterID
}
