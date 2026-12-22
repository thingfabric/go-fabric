// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/netwatch"
	"thingfabric.dev/go-fabric/tlv"
)

// NetworkInterfaceStruct mirrors Matter §11.12.5.6 (NetworkInterface
// struct) — the per-interface entry the GeneralDiagnostics
// `NetworkInterfaces` (0x0000) attribute exposes. matter.js shape:
// packages/model/src/standard/elements/general-diagnostics.element.ts
// :178-198 at effbe2151.
type NetworkInterfaceStruct struct {
	// Name is a non-empty UTF-8 label of at most 32 bytes: the OS
	// interface name ("en0", "eth0", …), cut to the field's "max 32"
	// ([interfaceName]).
	Name string
	// IsOperational is true for an interface the node is reached on: every
	// one, or the advertised ones when the advertiser is restricted
	// ([GeneralDiagnostics.SetAdvertisedInterfaces]).
	IsOperational bool
	// OffPremiseServicesReachableIPv4 / IPv6 are nullable booleans
	// (nil = "unknown" / "no DNS/HTTP probe done"). go-fabric does
	// not probe off-premise reachability — both stay nil.
	OffPremiseServicesReachableIPv4 *bool
	OffPremiseServicesReachableIPv6 *bool
	// HardwareAddress is the EUI-48 (6-byte) or EUI-64 (8-byte) MAC.
	// Empty for loopback / synthetic interfaces.
	HardwareAddress []byte
	// IPv4Addresses + IPv6Addresses carry the raw 4-byte / 16-byte
	// address bytes for every active address on the interface.
	IPv4Addresses [][]byte
	IPv6Addresses [][]byte
	// InterfaceType is the interface's InterfaceTypeEnum.
	InterfaceType gendiagdef.InterfaceTypeEnum
}

// GeneralDiagnostics implements the Matter GeneralDiagnostics cluster
// (0x0033) per Matter 1.6.1 §11.12. Mandatory on
// the Root endpoint. Reports basic runtime diagnostics: uptime,
// reboot reason, hardware faults, network faults.
//
// The fault lists and their change events are served when the host
// supplies its faults ([GeneralDiagnosticsConfig].Faults); UpTime and
// TotalOperationalHours come from a monotonic clock.
type GeneralDiagnostics struct {
	// mu guards clock, startTime, rebootCount, baseOperationalTime,
	// deviceLoad, endpoint and emitter. opMu is taken after it.
	mu sync.RWMutex

	// log is [GeneralDiagnosticsConfig].Logger; nil is slog.Default().
	log atomic.Pointer[slog.Logger]

	clock      clock.Clock
	startTime  time.Time
	bootReason gendiagdef.BootReasonEnum

	// The persisted counters ([GeneralDiagnosticsConfig].RebootCount and
	// OperationalTime). baseOperationalTime is the operational time
	// accumulated by prior process lifetimes, kept at the resolution
	// matter.js persists (totalOperationalHoursCounter, milliseconds); the
	// attribute adds the current process's uptime and floors the sum to
	// whole hours.
	rebootCount         uint16
	baseOperationalTime time.Duration

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped at construction, when a fault list changes and when
	// the network interfaces change (NetworkInterfaces). Runtime
	// attributes (UpTime,
	// TotalOperationalHours) change continuously but DataVersion is not bumped
	// per-second — controllers that cache UpTime do not need sub-second
	// invalidation. Satisfies [contract.ClusterDataVersion].
	// Mirrors chip's ember dirty-marking in
	// src/app/clusters/general-diagnostics-server/.
	dataVersion contract.DataVersionTracker

	// testEnableKey and testTrigger are [GeneralDiagnosticsConfig]'s
	// TestEnableKey and TestEventTriggers, fixed at construction: the
	// device's 16-byte test enable key (nil: none) and the trigger handler
	// (nil: no trigger is supported). Without a key TestEventTriggersEnabled
	// reads false and both test commands fail the enable-key check.
	testEnableKey []byte
	testTrigger   contract.TestEventTriggerHandler

	// deviceLoad supplies DeviceLoadStatus for an accessing fabric; nil
	// reports the zeroed struct matter.js reports before its interaction
	// server is online.
	deviceLoad func(ctx context.Context, fabricIndex datatype.FabricIndex) gendiagdef.DeviceLoadStruct

	// upTimeHighWater is the highest UpTime (in nanoseconds) reported since
	// startTime; see upTime.
	upTimeHighWater atomic.Int64

	// noDataModelTest is a feature selection without DMTEST
	// ([GeneralDiagnosticsConfig].Features); fixed at construction.
	noDataModelTest bool

	// opSession is the operational time this process counted up to the
	// checkpoint opLast, both guarded by opMu (taken after mu). Mirrors
	// matter.js GeneralDiagnosticsServer.ts totalOperationalHoursCounter and
	// lastTotalOperationalHoursCounterUpdateTime (:459-467 at effbe2151): what was
	// counted stays counted when the clock steps back.
	opMu      sync.Mutex
	opSession time.Duration
	opLast    time.Time

	// utcClock is the node's TimeSynchronization UTC time; nil when the
	// node has no TimeSynchronization cluster
	// ([GeneralDiagnosticsConfig].UTCClock).
	utcClock func() (time.Time, bool)

	// Event emitter + endpoint; wired by the bridge topology assembler
	// via [SetMatterEventEmitter] + [SetEndpoint] so [EmitBootReason]
	// can fire the §11.12.8.4 BootReason event.
	endpoint datatype.EndpointNumber
	emitter  contract.EventEmitter

	// changes are the listeners [GeneralDiagnostics.OnAttributeChange]
	// registers; NetworkInterfaces is reported through them when the
	// interfaces change.
	changes cluster.AttributeChanges
	// faults is the host's fault port ([GeneralDiagnosticsConfig].Faults);
	// nil serves no fault list. activeFaults are the lists it served last — hardware,
	// radio, network — faultsUnsub detaches its notifier, and
	// faultsWorker re-reads the lists off the host's stack. faultsGen
	// counts the attached ports, so a read of a detached one changes
	// nothing (a source need not be comparable). Guarded by mu.
	faults       contract.FaultSource
	activeFaults [3][]uint8
	faultsUnsub  func()
	faultsWorker *faultsWorker
	faultsGen    uint64
	// faultsWarned are the out-of-range values already logged, per list.
	faultsWarned [3]map[uint8]bool

	// ifWatch compares the interfaces while changes has a listener — the
	// observation of Network.interfacesChanged matter.js
	// GeneralDiagnosticsServer.initialize starts
	// (GeneralDiagnosticsServer.ts:168-171 at effbe2151).
	ifWatch *netwatch.Watcher
	// observers counts the change listeners, guarded by obsMu (taken
	// without mu).
	obsMu     sync.Mutex
	observers int
	// interfaces lists the interfaces NetworkInterfaces is selected
	// from; nil is the host's (enumerateNetworkInterfaces). A test seam.
	interfaces func() []NetworkInterfaceStruct
	// ifaceRules is how a host interface becomes an entry of
	// NetworkInterfaces ([GeneralDiagnosticsConfig].NetworkInterfaceType
	// and AdvertisedInterfaces), fixed at construction.
	ifaceRules networkInterfaceRules
}

