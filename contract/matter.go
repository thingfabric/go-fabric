// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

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
	// MatterDescribe states what the server is: its cluster, the elements
	// it serves and how it reports them ([ClusterDescription]). The bridge
	// asks for it whenever it needs a part of it — on every request that
	// reaches the cluster — so it is cheap: a value built once, or built
	// from fields the server holds. It may answer differently over the
	// server's life only where the server's configuration does (a command
	// a host installs a handler for later is listed from then on).
	MatterDescribe() ClusterDescription

	// MatterRead resolves an attribute value at read time:
	//
	//   - (value, true) serves the value;
	//   - (nil, true) serves the null of a nullable attribute — a value
	//     the server has not observed yet is a null when the attribute
	//     is nullable;
	//   - (nil, false) means the server does not serve the attribute: the
	//     read answers UNSUPPORTED_ATTRIBUTE (the dispatcher synthesises
	//     the global attributes only), so such an attribute must not be
	//     in [ClusterDescription.Attributes]. An attribute the server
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
	// ctx is the reader's and carries its [Subject] ([SubjectOf]). On an
	// Interaction Model request that is the requester: the FabricFiltered
	// flag, the accessing fabric and the subject's node and CATs. The
	// node's own read — the bridge comparing a value for change, a host
	// reading its node — carries [InternalSubject] and sees what a local
	// actor sees, every fabric's entries whole. A ctx without a subject
	// is no local actor: it sees what a request without a fabric sees,
	// so a host that reads a fabric-scoped attribute directly stamps
	// [WithSubject] with [InternalSubject] first. A server whose value depends on its reader reads ctx:
	// a fabric-filtered read of a fabric-scoped list returns the accessing
	// fabric's entries alone — none for fabric 0, a session without a
	// fabric — and an unfiltered one every fabric's
	// ([ClusterDescription.FilteredRead] says it does). Every other server
	// ignores it. The dispatcher scopes every fabric-scoped attribute of
	// the model on a request whatever the read returns: another fabric's
	// entries filtered, their fabric-sensitive fields withheld
	// ([FabricScope]; for a cluster outside the model,
	// [ClusterDescription.FabricScopes]).
	//
	// On a request for an attribute whose access is fabric-scoped ("F" or
	// "S" in the cluster's schema), (nil, false) means the scoped read
	// failed: the request answers FAILURE, and no other read stands in for
	// it.
	//
	// A read answers from memory — the value the server holds or its
	// source last observed — and does not wait on a backend: a wildcard
	// read or a subscription report calls it for every attribute of every
	// endpoint, on the request's goroutine. ctx is for what the read is
	// judged by, not a deadline to wait out.
	MatterRead(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool)

	// MatterWrite applies an attribute write and names the attributes of
	// the cluster it changed. The bridge has already decoded the TLV;
	// `value` carries the cluster-native type.
	//
	// changed is the write's verdict, decided inside the write: the written
	// attribute when its value moved, and any other attribute the write
	// moves with it (FanMode moves PercentSetting). The order does not
	// matter, and an id named twice counts once. An empty changed is a write
	// that stored nothing: the written value, in its stored form, equalled
	// the one the server holds, so the server kept what it held and the host
	// heard nothing of it — no setter of a state the host holds and no write
	// port (a Sink) the host is told writes through was called. Such a write
	// advances no DataVersion and is reported to no subscriber, as matter.js
	// advances a datasource's version only for a commit that changed a value
	// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
	// 2fc8945be), tells no one of a commit that changed none (postCommit,
	// :1495-1497), holds an equal value as no change (:1695, oldval ===
	// newval or isDeepEqual) and notes a property in a commit's change list
	// only when its value differs (:1692-1700). A list written as the list
	// the server holds is no change; an appended element always is.
	//
	// A write that stored, or one the server cannot tell, names the written
	// attribute: an over-report costs a version and a report, a missed change
	// a subscriber's view of the attribute. The verdict is the write's own:
	// the read of the held value, the comparison and the store are one step
	// under whatever serialises the server's writes, or the comparison comes
	// first and an equal value is not stored, so a change another writer
	// makes around the write — a host's Set, a second controller, a timer —
	// is never undone by a write that answers unchanged, and a write that
	// stored is never judged by what a host's state reads afterwards. A
	// server with its own [ClusterDataVersion] advances that version exactly
	// when changed is not empty. changed is ignored with a non-nil err: a
	// refused write has changed nothing.
	//
	// An attribute whose list is fabric-scoped, by the schema or by the
	// server's [ClusterDescription.FabricScopes], is written by a request with
	// an accessing fabric only; one without is refused before the server is
	// called. The value the server receives is that fabric's entries
	// alone, each with its FabricIndex field set to the accessing fabric
	// by the dispatcher (the Go field named FabricIndex, of type uint8 or
	// *uint8, of a struct entry or a pointer to one — the name every
	// generated struct gives field 254; an entry type without such a field
	// is handed on as written), whatever the request wrote (for an append: the
	// fabric's current entries and the new one). It replaces that
	// fabric's entries; the other fabrics' entries are not in the value
	// and stay as the server holds them. The accessing fabric is also in
	// ctx ([SubjectOf]).
	//
	// The southbound urgency is not a parameter: every write reaching
	// a cluster server comes from a controller acting on a user's
	// behalf, so implementations queue it at one fixed priority rather
	// than negotiating one per call.
	MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) (changed []datatype.AttributeID, err error)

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
}

