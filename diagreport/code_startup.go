// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

// The startup codes: why a start failed (the store, the socket, the
// host's wiring, the attestation files) or started degraded (IPv6,
// multicast, DNS-SD, the fabrics). [CodeHostNoIPv6],
// [CodeMDNSSendFailed], [CodeMDNSSelfUnresolvable] and
// [CodeClockImplausible] are shared with the pairing and reachability
// reports.
const (
	CodeStoreLocked                Code = "store-locked"
	CodeStoreSchemaNewer           Code = "store-schema-newer"
	CodeStoreMissing               Code = "store-missing"
	CodeStoreCorrupt               Code = "store-corrupt"
	CodeStoreForeignKeysOff        Code = "store-foreign-keys-off"
	CodeStoreSealKeyMissing        Code = "store-seal-key-missing"
	CodeStoreSealKeyMismatch       Code = "store-seal-key-mismatch"
	CodeStoreOpenFailed            Code = "store-open-failed"
	CodeStoreMigrationFailed       Code = "store-migration-failed"
	CodePortInUse                  Code = "port-in-use"
	CodeListenAddressUnavailable   Code = "listen-address-unavailable"
	CodePortBindDenied             Code = "port-bind-denied"
	CodeHostWiringIncomplete       Code = "host-wiring-incomplete"
	CodeAttestationFilesInvalid    Code = "attestation-files-invalid"
	CodeAttestationProductMismatch Code = "attestation-product-mismatch"
	CodeStartFailed                Code = "start-failed"
	CodeHostNoMulticastInterface   Code = "host-no-multicast-interface"
	CodeMulticastJoinFailed        Code = "multicast-join-failed"
	CodeMDNSPortUnavailable        Code = "mdns-port-unavailable"
	CodeMDNSPublishFailed          Code = "mdns-publish-failed"
	CodeMDNSNameConflict           Code = "mdns-name-conflict"
	CodeInterfaceNotFound          Code = "interface-not-found"
	CodeInterfaceFiltered          Code = "interface-filtered"
	CodeInterfaceNoAddresses       Code = "interface-no-addresses"
	CodeFabricLoadFailed           Code = "fabric-load-failed"
	CodeFabricLoadFailedAll        Code = "fabric-load-failed-all"
	CodeStartIncomplete            Code = "start-incomplete"
)

// The startup findings ([Finding] codes, not diagnoses): properties of the
// start that stand beside a diagnosis.
const (
	CodeMulticastJoinPartial Code = "multicast-join-partial"
	CodeContainerNetwork     Code = "container-network"
	CodeAttestationTestChain Code = "attestation-test-chain"
	// CodeStoreUnlocked: the operating system offers no instance lock, so
	// a second process on the database file is not refused.
	CodeStoreUnlocked Code = "store-unlocked"
	// CodeProbeNotRun: a check did not run or could not observe what it
	// checks; its evidence says why. It is never a pass.
	CodeProbeNotRun Code = "probe-not-run"
	// CodeCommissioningUnfinished: the controller ended, or the device fell
	// silent, before the end of a commissioning was known; the finding names
	// the nodes.
	CodeCommissioningUnfinished Code = "commissioning-unfinished"
	// CodeCertificateExpiring: the validity of the fabric's root or
	// intermediate certificate ends within a year, or has ended. Nothing
	// renews them.
	CodeCertificateExpiring Code = "certificate-expiring"
	// CodeCertificateNotRenewed: the start could not make or store the
	// controller's new operational key and certificate and goes on with the
	// stored ones. Every start tries again.
	CodeCertificateNotRenewed Code = "certificate-not-renewed"
)