// Cluster ID, revision, attribute, command and event ids: the generated
// definition's (cluster/spec/generaldiagnostics, ADR 0013, from matter.js
// general-diagnostics.element.ts). The lists, FeatureMap, the invoke
// privileges, the BootReason priority, the write statuses, the request
// payloads the bridge decodes and the response and struct codecs come from
// it as well; the counters, the clocks and the test-event gate are this
// server's.
const (
	gendiagClusterID       = gendiagdef.ClusterID
	gendiagClusterRevision = gendiagdef.Revision

	gendiagAttrNetworkInterfaces        = gendiagdef.AttrNetworkInterfaces
	gendiagAttrRebootCount              = gendiagdef.AttrRebootCount
	gendiagAttrUpTime                   = gendiagdef.AttrUpTime
	gendiagAttrTotalOperationalHours    = gendiagdef.AttrTotalOperationalHours
	gendiagAttrBootReason               = gendiagdef.AttrBootReason
	gendiagAttrActiveHardwareFaults     = gendiagdef.AttrActiveHardwareFaults
	gendiagAttrActiveRadioFaults        = gendiagdef.AttrActiveRadioFaults
	gendiagAttrActiveNetworkFaults      = gendiagdef.AttrActiveNetworkFaults
	gendiagAttrTestEventTriggersEnabled = gendiagdef.AttrTestEventTriggersEnabled
	// gendiagAttrDeviceLoadStatus is DeviceLoadStatus (conformance
	// "Rev >= v3", quality C): mandatory at the revision this server
	// advertises.
	gendiagAttrDeviceLoadStatus = gendiagdef.AttrDeviceLoadStatus

	// Commands. PayloadTestRequest / gendiagdef.PayloadTestResponse carry
	// conformance DMTEST.
	gendiagCmdTestEventTrigger    = gendiagdef.CmdTestEventTrigger
	gendiagCmdTimeSnapshot        = gendiagdef.CmdTimeSnapshot
	gendiagCmdTimeSnapshotResp    = gendiagdef.CmdTimeSnapshotResponse
	gendiagCmdPayloadTestRequest  = gendiagdef.CmdPayloadTestRequest
	gendiagCmdPayloadTestResponse = gendiagdef.CmdPayloadTestResponse

	// gendiagFeatureDataModelTest is the DMTEST bit. Mandatory above a
	// MaxPathsPerInvoke of one (Matter 1.6.1 Core §11.12.4.1, matter.js
	// GeneralDiagnosticsServer.ts #assertDataModelTest) — and this module's
	// BasicInformation advertises im.DefaultMaxPathsPerInvoke (10).
	gendiagFeatureDataModelTest = uint32(gendiagdef.FeatureDataModelTest)

	// payloadTestMaxCount is PayloadTestRequest.Count's constraint "max 2048".
	payloadTestMaxCount = 2048
	// payloadTestMaxResponse bounds the Payload a response can carry when
	// the invoke context names no exchange bound ([contract.Subject.MaxPayload]):
	// one unsegmented UDP message, 1280 minus the message and security
	// overhead, rounded down. With the bound stamped, the encoded response
	// is compared with it, as matter.js compares it with
	// `exchange.maxPayloadSize` (GeneralDiagnosticsServer.ts:262-292 at
	// effbe2151).
	payloadTestMaxResponse = 1100

	// BootReason is event 0x03; the lower three (HardwareFaultChange,
	// RadioFaultChange, NetworkFaultChange) are optional and emitted with
	// a fault port ([GeneralDiagnosticsConfig].Faults).
	gendiagEventBootReason = gendiagdef.EventBootReason
)

// gendiagInst is the definition bound to what the server serves: DMTEST,
// TotalOperationalHours (optional, from the persisted counters) and
// DeviceLoadStatus ("Rev >= v3", mandatory at revision 3, which
// cluster/spec resolves; declared to keep the list explicit). BootReason and the three fault
// lists stay out — matter.js's bridge sample does not advertise them.
var gendiagInst = mustInstance(gendiagdef.Definition, specserver.Selection{
	Features:   gendiagFeatureDataModelTest,
	Attributes: []datatype.AttributeID{gendiagAttrTotalOperationalHours, gendiagAttrDeviceLoadStatus},
})

// gendiagInstNoFeatures is the same surface without DMTEST, for a server
// built with [GeneralDiagnosticsFeatures.DataModelTest] false.
var gendiagInstNoFeatures = mustInstance(gendiagdef.Definition, specserver.Selection{
	Attributes: []datatype.AttributeID{gendiagAttrTotalOperationalHours, gendiagAttrDeviceLoadStatus},
})

// gendiagFaultAttrs and gendiagFaultEvents are the fault lists and their
// change events, served with a fault port: matter.js serves the three
// optional attributes once they are enabled and emits each list's change
// event from its $Changed reactor (GeneralDiagnosticsServer.ts:173-177,
// :296-411 at effbe2151).
var (
	gendiagFaultAttrs = []datatype.AttributeID{
		gendiagdef.AttrActiveHardwareFaults, gendiagdef.AttrActiveRadioFaults, gendiagdef.AttrActiveNetworkFaults,
	}
	gendiagFaultEvents = []datatype.EventID{
		gendiagdef.EventHardwareFaultChange, gendiagdef.EventRadioFaultChange, gendiagdef.EventNetworkFaultChange,
	}
)

// gendiagInstFaults and gendiagInstFaultsNoFeatures are gendiagInst and
// gendiagInstNoFeatures with the fault lists and events.
var (
	gendiagInstFaults = mustInstance(gendiagdef.Definition, specserver.Selection{
		Features:   gendiagFeatureDataModelTest,
		Attributes: append([]datatype.AttributeID{gendiagAttrTotalOperationalHours, gendiagAttrDeviceLoadStatus}, gendiagFaultAttrs...),
		Events:     gendiagFaultEvents,
	})
	gendiagInstFaultsNoFeatures = mustInstance(gendiagdef.Definition, specserver.Selection{
		Attributes: append([]datatype.AttributeID{gendiagAttrTotalOperationalHours, gendiagAttrDeviceLoadStatus}, gendiagFaultAttrs...),
		Events:     gendiagFaultEvents,
	})
)

// GeneralDiagnosticsFeatures is the feature selection of a
// GeneralDiagnostics server, matter.js GeneralDiagnosticsServer.with(…).
type GeneralDiagnosticsFeatures struct {
	// DataModelTest (DMTEST) adds PayloadTestRequest. It is mandatory above
	// a MaxPathsPerInvoke of one ([GeneralDiagnostics.CheckDataModelTest]).
	DataModelTest bool
}

