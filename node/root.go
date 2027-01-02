// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"time"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/store"

	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	ethdiagdef "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/attestation"
)

// Device types of the two system endpoints.
const (
	deviceTypeRootNode   datatype.DeviceTypeID = 0x0016 // Device Library §2.1
	deviceTypeAggregator datatype.DeviceTypeID = 0x000E // Device Library §11.2
)

// Settings keys of the root's and the Aggregator's UserLabel lists, the
// daemon's (root_optional.go:21-28 at b4ea1f96^), so a database the daemon wrote keeps
// its labels under the facade.
const (
	rootUserLabelsKey       = "user_label.root"
	aggregatorUserLabelsKey = "user_label.aggregator"
)

// deviceTypeRevision is the revision of a device type the module builds
// itself at version; every version has them.
func deviceTypeRevision(version *schema.VersionProfile, id datatype.DeviceTypeID) uint16 {
	rev, _ := version.DeviceTypeRevision(id)
	return rev
}

// RootClusters is endpoint 0's server set: matter.js's root endpoint
// composition (ServerNode.ts:276-311) as the reference daemon builds it
// (examples/reference-bridge/wiring.go:93-302 at b4ea1f96^, buildRootClusters, and
// root_optional.go). The fields are the servers a host may read or add a
// callback to ([Node.Root]).
// [RootClusters.Servers] is the mounted set in mount order.
type RootClusters struct {
	BasicInformation           *BasicInformationServer
	AccessControl              *AccessControlServer
	GeneralCommissioning       *GeneralCommissioningServer
	AdministratorCommissioning *AdministratorCommissioningServer
	// NetworkCommissioning is the Ethernet server; nil when
	// [Network].WiFi has a Driver.
	NetworkCommissioning *NetworkCommissioningServer
	// WiFiNetworkCommissioning is the Wi-Fi server, nil unless
	// [Network].WiFi has a Driver.
	WiFiNetworkCommissioning *WiFiNetworkCommissioningServer
	GeneralDiagnostics       *GeneralDiagnosticsServer
	DiagnosticLogs           *DiagnosticLogsServer
	// TimeSynchronization is nil with [TimeSynchronizationOff].
	TimeSynchronization    *TimeSynchronizationServer
	OperationalCredentials *OperationalCredentialsServer
	GroupKeyManagement     *GroupKeyManagementServer
	Groupcast              *GroupcastServer
	Descriptor             *DescriptorServer
	// OTARequestor is nil unless [Config].OTA is set.
	OTARequestor *OTARequestorServer
	// WiFiNetworkDiagnostics is nil unless [Network].WiFi has a Reporter.
	WiFiNetworkDiagnostics *WiFiNetworkDiagnosticsServer
	// PowerSourceConfiguration lists the node's PowerSource endpoints;
	// it starts empty, for the host to fill once the topology exists.
	PowerSourceConfiguration *PowerSourceConfigurationServer
	// ICDManagement is nil unless [Config].ICD is set.
	ICDManagement *ICDManagementServer
	// TLSCertificateManagement and TLSClientManagement are nil unless
	// [Config].TLS is set.
	TLSCertificateManagement *TLSCertificateManagementServer
	TLSClientManagement      *TLSClientManagementServer

	servers []contract.ClusterServer
	// failSafe is the control of GeneralCommissioning's fail-safe, which
	// the node's role received at construction (failSafeRole): the
	// expiries, the PASE arm and the terms reset are the node's, no
	// method of a server a host reaches.
	failSafe *mattercore.FailSafeControl
	// fabrics is the node's count of its fabrics (fabricCountCache),
	// AdministratorCommissioning's FabricCounter, shared with the
	// commissioning window and the bridge.
	fabrics *fabricCountCache
	// bootReason is the GeneralDiagnostics BootReason of this start
	// (startBootReason).
	bootReason gendiagdef.BootReasonEnum
}

// startBootReason is the BootReason of this start: SoftwareUpdateCompleted
// when the node's OTA requestor recorded an update in progress to the
// version basicInfo now serves — the start that update brought about,
// which the requestor reports as VersionApplied (mattercore.OTAUpdateApplied)
// — else the configured one ([Config].BootReason). matter.js leaves the
// value to the application after an update
// (OtaSoftwareUpdateRequestorServer.ts:155-157 at 2fc8945be); the node has
// the record and states it. A record that cannot be read is logged and
// leaves the configured value.
func startBootReason(ctx context.Context, d rootDeps, basicInfo *BasicInformationServer) gendiagdef.BootReasonEnum {
	if d.cfg.OTA == nil || d.st == nil {
		return d.bootReason
	}
	applied, err := mattercore.OTAUpdateApplied(ctx, d.st, basicInfo.OTANodeInformation().SoftwareVersion)
	if err != nil {
		d.logger.WarnContext(ctx, "matter.ota.boot_reason_unknown", slog.Any("err", err))
		return d.bootReason
	}
	if applied {
		return gendiagdef.BootReasonSoftwareUpdateCompleted
	}
	return d.bootReason
}

// Servers returns the mounted set, in mount order.
func (r *RootClusters) Servers() []contract.ClusterServer { return slices.Clone(r.servers) }