// The startup report's guided steps.
var (
	hintSecondInstance  = StepHint{"second-instance", "Stop the other process that has the database open (a second instance of this software, a backup, an sqlite3 shell), then start again."}
	hintNewerRelease    = StepHint{"newer-release", "This database was written by a newer release: run that release again, or restore the snapshot taken before the update. Do not delete the database."}
	hintRestoreSnapshot = StepHint{"restore-snapshot", "Restore the database from a snapshot (store.Restore); by hand, first delete the database's -wal, -shm and -journal files, which would damage the copy. Without a snapshot the fabrics are lost and every ecosystem must pair the device again."}
	hintStoreMissing    = StepHint{"store-missing", "Check the database path and that its volume is mounted: the file is missing, empty, or was never used. Only for a first start, allow a new database in the host's settings."}
	hintForeignKeys     = StepHint{"foreign-keys", "Open the database handle with foreign_keys(1) on every connection (store.OpenSQLite does)."}
	hintSealKey         = StepHint{"seal-key", "Supply the key the database was sealed with; without it the credentials in it cannot be read."}
	hintStorePath       = StepHint{"store-path", "Check the database path: that the directory exists, is writable by this process, and that the disk is neither full nor read-only."}
	hintReportStore     = StepHint{"report-store", "Do not delete the database; keep a copy and report the failed step with this report."}
	hintOtherMatter     = StepHint{"other-matter", "Stop the other process on the port (a second instance, another Matter device or bridge on this host), or configure another port."}
	hintListenAddress   = StepHint{"listen-address", "Correct the configured listen address: it is not an address of this host (any more)."}
	hintBindPolicy      = StepHint{"bind-policy", "The system refused the port: check the container or sandbox policy, and that a port below 1024 is allowed to this process."}
	hintHostWiring      = StepHint{"host-wiring", "The application embedding this software leaves a required part unwired: report it to its developer with this report."}
	hintAttestationFile = StepHint{"attestation-files", "Check the configured attestation files (DAC, its key, PAI, Certification Declaration): that they exist, load, and belong to this product's vendor and product id."}
	hintResumePairing   = StepHint{"resume-pairing", "Resume the pairing of the named device while it is on. If that fails for good, the device is not on the fabric: remove it here and pair it again."}
	hintNewFabric       = StepHint{"new-fabric", "Plan a new fabric: reset this controller and pair the devices again. A device that checks the dates may refuse the controller once the certificate has ended."}
	hintRenewal         = StepHint{"certificate-renewal", "Act on the error: make room on the disk or make the database writable, or bring the certificate signer back. Then restart the controller; each start tries again."}
	hintStartReport     = StepHint{"start-report", "Report the failed start with this report."}
	hintNetworkUp       = StepHint{"network-up", "Check that a network interface other than loopback is up; a container needs host networking."}
	hintJoinErrno       = StepHint{"join-errno", "Act on the error the join returned: the interface went away (ENODEV), a membership is stale (EADDRINUSE: restart), the membership limit is reached (ENOBUFS), or a policy refuses it (EPERM)."}
	hintMDNSPort        = StepHint{"mdns-port", "Another responder holds UDP 5353 exclusively: let it share the port, or run with host networking."}
	hintMDNSPublish     = StepHint{"mdns-publish", "Check the error of the publication; the device is not discoverable until it goes out."}
	hintNameConflict    = StepHint{"name-conflict", "Another device answers for this device's name: a cloned network address (a copied VM or container image) or a second instance on a copy of the database."}
	hintAllowList       = StepHint{"allow-list", "Correct the interface allow-list: name this host's LAN interface."}
	hintRepairEcosystem = StepHint{"repair-ecosystem", "That ecosystem shows the device as unreachable: remove the device there and pair it again; the other ecosystems are not affected."}
	hintFactoryReset    = StepHint{"factory-reset", "Restore a snapshot of the database; otherwise reset the device and pair it again in every ecosystem."}
)