// GeneralDiagnosticsConfig is a GeneralDiagnostics server's
// configuration.
type GeneralDiagnosticsConfig struct {
	// BootReason is the BootReason attribute, supplied by the host's
	// bootstrap (typically [gendiagdef.BootReasonPowerOnReboot] for a cold
	// start, or [gendiagdef.BootReasonSoftwareUpdateCompleted] after an OTA).
	BootReason gendiagdef.BootReasonEnum
	// Features is the feature selection — matter.js
	// GeneralDiagnosticsServer.with(…). nil is matter.js's default
	// selection, DataModelTest (GeneralDiagnosticsServer.ts:51-52,
	// "because we use MaxPathsPerInvoke > 1 by default"); a pointer to the
	// zero value selects none.
	Features *GeneralDiagnosticsFeatures
	// Clock is the clock the server counts its uptime on, from the
	// construction's now; nil is [clock.System].
	Clock clock.Clock
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger

	// RebootCount is the RebootCount attribute: the boots the host
	// counted, this one included (the node counts them in its store).
	// Zero, a host that keeps no count, is what matter.js starts an unset
	// RebootCount at (GeneralDiagnosticsServer.ts:159-163 at effbe2151).
	RebootCount uint16
	// OperationalTime is the operational time earlier process lifetimes
	// accumulated, at full resolution, so a node restarting more often
	// than hourly still accrues TotalOperationalHours: a host persists
	// [GeneralDiagnostics.TotalOperationalTime] and hands it back here at
	// the next start. Negative is zero. Mirrors matter.js
	// GeneralDiagnosticsServer.ts' persisted totalOperationalHoursCounter
	// (milliseconds), from which the totalOperationalHours getter derives
	// Hours.of(counter + elapsed).
	OperationalTime time.Duration

	// NetworkInterfaceType is the InterfaceType every entry of
	// NetworkInterfaces carries: the type of the root's
	// NetworkCommissioning server ([gendiagdef.InterfaceTypeWiFi] for one
	// with the Wi-Fi feature, [gendiagdef.InterfaceTypeThread] for Thread);
	// the zero value ([gendiagdef.InterfaceTypeUnspecified]) is
	// [gendiagdef.InterfaceTypeEthernet].
	NetworkInterfaceType gendiagdef.InterfaceTypeEnum
	// AdvertisedInterfaces names the host interfaces the node's DNS-SD
	// advertiser is restricted to: an entry of NetworkInterfaces is
	// IsOperational when its name is one of them, and every entry is
	// when it is empty.
	AdvertisedInterfaces []string
	// InterfaceCheckInterval is how often the server compares the host's
	// interfaces while their changes are observed: zero is 60 s, matter.js
	// INTERFACE_CHECK_INTERVAL (Network.ts:91-95 at effbe2151); negative
	// disables the comparison, and NetworkInterfaces is then current only
	// on read.
	InterfaceCheckInterval time.Duration

	// Faults is the host's fault port: the server serves
	// ActiveHardwareFaults, ActiveRadioFaults and ActiveNetworkFaults from
	// it, lists HardwareFaultChange, RadioFaultChange and
	// NetworkFaultChange in its EventList, and after each of the source's
	// notifications reads the lists again — on a goroutine of its own,
	// never on the host's stack — and, for each list that changed, reports
	// the attribute and emits its change event with the current and the
	// previous list: what matter.js GeneralDiagnosticsServer's
	// register…Fault / clear…Fault convenience methods drive
	// (GeneralDiagnosticsServer.ts:300-412 at effbe2151) through the
	// lists' $Changed reactors (:173-177). A value a list names twice is
	// served once, at its first place (§11.12.6.6); a value outside its
	// enum, and an entry past the list's maximum (11, 7, 4), is dropped
	// and logged once, as matter.js validates its state against the
	// schema. nil serves no fault list. [GeneralDiagnostics.Stop]
	// detaches it.
	Faults contract.FaultSource

	// UTCClock couples TimeSnapshot to the node's TimeSynchronization
	// cluster: it returns its UTC time, false while it is null. nil (no
	// TimeSynchronization on the node) leaves PosixTimeMs null, as
	// matter.js GeneralDiagnosticsServer.timeSnapshot leaves it. Pass
	// [TimeSynchronization.UTC] when both are mounted.
	UTCClock func() (time.Time, bool)

	// TestEnableKey is the device's test enable key: with one,
	// TestEventTriggersEnabled reads true and TestEventTrigger and
	// PayloadTestRequest accept a request carrying it. A device in the
	// field has none — the specification reserves test event triggers for
	// certification and development (§11.12.6.9). nil or an all-zero key,
	// of any length, is "not enabled", as matter.js derives
	// TestEventTriggersEnabled from the key (GeneralDiagnosticsServer.ts:
	// 144-154 at effbe2151); any other key must be [TestEnableKeySize]
	// bytes long, or the construction fails.
	TestEnableKey []byte
	// TestEventTriggers runs a TestEventTrigger that passed the key check
	// (a node passes its collection of the topology's handlers and the
	// host's). nil supports no trigger and answers each InvalidCommand,
	// matter.js triggerTestEvent's default (GeneralDiagnosticsServer.ts:
	// 231-233 at effbe2151).
	TestEventTriggers contract.TestEventTriggerHandler
}

// NewGeneralDiagnostics returns the server with cfg, its uptime counted
// from the construction.
func NewGeneralDiagnostics(cfg GeneralDiagnosticsConfig) (*GeneralDiagnostics, error) {
	features := GeneralDiagnosticsFeatures{DataModelTest: true}
	if cfg.Features != nil {
		features = *cfg.Features
	}
	var key []byte
	if !allZero(cfg.TestEnableKey) {
		if len(cfg.TestEnableKey) != TestEnableKeySize {
			return nil, fmt.Errorf("core: the test enable key must be %d bytes long, but it has %d", TestEnableKeySize, len(cfg.TestEnableKey))
		}
		key = bytes.Clone(cfg.TestEnableKey)
	}
	g := &GeneralDiagnostics{
		clock:               clock.Or(cfg.Clock),
		bootReason:          cfg.BootReason,
		noDataModelTest:     !features.DataModelTest,
		rebootCount:         cfg.RebootCount,
		baseOperationalTime: max(cfg.OperationalTime, 0),
		utcClock:            cfg.UTCClock,
		testEnableKey:       key,
		testTrigger:         cfg.TestEventTriggers,
		ifaceRules: networkInterfaceRules{
			interfaceType: cfg.NetworkInterfaceType,
			advertised:    slices.Clone(cfg.AdvertisedInterfaces),
		},
	}
	g.log.Store(cfg.Logger)
	g.startTime = g.clock.Now()
	g.opLast = g.startTime
	g.ifWatch = netwatch.New(g.currentClock, g.interfaceSnapshot, g.interfacesChanged)
	switch {
	case cfg.InterfaceCheckInterval < 0:
		g.ifWatch.SetInterval(0)
	case cfg.InterfaceCheckInterval > 0:
		g.ifWatch.SetInterval(cfg.InterfaceCheckInterval)
	}
	// Seed DataVersion at a non-zero sentinel so DataVersionFilter=0 does not
	// produce false-positive cache hits.
	g.dataVersion.Bump()
	// No request: the constructor takes no context, so the first read of
	// the host's faults is an assembly-time read.
	g.attachFaults(context.Background(), cfg.Faults)
	return g, nil
}

// UpTimeSeconds returns the seconds elapsed since the cluster was
// constructed (= daemon start). Daemon shutdown hooks read it to
// compute the operational-hours delta to persist back to the store.
func (g *GeneralDiagnostics) UpTimeSeconds() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return uint64(elapsedSince(g.startTime, g.clock.Now()).Seconds())
}

// TotalOperationalTime is the node's operational time: the persisted base
// plus this process's uptime. TotalOperationalHours is its floor in hours
// (matter.js Hours.of). Persist it, not the attribute, to keep the
// part-hour across a restart.
func (g *GeneralDiagnostics) TotalOperationalTime() time.Duration {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.baseOperationalTime + g.operationalSession()
}

// def is the definition bound to the server's feature selection.
func (g *GeneralDiagnostics) def() *specserver.Elements {
	g.mu.RLock()
	faults := g.faults != nil
	g.mu.RUnlock()
	switch {
	case faults && g.noDataModelTest:
		return gendiagInstFaultsNoFeatures
	case faults:
		return gendiagInstFaults
	case g.noDataModelTest:
		return gendiagInstNoFeatures
	}
	return gendiagInst
}

// CheckDataModelTest holds the feature selection against the node's
// BasicInformation MaxPathsPerInvoke: without DataModelTest a limit above
// one is an error (the feature is mandatory there, Matter 1.6.1 Core
// §11.12.4.1); with it a limit of one logs that the feature could be
// dropped. The owner of both servers calls it when the node comes online.
// Mirrors matter.js GeneralDiagnosticsServer.ts #assertDataModelTest
// (:186-204 at effbe2151), which #online runs (:414-415).
func (g *GeneralDiagnostics) CheckDataModelTest(maxPathsPerInvoke uint16, logger *slog.Logger) error {
	if g.noDataModelTest {
		if maxPathsPerInvoke > 1 {
			return fmt.Errorf("core: the DataModelTest feature is mandatory with a maxPathsPerInvoke of %d; select it with GeneralDiagnosticsFeatures.DataModelTest or set maxPathsPerInvoke to 1", maxPathsPerInvoke)
		}
		return nil
	}
	if maxPathsPerInvoke == 1 && logger != nil {
		logger.Info("matter.general_diagnostics.data_model_test_optional",
			slog.String("reason", "The DataModelTest feature is enabled but is only required when maxPathsPerInvoke is greater than 1; disable it with GeneralDiagnosticsFeatures if you do not want to advertise it"))
	}
	return nil
}

// elapsedSince is the time from start to end, floored at zero: a backward
// clock step would otherwise lower the operational time below what was
// persisted (and wrap the uint32 TotalOperationalHours and the uint64
// SystemTimeMs). Mirrors matter.js GeneralDiagnosticsServer.ts elapsedSince
// (:87-95 at effbe2151).
func elapsedSince(start, end time.Time) time.Duration {
	return max(end.Sub(start), 0)
}

// operationalSession folds the time elapsed since the last checkpoint into
// this process's operational time and returns it; call it with mu held.
// Mirrors matter.js GeneralDiagnosticsServer.ts
// #updateTotalOperationalHoursCounter (:459-467 at effbe2151).
func (g *GeneralDiagnostics) operationalSession() time.Duration {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	now := g.clock.Now()
	g.opSession += elapsedSince(g.opLast, now)
	g.opLast = now
	return g.opSession
}