// rootDeps is what buildRoot needs from the node under construction.
type rootDeps struct {
	// version is the profile of the node's Matter version.
	version    *schema.VersionProfile
	cfg        *Config
	logger     *slog.Logger
	bootReason gendiagdef.BootReasonEnum
	st         StorePort
	groups     *groups.Manager
	connector  mattercore.OTAProviderConnector
	// wifiDriver is [Network].WiFi's Driver as the node hands it to the
	// Wi-Fi NetworkCommissioning server, unwrapped; nil mounts the
	// Ethernet server. onWiFiConnected runs after each successful join
	// (Node.wifiConnected).
	wifiDriver        contract.WiFiDriver
	onWiFiConnected   func(ctx context.Context)
	onFabricInstalled func(ctx context.Context, fabricIndex datatype.FabricIndex, fabricID datatype.FabricID, nodeID datatype.NodeID, rootPublicKey []byte)
	// onCommissioningComplete runs after the root's own
	// CommissioningComplete handling (the host's observer).
	onCommissioningComplete func(ctx context.Context, fabricIndex datatype.FabricIndex)
	// failSafe holds the fail-safe's participants (failsafe.go): the root's
	// own join it here, the topology's with their topology.
	failSafe *failSafeParticipants
	// advertised are the interfaces the node's own advertiser is
	// restricted to (GeneralDiagnostics' operational interfaces); nil is
	// every interface.
	advertised []string
	// testEnableKey and testEventTriggers are the test enable key and
	// the node's collection of the test event trigger handlers
	// ([TestEventTriggers]); nil arms none.
	testEnableKey     []byte
	testEventTriggers contract.TestEventTriggerHandler
	// logs is DiagnosticLogs' log source (the node's diagnostic ring); nil
	// answers NoLogs.
	logs mattercore.LogProvider
	// saveLater is [Node.saveLater].
	saveLater func(ctx context.Context, what string, err error, save func(ctx context.Context) error)
}

