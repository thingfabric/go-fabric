// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command reference-bridge is a runnable Matter bridge assembled from
// go-fabric's public API.
//
// It bridges a hard-coded fleet of simulated devices — one per surface the
// module serves: lights, a speaker, a fan, a smoke alarm, a pump, a washer,
// a vacuum robot, a thermostat, a blind, a lock, sensors and a button — over
// mDNS, accepts a commissioner over PASE, and serves reads, writes and
// commands over the operational CASE session that follows. It
// exists as the module's second consumer: everything it does, a third-party
// host has to be able to do from the outside, and anything it cannot reach
// without an internal is a defect in the seam rather than in the example.
//
// It is built the way the README points a host at (ADR 0018): one
// node.Config, node.New, one device.New<Type> call per device added to the
// node's Aggregator, and Run. The node performs the bring-up — stores,
// root and Aggregator endpoints, sessions, PASE and CASE, the commissioning
// window, the fabric hooks — in the order bridge/bridge.go documents. What
// stays here is the host's own: its device models and the servers whose
// rules need a host port (fleet*.go), the out-of-band test controls
// (control.go), the OTA applier (ota.go) and the operator's banner. The
// node opens its SQLite file (node.StorePath), builds its DNS-SD
// advertiser (the module's responder, or none with node.MDNSOff),
// loads a vendor attestation chain (node.AttestationFromFiles) and runs the
// health probe (node.Config.Health); it names none of mdns, secure/* or
// bridge for them, and it lists its endpoints through the facade too
// (Node.Topology for the banner's count of bridged devices, Node.Endpoints
// for printTopology). Three things still reach below the facade: the
// thermostat's preset store (store.NewThermostatPresetStore over
// Node.Store), the charger's EnergyEvse with its host port
// (cluster/energy.NewEnergyEvse as the Declare's HostServer).
//
// It is not a product. The identity it advertises is the CSA *test*
// vendor/product pair and the attestation chain is the CSA *test* chain; see
// the README next to this file for what that means.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// CSA test identity. 0xFFF1 is the Connectivity Standards Alliance's test
// vendor block: every commissioner ships the matching test PAA, which is what
// lets this example pair with no vendor-supplied attestation material. It is
// also why nothing built on it may ship — see the README.
const (
	testVendorID  datatype.VendorID = 0xFFF1
	testProductID uint16            = 0x8001
)

// serialNumber only has to be stable across restarts; it seeds the rotating
// device identifier and the derived UniqueID.
const serialNumber = "GOFABRIC-REF-0001"

// exampleVendorName is the node's BasicInformation VendorName. A bridged
// device serves a VendorName only when the host states one
// (device.Options.Vendor): the demo devices have no manufacturer of their
// own, so theirs is not served.
const exampleVendorName = "go-fabric example"

func main() {
	if err := run(); err != nil {
		slog.Error("reference-bridge exited", slog.Any("err", err))
		os.Exit(1)
	}
}

// flags are the daemon's command line.
type flags struct {
	dbPath, listen, tcp, label, salt, logLevel     string
	appPipe, enableKey, otaDir, dcl, thObserve     string
	attestationDir, metricsExpvar                  string
	wifiSimSSIDs                                   string
	otbr, sealKey                                  string
	passcode, discriminator, customFlow            uint
	iterations                                     int
	advertise, osHostName, otaHarness, wifi        bool
	wifiSim                                        bool
	otaProvider, media, mediaMessages, lightSwitch bool
	icdLIT, bridgeSim                              bool
	tlsSim, cameraSim, jointFabricSim              bool
	fabricSyncSim                                  bool
	camera                                         cameraOptions
	icdIdleSeconds, icdActiveMillis                uint
	thermostatSchedules, metricsAnyAddress         bool
	tcRequired, unitTesting, traceLog              bool
	timeSyncFull                                   bool
	dumpSurface                                    bool
	extensions                                     string
	matterVersion                                  string
	specLevel                                      string
	profiles                                       string
	// passcodeErr is a --passcode that did not parse (passcodeValue).
	passcodeErr error
}