// Compile-time assertions: GeneralDiagnostics satisfies MatterClusterServer,
// the attribute-lister capability, the event-lister capability, the
// event-receiver (emitter wiring) capability, the command-lister capability,
// and MatterClusterDataVersion.
var (
	_ contract.ClusterServer           = (*GeneralDiagnostics)(nil)
	_ contract.EventReceiver           = (*GeneralDiagnostics)(nil)
	_ contract.ClusterDataVersion      = (*GeneralDiagnostics)(nil)
	_ contract.AttributeChangeNotifier = (*GeneralDiagnostics)(nil)
)

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the per-cluster monotonic counter seeded at construction.
// Mirrors chip's ember dirty-marking in
// src/app/clusters/general-diagnostics-server/ and matter.js behavior
// layer auto-tracking.
func (g *GeneralDiagnostics) MatterDataVersion() datatype.DataVersion {
	return g.dataVersion.Current()
}

// readPlain is MatterRead's read with no request behind it.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (g *GeneralDiagnostics) readPlain(attrID datatype.AttributeID) (any, bool) {
	if attrID == gendiagAttrDeviceLoadStatus {
		// Without an accessing fabric; the provider runs outside g.mu.
		return g.readScoped(context.Background(), attrID)
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	switch attrID {
	case gendiagAttrNetworkInterfaces:
		// The host's interfaces as matter.js lists them
		// (selectNetworkInterfaces): at most 8, an empty list when none
		// qualifies. Read on every read; a change is reported to
		// subscribers by the interface watcher (interfacesChanged).
		return g.listInterfaces(), true
	case gendiagAttrRebootCount:
		// [GeneralDiagnosticsConfig].RebootCount; 0 when persistence is
		// not wired, as matter.js starts an unset RebootCount at 0 and
		// counts the later boots (GeneralDiagnosticsServer.ts:159-163 at
		// effbe2151; W3-clucore-11).
		return g.rebootCount, true
	case gendiagAttrUpTime:
		return uint64(g.upTime().Seconds()), true
	case gendiagAttrTotalOperationalHours:
		// Hours.of(base + uptime): the floor of the whole operational
		// time, so the part-hours of earlier runs add up (matter.js
		// GeneralDiagnosticsServer.ts totalOperationalHours getter).
		total := g.baseOperationalTime + g.operationalSession()
		return uint32(total / time.Hour), true //nolint:gosec // 2^32 hours is ~490,000 years
	// BootReason / ActiveHardwareFaults / ActiveRadioFaults /
	// ActiveNetworkFaults are OPTIONAL on GeneralDiagnostics. matter.js's
	// `examples/device-bridge-onoff` Sample (Apple-pair-success byte-
	// dump) does NOT emit these four — Apple's MTRDevice-
	// Cache appears to treat the presence of empty fault-list arrays
	// as "unexpected schema" and refuses to persist the cluster.
	// BootReason still surfaces via the §11.12.8.4 BootReason event
	// (id 0x0000) on Subscribe-Initial, which Apple parses into
	// `estimated start time forward to ...`. The attribute itself is
	// not needed when the event flows.
	case gendiagAttrBootReason:
		return nil, false
	case gendiagAttrActiveHardwareFaults, gendiagAttrActiveRadioFaults, gendiagAttrActiveNetworkFaults:
		// Served with the host's fault port
		// ([GeneralDiagnosticsConfig].Faults), absent without one.
		if g.faults == nil {
			return nil, false
		}
		return faultList(slices.Clone(g.activeFaults[attrID-gendiagAttrActiveHardwareFaults])), true
	case gendiagAttrTestEventTriggersEnabled:
		// True exactly when a non-zero enable key is configured:
		// matter.js GeneralDiagnosticsServer.ts initialize derives the
		// attribute from deviceTestEnableKey (:143-157 at effbe2151, Core
		// §11.12.6.9).
		return g.testEnableKey != nil, true

	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return g.defLocked().ReadGlobal(attrID)
	}
	return nil, false
}

// defLocked is def with mu held.
func (g *GeneralDiagnostics) defLocked() *specserver.Elements {
	switch {
	case g.faults != nil && g.noDataModelTest:
		return gendiagInstFaultsNoFeatures
	case g.faults != nil:
		return gendiagInstFaults
	case g.noDataModelTest:
		return gendiagInstNoFeatures
	}
	return gendiagInst
}

// MatterWrite always rejects — GeneralDiagnostics is read-only: a served
// attribute answers UNSUPPORTED_WRITE and any other UNSUPPORTED_ATTRIBUTE,
// as the definition judges them.
func (g *GeneralDiagnostics) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := g.def().ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: GeneralDiagnostics is read-only (got attr 0x%04X)", attrID), err)
}

// MatterInvoke handles GeneralDiagnostics commands per Matter §11.12.7.
//
// Implemented:
//   - 0x01 TimeSnapshot — returns SystemTimeMs (monotonic since boot)
//     and PosixTimeMs (wall clock; null when the bridge is pre-time-sync).
//
// TestEventTrigger (0x00) and PayloadTestRequest (0x03, DMTEST) pass one
// enable-key gate (assertEnableKey); without a key
// ([GeneralDiagnosticsConfig].TestEnableKey) both answer ConstraintError.
func (g *GeneralDiagnostics) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	switch cmdID {
	case gendiagCmdTimeSnapshot:
		// SystemTimeMs reads the System Time UpTime reads, so both share
		// one base: matter.js GeneralDiagnosticsServer.ts systemTime
		// (:61-85 at effbe2151), used by timeSnapshot (:235-251), Core
		// §11.12.6.3.
		g.mu.RLock()
		systemMs := uint64(g.upTime().Milliseconds()) //nolint:gosec // G115: upTime is never negative
		g.mu.RUnlock()
		// PosixTimeMs only when the node's TimeSynchronization cluster holds
		// a UTC time: matter.js GeneralDiagnosticsServer.ts timeSnapshot
		// (agent.has(TimeSynchronizationBehavior) && utcTime !== null), and
		// TC-DGGEN-2.4 fails a node that reports one without it.
		resp := TimeSnapshotResponse{SystemTimeMs: systemMs}
		g.mu.RLock()
		utcClock := g.utcClock
		g.mu.RUnlock()
		if utcClock != nil {
			if now, ok := utcClock(); ok && now.UnixMilli() >= 0 {
				posix := uint64(now.UnixMilli()) //nolint:gosec // non-negative, checked above
				resp.PosixTimeMs = &posix
			}
		}
		return resp, nil
	case gendiagCmdPayloadTestRequest:
		if g.noDataModelTest {
			return nil, im.UnsupportedCommandf("core: GeneralDiagnostics PayloadTestRequest needs the DataModelTest feature")
		}
		return g.payloadTestRequest(ctx, fields)
	case gendiagCmdTestEventTrigger:
		return nil, g.testEventTrigger(ctx, fields)
	}
	return nil, im.UnsupportedCommandf("core: GeneralDiagnostics command 0x%02X not supported", cmdID)
}

// upTime is the node's System Time, the time since the node came up, which
// UpTime and TimeSnapshot's SystemTimeMs both read. Mirrors matter.js
// GeneralDiagnosticsServer.ts systemTime (:61-85 at effbe2151): the larger of the
// elapsed time on the monotonic clock and on the wall clock — Go's
// monotonic reading, like Time.nowUs, stops while the host is suspended,
// and the wall clock folds the suspend back in — never below the highest
// value already reported, so a backward wall-clock step (an NTP correction)
// cannot lower it, and never negative.
func (g *GeneralDiagnostics) upTime() time.Duration {
	now := g.clock.Now()
	return g.upTimeFrom(now.Sub(g.startTime), now.Round(0).Sub(g.startTime.Round(0)))
}

// upTimeFrom folds the elapsed monotonic and wall-clock times into UpTime
// against the high-water mark.
func (g *GeneralDiagnostics) upTimeFrom(mono, wall time.Duration) time.Duration {
	up := max(mono, wall, 0)
	for {
		hw := g.upTimeHighWater.Load()
		if int64(up) <= hw {
			return time.Duration(hw)
		}
		if g.upTimeHighWater.CompareAndSwap(hw, int64(up)) {
			return up
		}
	}
}