// ClusterDataVersion is the optional capability a
// [ClusterServer] can implement to expose its current DataVersion.
// The IM read layer reads it once per cluster per request and stamps it
// on every AttributeDataIB returned for that cluster. Without this
// capability the endpoint keeps the cluster's version: every (endpoint,
// cluster) has one, which the stack advances on every change it sees — a
// write that changed a value ([ClusterServer.MatterWrite]), a change the
// server reports, a command that moved an attribute.
// A server of the root or the Aggregator that implements it advances its
// own; a bridged endpoint's servers are versioned by the endpoint always.
//
// Mirrors matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:301-308 at
// 2fc8945be, which reads cluster.version with every value it reports.
type ClusterDataVersion interface {
	// MatterDataVersion returns the current per-cluster monotonic counter.
	// Every value is a version, 0 included: a DataVersionFilter and a
	// write's DataVersion are compared with it whatever it is.
	// [DataVersionTracker] wraps past 0xFFFFFFFF to 0.
	MatterDataVersion() datatype.DataVersion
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
// so a new built-in is appended, never inserted. A host-registered class
// is derived from the host's own identifier ([RegisterMeasurementKind])
// into a range of its own, so it is as stable as a built-in.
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

// hostMeasurementClassBit marks the range of the host-registered classes:
// bit 30, above every built-in and inside a 32-bit int, so the class is
// the same value on every platform the module builds for.
const hostMeasurementClassBit = 1 << 30

// ErrMeasurementKind is the error [RegisterMeasurementKind] wraps when it
// refuses a registration: an empty identifier, an identifier registered
// already, one whose class another identifier holds, or a kind without a
// Materialize.
var ErrMeasurementKind = errors.New("contract: measurement kind refused")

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
// source: the node's Matter version, which every server is built at, and
// the endpoint id. The two built-in kinds that need the id need it at
// different moments: GenericSwitch captures it
// at construction, because its press events address a Matter path, and
// PowerSource takes it post-construction, because EndpointList
// (Matter §11.7.7.32) must name the endpoint the power source feeds.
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
	// Version is the Matter version of the node, "major.minor": the
	// servers are built from its definitions. It is the text of a
	// surface.Version, whose Profile a host's materialiser asks for.
	Version string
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
	// measurementKindsMu guards measurementKinds and measurementKindIDs.
	measurementKindsMu sync.RWMutex
	measurementKinds   = builtinMeasurementKinds()
	// measurementKindIDs is the host identifier each registered class was
	// derived from.
	measurementKindIDs = map[MeasurementClass]string{}
)

// hostMeasurementClass is the class [RegisterMeasurementKind] derives from
// a host identifier, as its documentation states.
func hostMeasurementClass(id string) MeasurementClass {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return MeasurementClass(hostMeasurementClassBit | int(h.Sum32()&(hostMeasurementClassBit-1)))
}