func parseFlags() flags {
	var f flags
	flag.StringVar(&f.dbPath, "db", "reference-bridge.db", "SQLite file holding fabrics, credentials and endpoint numbers")
	flag.StringVar(&f.sealKey, "seal-key", "", "seal the secrets of --db under a key outside it (node.StorePath.Sealer, AES-256-GCM): file:<path> holding 64 hex digits, created with a new random key when missing; every later start needs it; see sealkey.go")
	flag.StringVar(&f.listen, "listen", ":5540", "UDP listen address for Matter traffic")
	flag.StringVar(&f.tcp, "tcp", "true", "Matter TCP: true (accept and open connections), false, or incoming / outgoing comma-separated; incoming listens on the UDP port, both are advertised in the operational T key")
	flag.StringVar(&f.label, "label", "go-fabric reference bridge", "operator-visible bridge name (BasicInformation.NodeLabel)")
	f.passcode = 20202021
	flag.Var(passcodeValue{&f.passcode, &f.passcodeErr}, "passcode", "Matter setup passcode (8 digits, not trivially guessable), or @file holding it (a value on the command line is visible to the machine's other users); default $"+passcodeEnv+" when set — change it for anything real")
	flag.UintVar(&f.discriminator, "discriminator", 3840, "12-bit commissioning discriminator")
	flag.UintVar(&f.customFlow, "custom-flow", 0, "the commissioning flow the onboarding payload states: 0 Standard, 1 User-Intent, 2 Custom (node.Commissioning.Flow; flow 1 and 2 print the long manual code with vendor and product id). Under 1 an uncommissioned daemon opens no commissioning window by itself (node.Commissioning.WindowOnDemand): it is not commissionable until the app pipe's UserIntentCommissioningStart opens the window, the user action the flow stands for; see control.go")
	flag.IntVar(&f.iterations, "pbkdf-iterations", 1000, "SPAKE2+ PBKDF2 iteration count")
	flag.StringVar(&f.salt, "pbkdf-salt", "", "SPAKE2+ salt (16-32 bytes); default a random 32-byte salt drawn at each start")
	flag.BoolVar(&f.advertise, "advertise", true, "publish the commissionable mDNS record (false = no discovery, direct address only)")
	flag.StringVar(&f.logLevel, "log-level", "info", "debug, info, warn or error")
	flag.StringVar(&f.appPipe, "app-pipe", "", "TESTING ONLY: named pipe of CHIP-style JSON test commands (button presses, sensor values, …); see control.go")
	flag.StringVar(&f.thObserve, "th-observe", "", "TESTING ONLY: append the commands served by GeneralCommissioning, OperationalCredentials, ThreadBorderRouterManagement and ThreadNetworkDiagnostics with their fields to this file, one JSON object per line, for the certification cases that prove a controller by what this daemon received; the fields include a fabric's identity protection key and a Thread network's key; see observe.go")
	flag.StringVar(&f.enableKey, "enable-key", "", "TESTING ONLY: 16-byte hex test enable key that arms GeneralDiagnostics TestEventTrigger, or @file holding it; see control.go")
	flag.BoolVar(&f.osHostName, "mdns-os-hostname", false, "TESTING ONLY: advertise the OS host name as SRV target instead of the MAC-derived one, for a test host whose LAN interface has no IPv6")
	flag.StringVar(&f.otaDir, "ota-dir", "", "directory OTA images are downloaded to (default: an \"ota\" directory beside --db)")
	flag.BoolVar(&f.otaHarness, "ota-harness", false, "TESTING ONLY: apply a downloaded OTA image in place — report its version as running without a restart, as the CHIP SU cases read it; see ota.go")
	flag.BoolVar(&f.otaProvider, "ota-provider", false, "TESTING ONLY: serve one embedded test OTA image (software version 2 of the test vendor/product) from an OtaProvider endpoint, consent granted unless the app pipe withholds it; see ota_provider.go")
	flag.StringVar(&f.attestationDir, "attestation-dir", "", "directory with a vendor attestation chain — dac.pem, dac-key.pem, pai.pem, cd.der (PEM or DER each, the key PKCS#8 or SEC1) — served instead of the CSA test chain; see attestation.go")
	flag.StringVar(&f.dcl, "dcl", "off", "prod, testnet or off: look the --ota-provider image up in the CSA Distributed Compliance Ledger (sends the requestor's vendor/product id and the offered version to the ledger); see dcl.go")
	flag.BoolVar(&f.wifi, "wifi", false, "TESTING ONLY: serve WiFiNetworkDiagnostics on the root from a simulated Wi-Fi link (fixed values, counters the app pipe steps), stating the RootNode condition WiFi; see wifi.go")
	flag.BoolVar(&f.wifiSim, "wifi-sim", false, "TESTING ONLY: NetworkCommissioning with the Wi-Fi feature instead of Ethernet, over a simulated driver that knows the --wifi-sim-ssid networks, connects to one after a short delay and stays on the Ethernet address; see wifisim.go")
	flag.StringVar(&f.wifiSimSSIDs, "wifi-sim-ssid", defaultWiFiSimSSIDs, "TESTING ONLY, with --wifi-sim: the networks the simulated driver finds and joins, comma-separated ssid:passphrase (an entry without a passphrase takes any); see wifisim.go")
	flag.StringVar(&f.metricsExpvar, "metrics-expvar", "", "address (\"127.0.0.1:9090\") to serve the node's metrics on as /debug/vars, in expvar's JSON shape and without authentication — a non-loopback address is refused unless --metrics-expvar-any-address; off when empty; see metrics.go")
	flag.BoolVar(&f.traceLog, "trace-log", false, "write the node's spans (node.Config.Tracer: the requests it serves, the cluster calls under them, its handshakes) to the log as records at debug level, one per ended span with its name, duration, parent and attributes — shown with --log-level debug; see tracing.go")
	flag.BoolVar(&f.metricsAnyAddress, "metrics-expvar-any-address", false, "serve --metrics-expvar on an address that is not loopback (\":9090\", a LAN address), where anyone who reaches it reads the counters without authentication")
	flag.BoolVar(&f.thermostatSchedules, "thermostat-schedules", false, "serve MatterScheduleConfiguration (week programs) on the demo thermostat; off by default until a live ecosystem pairing is verified (issue #273); see fleet_climate.go")
	flag.BoolVar(&f.tcRequired, "tc-required", false, "TESTING ONLY: serve GeneralCommissioning's TermsAndConditions feature with version 1 and acknowledgement bit 0 (the bitmap 1) required — what the CSA's CGEN cases expect as PIXIT.CGEN.TCRevision / RequiredTCAcknowledgements — and enable the extension "+termsAndConditionsRow+"; a commissioner then has to send SetTCAcknowledgements before CommissioningComplete (chip-tool pairing --tc-acknowledgements 1 --tc-acknowledgements-version 1); see surface.go")
	flag.BoolVar(&f.timeSyncFull, "timesync-full", false, "serve the root TimeSynchronization with the TimeZone, NTPClient and TimeSyncClient features (node.TimeSynchronizationFeatures) and enable the extension "+timeSyncRow+", for the TIMESYNC certification cases; the node's UTC stays the host clock, offset by SetUTCTime — no time source is simulated and no NTP server runs, so NTPServer is not declared; see timesync.go")
	flag.BoolVar(&f.unitTesting, "unit-testing", false, "TESTING ONLY: serve CHIP's UnitTesting cluster (0xFFF1FC05; floatSingle, octetString, structAttr, listLongOctetString) on the Aggregator, endpoint 1, as matter.js's all-clusters test app serves it, for TC-IDM-3.1 and TC-IDM-4.1, whose steps write one attribute per data type, and for TC-IDM-2.1, which looks for a manufacturer-specific cluster; see unit_testing.go")
	flag.StringVar(&f.extensions, "extensions", "", "comma-separated \"Ahead of matter.js\" register IDs to enable (surface.Policies.Extensions, notes/parity/by_design.md), on the node and every device; an unknown ID stops the daemon with the list of known ones; see surface.go")
	flag.StringVar(&f.otbr, "otbr", "", "add a ThreadBorderRouter endpoint over the OpenThread Border Router's REST API at this URL (\"http://[fd00::1]:8081\"); off when empty; see otbr.go")
	flag.BoolVar(&f.media, "media", false, "TESTING ONLY: add a simulated video player (CastingVideoPlayer) and content app (ContentApp) after chip's tv-app, for the media certification families; see media.go")
	flag.BoolVar(&f.mediaMessages, "media-messages", false, "TESTING ONLY, with --media: add Messages to the video player, as chip's tv-app serves it (tv-app.matter endpoint 1); off by default, an option of the composition; connectedhomeip's TC-IDM-10.5 at 043d5633 allows the cluster by the device type's revision (device_conformance_tests.py:423-434), see docs/certifiability.md")
	flag.BoolVar(&f.icdLIT, "icd-lit", false, "TESTING ONLY: make the node a Long Idle Time ICD after matter.js's lit-icd test app — ICD Management with Check-In, User Active Mode Trigger, LIT and Dynamic SIT/LIT on the root, a fixed idle/active cadence and the ICD test event triggers on TestEventTrigger (needs --enable-key) — for the ICD client certification cases; see icd.go")
	flag.UintVar(&f.icdIdleSeconds, "icd-idle-mode-duration", defaultICDIdleSeconds, "with --icd-lit: the IdleModeDuration in seconds (the lit-icd app's --icdIdleModeDuration)")
	flag.UintVar(&f.icdActiveMillis, "icd-active-mode-duration-ms", defaultICDActiveMillis, "with --icd-lit: the ActiveModeDuration in milliseconds (the lit-icd app's --icdActiveModeDurationMs)")
	flag.BoolVar(&f.lightSwitch, "light-switch", false, "TESTING ONLY: add an On/Off Light Switch whose Binding entries the node resolves, and the app-pipe command SendOnOffToBindings that has it send OnOff On or Off to them, for the binding certification cases; turns on the node's client stack; see light_switch.go")
	flag.BoolVar(&f.bridgeSim, "bridge-sim", false, "TESTING ONLY: add the bridge matter.js's bridge test instance simulates after chip's bridge-app — \"Light 1\", \"TempSensor 1\" and \"2\", a battery-powered \"Composed Device\" with two temperature sensors as its parts, \"Action Light 1\"–\"4\" — and the app-pipe commands toggleBridgedLights, warmBridgedTemperatureSensors, renameBridgedLights, addBridgedLight and removeBridgedLight, for the bridge-client certification case TC-BR-4; see bridge_sim.go")
	flag.StringVar(&f.matterVersion, "matter-version", string(defaultVersion), "the Matter version the node and every device serve (surface.Policies.Version), one of "+versionList()+": the whole version, its SpecificationVersion, revisions and definitions included — --spec-level limits optional elements within it. The --db store may be served at another version at the next start; an unknown version stops the daemon with the list; see surface.go")
	flag.StringVar(&f.specLevel, "spec-level", "", "the Matter specification level to compose at (surface.Policies.Level): one of the revisions matter.js has shipped, "+levelList()+" (a newer --matter-version adds its own); the default is the newest patch of --matter-version. Optional elements the level does not know are removed, devices whose type it does not know are withheld and logged, behaviour and ClusterRevision stay the pin's; an unknown level stops the daemon with the list; see surface.go")
	flag.StringVar(&f.profiles, "profile", "", "comma-separated controller profiles to compose for (surface.Policies.Profiles): "+profileList()+". A profile removes only what a Reproduced row of notes/parity/controller_profiles.md names and logs every other row that names a served element as a warning decision; a profile's level applies when --spec-level is not set; an unknown profile stops the daemon with the list; see surface.go")
	flag.BoolVar(&f.tlsSim, "tls-sim", false, "TESTING ONLY: serve TlsCertificateManagement and TlsClientManagement on the root over a software P-256 key store kept in --db, for the TLS certification families and the camera's push transport; see tls.go")
	flag.BoolVar(&f.cameraSim, "camera-sim", false, "TESTING ONLY: add a simulated Camera and Chime after chip's camera-app (no media is captured or sent), and a simulated battery PowerSource on the root, for the camera certification families; with --tls-sim its push transports reach the root's TLS clusters; see camera.go")
	flag.BoolVar(&f.camera.deferredOffer, "camera-deferred-offer", false, "TESTING ONLY, with --camera-sim: answer SolicitOffer with DeferredOffer true, as chip's camera-app does with the same switch; see camera.go")
	flag.BoolVar(&f.camera.testVideoSource, "camera-test-videosrc", false, "TESTING ONLY, with --camera-sim: capture snapshots from a test pattern, as chip's camera-app does with the same switch (without it the simulated camera has no video device); see camera.go")
	flag.BoolVar(&f.camera.testAudioSource, "camera-test-audiosrc", false, "TESTING ONLY, with --camera-sim: chip's camera-app switch to a test audio source; accepted, nothing observable changes (no audio is captured); see camera.go")
	flag.BoolVar(&f.jointFabricSim, "jointfabric-sim", false, "TESTING ONLY: add a JointFabricAdministrator endpoint (Joint Fabric Datastore and Administrator) whose member-node synchronisation is simulated, and turn on the node's client stack for its commissioner reach, for the Joint Fabric certification families; see jointfabric.go")
	flag.BoolVar(&f.fabricSyncSim, "fabric-sync-sim", false, "TESTING ONLY: act as a fabric-synchronizing administrator — CommissionerControl on the Aggregator, and a controller in this process whose nodes are bridged — driven by the app-pipe commands FabricSyncApprove, FabricSyncPairDevice, FabricSyncAddBridge, FabricSyncSyncFrom and FabricSyncRemoveDevice, for the CCTRL, ECOINFO and MCORE_FS certification cases; its fabric lives in memory; see fabric_sync.go")
	flag.BoolVar(&f.dumpSurface, "dump-surface", false, "print the node's served surface — the assembled effective surface of the root, the Aggregator and every endpoint, the clusters the endpoint assembler mounts included, the surface policies' digest, the selected profiles, the effective level and its origin (explicit, profile <name> or pin) and every decision (package surface) — as JSON on stdout and exit, composed as the other flags say on an in-memory store and assembled by starting the node on a loopback UDP port the system assigns, then stopping it: no mDNS record is published and the --db store is not opened; see surface.go")
	flag.Parse()
	if err := passcodeFromEnv(flag.CommandLine); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	return f
}