// buildRoot constructs endpoint 0's cluster surface and cross-wires the
// fail-safe hooks, as the daemon's buildRootClusters does
// (wiring.go:93-302 at b4ea1f96^).
func buildRoot(ctx context.Context, d rootDeps) (*RootClusters, error) { //nolint:funlen // one pass over the root's servers, as buildRootClusters
	cfg := d.cfg
	bi := cfg.BasicInformation
	pd := cfg.ProductDescription
	r := &RootClusters{}

	basicInfo, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{
		Version:            d.version,
		VendorName:         bi.VendorName,
		VendorID:           pd.VendorID,
		ProductName:        bi.ProductName,
		ProductID:          pd.ProductID,
		ProductLabel:       bi.ProductLabel,
		ProductAppearance:  bi.ProductAppearance,
		NodeLabel:          bi.NodeLabel,
		HardwareVersion:    bi.HardwareVersion,
		HardwareVersionStr: bi.HardwareVersionString,
		SoftwareVersion:    bi.SoftwareVersion,
		SoftwareVersionStr: bi.SoftwareVersionString,
		SerialNumber:       bi.SerialNumber,
		UniqueID:           bi.UniqueID,
		CapabilityMinima:   cfg.CapabilityMinima,
		MaxPathsPerInvoke:  cfg.Limits.MaxPathsPerInvoke,
		Logger:             d.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("basic information: %w", err)
	}
	// TESTING ONLY (internal/nodeseam.UseSpecificationVersion); 0, every
	// release node's value, leaves the server's own.
	setSpecificationVersion(basicInfo, cfg.specificationVersion)
	r.BasicInformation = basicInfo

	r.bootReason = startBootReason(ctx, d, basicInfo)
	// Before GeneralDiagnostics and DiagnosticLogs, which take its UTC.
	if r.TimeSynchronization, err = d.timeSynchronization(cfg); err != nil { //nolint:contextcheck // the constructor takes no context; it reads the store once
		return nil, err
	}
	if r.GeneralDiagnostics, err = d.generalDiagnostics(ctx, cfg, r.bootReason, r.TimeSynchronization); err != nil {
		return nil, fmt.Errorf("general diagnostics: %w", err)
	}

	// The node plays the fail-safe's role (failSafeRole): the start, the
	// commit and the rollback of a fail-safe context, given to the server at
	// construction, never replaced.
	role := &failSafeRole{participants: d.failSafe, without: cfg.withoutFailSafeHooks}
	if r.GeneralCommissioning, err = newGeneralCommissioning(ctx, d, basicInfo, role); err != nil {
		return nil, err
	}
	generalCom := r.GeneralCommissioning
	r.failSafe = role.ctl

	supportedFabrics := cfg.Limits.SupportedFabrics
	if supportedFabrics == 0 {
		supportedFabrics = defaultSupportedFabrics
	}
	opcredsCfg := mattercore.OpcredsConfig{
		Version:          d.version,
		Logger:           d.logger,
		SupportedFabrics: supportedFabrics,
		// The CASE identity is rebuilt from the freshly written fabric
		// (wiring.go:164-168 at b4ea1f96^).
		OnFabricInstalled: d.onFabricInstalled,
		// The fail-safe's control: the commands' check of the window, and
		// a successful AddNOC re-arms the fail-safe onto its fabric, Matter
		// §11.18.6.8 (wiring.go:169-175 at b4ea1f96^).
		FailSafe: role.ctl,
	}
	if err := withAttestation(ctx, cfg, &opcredsCfg); err != nil {
		return nil, err
	}
	opcredsCfg.Store = d.st
	opcredsCfg.Keystore = cfg.OperationalKeystore
	opcredsCfg.Context = ctx
	r.OperationalCredentials, err = mattercore.NewOperationalCredentials(opcredsCfg) //nolint:contextcheck // New's ctx reaches the constructor as opcredsCfg.Context
	if err != nil {
		return nil, fmt.Errorf("operational credentials: %w", err)
	}

	deviceTypes := []descdef.DeviceTypeStruct{{DeviceType: deviceTypeRootNode, Revision: deviceTypeRevision(d.version, deviceTypeRootNode)}}
	if cfg.OTA != nil {
		r.OTARequestor, err = buildOtaRequestor(d.version, cfg, d.st, d.connector, basicInfo)
		if err != nil {
			return nil, fmt.Errorf("ota requestor: %w", err)
		}
		deviceTypes = append(deviceTypes, mattercore.OTARequestorDeviceType(d.version))
	}
	otaRequestor := r.OTARequestor
	observer := d.onCommissioningComplete
	commissioned := func(ctx context.Context, fabricIndex datatype.FabricIndex) {
		// The node first: its participants keep what the commissioning
		// did, which nothing after it may cost them.
		if observer != nil {
			observer(ctx, fabricIndex)
		}
		if otaRequestor != nil {
			// A query 30 s after a commissioning (wiring.go:207-212 at b4ea1f96^).
			otaRequestor.Commissioned()
		}
	}
	// The limits are given at construction and judged there: one outside
	// its range fails New.
	r.AccessControl, err = mattercore.NewAccessControl(ctx, mattercore.AccessControlConfig{Version: d.version, Store: d.st, Limits: cfg.Limits.accessControl(), Logger: d.logger})
	if err != nil {
		return nil, fmt.Errorf("access control: %w", err)
	}
	r.GroupKeyManagement, err = mattercore.NewGroupKeyManagement(mattercore.GroupKeyMgmtConfig{ //nolint:contextcheck // the constructor takes no context; it repairs the store once
		Version:               d.version,
		Store:                 d.st,
		MaxGroupsPerFabric:    cfg.Limits.MaxGroupsPerFabric,
		MaxGroupKeysPerFabric: cfg.Limits.MaxGroupKeysPerFabric,
		Groups:                d.groups,
		Logger:                d.logger,
		Clock:                 cfg.Clock,
	})
	if err != nil {
		return nil, fmt.Errorf("group key management: %w", err)
	}
	r.Groupcast, err = mattercore.NewGroupcast(mattercore.GroupcastConfig{ //nolint:contextcheck // the constructor takes no context
		Version: d.version,
		Groups:  d.groups, GroupKeyManagement: r.GroupKeyManagement, AccessControl: r.AccessControl,
		Clock: cfg.Clock,
	})
	if err != nil {
		return nil, fmt.Errorf("groupcast: %w", err)
	}
	r.Descriptor, err = mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: d.version, DeviceTypes: deviceTypes})
	if err != nil {
		return nil, fmt.Errorf("root descriptor: %w", err)
	}
	// The node's count of its fabrics, shared by AdministratorCommissioning,
	// the commissioning window and the bridge (wireCommissioningWindow).
	r.fabrics = &fabricCountCache{
		list: func(ctx context.Context) (int, error) {
			recs, err := d.st.ListFabrics(ctx)
			return len(recs), err
		},
		armed: generalCom.FailSafeArmed,
	}
	if r.AdministratorCommissioning, err = mattercore.NewAdministratorCommissioning(mattercore.AdministratorCommissioningConfig{
		Version:            d.version,
		BasicCommissioning: cfg.Commissioning.BasicCommissioning,
		FailSafeArmed:      generalCom.FailSafeArmed,
		VendorIDResolver: func(ctx context.Context, fabricIndex datatype.FabricIndex) datatype.VendorID {
			rec, err := d.st.GetFabric(ctx, fabricIndex)
			if err != nil {
				return 0
			}
			return rec.VendorID
		},
		FabricCounter: r.fabrics.count,
	}); err != nil {
		return nil, fmt.Errorf("administrator commissioning: %w", err)
	}
	// DiagnosticLogs serves RetrieveLogsRequest from the node's diagnostic
	// ring, hands logs over BDX on the requesting session (ADR 0021) and
	// stamps UTCTimeStamp with the root TimeSynchronization's UTC when it
	// is mounted (issue 445).
	logsCfg := mattercore.DiagnosticLogsConfig{Version: d.version, Clock: cfg.Clock, Logger: d.logger, Provider: d.logs, BDX: true}
	if r.TimeSynchronization != nil {
		logsCfg.UTCClock = r.TimeSynchronization.UTC
	}
	if r.DiagnosticLogs, err = mattercore.NewDiagnosticLogs(logsCfg); err != nil {
		return nil, fmt.Errorf("diagnostic logs: %w", err)
	}
	netComm, err := d.networkCommissioning(cfg, r) //nolint:contextcheck // the Wi-Fi server's constructor takes no context; it reads the store once
	if err != nil {
		return nil, err
	}
	d.failSafe.attachRoot(ctx, generalCom, netComm)
	// The facade's callback is the server's first: generalCom is not yet
	// reachable by a host ([Node.Root] hands it out after New), so every
	// host callback registers after it, runs after it and cannot remove
	// it — the stop is dropped.
	generalCom.OnCommissioningComplete(commissioned)

	// IcdManagement is mounted only on an ICD ([Config].ICD): RootNode
	// requires it under "Sit | Lit" (root-node.element.ts:91), which an
	// always-on, mains-powered node is not, and matter.js mounts it on no
	// node that is not an ICD (it is in neither ServerNode.RootEndpoint
	// nor any non-ICD test app). A controller reads its presence as "this
	// node sleeps" (NodePhysicalProperties isIntermittentlyConnected).
	if cfg.ICD != nil {
		//nolint:contextcheck // assembly: the ICD mode machine's events run under the server's own run context (committed(s.life)), not the build's
		if r.ICDManagement, err = buildICDManagement(d.version, cfg, d.st, d.logger); err != nil {
			return nil, fmt.Errorf("root icd management: %w", err)
		}
	}

	if cfg.TLS != nil {
		if r.TLSCertificateManagement, r.TLSClientManagement, err = buildTLS(ctx, d.version, cfg.TLS, d.st, d.logger); err != nil {
			return nil, fmt.Errorf("root %w", err)
		}
	}

	if r.WiFiNetworkDiagnostics, err = buildWiFiDiagnostics(d.version, cfg.Network.WiFi); err != nil {
		return nil, err
	}
	optional, err := buildRootOptional(ctx, d.version, d.st, d.logger, cfg.FixedLabels, cfg.Locales, cfg.TimeFormat, r.WiFiNetworkDiagnostics, cfg.HeapWatermarks)
	if err != nil {
		return nil, fmt.Errorf("root labels and diagnostics: %w", err)
	}
	r.PowerSourceConfiguration, err = mattercore.NewPowerSourceConfiguration(mattercore.PowerSourceConfigurationConfig{Version: d.version})
	if err != nil {
		return nil, fmt.Errorf("root power source configuration: %w", err)
	}
	optional = append(optional, r.PowerSourceConfiguration)

	// The daemon's mount order (wiring.go:285-299 at b4ea1f96^).
	servers := []contract.ClusterServer{
		basicInfo,
		r.AccessControl,
		generalCom,
		r.AdministratorCommissioning,
		netComm,
		r.GeneralDiagnostics,
		r.DiagnosticLogs,
	}
	if r.TimeSynchronization != nil {
		servers = append(servers, r.TimeSynchronization)
	}
	servers = append(servers,
		r.OperationalCredentials,
		r.GroupKeyManagement,
		r.Groupcast,
		r.Descriptor,
	)
	servers = append(servers, r.configured()...)
	servers = append(servers, optional...)
	if servers, err = withRootServers(servers, cfg.RootServers); err != nil {
		return nil, err
	}
	r.servers = servers
	r.Descriptor.SetServerListProvider(clusterIDsOf(r.servers))
	return r, nil
}