// SetDeviceLoadProvider wires the source of DeviceLoadStatus. The bridge
// installs its own counters when the cluster is attached to the root
// (bridge.AttachRootClusters); a host only calls this to override them.
// fn gets the read's context, with its cancellation.
func (g *GeneralDiagnostics) SetDeviceLoadProvider(fn func(ctx context.Context, fabricIndex datatype.FabricIndex) gendiagdef.DeviceLoadStruct) {
	g.mu.Lock()
	g.deviceLoad = fn
	g.mu.Unlock()
}

// readScoped is MatterRead's read by its reader for
// DeviceLoadStatus, whose CurrentSubscriptionsForFabric counts the
// accessing fabric's subscriptions; every other attribute reads as
// MatterRead does.
func (g *GeneralDiagnostics) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != gendiagAttrDeviceLoadStatus {
		return g.readPlain(attrID) //nolint:contextcheck // MatterRead is the contract's context-free read; no request state applies
	}
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	g.mu.RLock()
	fn := g.deviceLoad
	g.mu.RUnlock()
	if fn == nil {
		return gendiagdef.DeviceLoadStruct{}, true
	}
	return fn(ctx, fabricIndex), true
}

// MatterRead implements [contract.ClusterServer]: the read of
// [GeneralDiagnostics.readScoped] for a reader its value depends on, and
// [GeneralDiagnostics.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (g *GeneralDiagnostics) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := g.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, g.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return g.readPlain(attrID)
}

// TestEnableKeySize is the length of the EnableKey field and the device's
// test enable key (general-diagnostics.element.ts, "16" octets).
const TestEnableKeySize = 16

// assertEnableKey is the gate of both test commands, so they accept exactly
// when TestEventTriggersEnabled reads true, before any handler runs —
// matter.js GeneralDiagnosticsServer.ts #assertEnableKey (:213-222 at
// effbe2151, before triggerTestEvent at :228; Core §11.12.7.1.1,
// §11.12.7.4): ConstraintError while no key is configured (:214-216), for
// an all-zero key (:217-219) and for a key that does not match
// (:220-222). The comparison covers the whole key in constant time, and a
// key of any length other than 16 bytes never matches (enableKeysMatch,
// :107-111).
func (g *GeneralDiagnostics) assertEnableKey(cmd string, key []byte) error {
	want := g.testEnableKey
	switch {
	case want == nil:
		return spec.Errorf(contract.StatusConstraintError, "core: GeneralDiagnostics %s", cmd+": test event triggers are disabled")
	case allZero(key):
		return spec.Errorf(contract.StatusConstraintError, "core: GeneralDiagnostics %s", cmd+": invalid test enable key, all zeros")
	case len(key) != TestEnableKeySize || len(want) != TestEnableKeySize || subtle.ConstantTimeCompare(key, want) != 1:
		return spec.Errorf(contract.StatusConstraintError, "core: GeneralDiagnostics %s", cmd+": invalid test enable key")
	}
	return nil
}

// testEventTrigger passes the enable-key gate and runs the trigger. Mirrors
// matter.js GeneralDiagnosticsServer.ts testEventTrigger (:225-233 at
// effbe2151): the gate's ConstraintError first, an unsupported trigger
// InvalidCommand (:231-233); a handler's error that carries a status
// answers it, as matter.js answers what triggerTestEvent throws (:228).
func (g *GeneralDiagnostics) testEventTrigger(ctx context.Context, fields any) error {
	key, trigger, ok := decodeTestEventTrigger(fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "core: GeneralDiagnostics TestEventTrigger: malformed fields")
	}
	if err := g.assertEnableKey("TestEventTrigger", key); err != nil {
		return err
	}
	handler := g.testTrigger
	if handler == nil {
		return spec.Errorf(contract.StatusInvalidCommand, "core: GeneralDiagnostics TestEventTrigger: unsupported test event trigger 0x%016X", trigger)
	}
	if err := handler.HandleTestEventTrigger(ctx, trigger); err != nil {
		if specserver.CarriesStatus(err) { // a host's contract.StatusError or an im.StatusCodeError
			return err
		}
		return spec.Errorf(contract.StatusInvalidCommand, "core: GeneralDiagnostics TestEventTrigger 0x%016X: %w", trigger, err)
	}
	return nil
}

// payloadTestRequest implements PayloadTestRequest, mirroring matter.js
// GeneralDiagnosticsServer.ts payloadTestRequest (:253-298 at effbe2151):
// Count's constraint is checked as the schema checks it, the enable key
// passes the gate TestEventTrigger passes (assertEnableKey), and a payload
// too large for one message of the request's exchange is ResourceExhausted
// ([payloadTestResponseFits]). Fields: [0] EnableKey octets, [1] Value
// uint8, [2] Count uint16 (max 2048).
func (g *GeneralDiagnostics) payloadTestRequest(ctx context.Context, fields any) (any, error) {
	key, value, count, ok := decodePayloadTestRequest(fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: GeneralDiagnostics PayloadTestRequest: malformed fields")
	}
	if count > payloadTestMaxCount {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: GeneralDiagnostics PayloadTestRequest: Count above 2048")
	}
	if err := g.assertEnableKey("PayloadTestRequest", key); err != nil {
		return nil, err
	}
	resp := gendiagdef.PayloadTestResponse{Payload: bytes.Repeat([]byte{value}, int(count))}
	if !payloadTestResponseFits(ctx, resp) {
		return nil, spec.Errorf(contract.StatusResourceExhausted, "core: GeneralDiagnostics PayloadTestRequest: response too large")
	}
	return resp, nil
}

// payloadTestResponseFits reports whether resp fits one message of the
// request's exchange. With the exchange's bound stamped
// ([contract.Subject.MaxPayload]) it encodes the InvokeResponse that
// would carry resp alone — not suppressed, MoreChunkedMessages set, the
// command's path with the response command id 0x04 and CommandRef 0 — and
// compares its size, as matter.js does (GeneralDiagnosticsServer.ts:262-292
// at effbe2151: the dummy TlvInvokeResponse, then `responseSize >
// exchange.maxPayloadSize`). The path is the dispatched command's
// ([im.CommandPathFromContext]), the root endpoint without one. Without the
// stamp the Payload is held to [payloadTestMaxResponse].
func payloadTestResponseFits(ctx context.Context, resp gendiagdef.PayloadTestResponse) bool {
	limit := contract.SubjectOf(ctx).MaxPayload
	ok := limit > 0
	if !ok {
		return len(resp.Payload) <= payloadTestMaxResponse
	}
	path := im.ConcreteCommandPath{Cluster: gendiagdef.ClusterID}
	if p, ok := im.CommandPathFromContext(ctx); ok {
		path.Endpoint = p.Endpoint
	}
	path.Command = gendiagCmdPayloadTestResponse
	enc := tlv.NewEncoder()
	im.InvokeResponse{
		MoreChunkedMessages: true,
		Responses:           []im.InvokeResponseEntry{{Path: path, Response: resp, HasResponse: true, HasCommandRef: true}},
	}.MarshalTLV(enc, func(enc *tlv.Encoder, tag tlv.Tag, v any) {
		if r, ok := v.(gendiagdef.PayloadTestResponse); ok {
			r.EncodeTLV(enc, tag)
		}
	})
	encoded, err := enc.Bytes()
	return err == nil && len(encoded) <= limit
}

// decodePayloadTestRequest accepts the generated request the bridge
// decodes or the generic tag-keyed map a host hands over.
func decodePayloadTestRequest(fields any) (key []byte, value uint8, count uint64, ok bool) {
	switch f := fields.(type) {
	case gendiagdef.PayloadTestRequestRequest:
		return f.EnableKey, f.Value, uint64(f.Count), true
	case *gendiagdef.PayloadTestRequestRequest:
		if f != nil {
			return f.EnableKey, f.Value, uint64(f.Count), true
		}
	case map[uint8]any:
		key, _ := f[0].([]byte)
		v, ok1 := f[1].(uint64)
		c, ok2 := f[2].(uint64)
		if ok1 && ok2 && v <= 0xFF {
			return key, uint8(v), c, true
		}
	}
	return nil, 0, 0, false
}