// checkFlags applies the checks whose message names the flag; the node's
// Config.Validate holds the same ranges again.
func checkFlags(f flags) (passcode uint32, discriminator uint16, err error) {
	if f.discriminator > node.MaxDiscriminator {
		return 0, 0, fmt.Errorf("--discriminator %d exceeds the 12-bit maximum %d", f.discriminator, node.MaxDiscriminator)
	}
	if f.passcodeErr != nil {
		return 0, 0, f.passcodeErr
	}
	// setupPasscodeMax is the Matter §5.1.1.6 upper bound; the narrowing
	// below is safe exactly because of this check.
	const setupPasscodeMax = 99999998
	if f.passcode > setupPasscodeMax {
		return 0, 0, fmt.Errorf("--passcode exceeds the Matter maximum %d", setupPasscodeMax)
	}
	passcode = uint32(f.passcode)
	if err := node.ValidateSetupPIN(passcode); err != nil {
		return 0, 0, fmt.Errorf("--passcode: %w", err)
	}
	if f.customFlow > uint(node.FlowCustom) {
		return 0, 0, fmt.Errorf("--custom-flow %d is not 0 (Standard), 1 (User-Intent) or 2 (Custom)", f.customFlow)
	}
	if f.iterations < node.PBKDFIterationsMin || f.iterations > node.PBKDFIterationsMax {
		return 0, 0, fmt.Errorf("--pbkdf-iterations %d is outside [%d, %d]", f.iterations, node.PBKDFIterationsMin, node.PBKDFIterationsMax)
	}
	if _, err := dclClient(f.dcl); err != nil {
		return 0, 0, err
	}
	// A zero value is a flags struct built without the flag set's defaults.
	moved := func(v, def uint) bool { return v != 0 && v != def }
	if !f.icdLIT && (moved(f.icdIdleSeconds, defaultICDIdleSeconds) || moved(f.icdActiveMillis, defaultICDActiveMillis)) {
		return 0, 0, errors.New("--icd-idle-mode-duration and --icd-active-mode-duration-ms need --icd-lit")
	}
	// IdleModeDuration is 1 s to 18 h, ActiveModeDuration at most the idle
	// duration (node.ICDConfig, Core § 9.16.6.1, § 9.16.6.2).
	if f.icdLIT && (f.icdIdleSeconds < 1 || f.icdIdleSeconds > 64800 || f.icdActiveMillis > f.icdIdleSeconds*1000) {
		return 0, 0, fmt.Errorf("--icd-idle-mode-duration %d s must be 1 to 64800 and --icd-active-mode-duration-ms %d at most it", f.icdIdleSeconds, f.icdActiveMillis)
	}
	return passcode, uint16(f.discriminator), nil
}