// configured are the root servers the configuration adds, in mount
// order: the OTA requestor, ICD Management and the two TLS servers.
func (r *RootClusters) configured() []contract.ClusterServer {
	var out []contract.ClusterServer
	if r.OTARequestor != nil {
		out = append(out, r.OTARequestor)
	}
	if r.ICDManagement != nil {
		out = append(out, r.ICDManagement)
	}
	if r.TLSCertificateManagement != nil {
		out = append(out, r.TLSCertificateManagement, r.TLSClientManagement)
	}
	return out
}

// withAttestation puts the attestation material into opcredsCfg: with
// an AttestationProvider a provider the server calls on the commissioner's
// first ask, never here (OperationalCredentialsServer.ts:561-573), else the
// configured or test material; a host's chain is checked against the
// product description either way (checkProduct).
func withAttestation(ctx context.Context, cfg *Config, opcredsCfg *mattercore.OpcredsConfig) error {
	if provider, ok := cfg.Attestation.(AttestationProvider); ok {
		opcredsCfg.AttestationProvider = func(ctx context.Context) (mattercore.OpcredsAttestation, error) {
			chain, cd, err := provider(ctx)
			if err != nil {
				return mattercore.OpcredsAttestation{}, err
			}
			if err := checkProduct(cfg, chain); err != nil {
				return mattercore.OpcredsAttestation{}, fmt.Errorf("node: attestation provider: %w", err)
			}
			warnTestMaterial(ctx, cfg, "AttestationProvider", chain, cd)
			return attestationMaterialOf(cfg, chain, cd)
		}
		return nil
	}
	material, given := cfg.Attestation.(AttestationMaterial) // nil after resolveAttestation is the test material
	if given {
		warnTestMaterial(ctx, cfg, "AttestationMaterial", material.Chain, material.CertificationDeclaration)
	}
	if err := checkProduct(cfg, material.Chain); err != nil {
		return fmt.Errorf("node: attestation chain: %w", err)
	}
	m, err := attestationMaterialOf(cfg, material.Chain, material.CertificationDeclaration)
	if err != nil {
		return err
	}
	opcredsCfg.DACSigner, opcredsCfg.DAC, opcredsCfg.PAI = m.DACSigner, m.DAC, m.PAI
	opcredsCfg.CertificationDeclaration = m.CertificationDeclaration
	return nil
}

// checkProduct holds a host's chain — AttestationMaterial.Chain at New,
// the one an AttestationProvider returns on the commissioner's ask — to
// the product description, as resolveAttestation holds the one
// AttestationFromFiles loads: matter.js validates every certification against the product,
// whether configured or supplied by a function (DeviceCertification.ts:45,
// :76-77 at 2fc8945be). A nil chain is the test chain built for the
// product, and a product description without ids checks nothing.
func checkProduct(cfg *Config, chain *attestation.Chain) error {
	pd := cfg.ProductDescription
	if chain == nil || (pd.VendorID == 0 && pd.ProductID == 0) {
		return nil
	}
	return validateProduct(chain, pd)
}

// testMaterialFor names what attestationMaterialOf replaces with the CSA
// test material for chain and cd: the parts that are nil.
func testMaterialFor(chain *attestation.Chain, cd []byte) []string {
	var parts []string
	if chain == nil {
		parts = append(parts, "chain")
	}
	if cd == nil {
		parts = append(parts, "certification declaration")
	}
	return parts
}

// warnTestMaterial logs that material a host gave as source leaves a part to
// the CSA test material. A host that gives none chose the test material: the
// start report states it (attestationMaterial) and nothing is logged.
func warnTestMaterial(ctx context.Context, cfg *Config, source string, chain *attestation.Chain, cd []byte) {
	if parts := testMaterialFor(chain, cd); len(parts) > 0 {
		cmp.Or(cfg.Logger, slog.Default()).WarnContext(ctx, "matter.attestation.test_material",
			slog.String("source", source), slog.Any("missing", parts),
			slog.String("detail", "the CSA test material is served in place of what is missing: ecosystems show the node as a test device"))
	}
}