// decodeTestEventTrigger accepts the typed request or the generic
// tag-keyed map the bridge's fields reader produces for it.
func decodeTestEventTrigger(fields any) (enableKey []byte, trigger uint64, ok bool) {
	switch f := fields.(type) {
	case gendiagdef.TestEventTriggerRequest:
		return f.EnableKey, f.EventTrigger, true
	case *gendiagdef.TestEventTriggerRequest:
		if f == nil {
			return nil, 0, false
		}
		return f.EnableKey, f.EventTrigger, true
	case map[uint8]any:
		key, ok1 := f[0].([]byte)
		trigger, ok2 := f[1].(uint64)
		return key, trigger, ok1 && ok2
	}
	return nil, 0, false
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// TimeSnapshotResponse is the TimeSnapshot response.
type TimeSnapshotResponse struct {
	// SystemTimeMs is the bridge's monotonic time since boot,
	// expressed in milliseconds.
	SystemTimeMs uint64
	// PosixTimeMs is wall-clock time (Unix epoch ms), nullable. Set
	// to nil when the bridge has no synchronised wall clock yet.
	PosixTimeMs *uint64
}

// EncodeTLV implements spec.Encodable with the generated codec: a nil
// PosixTimeMs is null.
func (r TimeSnapshotResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	posix := spec.NullOf[uint64]()
	if r.PosixTimeMs != nil {
		posix = spec.ValueOf(*r.PosixTimeMs)
	}
	gendiagdef.TimeSnapshotResponse{SystemTimeMs: r.SystemTimeMs, PosixTimeMs: posix}.EncodeTLV(enc, tag)
}

// ResponseCommand implements spec.ResponsePayload.
func (TimeSnapshotResponse) ResponseCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID) {
	return gendiagdef.TimeSnapshotResponse{}.ResponseCommand()
}

// NetworkInterfaceList is the NetworkInterfaces attribute value; its
// EncodeTLV is the generated NetworkInterface codec, so the bridge encodes
// a []NetworkInterfaceStruct by converting it.
type NetworkInterfaceList []NetworkInterfaceStruct

// EncodeTLV implements spec.Encodable: a nil reachability is null.
func (l NetworkInterfaceList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	nullable := func(b *bool) spec.Nullable[bool] {
		if b == nil {
			return spec.NullOf[bool]()
		}
		return spec.ValueOf(*b)
	}
	out := make(spec.List[gendiagdef.NetworkInterface], len(l))
	for i, n := range l {
		out[i] = gendiagdef.NetworkInterface{
			Name:                            n.Name,
			IsOperational:                   n.IsOperational,
			OffPremiseServicesReachableIPv4: nullable(n.OffPremiseServicesReachableIPv4),
			OffPremiseServicesReachableIPv6: nullable(n.OffPremiseServicesReachableIPv6),
			HardwareAddress:                 n.HardwareAddress,
			IPv4Addresses:                   n.IPv4Addresses,
			IPv6Addresses:                   n.IPv6Addresses,
			Type:                            n.InterfaceType,
		}
	}
	out.EncodeTLV(enc, tag)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable returns the attributes that move: UpTime,
// RebootCount and TotalOperationalHours. BootReason was listed although
// MatterRead does not serve it (W3-clucore-11).
func (g *GeneralDiagnostics) MatterDescribe() contract.ClusterDescription {
	d := g.def().MatterDescribe()
	d.ID = gendiagClusterID
	d.FilteredRead = true
	d.Reportable = []datatype.AttributeID{gendiagAttrRebootCount, gendiagAttrUpTime, gendiagAttrTotalOperationalHours}
	return d
}

// SetMatterEventEmitter implements [contract.EventReceiver].
// Called by the bridge during topology assembly so [EmitBootReason]
// can fire the §11.12.8.4 BootReason event without the cluster holding
// a direct reference to the bridge. Idempotent — re-wiring during
// topology rebuild replaces the emitter cleanly.
func (g *GeneralDiagnostics) SetMatterEventEmitter(emitter contract.EventEmitter) {
	g.mu.Lock()
	g.emitter = emitter
	g.mu.Unlock()
}

// SetEndpoint stamps the endpoint id this GeneralDiagnostics server is
// mounted on. Matter events carry the (endpoint, cluster, event) triple
// so the commissioner can fan them out to the right subscription path.
// The root endpoint is always 0 in standard topologies, but the bridge
// injects the real value here so the cluster does not hard-code it.
func (g *GeneralDiagnostics) SetEndpoint(endpoint datatype.EndpointNumber) {
	g.mu.Lock()
	g.endpoint = endpoint
	g.mu.Unlock()
}

// EmitBootReason fires the Matter §11.12.8.4 BootReason event (id
// 0x0000, priority Critical) via the wired [contract.EventEmitter].
// No-op when the emitter has not been wired yet — the daemon calls this
// once at startup after topology assembly. Mirrors matter.js
// packages/node/src/behaviors/general-diagnostics/
// GeneralDiagnosticsServer.ts where the BootReason event is emitted
// on startup with the persisted boot-reason value. ctx is the host's,
// entered as every host call that changes module state is
// (internal/hostcall.Enter): not abortable, no module request value; the
// event emitter sees it.
func (g *GeneralDiagnostics) EmitBootReason(ctx context.Context) {
	g.mu.RLock()
	emitter := g.emitter
	endpoint := g.endpoint
	bootReason := g.bootReason
	g.mu.RUnlock()
	if emitter == nil {
		g.logger().Warn("matter.general_diagnostics.emit_bootreason_skipped",
			slog.String("reason", "emitter nil — wiring race"))
		return
	}
	g.logger().Info("matter.general_diagnostics.emit_bootreason",
		slog.Any("endpoint", endpoint), slog.Any("boot_reason", bootReason))
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, gendiagClusterID, gendiagEventBootReason,
		gendiagdef.BootReasonEvent{BootReason: bootReason},
		g.def().EventPriority(gendiagEventBootReason))
}

// The list bounds of NetworkInterfaces and of an entry's address lists,
// from the model: "max 8" interfaces, "max 4" IPv4 and "max 8" IPv6
// addresses (matter.js packages/model/src/standard/elements/
// general-diagnostics.element.ts:27, :191, :195 at effbe2151). matter.js
// cuts each list to its bound (GeneralDiagnosticsServer.ts:518, :525,
// :526 at effbe2151).
const (
	maxNetworkInterfaces = 8
	maxIPv4PerIface      = 4
	maxIPv6PerIface      = 8
)

// enumerateNetworkInterfaces lists the host's own interfaces, the
// candidates [selectNetworkInterfaces] chooses from: every non-loopback
// interface with at least one address (matter.js NodeJsNetwork.ts:193-194
// at effbe2151 skips an interface without addresses and an internal one),
// projected into a [NetworkInterfaceStruct]. A failed listing is nil.
//
// InterfaceType and IsOperational follow matter.js's
// GeneralDiagnosticsServer.ts #updateNetworkList at effbe2151. An entry's
// type is the platform's type of the interface, else the root's network
// type — Ethernet unless the root's NetworkCommissioning has the Wi-Fi or
// Thread feature (`type: type ?? networkType`, :527; :477-494). This
// module has no platform mapping of interfaces to types, so every entry
// takes that fallback, the root's network type. matter.js on Node.js never
// reaches it: its platform types every interface Ethernet unless the
// configuration maps the name to another type
// (packages/nodejs/src/net/NodeJsNetwork.ts:184, :195-202;
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:102-126
// passes the type on), so a Wi-Fi root
// serves WiFi here and Ethernet there. An entry is operational when the
// advertiser is not restricted to interfaces or is restricted to it
// (:496-503, :521, mdnsService.limitedToNetInterface, one name there and a
// list here, BD-matterjs-mdns-interface-allowlist).
//
// What this server decides without matter.js:
//
//   - An interface whose hardware address is not 6 or 8 bytes long is
//     skipped: the field is a hwadr, and Go reports no address at all
//     for an interface without one.
//   - IPv4 addresses are emitted as the raw 4-byte form, IPv6 addresses
//     as the raw 16-byte form; link-local (fe80::/10) addresses are kept.
func enumerateNetworkInterfaces(rules networkInterfaceRules) []NetworkInterfaceStruct {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]NetworkInterfaceStruct, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if len(iface.HardwareAddr) != 6 && len(iface.HardwareAddr) != 8 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil || len(addrs) == 0 {
			continue
		}
		entry := NetworkInterfaceStruct{
			Name:            interfaceName(iface.Name),
			IsOperational:   rules.operational(iface.Name),
			InterfaceType:   rules.typeOf(),
			HardwareAddress: append([]byte(nil), iface.HardwareAddr...),
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipnet.IP.To4(); v4 != nil {
				if len(entry.IPv4Addresses) < maxIPv4PerIface {
					entry.IPv4Addresses = append(entry.IPv4Addresses, append([]byte(nil), v4...))
				}
			} else if v6 := ipnet.IP.To16(); v6 != nil {
				if len(entry.IPv6Addresses) < maxIPv6PerIface {
					entry.IPv6Addresses = append(entry.IPv6Addresses, append([]byte(nil), v6...))
				}
			}
		}
		out = append(out, entry)
	}
	return out
}

