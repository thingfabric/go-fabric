// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

// The OTA codes (notes/reads/2026-12-14-fact-ota-camera-report.md §A.10,
// §D.5): why an update did not happen, for both sides.
const (
	CodeOTANoImage                 Code = "ota-no-image"
	CodeOTADCLUnreachable          Code = "ota-dcl-unreachable"
	CodeOTANotApplicable           Code = "ota-not-applicable"
	CodeOTAConsentMissing          Code = "ota-consent-missing"
	CodeOTADeviceNotQuerying       Code = "ota-device-not-querying"
	CodeOTAProviderUnreachable     Code = "ota-provider-unreachable"
	CodeOTAProviderBusy            Code = "ota-provider-busy"
	CodeOTADownloadStalled         Code = "ota-download-stalled"
	CodeOTATransferAborted         Code = "ota-transfer-aborted"
	CodeOTAImageRejected           Code = "ota-image-rejected"
	CodeOTAStorageFailed           Code = "ota-storage-failed"
	CodeOTAApplyRefused            Code = "ota-apply-refused"
	CodeOTAAppliedVersionUnchanged Code = "ota-applied-version-unchanged"
	CodeOTARestartNotObserved      Code = "ota-restart-not-observed"
	CodeOTAPeerStuckDownloading    Code = "ota-peer-stuck-downloading"
)

// The OTA report's guided steps.
var (
	hintOTACheckUpdates = StepHint{"ota-check-updates", "Nothing to do here: the provider holds no update for this device. Check for updates again later."}
	hintOTAInternet     = StepHint{"ota-internet", "Check this host's internet connection to the Distributed Compliance Ledger, then check for updates again."}
	hintOTAVendor       = StepHint{"ota-vendor", "The update is published but does not apply to the version the device runs: ask the manufacturer, or install an intermediate version first."}
	hintOTAApprove      = StepHint{"ota-approve", "Approve the update for this device."}
	hintOTAWakeDevice   = StepHint{"ota-wake-device", "Wake the device or keep it powered while it updates; the reachability report tells whether it is reachable."}
	hintOTAControllerUp = StepHint{"ota-controller-online", "Check that the controller that offers the update is online and that its access control admits this node on its OTA Provider cluster."}
	hintOTAWait         = StepHint{"ota-wait", "Wait and let the device query again: a provider busy with a transfer answers so."}
	hintOTARange        = StepHint{"ota-range", "Keep the device powered and close to the network (Thread border router, access point), then retry the update."}
	hintOTAPerCode      = StepHint{"ota-status", "The transfer ended with the BDX status the report shows; retry the update."}
	hintOTAOtherImage   = StepHint{"ota-other-image", "The device refused the image: check that it is the right image for this device, or ask the manufacturer."}
	hintOTAFreeSpace    = StepHint{"ota-free-space", "The device could not store the image: power-cycle it (and free space where it offers that), then retry."}
	hintOTAConsentAgain = StepHint{"ota-consent-again", "Approve the update again and check that the version offered is the one the device asked to apply."}
	hintOTAPowerCycle   = StepHint{"ota-power-cycle", "Power-cycle the device and retry; if it still runs the old version, ask the manufacturer."}
	hintOTAWaitRestart  = StepHint{"ota-wait-restart", "Give the device a few more minutes to restart; then see its reachability report."}
	hintOTAStuck        = StepHint{"ota-stuck", "Power-cycle the device before retrying: it stays in its download state until a restart or its own watchdog clears it."}
)

// otaLikely are the OTA verdicts stated as likely: what keeps a device
// from querying, whether a device that went away after Proceed is still
// applying, and what a requestor's NotAvailable stood for are not visible
// (fact note §A.1, §A.6, §A.8).
var otaLikely = map[Code]bool{CodeOTADeviceNotQuerying: true, CodeOTARestartNotObserved: true}

// otaCatalogue holds the OTA codes' responsibility, sentence and steps.
var otaCatalogue = map[Code]entry{
	CodeOTANoImage: {
		responsibility: ResponsibilityNone, summary: "No update was offered: the provider answered that none is available.",
		steps: []StepHint{hintOTACheckUpdates},
	},
	CodeOTADCLUnreachable: {
		responsibility: ResponsibilityEnvironment, summary: "The update check could not reach the ledger, so no update was found.",
		steps: []StepHint{hintOTAInternet},
	},
	CodeOTANotApplicable: {
		responsibility: ResponsibilityVendor, summary: "Newer versions are published, but none applies to the version the device runs.",
		steps: []StepHint{hintOTAVendor},
	},
	CodeOTAConsentMissing: {
		responsibility: ResponsibilityUser, summary: "The update needs a consent that was not given.",
		steps: []StepHint{hintOTAApprove},
	},
	CodeOTADeviceNotQuerying: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityEnvironment,
		summary: "Likely: the device did not ask for the update — it was asleep, unreachable, or busy with another update.",
		steps:   []StepHint{hintOTAWakeDevice},
	},
	CodeOTAProviderUnreachable: {
		responsibility: ResponsibilityEnvironment, summary: "This node could not reach its OTA provider.",
		steps: []StepHint{hintOTAControllerUp},
	},
	CodeOTAProviderBusy: {
		responsibility: ResponsibilityNone, summary: "The provider answered Busy: it was serving another transfer or could not start one.",
		steps: []StepHint{hintOTAWait},
	},
	CodeOTADownloadStalled: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityDevice,
		summary: "The image transfer stopped moving: no block for longer than its bound.",
		steps:   []StepHint{hintOTARange},
	},
	CodeOTATransferAborted: {
		responsibility: ResponsibilityOpen, summary: "The image transfer was aborted with a BDX status.",
		steps: []StepHint{hintOTAPerCode},
	},
	CodeOTAImageRejected: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityVendor,
		summary: "The image was refused as invalid.",
		steps:   []StepHint{hintOTAOtherImage},
	},
	CodeOTAStorageFailed: {
		responsibility: ResponsibilityDevice, summary: "The image could not be stored.",
		steps: []StepHint{hintOTAFreeSpace},
	},
	CodeOTAApplyRefused: {
		responsibility: ResponsibilityUser, summary: "The provider refused the apply (Discontinue).",
		steps: []StepHint{hintOTAConsentAgain},
	},
	CodeOTAAppliedVersionUnchanged: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityVendor,
		summary: "The device applied the update and came back with a version below the target.",
		steps:   []StepHint{hintOTAPowerCycle},
	},
	CodeOTARestartNotObserved: {
		responsibility: ResponsibilityOpen,
		summary:        "Likely: the device was allowed to apply the update and has not been seen since — still applying, or offline.",
		steps:          []StepHint{hintOTAWaitRestart},
	},
	CodeOTAPeerStuckDownloading: {
		responsibility: ResponsibilityDevice, summary: "The device aborted the transfer and still reports Downloading.",
		steps: []StepHint{hintOTAStuck},
	},
}

// OTACodes are the codes the ota classifier returns.
func OTACodes() []Code {
	return []Code{
		CodeOTANoImage, CodeOTADCLUnreachable, CodeOTANotApplicable, CodeOTAConsentMissing, CodeOTADeviceNotQuerying,
		CodeOTAProviderUnreachable, CodeOTAProviderBusy, CodeOTADownloadStalled, CodeOTATransferAborted,
		CodeOTAImageRejected, CodeOTAStorageFailed, CodeOTAApplyRefused, CodeOTAAppliedVersionUnchanged,
		CodeOTARestartNotObserved, CodeOTAPeerStuckDownloading,
	}
}