// attestationMaterialOf returns chain and cd, the CSA test material for
// the vendor and product in place of a nil one.
func attestationMaterialOf(cfg *Config, chain *attestation.Chain, cd []byte) (mattercore.OpcredsAttestation, error) {
	pd := cfg.ProductDescription
	if chain == nil {
		var err error
		if chain, err = attestation.BuildTestChainAt(pd.VendorID, pd.ProductID, clock.Or(cfg.Clock).Now()); err != nil {
			return mattercore.OpcredsAttestation{}, fmt.Errorf("attestation chain: %w", err)
		}
	}
	if cd == nil {
		var err error
		if cd, err = attestation.BuildTestCertificationDeclaration(pd.VendorID, pd.ProductID); err != nil {
			return mattercore.OpcredsAttestation{}, fmt.Errorf("certification declaration: %w", err)
		}
	}
	return mattercore.OpcredsAttestation{DACSigner: chain.DACSigner, DAC: chain.DAC, PAI: chain.PAI, CertificationDeclaration: cd}, nil
}

// buildRootOptional constructs the root's optional label, localization
// and diagnostics clusters as the daemon does (root_optional.go:30-82 at b4ea1f96^):
// FixedLabel, UserLabel (persisted), LocalizationConfiguration (locales,
// nil is en-US alone),
// TimeFormatLocalization (the host's [Config].TimeFormat, nil is 24-hour
// and Gregorian), UnitLocalization,
// SoftwareDiagnostics (the Go heap, its watermark with heapWatermarks), the host's WiFiNetworkDiagnostics when
// it has one, and EthernetNetworkDiagnostics (every value null).
func buildRootOptional(ctx context.Context, version *schema.VersionProfile, st Settings, logger *slog.Logger, fixed []fixedlabeldef.LabelStruct, locales []string,
	timeFormatCfg *TimeFormatConfig, wifi *WiFiNetworkDiagnosticsServer, heapWatermarks bool,
) ([]contract.ClusterServer, error) {
	fixedLabel, userLabel, err := buildLabels(ctx, version, st, logger, rootUserLabelsKey, fixed)
	if err != nil {
		return nil, err
	}
	if len(locales) == 0 {
		locales = []string{"en-US"}
	}
	localization, err := mattercore.NewLocalizationConfiguration(mattercore.LocalizationConfigurationConfig{
		Version:          version,
		ActiveLocale:     locales[0],
		SupportedLocales: slices.Clone(locales),
	})
	if err != nil {
		return nil, err
	}
	timeFormat, err := mattercore.NewTimeFormatLocalization(timeFormatCfg.core(version))
	if err != nil {
		return nil, err
	}
	units, err := mattercore.NewUnitLocalization(mattercore.UnitLocalizationConfig{Version: version})
	if err != nil {
		return nil, err
	}
	heap := newRuntimeHeap()
	swdiag := mattercore.SoftwareDiagnosticsConfig{Version: version, Heap: heap}
	if heapWatermarks {
		// The watermark on the heap reading Heap serves ([Config].HeapWatermarks).
		swdiag.Watermarks = heap
	}
	software, err := mattercore.NewSoftwareDiagnostics(swdiag)
	if err != nil {
		return nil, err
	}
	ethernet, err := mattercore.NewEthernetNetworkDiagnostics(mattercore.EthernetNetworkDiagnosticsConfig{
		Version:    version,
		Reporter:   unknownEthernet{},
		Attributes: []datatype.AttributeID{ethdiagdef.AttrPhyRate, ethdiagdef.AttrFullDuplex, ethdiagdef.AttrCarrierDetect},
	})
	if err != nil {
		return nil, err
	}
	servers := []contract.ClusterServer{fixedLabel, userLabel, localization, timeFormat, units, software}
	if wifi != nil {
		servers = append(servers, wifi)
	}
	return append(servers, ethernet), nil
}

// buildLabels constructs one endpoint's FixedLabel and UserLabel, the
// latter restored from and persisted under key (root_optional.go:84-113 at b4ea1f96^).
func buildLabels(ctx context.Context, version *schema.VersionProfile, st Settings, logger *slog.Logger, key string, fixed []fixedlabeldef.LabelStruct) (fixedLabel, userLabel contract.ClusterServer, err error) {
	fixedLabel, err = mattercore.NewFixedLabel(mattercore.FixedLabelConfig{Version: version, Labels: fixed})
	if err != nil {
		return nil, nil, err
	}
	// A store that fails the read fails the build, and New with it: an
	// empty list served in the stored one's place would be stored over
	// it by a controller's read-modify-write. A value that does not decode
	// is logged and served as none.
	var labels []userlabeldef.LabelStruct
	v, ok, err := st.GetSetting(ctx, store.Setting(key))
	if err != nil {
		return nil, nil, fmt.Errorf("node: load %s: %w", key, err)
	}
	if ok {
		if uerr := json.Unmarshal([]byte(v), &labels); uerr != nil {
			labels = nil
			logger.WarnContext(ctx, "label.restore", slog.String("key", key), slog.Any("err", uerr))
		}
		labels = shortenStoredLabels(version, logger, key, labels)
	}
	userLabel, err = mattercore.NewUserLabel(mattercore.UserLabelConfig{
		Version: version,
		Labels:  labels,
		OnWrite: func(ctx context.Context, l []userlabeldef.LabelStruct) error {
			b, err := json.Marshal(l)
			if err != nil {
				return fmt.Errorf("user labels: %w", err)
			}
			return st.SetSetting(context.WithoutCancel(ctx), store.Setting(key), string(b))
		},
	})
	if err != nil {
		return nil, nil, err
	}
	return fixedLabel, userLabel, nil
}