// networkInterfaceRules is how a host interface becomes an entry of
// NetworkInterfaces. The zero value types every entry Ethernet and calls
// every entry operational.
type networkInterfaceRules struct {
	// interfaceType is InterfaceType for every entry; zero is Ethernet.
	interfaceType gendiagdef.InterfaceTypeEnum
	// advertised are the interfaces the advertiser is restricted to;
	// empty is every interface.
	advertised []string
}

// typeOf is the InterfaceType of every entry.
func (r networkInterfaceRules) typeOf() gendiagdef.InterfaceTypeEnum {
	if r.interfaceType == gendiagdef.InterfaceTypeUnspecified {
		return gendiagdef.InterfaceTypeEthernet
	}
	return r.interfaceType
}

// operational reports whether the interface name is operational: every
// one while the advertiser is not restricted, the advertised ones
// otherwise.
func (r networkInterfaceRules) operational(name string) bool {
	return len(r.advertised) == 0 || slices.Contains(r.advertised, name)
}

// unassignedMAC is the hardware address matter.js reads as "no address
// assigned" (GeneralDiagnosticsServer.ts:507 at effbe2151).
var unassignedMAC = make([]byte, 6)

// selectNetworkInterfaces is matter.js's selection over the host's
// interfaces (GeneralDiagnosticsServer.ts:505-518 at effbe2151): the
// entries with the unassigned MAC are dropped, the operational ones come
// first in their listed order, and the list ends after 8 entries. It adds
// no entry of its own: a host without a qualifying interface serves an
// empty list.
func selectNetworkInterfaces(candidates []NetworkInterfaceStruct) []NetworkInterfaceStruct {
	out := make([]NetworkInterfaceStruct, 0, len(candidates))
	for _, c := range candidates {
		if bytes.Equal(c.HardwareAddress, unassignedMAC) {
			continue
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b NetworkInterfaceStruct) int {
		switch {
		case a.IsOperational && !b.IsOperational:
			return -1
		case !a.IsOperational && b.IsOperational:
			return 1
		}
		return 0
	})
	if len(out) > maxNetworkInterfaces {
		out = out[:maxNetworkInterfaces]
	}
	return out
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb sees
// NetworkInterfaces whenever the host's interfaces change. While at least
// one listener is registered the server compares the interfaces every
// interface check interval ([GeneralDiagnostics.SetInterfaceCheckInterval])
// and reports a change — matter.js GeneralDiagnosticsServer.ts reacts to
// Network.interfacesChanged and reads the interfaces again
// (#interfacesChanged, :447-457 at effbe2151), and the Network polls only
// while observed (Network.ts:142-171). The bridge registers here when it
// mounts the root endpoint.
//
// cb gets the context of the change, without its cancellation.
func (g *GeneralDiagnostics) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	unsub := g.changes.OnAttributeChange(cb)
	// Start and Stop run under obsMu, so a register racing an unregister
	// cannot leave the watcher running with no observer or stopped with one.
	g.obsMu.Lock()
	g.observers++
	if g.observers == 1 {
		g.ifWatch.Start()
	}
	g.obsMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			unsub()
			g.obsMu.Lock()
			g.observers--
			if g.observers == 0 {
				g.ifWatch.Stop()
			}
			g.obsMu.Unlock()
		})
	}
}

// Stop ends the interface comparison: matter.js closes the Network, and
// with it the periodic check, when the node's environment shuts down
// (Network.ts close, :239-244 at effbe2151). The node calls it from Stop,
// after which no listener registers (a stopped node is ErrStopped), so no
// interface check stays armed on its clock; the observer count is not
// reset, a later registration does not restart the watcher. It also
// detaches the host's fault notifier and ends the re-read worker, so a
// removed node emits no fault event; the lists of the last read stay.
func (g *GeneralDiagnostics) Stop() {
	g.ifWatch.Stop()
	g.stopFaults()
}

// currentClock is the server's clock, for the interface watcher.
func (g *GeneralDiagnostics) currentClock() clock.Clock {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.clock
}

// listInterfaces is the NetworkInterfaces value.
func (g *GeneralDiagnostics) listInterfaces() []NetworkInterfaceStruct {
	if g.interfaces != nil {
		return selectNetworkInterfaces(g.interfaces())
	}
	return selectNetworkInterfaces(enumerateNetworkInterfaces(g.ifaceRules))
}

// interfaceSnapshot describes each listed interface by its hardware
// address and addresses, the comparison matter.js's Network makes
// (Network.ts:188-195, :251-254 at effbe2151).
func (g *GeneralDiagnostics) interfaceSnapshot() map[string]string {
	// A failed listing keeps the previous snapshot (nil, the Watcher's
	// contract), as matter.js keeps its state (Network.ts:174-177 at
	// effbe2151); listInterfaces would turn it into an empty list and
	// report a change twice.
	if _, err := net.Interfaces(); err != nil {
		return nil
	}
	out := map[string]string{}
	for _, iface := range g.listInterfaces() {
		v4 := make([]string, 0, len(iface.IPv4Addresses))
		for _, a := range iface.IPv4Addresses {
			v4 = append(v4, net.IP(a).String())
		}
		v6 := make([]string, 0, len(iface.IPv6Addresses))
		for _, a := range iface.IPv6Addresses {
			v6 = append(v6, net.IP(a).String())
		}
		out[iface.Name] = netwatch.Describe(net.HardwareAddr(iface.HardwareAddress).String(), v4, v6)
	}
	return out
}

// faultList is a fault list on the wire: an array of enum8 values.
type faultList []uint8

// EncodeTLV implements spec.Encodable.
func (l faultList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartArray(tag)
	for _, v := range l {
		enc.PutUint(tlv.AnonymousTag(), uint64(v))
	}
	_ = enc.EndContainer()
}

// faultsWorker re-reads the host's fault lists on its own goroutine: the
// host's notification only signals it, so the host may fire it under the
// lock its MatterActiveFaults takes, or synchronously while the server
// subscribes, without deadlocking (contract.FaultSource).
type faultsWorker struct {
	signal chan struct{}
	done   chan struct{}
	exited chan struct{}
	// pending counts the signals sent and not yet read through, so a
	// caller can tell the worker is idle.
	pending atomic.Int32
	// ctx is the context of the latest notification, entered as a host
	// call is (internal/hostcall.Enter): the re-read, the attribute
	// report and the change event run under it.
	ctx atomic.Pointer[context.Context]
}

// notify signals a re-read; one pending signal covers any number of
// notifications, since its read comes after them, and the read runs under
// the latest notification's context.
func (w *faultsWorker) notify(ctx context.Context) {
	ctx = hostcall.Enter(ctx)
	w.ctx.Store(&ctx)
	select {
	case w.signal <- struct{}{}:
		w.pending.Add(1)
	default:
	}
}

// stop ends the worker and waits for its exit.
func (w *faultsWorker) stop() {
	close(w.done)
	<-w.exited
}