// startupCatalogue holds the startup codes' responsibility, sentence and
// steps.
var startupCatalogue = map[Code]entry{
	CodeStoreLocked: {
		responsibility: ResponsibilityHost, shared: ResponsibilityEnvironment,
		summary: "The database is in use by another process.", steps: []StepHint{hintSecondInstance},
	},
	CodeStoreSchemaNewer: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "The database was written by a newer release than this one.", steps: []StepHint{hintNewerRelease},
	},
	CodeStoreMissing: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "The database is missing or empty, and this software was told that it exists.", steps: []StepHint{hintStoreMissing, hintRestoreSnapshot},
	},
	CodeStoreCorrupt: {
		responsibility: ResponsibilityEnvironment,
		summary:        "The database file is damaged or is not a database.", steps: []StepHint{hintRestoreSnapshot},
	},
	CodeStoreForeignKeysOff: {
		responsibility: ResponsibilityHost,
		summary:        "The database handle has foreign keys off.", steps: []StepHint{hintForeignKeys},
	},
	CodeStoreSealKeyMissing: {
		responsibility: ResponsibilityHost,
		summary:        "The database is sealed, and no key was supplied to open it.", steps: []StepHint{hintSealKey},
	},
	CodeStoreSealKeyMismatch: {
		responsibility: ResponsibilityHost,
		summary:        "The database is sealed under another key than the one supplied.", steps: []StepHint{hintSealKey},
	},
	CodeStoreOpenFailed: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityHost,
		summary: "The database could not be opened.", steps: []StepHint{hintStorePath},
	},
	CodeStoreMigrationFailed: {
		responsibility: ResponsibilityModule,
		summary:        "The database could not be brought to this release's schema.", steps: []StepHint{hintReportStore},
	},
	CodePortInUse: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityHost,
		summary: "The configured port is in use by another process.", steps: []StepHint{hintOtherMatter},
	},
	CodeListenAddressUnavailable: {
		responsibility: ResponsibilityHost, shared: ResponsibilityEnvironment,
		summary: "The configured listen address is not an address of this host.", steps: []StepHint{hintListenAddress},
	},
	CodePortBindDenied: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityHost,
		summary: "The system refused the port to this process.", steps: []StepHint{hintBindPolicy},
	},
	CodeHostWiringIncomplete: {
		responsibility: ResponsibilityHost,
		summary:        "The embedding application did not wire a part the start needs.", steps: []StepHint{hintHostWiring},
	},
	CodeAttestationFilesInvalid: {
		responsibility: ResponsibilityHost,
		summary:        "The configured attestation files did not load.", steps: []StepHint{hintAttestationFile},
	},
	CodeAttestationProductMismatch: {
		responsibility: ResponsibilityHost,
		summary:        "The configured attestation chain belongs to another vendor or product id.", steps: []StepHint{hintAttestationFile},
	},
	CodeStartFailed: {
		responsibility: ResponsibilityOpen,
		summary:        "The start failed for a reason this software does not classify.", steps: []StepHint{hintStartReport},
	},
	CodeHostNoMulticastInterface: {
		responsibility: ResponsibilityEnvironment,
		summary:        "No multicast-capable network interface is up.", steps: []StepHint{hintNetworkUp},
	},
	CodeMulticastJoinFailed: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Every multicast group join was refused although multicast interfaces exist.", steps: []StepHint{hintJoinErrno, hintHostMulticast},
	},
	CodeMDNSPortUnavailable: {
		responsibility: ResponsibilityEnvironment,
		summary:        "The DNS-SD port 5353 could not be opened for either address family.", steps: []StepHint{hintMDNSPort},
	},
	CodeMDNSPublishFailed: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityOpen,
		summary: "The DNS-SD publication at start failed.", steps: []StepHint{hintMDNSPublish},
	},
	CodeMDNSNameConflict: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Another device answers for this device's DNS-SD name with other data.", steps: []StepHint{hintNameConflict},
	},
	CodeInterfaceNotFound: {
		responsibility: ResponsibilityHost,
		summary:        "The advertiser is restricted to an interface this host does not have.", steps: []StepHint{hintAllowList},
	},
	CodeInterfaceFiltered: {
		responsibility: ResponsibilityHost,
		summary:        "The advertiser is restricted to a container or virtualisation bridge, which the default filter keeps out.", steps: []StepHint{hintAllowList},
	},
	CodeInterfaceNoAddresses: {
		responsibility: ResponsibilityHost, shared: ResponsibilityEnvironment,
		summary: "The advertiser is restricted to an interface that carries no address it publishes.", steps: []StepHint{hintAllowList, hintInterfaceUp},
	},
	CodeFabricLoadFailed: {
		responsibility: ResponsibilityOpen,
		summary:        "A stored fabric did not load; its ecosystem cannot reach the device.", steps: []StepHint{hintRepairEcosystem},
	},
	CodeFabricLoadFailedAll: {
		responsibility: ResponsibilityOpen,
		summary:        "None of the stored fabrics loaded; the device is not opened for commissioning either.", steps: []StepHint{hintFactoryReset},
	},
	CodeStartIncomplete: {
		responsibility: ResponsibilityModule,
		summary:        "The start finished with steps that failed closed.", steps: []StepHint{hintStartReport},
	},
	CodeMulticastJoinPartial: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Some interfaces refused the multicast group join; the device is not discoverable on them.", steps: []StepHint{hintInterfaceUp},
	},
	CodeContainerNetwork: {
		responsibility: ResponsibilityEnvironment,
		summary:        "The advertisement carries container-internal addresses a controller on the LAN cannot reach.", steps: []StepHint{hintHostMulticast},
	},
	CodeAttestationTestChain: {
		responsibility: ResponsibilityNone,
		summary:        "The device attests with the CSA test chain: ecosystems show it as a test device.",
	},
	CodeStoreUnlocked: {
		responsibility: ResponsibilityNone,
		summary:        "This operating system offers no instance lock: a second process on the database file is not refused.",
	},
	CodeProbeNotRun: {
		responsibility: ResponsibilityNone,
		summary:        "A check did not run or could not observe what it checks.",
	},
	CodeCommissioningUnfinished: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "A device may be on this controller's fabric whose pairing did not come to its end.", steps: []StepHint{hintResumePairing},
	},
	CodeCertificateExpiring: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "The validity of a certificate this controller's fabric rests on ends within a year, or has ended.", steps: []StepHint{hintNewFabric},
	},
	CodeCertificateNotRenewed: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "The controller could not renew its own certificate and goes on with the stored one.", steps: []StepHint{hintRenewal},
	},
}