// buildAggregatorClusters constructs endpoint 1, the Aggregator: Identify,
// Descriptor, FixedLabel ("role" "aggregator"), UserLabel and the host's
// extra servers (wiring.go:348-378 at b4ea1f96^). Identify counts down on clk, the
// node's clock; version is the node's Matter version.
func buildAggregatorClusters(ctx context.Context, version *schema.VersionProfile, st Settings, logger *slog.Logger, extra []contract.ClusterServer, ident AggregatorIdentify, clk Clock) ([]contract.ClusterServer, error) {
	descriptor, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: version, DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: deviceTypeAggregator, Revision: deviceTypeRevision(version, deviceTypeAggregator)}}})
	if err != nil {
		return nil, fmt.Errorf("aggregator descriptor: %w", err)
	}
	fixedLabel, userLabel, err := buildLabels(ctx, version, st, logger, aggregatorUserLabelsKey, []fixedlabeldef.LabelStruct{
		{Label: "role", Value: "aggregator"},
	})
	if err != nil {
		return nil, fmt.Errorf("aggregator labels: %w", err)
	}
	identify, err := mattercore.NewIdentify(mattercore.IdentifyConfig{Version: version, Type: ident.Type, Handler: ident.Handler, Clock: clk})
	if err != nil {
		return nil, fmt.Errorf("aggregator identify: %w", err)
	}
	// The host's servers, and the CommissionerControl the node mounts,
	// under the root's rule: a cluster the Aggregator serves already is
	// refused.
	servers, err := withHostServers([]contract.ClusterServer{identify, descriptor, fixedLabel, userLabel}, extra, "Aggregator", "Config.AggregatorServers")
	if err != nil {
		return nil, err
	}
	descriptor.SetServerListProvider(clusterIDsOf(servers))
	return servers, nil
}

// withRootServers appends the host's own root servers ([Config].RootServers);
// a cluster the root serves already is refused.
func withRootServers(servers, extra []contract.ClusterServer) ([]contract.ClusterServer, error) {
	return withHostServers(servers, extra, "root", "Config.RootServers")
}

// withHostServers appends a host's own servers of one endpoint (where),
// configured in field; a cluster the endpoint serves already — its own
// or an earlier one of extra — is refused: one endpoint serves one server
// per cluster.
func withHostServers(servers, extra []contract.ClusterServer, where, field string) ([]contract.ClusterServer, error) {
	for _, srv := range extra {
		id := srv.MatterDescribe().ID
		if slices.ContainsFunc(servers, func(s contract.ClusterServer) bool { return s.MatterDescribe().ID == id }) {
			return nil, fmt.Errorf("node: %s: %s names cluster 0x%04x, which the %s serves already", where, field, id, where)
		}
		servers = append(servers, srv)
	}
	return servers, nil
}

// clusterIDsOf returns a provider over the cluster ids of the mounted
// set, deduplicated and in mount order (wiring.go:380-396 at b4ea1f96^).
func clusterIDsOf(servers []contract.ClusterServer) func(context.Context) []datatype.ClusterID {
	return func(context.Context) []datatype.ClusterID {
		ids := make([]datatype.ClusterID, 0, len(servers))
		seen := make(map[datatype.ClusterID]struct{}, len(servers))
		for _, srv := range servers {
			id := srv.MatterDescribe().ID
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		return ids
	}
}

// heapSampleAge is how long one reading of the Go heap answers the
// SoftwareDiagnostics heap attributes: runtime.ReadMemStats stops the
// world, and a peer that may read the root would otherwise stop it once
// per attribute it reads, at its own request rate.
const heapSampleAge = time.Second

// runtimeHeap reports the Go heap (root_optional.go:115-136 at b4ea1f96^),
// from one reading per heapSampleAge.
type runtimeHeap struct {
	// readMemStats reads the heap (runtime.ReadMemStats); now is the
	// sample's clock (clock.System).
	readMemStats func(*runtime.MemStats)
	now          func() time.Time
	// mu guards at, m and peak: the last reading, when it was taken,
	// and the highest HeapAlloc of the readings since the start or the
	// last ResetWatermarks.
	mu   sync.Mutex
	at   time.Time
	m    runtime.MemStats
	peak uint64
}

func newRuntimeHeap() *runtimeHeap {
	return &runtimeHeap{readMemStats: runtime.ReadMemStats, now: clock.System{}.Now}
}

// read returns the last reading while it is younger than heapSampleAge,
// else a new one.
func (h *runtimeHeap) read() runtime.MemStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readLocked()
}

// readLocked is read with mu held: a new reading raises the watermark.
func (h *runtimeHeap) readLocked() runtime.MemStats {
	if now := h.now(); h.at.IsZero() || now.Sub(h.at) >= heapSampleAge || now.Before(h.at) {
		h.readMemStats(&h.m)
		h.at = now
		h.peak = max(h.peak, h.m.HeapAlloc)
	}
	return h.m
}

// CurrentHeapFree implements mattercore.HeapReporter.
func (h *runtimeHeap) CurrentHeapFree(context.Context) (uint64, error) {
	m := h.read()
	return m.HeapSys - m.HeapReleased - m.HeapAlloc, nil
}

// CurrentHeapUsed implements mattercore.HeapReporter.
func (h *runtimeHeap) CurrentHeapUsed(context.Context) (uint64, error) {
	return h.read().HeapAlloc, nil
}

// CurrentHeapHighWatermark implements mattercore.WatermarkReporter: the
// highest HeapAlloc of the readings since the start or the last
// ResetWatermarks, the current reading included, so never below
// CurrentHeapUsed.
func (h *runtimeHeap) CurrentHeapHighWatermark(context.Context) (uint64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.readLocked()
	return h.peak, nil
}

// ResetWatermarks implements mattercore.WatermarkReporter: the watermark
// restarts at the current reading (within heapSampleAge the last one).
func (h *runtimeHeap) ResetWatermarks(context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.peak = h.readLocked().HeapAlloc
	return nil
}

// unknownEthernet is an Ethernet reporter that has no value: the
// node binds every interface and knows no single link.
type unknownEthernet struct{}

func (unknownEthernet) PHYRate(context.Context) (ethdiagdef.PHYRateEnum, error) {
	return 0, errors.ErrUnsupported
}