// stopWithin is how long an error path waits for the node's stop, as
// [node.Node.Run] does.
const stopWithin = 5 * time.Second

// stopUnstarted stops a node whose start, or a step behind it, failed; the error
// the caller returns is that one.
func stopUnstarted(ctx context.Context, n *node.Node) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWithin)
	defer cancel()
	_ = n.Stop(ctx)
}

func run() error { //nolint:funlen // the composition root: one sequential pass, readable top to bottom
	f := parseFlags()
	level := slog.LevelInfo
	if err := level.UnmarshalText([]byte(f.logLevel)); err != nil {
		return fmt.Errorf("--log-level: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	tcpConfig, err := parseTCPFlag(f.tcp)
	if err != nil {
		return err
	}
	passcode, discriminator, err := checkFlags(f)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if f.dumpSurface {
		return dumpSurface(ctx, f, logger, passcode, discriminator, tcpConfig, os.Stdout)
	}
	n, devices, err := compose(ctx, f, logger, passcode, discriminator, tcpConfig, nil)
	if err != nil {
		return err
	}
	defer devices.icd.stop()
	started := false
	defer func() {
		if !started {
			stopUnstarted(ctx, n)
		}
	}()

	if err := serveMetrics(ctx, f.metricsExpvar, f.metricsAnyAddress, logger); err != nil {
		return fmt.Errorf("--metrics-expvar: %w", err)
	}
	if devices.fabricSync != nil {
		// The simulated administrator's own controller, beside the node.
		ctrl, stopController, err := openFabricSyncController(ctx, devices.surface.Version, logger)
		if err != nil {
			return fmt.Errorf("--fabric-sync-sim: %w", err)
		}
		defer stopController()
		devices.fabricSync.use(ctrl)
	}
	if err := n.Start(ctx); err != nil {
		return err
	}
	started = true
	// The PowerSource parts name their own endpoint, numbered now.
	if err := devices.numberPowerSources(ctx); err != nil {
		logger.Warn("powersource.endpointlist", slog.Any("err", err))
	}
	if err := printPairingInfo(n, discriminator, passcode); err != nil {
		stopUnstarted(ctx, n)
		return err
	}
	printTopology(n)
	if f.appPipe != "" {
		if err := serveAppPipe(ctx, devices, f.appPipe, logger); err != nil {
			stopUnstarted(ctx, n)
			return err
		}
	}

	// Run on a started node waits for ctx and stops it (node.Run is Start,
	// wait, Stop; Start is idempotent).
	if err := n.Run(ctx); err != nil {
		return err
	}
	logger.Info("shutting down")
	return nil
}

// dumpEnv is what a --dump-surface composition runs on instead of the
// daemon's own: an in-memory store and a scratch OTA download directory.
type dumpEnv struct {
	db     *sql.DB
	otaDir string
}

// compose builds the node and its devices from the flags, unstarted — the
// one composition run() starts and --dump-surface reports. dump, when set,
// replaces the store and the OTA directory and disables mDNS.
func compose(ctx context.Context, f flags, logger *slog.Logger, passcode uint32, discriminator uint16, tcpConfig node.TCPConfig, dump *dumpEnv) (*node.Node, *fleet, error) { //nolint:funlen // the composition root: one sequential pass, readable top to bottom
	// The node opens --db itself (node.StorePath) and builds its
	// advertiser: the module's mDNS responder (mdns.NewResponder), which
	// publishes and answers the subtype records too — the
	// `_L<discriminator>._sub` browse a commissioner filtering by discriminator
	// sends (chip-tool's `pairing onnetwork-long`; Apple Home's is recorded in
	// OpenCCU-Loom's CHANGELOG, 0.26.5) — or nothing under --advertise=false.
	policies, err := surfacePolicies(f)
	if err != nil {
		return nil, nil, err
	}
	devices := newFleet(policies)
	devices.thermostat.schedules = f.thermostatSchedules
	otaDownloads := f.otaDir
	if otaDownloads == "" {
		otaDownloads = filepath.Join(filepath.Dir(f.dbPath), "ota")
	}
	if dump != nil {
		otaDownloads = dump.otaDir
	}
	// The daemon's applier (ota.go); it reaches BasicInformation and the
	// requestor once the node has built them.
	applier := &otaApplier{
		vendorID: testVendorID, productID: testProductID,
		dir: otaDownloads, harness: f.otaHarness, logger: logger, life: ctx,
	}
	// Actions on the Aggregator (Aggregator: optional), over the demo
	// scenes (fleet_node.go).
	actions, err := node.NewActions(node.ActionsConfig{Version: matterProfile(policies.Version), Host: devices.actions})
	if err != nil {
		return nil, nil, fmt.Errorf("aggregator actions: %w", err)
	}
	cfg := nodeConfig(f, policies, passcode, discriminator, tcpConfig, applier, actions, logger)
	cfg.Attestation = attestationConfig(f.attestationDir)
	// The listener's verdict every probe interval (node.Config.Health),
	// logged when it fails (Node.OnHealthSample, registered after New).
	cfg.Health = &node.Health{Interval: node.DefaultProbeInterval}
	applyTestWiFi(&cfg, f, devices)
	applyMetrics(&cfg, f.metricsExpvar)
	applyTracing(&cfg, f.traceLog, logger)
	if err := applySealKey(&cfg, f, dump); err != nil {
		return nil, nil, err
	}
	if dump != nil {
		// The surface dump touches neither --db nor the network: it
		// starts the node to assemble the topology (bridge.Bridge.Start
		// assembles before it opens its listener, and no other public
		// path installs a topology), on a loopback port the system
		// assigns.
		cfg.Store = node.StoreDB{DB: dump.db}
		cfg.Network.MDNS = node.MDNSOff{}
		cfg.Network.Listen, cfg.Network.PreferIPv4 = "127.0.0.1:0", true
	}
	if f.otaProvider {
		// The OTA provider with its test image (ota_provider.go), TESTING
		// ONLY.
		images, err := newTestImages()
		if err != nil {
			return nil, nil, err
		}
		devices.otaImages = images
		// The test provider is for every fabric that commissions the daemon:
		// the node writes its ACL entry into no fabric unasked
		// (node.OTAProviderConfig.GrantFabric), and a harness requestor has
		// no administrator to write it.
		cfg.OTAProvider = &node.OTAProviderConfig{
			ImageSource: images, Consent: images,
			GrantFabric: func(node.FabricInfo) bool { return true },
		}
		// The ledger lookup of the offered image (dcl.go), off by default.
		if ledger, err := dclClient(f.dcl); err != nil {
			return nil, nil, err
		} else if ledger != nil {
			cfg.OTAProvider.ImageSource = &ledgerCheckedImages{
				OTAImageSource: images, versions: &node.DCLOTAVersions{Client: ledger, Logger: logger},
				image: func(string) []byte { return images.image }, logger: logger,
			}
		}
	}
	if err := applyObserver(&cfg, f, dump, logger); err != nil {
		return nil, nil, err
	}
	if f.media {
		// The video player and content app (media.go), TESTING ONLY.
		if devices.media, err = newDemoMedia(ctx, policies, logger, f.mediaMessages); err != nil {
			return nil, nil, err
		}
	}
	if f.icdLIT {
		// The node as a LIT ICD with the test app's cadence (icd.go),
		// TESTING ONLY.
		cfg.ICD = icdConfig(f.icdIdleSeconds, f.icdActiveMillis)
		devices.icd = newDemoICD(cfg.ICD, logger)
	}
	if f.lightSwitch {
		// The light switch and its client stack (light_switch.go), TESTING
		// ONLY.
		if devices.lightSwitch, err = newDemoLightSwitch(ctx, devices, logger); err != nil {
			return nil, nil, err
		}
		cfg.Client = &node.ClientConfig{}
	}
	if f.bridgeSim {
		// The simulated bridge (bridge_sim.go), TESTING ONLY.
		if devices.bridgeSim, err = newDemoBridgeSim(ctx, devices); err != nil {
			return nil, nil, err
		}
	}
	if f.cameraSim {
		// The camera and the chime (camera.go), TESTING ONLY.
		devices.camera = newDemoCamera(policies, f.camera, logger)
		// The node as a battery-powered camera: PowerSource with Battery
		// on the root, simulated (fleet_cert.go rootBattery).
		battery, err := rootBattery(policies.Version)
		if err != nil {
			return nil, nil, err
		}
		cfg.RootServers = append(cfg.RootServers, battery)
		devices.rootBattery = true
	}
	if f.jointFabricSim {
		// The Joint Fabric administrator (jointfabric.go), TESTING ONLY.
		devices.jointFabric = newDemoJointFabric(policies, logger)
		applyJointFabric(&cfg)
	}
	applyFabricSync(&cfg, f, devices, logger)
	if f.tlsSim {
		// The root's TLS clusters over a software key store (tls.go),
		// TESTING ONLY.
		devices.tlsKeys = newTLSKeys(logger)
		cfg.TLS = devices.tlsKeys.tlsConfig()
	}
	if f.otbr != "" {
		// The ThreadBorderRouter endpoint (otbr.go), off by default.
		if devices.otbr, err = newDemoBorderRouter(ctx, f.otbr, policies, logger); err != nil {
			return nil, nil, err
		}
		if dump == nil {
			go devices.otbr.watch(ctx)
		}
	}
	if f.unitTesting {
		// CHIP's UnitTesting cluster on the Aggregator (unit_testing.go),
		// TESTING ONLY.
		ut, err := newUnitTesting()
		if err != nil {
			return nil, nil, fmt.Errorf("unit testing: %w", err)
		}
		cfg.AggregatorServers = append(cfg.AggregatorServers, ut)
	}
	// TestEventTrigger, armed by the test enable key (control.go).
	if cfg.TestEventTriggers, err = testEventTriggers(f, devices); err != nil {
		return nil, nil, err
	}
	n, err := assemble(ctx, devices, cfg, applier)
	if err != nil {
		return nil, nil, err
	}
	return n, devices, nil
}

// testEventTriggers is the --enable-key arming: the key and the fleet as
// the host handler of the triggers its simulated devices carry out; the
// zero value without the flag.
func testEventTriggers(f flags, devices *fleet) (node.TestEventTriggers, error) {
	if f.enableKey == "" {
		return node.TestEventTriggers{}, nil
	}
	key, err := enableKeyBytes(f.enableKey)
	if err != nil {
		return node.TestEventTriggers{}, err
	}
	return node.TestEventTriggers{EnableKey: key, Handlers: []contract.TestEventTriggerHandler{devices}}, nil
}

// assemble builds the node for the fleet, unstarted: node.New, the OTA
// applier's handles, the blind's persisted position, one device per fleet
// member under the Aggregator (fleet.endpoints), the set marked complete,
// the app pipe's configuration-version change, and the node-level
// providers that name endpoints by StableKey.
func assemble(ctx context.Context, devices *fleet, cfg node.Config, applier *otaApplier) (*node.Node, error) {
	n, err := node.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	n.OnHealthSample(func(ctx context.Context, s node.HealthSample) {
		if !s.Healthy {
			cfg.Logger.Warn("health.listener", slog.String("note", s.Note))
		}
	})
	ok := false
	defer func() {
		if !ok {
			stopUnstarted(ctx, n)
		}
	}()
	// The simulated Wi-Fi link raises its events on the root's server
	// (nil without --wifi).
	devices.wifi.attach(n.Root().WiFiNetworkDiagnostics)
	attachLightSwitch(devices.lightSwitch, n)
	attachICD(devices.icd, n)
	if applier != nil {
		applier.basicInfo = n.Root().BasicInformation
		applier.requestor = func() *node.OTARequestorServer { return n.Root().OTARequestor }
	}
	restoreBlind(ctx, n.Store(), devices.blind, cfg.Logger)
	devices.lock.auth = n.Store()
	if devices.tlsKeys != nil {
		devices.tlsKeys.attach(ctx, n.Store())
	}
	if devices.camera != nil {
		devices.camera.attach(ctx)
	}
	if devices.jointFabric != nil {
		devices.jointFabric.attach(n.Store())
	}
	if devices.fabricSync != nil {
		devices.fabricSync.attach(n)
	}
	devices.thermostat.attachStore(store.NewThermostatPresetStore(n.Store(), thermostatStoreKey), n.Store())

	eps, err := devices.endpoints(ctx) //nolint:contextcheck // thermo.NewThermostat takes no context; its PresetStore load runs once, at construction
	if err != nil {
		return nil, err
	}
	agg := n.Aggregator()
	if eps, err = addAll(ctx, agg, eps, cfg.Logger); err != nil {
		return nil, err
	}
	// The app pipe's UserIntentCommissioningStart opens the node's own
	// window: the user action --custom-flow 1 waits for.
	devices.openWindow = func(ctx context.Context) error { return n.OpenOwnWindow(ctx, 0) }
	// The app pipe's SimulateConfigurationVersionChange raises every
	// bridged device's ConfigurationVersion, persisted by the node.
	devices.configChange = func() error { //nolint:contextcheck // an app-pipe command, long after the assembly's ctx
		keys := make([]device.SourceKey, 0, len(eps))
		for _, ep := range eps {
			keys = append(keys, ep.Spec().StableKey)
		}
		// One change of the node: each device once, the node once.
		return agg.IncreaseConfigurationVersions(context.Background(), keys...)
	}
	// The simulated bridge adds and removes its lights through the
	// Aggregator (nil without --bridge-sim).
	devices.bridgeSim.attach(agg)
	// PowerSourceConfiguration and the demo actions name endpoints by
	// their StableKey, resolved through the live topology.
	attachNodeProviders(n.Topology, n.Root().PowerSourceConfiguration, devices)
	ok = true
	return n, nil
}

// nodeConfig is the daemon's node.Config: the surface policies, the CSA test
// identity, the flags, and the root's optional labels and locales.
func nodeConfig(f flags, policies surface.Policies, passcode uint32, discriminator uint16, tcp node.TCPConfig,
	applier *otaApplier, actions contract.ClusterServer, logger *slog.Logger,
) node.Config {
	cfg := node.Config{
		Surface: policies,
		Network: node.Network{Listen: f.listen, TCP: tcp, MDNS: mdnsConfig(f)},
		Commissioning: node.Commissioning{
			Passcode: passcode, Discriminator: discriminator,
			PBKDFIterations: pbkdfIterations(f.iterations), Salt: pbkdfSalt(f.salt),
			// The Basic feature (BC), as connectedhomeip's all-clusters app
			// serves it: TC-CADMIN-1.4 and 1.11 exercise
			// OpenBasicCommissioningWindow.
			BasicCommissioning: true,
			// --tc-required: GeneralCommissioning's TermsAndConditions
			// feature, behind the extension surfacePolicies enables.
			TermsAndConditions: termsAndConditions(f),
			// --custom-flow: the flow the payload states, and under
			// User-Intent the window left to the app pipe's
			// UserIntentCommissioningStart (commissioningFlow).
			Flow:           commissioningFlow(f.customFlow),
			WindowOnDemand: commissioningFlow(f.customFlow) == node.FlowUserIntent,
		},
		ProductDescription: node.ProductDescription{VendorID: testVendorID, ProductID: testProductID},
		BasicInformation: node.BasicInformation{
			VendorName:            exampleVendorName,
			ProductName:           "reference-bridge",
			NodeLabel:             f.label,
			SerialNumber:          serialNumber,
			HardwareVersion:       1,
			HardwareVersionString: "1",
			SoftwareVersion:       1,
			SoftwareVersionString: "1",
			ProductAppearance:     satinWhite(),
		},
		// The node opens the SQLite file and applies both schemas
		// (persist.go has the daemon's own settings).
		Store: node.StorePath{Path: f.dbPath},
		// The OTA Software Update Requestor (ADR 0019) on the root, with
		// the daemon's applier (ota.go) and --ota-harness's settings.
		OTA: otaConfig(applier),
		FixedLabels: []fixedlabeldef.LabelStruct{
			{Label: "role", Value: "bridge"},
			{Label: "example", Value: "reference"},
		},
		// The detected values matter.js takes from Intl are this host's
		// choice: en-US, with de-DE supported.
		Locales:           []string{"en-US", "de-DE"},
		AggregatorServers: []contract.ClusterServer{actions},
		// --timesync-full: the TimeSynchronization features (timesync.go).
		TimeSynchronization: timeSynchronization(f),
		// SoftwareDiagnostics' Watermarks feature on the node's heap
		// reading (TC-DGSW-2.3, 3.2).
		HeapWatermarks: true,
		Logger:         logger,
	}
	return cfg
}

// otaConfig is the daemon's OTA requestor: the download directory and the
// daemon's applier. Under --ota-harness (TESTING ONLY) the applier
// consents and applies an image in place (ota.go), so the requestor
// declares CanConsent, and it waits 250 ms after an announcement instead
// of matter.js's random 1-600 s — the matter.js cert requestor's wait
// (OtaRequestorTestInstance.ts:65, :330-335) and its canConsent: true
// (:337-340), at 2fc8945be.
func otaConfig(applier *otaApplier) *node.OTAConfig {
	ota := &node.OTAConfig{Dir: applier.dir, Applier: applier}
	if applier.harness {
		quick := 250 * time.Millisecond
		ota.CanConsent = true
		ota.AnnouncedUpdateQueryDelay = quick
	}
	return ota
}

// commissioningFlow is the --custom-flow value as the node's field;
// checkFlags refused a value above node.FlowCustom, and one is Standard
// here, never a wrapped uint8.
//
// Only the User-Intent flow leaves the window to the host: the flow
// states what the payload says (node.Commissioning.Flow), the window is
// node.Commissioning.WindowOnDemand, and a Custom-flow product may well
// be commissionable from its start.
func commissioningFlow(v uint) node.CommissioningFlow {
	switch v {
	case uint(node.FlowUserIntent):
		return node.FlowUserIntent
	case uint(node.FlowCustom):
		return node.FlowCustom
	}
	return node.FlowStandard
}

// mdnsConfig is the advertiser the node builds: none under
// --advertise=false, the OS host name as SRV target under
// --mdns-os-hostname.
func mdnsConfig(f flags) node.MDNS {
	if !f.advertise {
		return node.MDNSOff{}
	}
	var m node.MDNSResponder
	if f.osHostName {
		if h, err := os.Hostname(); err == nil && h != "" {
			m.HostName = strings.TrimSuffix(h, ".local")
		}
	}
	return m
}

// pbkdfIterations is the --pbkdf-iterations count as the node's field;
// checkFlags refused a count outside [node.PBKDFIterationsMin,
// node.PBKDFIterationsMax], and one is 0 here, which node.Config.Validate
// refuses by name.
func pbkdfIterations(v int) uint32 {
	if v < node.PBKDFIterationsMin || v > node.PBKDFIterationsMax {
		return 0
	}
	return uint32(v)
}

// printPairingInfo writes the onboarding payload to stdout. It goes to stdout
// rather than the log because it is the one thing an operator has to copy.
func printPairingInfo(n *node.Node, discriminator uint16, passcode uint32) error {
	payload, err := n.SetupPayload()
	if err != nil {
		return err
	}
	qr, manual := payload.QR, payload.Manual
	bridged := len(n.Topology().Devices)

	fmt.Printf(`
  go-fabric reference bridge
  --------------------------------------------------------------
  listening on     %s
  bridged devices  %d
  vendor/product   0x%04X / 0x%04X  (CSA TEST identity — not shippable)

  discriminator    %d
  setup passcode   %08d
  manual code      %s
  QR payload       %s

  pair with, e.g.:
    chip-tool pairing onnetwork-long 1 %d %d
  --------------------------------------------------------------

`, n.LocalAddr(), bridged, testVendorID, testProductID,
		discriminator, passcode, manual, qr, passcode, discriminator)
	return nil
}

// printTopology writes the assembled endpoints and their device types to
// stdout after the banner — what a test driver reads to point a case at
// the endpoint that serves its cluster, without a controller of its own.
// Like the banner it is for an operator's eyes too.
func printTopology(n *node.Node) {
	fmt.Print(topologyBlock(n.Endpoints()))
}

// topologyBlock renders the topology block from the node's endpoints
// (node.Node.Endpoints: ascending by endpoint number): one line per
// endpoint with the first entry of its Descriptor DeviceTypeList — the
// device type the assembled endpoint carries, which the Descriptor lists
// first (endpoint/helpers.go listedDeviceTypes;
// TestTopologyBlockIsTheAssembledTree holds the block against the tree).
// Empty for a node that serves no endpoint yet.
func topologyBlock(endpoints []node.EndpointInfo) string {
	if len(endpoints) == 0 {
		return ""
	}
	var b bytes.Buffer
	b.WriteString("  topology\n")
	for i := range endpoints {
		ep := &endpoints[i]
		var deviceType datatype.DeviceTypeID
		if len(ep.DeviceTypes) > 0 {
			deviceType = ep.DeviceTypes[0].ID
		}
		fmt.Fprintf(&b, "    endpoint %3d  device types 0x%04X\n", ep.Endpoint, deviceType)
	}
	b.WriteString("  topology end\n\n")
	return b.String()
}

// deviceTypeRevision reads a device type's revision from the profile of the
// daemon's version v instead of restating it, so a schema regeneration propagates here
// without an edit. A device type the version does not have is a programming
// error in this file, not a runtime condition.
func deviceTypeRevision(v surface.Version, id datatype.DeviceTypeID) uint16 {
	rev, ok := matterProfile(v).DeviceTypeRevision(id)
	if !ok {
		panic(fmt.Sprintf("Matter %s has no device type %#06x", v, id))
	}
	return rev
}