// RegisterMeasurementKind adds a host-defined measurement kind under the
// host's stable identifier id and returns the [MeasurementClass] that
// stands for it. [MeasurementKindFor],
// [MeasurementClassDeviceType] and [MeasurementClassClusterID] answer for
// it from the moment this returns.
//
// The identifier is the identity, the descriptor only what that class
// answers with. The class follows from id alone — the 32-bit FNV-1a hash
// of id, its low 30 bits, with bit 30 set — so it is the same in every run
// and module version whatever the order of registration, a host may
// persist it, and it is never a built-in value; the derivation is part of
// the contract. A host picks an identifier it owns ("com.example.flow"),
// not a label.
//
// It refuses, with an error wrapping [ErrMeasurementKind], an empty id;
// an id registered already (a second registration under one identifier
// would make the persisted class name two kinds); an id whose class
// another identifier holds (a hash collision, decided here rather than
// on a later read); and a kind whose Materialize is nil — the registry's
// answers are operator-facing, and the eligibility classifier would turn
// a kind that cannot build its clusters into an exposure the bridge
// silently fails to deliver. A refused registration changes nothing.
//
// Registration is start-up-time state: the intended caller is a host's
// wiring, before the bridge serves its first read. Registering while
// the bridge runs is safe as far as the registry goes — this function
// and every lookup may be called concurrently — but a class that
// appears after materialisation reaches no endpoint, because
// materialisation has already run.
func RegisterMeasurementKind(id string, kind MeasurementKind) (MeasurementClass, error) {
	if id == "" {
		return 0, fmt.Errorf("%w: empty identifier", ErrMeasurementKind)
	}
	if kind.Materialize == nil {
		return 0, fmt.Errorf("%w: kind %q has no Materialize; a kind the registry can name but not build advertises an exposure the bridge cannot deliver", ErrMeasurementKind, id)
	}
	class := hostMeasurementClass(id)
	measurementKindsMu.Lock()
	defer measurementKindsMu.Unlock()
	if held, ok := measurementKindIDs[class]; ok {
		if held == id {
			return 0, fmt.Errorf("%w: identifier %q is registered already", ErrMeasurementKind, id)
		}
		return 0, fmt.Errorf("%w: identifier %q derives class %d, which %q holds", ErrMeasurementKind, id, class, held)
	}
	measurementKindIDs[class] = id
	measurementKinds[class] = kind
	return class, nil
}