// StartupCodes are the diagnoses the startup classifier returns, in
// evaluation order (store, socket, wiring, attestation, interfaces and
// multicast, DNS-SD, fabrics) — the shared ones included.
func StartupCodes() []Code {
	return []Code{
		CodeStoreLocked, CodeStoreSchemaNewer, CodeStoreMissing, CodeStoreCorrupt, CodeStoreForeignKeysOff, CodeStoreSealKeyMissing,
		CodeStoreSealKeyMismatch, CodeStoreOpenFailed, CodeStoreMigrationFailed, CodePortInUse,
		CodeListenAddressUnavailable, CodePortBindDenied, CodeHostWiringIncomplete, CodeAttestationFilesInvalid,
		CodeAttestationProductMismatch, CodeStartFailed, CodeHostNoIPv6, CodeHostNoMulticastInterface,
		CodeMulticastJoinFailed, CodeInterfaceNotFound, CodeInterfaceFiltered, CodeInterfaceNoAddresses,
		CodeMDNSPortUnavailable, CodeMDNSPublishFailed, CodeMDNSSendFailed, CodeMDNSNameConflict,
		CodeMDNSSelfUnresolvable, CodeFabricLoadFailedAll, CodeFabricLoadFailed, CodeStartIncomplete,
	}
}

// StartupFindingCodes are the startup report's finding codes: its own and
// the shared clock and IPv6 findings.
func StartupFindingCodes() []Code {
	return []Code{CodeMulticastJoinPartial, CodeContainerNetwork, CodeAttestationTestChain, CodeStoreUnlocked, CodeProbeNotRun, CodeCommissioningUnfinished, CodeCertificateExpiring, CodeCertificateNotRenewed, CodeClockImplausible, CodeIPv6LinkLocalOnly}
}