func (unknownEthernet) FullDuplex(context.Context) (bool, error) {
	return false, errors.ErrUnsupported
}

func (unknownEthernet) CarrierDetect(context.Context) (bool, error) {
	return false, errors.ErrUnsupported
}

func (unknownEthernet) TimeSinceReset(context.Context) (uint64, error) {
	return 0, errors.ErrUnsupported
}

// networkCommissioning builds the root's NetworkCommissioning: the Wi-Fi
// server over the host's driver, or the Ethernet server.
func (d rootDeps) networkCommissioning(cfg *Config, r *RootClusters) (contract.ClusterServer, error) {
	var err error
	if drv := d.wifiDriver; drv != nil {
		r.WiFiNetworkCommissioning, err = mattercore.NewWiFiNetworkCommissioning(mattercore.WiFiNetworkCommissioningConfig{
			Version: d.version,
			Driver:  drv, OnConnected: d.onWiFiConnected,
			// The committed network survives a restart, as chip's driver
			// keeps it (Linux/NetworkCommissioningWiFiDriver.cpp:135-168 at
			// 043d5633);
			// Node.Start reconnects to it.
			Store: d.st, Logger: d.logger, Clock: cfg.Clock,
		})
		if err != nil {
			return nil, fmt.Errorf("wi-fi network commissioning: %w", err)
		}
		return r.WiFiNetworkCommissioning, nil
	}
	if r.NetworkCommissioning, err = mattercore.NewNetworkCommissioning(mattercore.NetworkCommissioningConfig{Version: d.version}); err != nil {
		return nil, fmt.Errorf("network commissioning: %w", err)
	}
	return r.NetworkCommissioning, nil
}

// generalDiagnostics builds the root GeneralDiagnostics. RebootCount and
// the operational time carry over from the previous boots
// (wiring.go:119-129 at b4ea1f96^). NetworkInterfaces types every entry
// with the root's network — matter.js's fallback for an interface the
// platform gives no type (GeneralDiagnosticsServer.ts:527, :477-494 at
// 2fc8945be), which every entry takes here because the module has no
// platform mapping; matter.js's Node.js platform types every interface
// Ethernet unless configured (cluster/core enumerateNetworkInterfaces) —
// and calls the interfaces the node's own advertiser is restricted to the
// operational ones (:496-503). TimeSnapshot's PosixTimeMs reads ts's UTC
// when the root mounts one.
func (d rootDeps) generalDiagnostics(ctx context.Context, cfg *Config, bootReason gendiagdef.BootReasonEnum, ts *TimeSynchronizationServer) (*GeneralDiagnosticsServer, error) {
	reboots, unsaved, err := countBoot(ctx, d.st)
	if err != nil {
		return nil, err
	}
	if unsaved != nil {
		d.saveLater(ctx, rebootCountSetting, unsaved, func(ctx context.Context) error { return saveBoot(ctx, d.st, reboots) })
	}
	opTime, err := loadOperationalTime(ctx, d.st)
	if err != nil {
		return nil, err
	}
	gc := mattercore.GeneralDiagnosticsConfig{
		Version:    d.version,
		BootReason: bootReason, Features: cfg.GeneralDiagnosticsFeatures, Clock: d.cfg.Clock, Logger: d.logger,
		RebootCount: reboots, OperationalTime: opTime,
		AdvertisedInterfaces:   d.advertised,
		InterfaceCheckInterval: cfg.Network.InterfaceCheck,
		Faults:                 cfg.Faults, // nil serves no fault list
		TestEnableKey:          d.testEnableKey,
		TestEventTriggers:      d.testEventTriggers,
	}
	if cfg.Network.WiFi != nil {
		gc.NetworkInterfaceType = gendiagdef.InterfaceTypeWiFi
	}
	if ts != nil {
		gc.UTCClock = ts.UTC
	}
	return mattercore.NewGeneralDiagnostics(gc) //nolint:contextcheck // assembly: the interface watcher's changes carry hostcall.NoRequest
}

// timeSynchronization builds the root TimeSynchronization: without
// features, or with [TimeSynchronizationFeatures]' on the node's store;
// nil with [TimeSynchronizationOff].
func (d rootDeps) timeSynchronization(cfg *Config) (*TimeSynchronizationServer, error) {
	off, tc := timeSynchronizationOf(cfg.TimeSynchronization)
	if off {
		return nil, nil
	}
	var c mattercore.TimeSynchronizationConfig
	if tc != nil {
		c = *tc
		c.Store, c.Logger = d.st, cmp.Or(c.Logger, d.logger)
	}
	c.Version, c.Clock = d.version, cfg.Clock
	ts, err := mattercore.NewTimeSynchronization(c)
	if err != nil {
		return nil, fmt.Errorf("time synchronization: %w", err)
	}
	return ts, nil
}

// buildWiFiDiagnostics is the root's WiFiNetworkDiagnostics server of
// [Network].WiFi; nil without one.
func buildWiFiDiagnostics(version *schema.VersionProfile, wifi *WiFi) (*WiFiNetworkDiagnosticsServer, error) {
	if wifi == nil || wifi.Reporter == nil {
		return nil, nil //nolint:nilnil // no Wi-Fi interface, no server
	}
	srv, err := mattercore.NewWiFiNetworkDiagnostics(mattercore.WiFiNetworkDiagnosticsConfig{
		Version:  version,
		Reporter: wifi.Reporter, Features: wifi.Features, Attributes: wifi.Attributes,
	})
	if err != nil {
		return nil, fmt.Errorf("root wifi diagnostics: %w", err)
	}
	return srv, nil
}