// MeasurementKindFor returns the descriptor registered for a class.
// ok is false for a class that is neither a built-in nor the result of
// a successful [RegisterMeasurementKind] call; callers that only want one of the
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
// the boundary stays the standard library's alone.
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
		// Alexa is reported to stop answering for a whole bridge with one
		// 0x0043 endpoint (docs/matter-ecosystem-observations.md, Reported: a
		// third party's report, not reproduced here).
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
//
// The five readings are provider reads: the cluster server calls them while
// it answers a read, under the request's ctx with its cancellation and the
// reading subject (an [InternalSubject] for a local read), so a host that
// answers with I/O stops when the reader has gone. HasEnergy is read at
// assembly and takes none.
type ElectricalReadings interface {
	ActivePower(ctx context.Context) (value float64, observed bool)
	Voltage(ctx context.Context) (value float64, observed bool)
	Current(ctx context.Context) (value float64, observed bool)
	Frequency(ctx context.Context) (value float64, observed bool)
	Energy(ctx context.Context) (value float64, observed bool)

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
//
// MatterFloatValue is a provider read: the cluster server calls it while it
// answers a read, under the request's ctx with its cancellation and the
// reading subject (an [InternalSubject] for a local read).
type FloatMeasurementSource interface {
	MeasurementSource
	MatterFloatValue(ctx context.Context) (value float64, observed bool)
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
//
// MatterBoolValue is a provider read, as [FloatMeasurementSource]'s
// MatterFloatValue is: under the request's ctx with its cancellation and
// the reading subject.
type BoolMeasurementSource interface {
	MeasurementSource
	MatterBoolValue(ctx context.Context) (value, observed bool)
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
//
// MatterConcentrationReadings is a provider read, as
// [FloatMeasurementSource]'s MatterFloatValue is: under the request's ctx
// with its cancellation and the reading subject.
type ConcentrationReadingsSource interface {
	MatterConcentrationReadings(ctx context.Context) ConcentrationReadings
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
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:954-957 at
// 2fc8945be for the canonical `reactTo(...measuredValue$Changed, handler)` pattern).
// Without this push path the Subscribe engine emits only empty heartbeats and a
// controller keeps the values of the initial ReportData.
//
// cb takes the context of the change, first, as matter.js hands every
// `ChangedObservable` observer (an attribute's $Changed event) the
// change's context
// (packages/node/src/behavior/cluster/ClusterEvents.ts:61-64 at
// 2fc8945be). The source decides it: a change a controller's request made
// is reported with that request's context, one the host made with the
// context of the host's own work. The module strips its cancellation and
// deadline before it acts on it ([context.WithoutCancel]): a context the
// host hands in never ends, shortens or defers the module's work for the
// change. The bridge advances the version and marks the attributes dirty
// under it; the report itself goes out under the subscription's own
// context.
//
// Returns a closure that ends the subscription; further calls of it do
// nothing. The closure is the only safe way to detach the callback; do not
// retain `cb` references elsewhere.
//
// Locking: the bridge registers and unregisters with none of its locks
// held, so an implementation may invoke `cb` synchronously from inside
// OnMatterValueChanged (a replay of the current value), and its
// unsubscribe closure may wait for a `cb` in flight to return. `cb`
// itself may take the bridge's locks; do not call it, or wait for it,
// while holding a lock the bridge's readers of this source need. The
// bridge calls MatterRead under a lock that `cb` takes too, so MatterRead
// itself neither calls `cb` nor waits for one. The same holds for
// [AttributeChangeNotifier] and [AttributeReportNotifier].
//
// A host's notifier does not re-wire from inside its registration or its
// unsubscribe closure (the bridge's Reassemble, AttachSubscriptionManager):
// the second wiring would wait for the first on the same goroutine.
//
// The bridge ends its subscription and makes a new one at every reassembly. A
// change told in between is not lost: once it is subscribed again the bridge
// compares the reportable values with the last ones it told of, and reports
// those that moved.
type ChangeNotifier interface {
	OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func())
}

// AttributeChangeNotifier is the optional capability of a [ClusterServer]
// that holds its attribute state itself, as a matter.js behavior does,
// and therefore knows exactly which of its attributes moved. It reports
// every change at once, whoever made it, as the matter.js Datasource
// queues a notification for each committed change
// (packages/node/src/behavior/state/managed/Datasource.ts:1703-1708 at
// 2fc8945be): the host's OnChanged is subscribed here. The bridge
// subscribes to it at reassembly for every bridged endpoint — to
// [AttributeReportNotifier] instead when the server implements that —, stays
// subscribed while the same server serves the endpoint, and
// on a fire it advances the endpoint-hosted DataVersion of the server's
// cluster and marks the named attributes — and only those — dirty for
// every subscription that covers them. A controller's write is reported
// by the write path as well; the two mark the same attribute, and a
// subscription reports it once.
//
// Unlike [ChangeNotifier], which a host's source fires and which marks
// every reportable attribute of its cluster dirty, this one names the
// attributes that moved. Mirrors matter.js Datasource onChange, which
// reports the properties that changed.
//
// Each change carries the attributes that moved and where the change came
// from ([Change], [Origin]) — the session matter.js hands every change
// observer with the new and the old value
// (packages/node/src/behavior/state/managed/Datasource.ts:1702-1708);
// a server that cannot tell reports [OriginUnknown]. It states the values it
// captured where it stored them, and an attribute without one is unknown to
// the listener ([Change].Values). The ids are the listener's own.
//
// cb takes the context of the change, first — matter.js hands every
// `ChangedObservable` observer (an attribute's $Changed event) the
// change's context, the session of the transaction that committed it
// (packages/node/src/behavior/cluster/ClusterEvents.ts:61-64 at 2fc8945be;
// state/managed/Datasource.ts:1702-1708 queues it as the notification's
// last parameter) — and runs after the change is committed, as matter.js
// emits the changed events post-commit in `emitChanged`
// (Datasource.ts:1512-1533). Which context:
//
//   - a change a controller's write made, and one a command made on a
//     server that reports under the request's context (the hand-written
//     core servers — Operational Credentials, Access Control, General
//     Commissioning): the request's context without its cancellation and
//     deadline ([context.WithoutCancel]) — the host's HandlerContext
//     values, the accessing subject, the origin;
//   - a change a command made on a server that stores through specserver
//     (SetAttributesFrom, Begin, EmitEvent — every generated and kit
//     server): the request's context as the module's host-call entry left
//     it — the host's HandlerContext values, no accessing subject; the
//     origin is in [Change].Origin;
//   - a host's change (a typed server's Set, MarkChanged, a kit server's
//     host method): the context the host passed, as the module's host-call
//     entry left it — cancel-free, with no module request value;
//   - a change no request made (a timer, a transition's step): the arming
//     call's host values, cancel-free, as the module's host-call entry
//     leaves them — no accessing subject; a server whose observers read
//     the origin keeps the arming request's — a change with no request
//     at all (an interface watcher's poll, an assembly-time stamp) carries
//     no values at the server, and the bridge's hook — so the node's and
//     the controller's observers — gets the run's values for it; before
//     the node's or controller's first Start those run values are the
//     background context's.
//
// The cancellation is stripped once, where the module tells its
// listeners, before any listener runs. Unlike matter.js's, the context
// is never nil.
//
// From inside cb, do not send a command to an alarm cluster, DoorLock, Groupcast
// or a valve whose device reports from inside its port when that server tells the
// change: it holds the queue the command would wait for, which never returns.
// The same holds for DeviceEnergyManagement, WaterHeaterManagement,
// MicrowaveOvenControl and the media and camera clusters when the host calls a
// setter from inside the port of their command. Send it from a goroutine of its
// own. The other servers of the module take one.
//
// Returns a closure that ends the subscription; further calls of it do
// nothing.
type AttributeChangeNotifier interface {
	OnAttributeChange(cb func(ctx context.Context, change Change)) (unsubscribe func())
}

// ChangeSettler is the optional capability of an [AttributeChangeNotifier] that
// tells its changes in the order it stored them, on the goroutine that made one
// or on another that is telling already. SettleChanges returns when every change
// made before the call was told, and what telling it added, such as the report
// of a value that is not reported at every step; or when ctx ended.
//
// The dispatcher calls it for a peer's write and invoke, once the server
// returned and before the response leaves, holding no lock: what the request
// changed is then in the report and in the data version before the peer knows
// that the request is done. It passes a ctx that ends soon and may call again,
// so that a listener that blocks holds a peer up for a bounded time. A server
// that wraps another one forwards it. Nothing a listener runs in calls it,
// because it would wait for itself.
type ChangeSettler interface {
	SettleChanges(ctx context.Context)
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
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be). Mirrors matter.js's OnlineEvent.online — the observable of what
// goes to other nodes, the event itself normally and its QuietObservable for a
// server-side quieter element
// (packages/node/src/behavior/Events.ts:231-239, :269-300;
// internal/ClusterDerivation.ts:219-220, :230 at 2fc8945be) — which
// ServerBehaviorBacking subscribes, as the event's `quiet`, for the report
// of a quieter property (internal/ServerBehaviorBacking.ts:251-259).
//
// A type that forwards OnAttributeChange to a server implementing this
// forwards OnAttributeReport too, or the bridge reports every change of
// a quieter attribute at once.
//
// cb takes the context of the change, first, as
// [AttributeChangeNotifier] states it; a quieter attribute's deferred
// report, which a throttle's timer sends, takes the context of the last
// change it carries, cancel-free.
//
// Returns a closure that ends the subscription; further calls of it do
// nothing.
type AttributeReportNotifier interface {
	OnAttributeReport(cb func(ctx context.Context, change Change)) (unsubscribe func())
}

// Lifecycle is the optional capability of a [ClusterServer] that owns
// work beyond a request: a timer, such as an attribute transition, or a
// goroutine that outlives the command that started it. The bridge calls
// MatterStart when the server enters the topology it serves — its Start, a
// reassembly that adds the server's endpoint or the server — and
// MatterClose when the server leaves it: a reassembly that drops the
// endpoint or replaces the server, and the bridge's Stop. A closed server
// may be mounted again, and the bridge then calls MatterStart again: Close
// and Start repeat, and both are idempotent — the bridge calls them for
// every server of a topology it reconciles, not only for the ones that
// moved.
//
// MatterStart arms what the server owns: a context of the server's own
// that the work it starts later runs under, with no deadline and no
// cancellation of ctx's. A server is usable before MatterStart — a host or
// a test may call it without a bridge — and arms itself on first use then.
// An error is logged by the bridge; the server stays mounted.
//
// MatterClose ends that work without reporting it: a timer stops where it
// is, a value a cancelled timer was to store is not stored, the server's
// context is cancelled; and it waits for the goroutines started under it
// until ctx is done. It returns an error when the wait did not finish —
// the bridge's Stop reports it with ErrStopIncomplete. The server stays
// usable: a later command, or a report of the server's source, starts its
// work again. Identify's IdentifyTime is the exception: a close that ends
// its countdown sets it to 0, unreported, since a non-zero IdentifyTime
// states that the endpoint is identifying, and no timer would end that.
//
// A server whose value cannot be compared — an uncomparable type, or a
// comparable one holding a slice in an interface field — is left out:
// the bridge cannot tell it from another server, so it never calls its
// Lifecycle, and the server's work ends only when it ends it.
type Lifecycle interface {
	MatterStart(ctx context.Context) error
	MatterClose(ctx context.Context) error
}

// TimedState is a state of the device that a command limited in time, as one
// server hands it to the next: a lock unlocked until its relock, a light on
// until its timed off.
type TimedState struct {
	// Duration is the whole time the state was given, which a start that
	// finds the state still there gives it anew. Zero when it was dropped: the
	// state was seen to end before its time.
	Duration time.Duration
	// Running says that the time was running when the server closed, and
	// Remaining what is left of it: zero or less when it has run out since.
	Running   bool
	Remaining time.Duration
	// Late says that the command which limited the state ended after its server was
	// closed, and so after what the next server had carried out by then.
	Late bool
	// Resumed says that the running time is one a start gave anew, and no command's
	// own: the device's word that the state has ended ends it.
	Resumed bool
}

// TimedStateKeeper is the optional capability of a [ClusterServer] that undoes
// what a command did once a time has run out — DoorLock's relock, OnOff's timed
// off. Its timer ends with the server ([Lifecycle]); without a keeper of the
// time the device would stay in a state the user meant to end.
//
// Two things keep it. The bridge hands the running time of a server that leaves
// the topology to the one that serves the same cluster of the same endpoint from
// then on, which ends the state when the first would have; with none there the
// time is dropped. The node stores the duration while there is one
// (docs/guides/persistence.md) and gives it to the server of a later start. That
// one waits for the device's state, as the host or the restored attributes give
// it: a state that still holds then lasts the whole duration once more, one that
// has ended drops it.
//
// A server that wraps another one forwards the four methods, or the time ends
// with the one it wraps.
type TimedStateKeeper interface {
	// MatterKeptDuration is the duration to store; zero for none.
	MatterKeptDuration() time.Duration
	// OnMatterKeptDuration calls cb after each change of it that is not the
	// server's close. It returns a closure that ends the subscription.
	OnMatterKeptDuration(cb func(ctx context.Context)) (unsubscribe func())
	// MatterTakeTimedState returns the state of a server that was closed, which
	// keeps nothing of it. A command the device still carries out then, or one that
	// reaches the closed server, limits a state later: until its next MatterStart
	// the server runs no time for it but calls late with it, holding no lock.
	MatterTakeTimedState(ctx context.Context, late func(ctx context.Context, state TimedState)) TimedState
	// MatterContinueTimedState goes on with a state another server was closed
	// in, or, when it was not Running, waits to start its Duration. A server that
	// has carried out a command since it was made or closed knows better and
	// ignores it, but for a Late one while it limits no state itself.
	MatterContinueTimedState(ctx context.Context, state TimedState)
}

// LockoutKeeper is the optional capability of a [ClusterServer] that refuses
// commands for a time after too many wrong attempts — DoorLock's wrong codes. What
// it counted is the device's, not the object's that counted it, so it outlives the
// server.
//
// The bridge has the server that takes another one's place, the same cluster of the
// same endpoint, share the other's record before it is served: one count, one
// lockout, whichever of the two carries out a command. The node stores the duration
// of a lockout while it runs (docs/guides/persistence.md), nothing of an attempt,
// and gives it to the server of a later start, where the whole time runs anew.
//
// It is an interface beside [TimedStateKeeper] because a lock has both at once, and
// because a lockout is the server's own state: it waits for no word of the device.
// A server that wraps another one forwards the five methods, or the record ends
// with the one it wraps.
type LockoutKeeper interface {
	// MatterKeptLockout is the whole duration of the running lockout, which the
	// node stores; zero for none.
	MatterKeptLockout() time.Duration
	// OnMatterKeptLockout calls cb after a lockout began or ended, but not at the
	// server's close. It returns a closure that ends the subscription.
	OnMatterKeptLockout(cb func(ctx context.Context)) (unsubscribe func())
	// MatterResumeLockout has the lockout of an earlier run go on: refused from now
	// on, and for the whole duration from the server's start. A server that knows of
	// a lockout itself ignores it.
	MatterResumeLockout(ctx context.Context, duration time.Duration)
	// MatterLockoutRecord is what the server counted. It means something to a server
	// of the same kind only.
	MatterLockoutRecord() any
	// MatterShareLockoutRecord has the server count in the record of another one
	// from now on. One it does not know it ignores, as it does any while a lockout
	// of its own runs. Nil is an empty record: the device was removed or the node
	// reset.
	MatterShareLockoutRecord(ctx context.Context, record any)
}

// EventPriority mirrors the Matter §7.14.1.3 priority enum.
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
//
// ctx is the context of the work that emits the event — matter.js
// declares an event observer's last parameter the emitter's ActionContext
// (packages/node/src/behavior/cluster/ClusterEvents.ts:149 at 2fc8945be),
// and a reactor takes it from the emission's last argument and runs in
// it (packages/node/src/behavior/internal/Reactors.ts:305,312):
// a controller request's for an event a write raises or a command raises
// on a server that emits under the request's context (the hand-written
// core servers), the request's as the module's host-call entry left it
// (host values, no accessing subject) for one a command raises through
// specserver's EmitEvent, the host's as that entry left it for one the
// host records, the arming call's host values for one a timer raises; an
// event with no request at all carries no values at the server, and the
// bridge's hook — so the node's observers — gets the run's values for
// it. The emitter strips its cancellation and deadline
// before it records the event ([context.WithoutCancel]): an event is
// recorded whatever becomes of the request. The event log and every event
// observer behind the emitter see it; the report goes out under the
// subscription's own context.
type EventEmitter interface {
	MatterEmitEvent(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, priority EventPriority)
}

// FabricEvent is the payload of an event that belongs to one fabric. An event
// whose access is fabric-sensitive in the model is disclosed to that fabric
// alone; one whose payload does not implement FabricEvent, or answers 0, has
// no owner and is disclosed to nobody. Any other event goes to every fabric that
// may read it, but on a fabric-filtered request to the fabric it answers alone,
// and when it answers 0 only to a session without a fabric; one whose payload
// does not implement FabricEvent goes to every reader. The generated payloads
// implement it; a host that emits a payload type of its own for such an event
// does too.
type FabricEvent interface {
	// EventFabric is the fabric the event belongs to; 0 when its field holds
	// 0 or null.
	EventFabric() datatype.FabricIndex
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
// host's.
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