// attachFaults attaches the host's fault port at construction
// ([GeneralDiagnosticsConfig].Faults); nil attaches none. ctx is the
// first read's.
func (g *GeneralDiagnostics) attachFaults(ctx context.Context, src contract.FaultSource) {
	if src == nil {
		return
	}
	g.mu.Lock()
	g.faults = src
	gen := g.faultsGen
	g.mu.Unlock()
	// Subscribe, then read: a change before the read is in the read, one
	// after it signals the worker — read first, a change between the two
	// would be neither (review II, R2-P1-core-09).
	w := &faultsWorker{signal: make(chan struct{}, 1), done: make(chan struct{}), exited: make(chan struct{})}
	off := src.OnMatterValueChanged(w.notify)
	lists := g.faultListsOf(src.MatterActiveFaults(ctx))
	g.mu.Lock()
	g.activeFaults, g.faultsUnsub, g.faultsWorker = lists, off, w
	g.mu.Unlock()
	// The worker outlives the first read: each re-read runs under the
	// context the host's notification carried (faultsWorker.notify).
	go g.runFaults(w, gen) //nolint:contextcheck // each re-read takes its notification's ctx, not the assembly read's
}

// runFaults is the worker's loop: one re-read per signal until stopped.
func (g *GeneralDiagnostics) runFaults(w *faultsWorker, gen uint64) {
	defer close(w.exited)
	for {
		select {
		case <-w.done:
			return
		case <-w.signal:
			g.faultsChanged(*w.ctx.Load(), gen)
			w.pending.Add(-1)
		}
	}
}

// faultListsOf is the three lists of f, each without a repeated value, an
// unknown enum value or an entry past the list's maximum; a dropped value
// is logged once per list.
func (g *GeneralDiagnostics) faultListsOf(f contract.Faults) [3][]uint8 {
	enums := [3]*spec.Enum{gendiagdef.HardwareFaultEnumDef, gendiagdef.RadioFaultEnumDef, gendiagdef.NetworkFaultEnumDef}
	limits := [3]int{11, 7, 4} // the lists' constraints, "max 11", "max 7", "max 4"
	var out [3][]uint8
	for i, in := range [3][]uint8{f.Hardware, f.Radio, f.Network} {
		list := make([]uint8, 0, len(in))
		for _, v := range in {
			switch {
			case slices.Contains(list, v):
			case !enumHas(enums[i], v) || len(list) == limits[i]:
				g.warnFault(i, v)
			default:
				list = append(list, v)
			}
		}
		out[i] = list
	}
	return out
}

// enumHas reports whether e names v.
func enumHas(e *spec.Enum, v uint8) bool {
	for i := range e.Values {
		if e.Values[i].Value == uint64(v) {
			return true
		}
	}
	return false
}

// warnFault logs a dropped fault value once per list.
func (g *GeneralDiagnostics) warnFault(list int, v uint8) {
	g.mu.Lock()
	if g.faultsWarned[list] == nil {
		g.faultsWarned[list] = map[uint8]bool{}
	}
	seen := g.faultsWarned[list][v]
	g.faultsWarned[list][v] = true
	g.mu.Unlock()
	if !seen {
		g.logger().Warn("matter.general_diagnostics.fault_dropped", slog.Uint64("event", uint64(gendiagFaultEvents[list])),
			slog.Uint64("value", uint64(v)))
	}
}

// faultsChanged reads the host's lists again and reports each list that
// changed: the attribute to subscribers and its change event with the
// current and the previous list (GeneralDiagnosticsServer.ts
// #triggerActiveHardwareFaultsChangedEvent and siblings, :325-337,
// :363-375, :401-413 at effbe2151). A list that did not change emits
// nothing, as a register of an active fault or a clear of an absent one
// does not change matter.js's state. It runs on the worker only, with no
// lock held across the host's call.
func (g *GeneralDiagnostics) faultsChanged(ctx context.Context, gen uint64) {
	g.mu.RLock()
	src, current := g.faults, g.faultsGen == gen
	g.mu.RUnlock()
	if src == nil || !current {
		return
	}
	next := g.faultListsOf(src.MatterActiveFaults(ctx))
	g.mu.Lock()
	if g.faultsGen != gen {
		g.mu.Unlock()
		return
	}
	prev := g.activeFaults
	g.activeFaults = next
	emitter, endpoint, inst := g.emitter, g.endpoint, g.defLocked()
	g.mu.Unlock()
	for i := range next {
		if slices.Equal(prev[i], next[i]) {
			continue
		}
		attr, event := gendiagFaultAttrs[i], gendiagFaultEvents[i]
		g.dataVersion.Bump()
		g.changes.Notify(ctx, attr)
		if emitter == nil {
			g.logger().Warn("matter.general_diagnostics.fault_event_skipped", slog.Uint64("event", uint64(event)),
				slog.String("reason", "no event emitter wired"))
			continue
		}
		emitter.MatterEmitEvent(ctx, endpoint, gendiagClusterID, event, faultChangeEvent(i, next[i], prev[i]),
			inst.EventPriority(event))
	}
}

// stopFaults detaches the host's notifier and ends the worker; the source
// stays, so the lists keep being served from the last read.
func (g *GeneralDiagnostics) stopFaults() {
	g.mu.Lock()
	unsub, worker := g.faultsUnsub, g.faultsWorker
	g.faultsUnsub, g.faultsWorker = nil, nil
	g.faultsGen++
	g.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if worker != nil {
		worker.stop()
	}
}

// faultChangeEvent is the change event payload of fault list i.
func faultChangeEvent(i int, current, previous []uint8) spec.Encodable {
	switch i {
	case 0:
		return gendiagdef.HardwareFaultChangeEvent{Current: enums[gendiagdef.HardwareFaultEnum](current), Previous: enums[gendiagdef.HardwareFaultEnum](previous)}
	case 1:
		return gendiagdef.RadioFaultChangeEvent{Current: enums[gendiagdef.RadioFaultEnum](current), Previous: enums[gendiagdef.RadioFaultEnum](previous)}
	}
	return gendiagdef.NetworkFaultChangeEvent{Current: enums[gendiagdef.NetworkFaultEnum](current), Previous: enums[gendiagdef.NetworkFaultEnum](previous)}
}

// enums converts a fault list to its enum type.
func enums[E ~uint8](in []uint8) []E {
	out := make([]E, len(in))
	for i, v := range in {
		out[i] = E(v)
	}
	return out
}

// interfacesChanged reports NetworkInterfaces after the interfaces
// changed: the root's own DataVersion advances before the listeners mark
// the attribute dirty (bridge wireAttributeNotifiers), as matter.js
// assigns the re-read list to the attribute state (#updateNetworkList,
// GeneralDiagnosticsServer.ts:469-529 at effbe2151).
func (g *GeneralDiagnostics) interfacesChanged([]string) {
	g.dataVersion.Bump()
	// No request: the interface watcher's own poll; the bridge's hook
	// gives the host the run's values for it (hostcall.NoRequest).
	g.changes.Notify(hostcall.NoRequest(), gendiagAttrNetworkInterfaces)
}

// logger is the GeneralDiagnostics's logger, slog.Default() until SetLogger gives it one.
func (g *GeneralDiagnostics) logger() *slog.Logger {
	if l := g.log.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// maxInterfaceName is the NetworkInterfaceStruct Name field's maximum
// length in bytes, read from its constraint in the generated definition
// ("max 32", parity/schema.json).
var maxInterfaceName = func() int {
	for i := range gendiagdef.NetworkInterfaceDef.Fields {
		if f := &gendiagdef.NetworkInterfaceDef.Fields[i]; f.Name == "Name" && f.Constraint.Max != nil {
			return int(f.Constraint.Max.Int)
		}
	}
	panic("generaldiagnostics: NetworkInterface.Name states no maximum length")
}()

// interfaceName is the OS interface name cut to [maxInterfaceName] bytes,
// never inside a rune: a longer name keeps its longest prefix that fits
// and ends on a rune boundary.
func interfaceName(name string) string {
	if len(name) <= maxInterfaceName {
		return name
	}
	cut := maxInterfaceName
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut]
}