// newGeneralCommissioning builds the root's GeneralCommissioning server
// and restores the committed terms-and-conditions acceptance from the
// node's store ([Commissioning].TermsAndConditions).
func newGeneralCommissioning(ctx context.Context, d rootDeps, basicInfo *BasicInformationServer, role *failSafeRole) (*GeneralCommissioningServer, error) {
	cfg := d.cfg
	gc, err := mattercore.NewGeneralCommissioning(mattercore.GeneralCommissioningConfig{
		Version:                      d.version,
		Logger:                       d.logger,
		LocationCapability:           cfg.Commissioning.locationCapability(),
		SupportsConcurrentConnection: true,
		BasicInformation:             basicInfo,
		RefuseCountryCodeChange:      cfg.Commissioning.RefuseCountryCodeChange,
		CountryCodeWhitelist:         cfg.Commissioning.CountryCodeWhitelist,
		TermsAndConditions:           cfg.Commissioning.TermsAndConditions.core(),
		Settings:                     d.st,
		Clock:                        cfg.Clock,
		FailSafeContext:              role,
	})
	if err != nil {
		return nil, fmt.Errorf("general commissioning: %w", err)
	}
	if err := role.ctl.RestoreTermsAcceptance(ctx); err != nil {
		// A malformed stored acceptance reads as none: the commissioner
		// acknowledges the terms again (TCAcknowledgementsRequired true);
		// the node starts.
		d.logger.WarnContext(ctx, "node.terms.restore", slog.Any("err", err))
	}
	return gc, nil
}

// failSafeRole is the node's part of the root's fail-safe
// ([mattercore.FailSafeContext]), given to GeneralCommissioning at
// construction (wiring.go:182-196 at b4ea1f96^): a fresh fail-safe context
// starts with OperationalCredentials' rollback of what an earlier one left
// pending, before its arm is recorded, so an arm from a fabric whose
// earlier rollback it lands arms nothing. CommissioningComplete commits the fabric row
// the fail-safe's NOC command wrote, as its last store write, after what a participant
// must store before it. The expiry rolls OperationalCredentials back, then the
// participants (failsafe.go). The Go method set is this module's own; the name follows
// matter.js's ServerNodeFailsafeContext, the node's subclass of FailsafeContext
// (packages/node/src/behaviors/general-commissioning/ServerNodeFailsafeContext.ts:16).
type failSafeRole struct {
	// ctl is the fail-safe's control, bound by NewGeneralCommissioning.
	ctl *mattercore.FailSafeControl
	// participants are the node's fail-safe participants (failsafe.go).
	participants *failSafeParticipants
	// without leaves the named paths out, TESTING ONLY
	// (Config.withoutFailSafeHooks).
	without failSafeHooks
}

var _ mattercore.FailSafeContext = (*failSafeRole)(nil)

// BindFailSafe implements [mattercore.FailSafeContext].
func (r *failSafeRole) BindFailSafe(c *mattercore.FailSafeControl) { r.ctl = c }

// FailSafeStarting implements [mattercore.FailSafeContext]:
// OperationalCredentials' pending state, through the control
// (FailSafeControl.PrepareCredentials).
func (r *failSafeRole) FailSafeStarting(ctx context.Context) []datatype.FabricIndex {
	if r.without.has(failSafeHookStarting) {
		return nil
	}
	return r.ctl.PrepareCredentials(ctx)
}

// FailSafeCommit implements [mattercore.FailSafeContext]: the
// participants' writes, then the fabric row
// (FailSafeControl.CommitCredentials). A row that is not committed takes
// them back.
func (r *failSafeRole) FailSafeCommit(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	if r.without.has(failSafeHookCommit) {
		complete(nil)
		return
	}
	r.ctl.CommitCredentials(ctx, func(commitFabric func(ctx context.Context) error) {
		complete(func(ctx context.Context) error {
			undo, err := r.participants.prepareCommit(ctx)
			if err != nil || commitFabric == nil {
				return err
			}
			if err := commitFabric(ctx); err != nil {
				undo(context.WithoutCancel(ctx))
				return err
			}
			return nil
		})
	})
}

// FailSafeExpired implements [mattercore.FailSafeContext]:
// OperationalCredentials' rollback, with which the PASE sessions close, then the
// participants.
func (r *failSafeRole) FailSafeExpired(ctx context.Context, e mattercore.FailSafeExpiry) {
	fi := expiredFabric(e)
	if !r.without.has(failSafeHookExpiry) {
		// The participants are reverted also when the credentials' rollback,
		// which reaches the store and the fabric's removal, panics.
		r.participants.contain("credentials_rollback", func() { r.ctl.RollBackCredentials(ctx, fi) })
	}
	r.participants.expired(ctx, fi)
}

// expiredFabric is the fabric the expired fail-safe was armed for at its
// end — the one an AddNOC under it added, else the one whose session armed
// it (0 for PASE): the fabric OperationalCredentials' rollback and the
// participants are handed. Neither chooses by it: the rollback rolls back
// every row the store lists as pending, and the participants revert their
// own state. So an AddNOC the expiry overtook before it re-stamped the
// fail-safe — reported as the armed fabric, its row pending — is rolled
// back all the same.
func expiredFabric(e mattercore.FailSafeExpiry) datatype.FabricIndex {
	if e.AddedFabric != 0 {
		return e.AddedFabric
	}
	return e.ArmedFabric
}

// failSafeHooks names the paths of the node's fail-safe role
// (failSafeRole) that clear the pending credential state:
// CommissioningComplete's commit (CommitCredentials), a fresh fail-safe's start
// (PrepareCredentials) and the fail-safe's expiry (RollBackCredentials).
// Config.withoutFailSafeHooks, TESTING ONLY, leaves the named ones out.
type failSafeHooks uint8

const (
	failSafeHookCommit failSafeHooks = 1 << iota
	failSafeHookStarting
	failSafeHookExpiry
)

func (h failSafeHooks) has(hook failSafeHooks) bool { return h&hook != 0 }
