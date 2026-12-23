// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"time"
)

// The wire values the ota classifier reads.
const (
	// QueryImageResponse StatusEnum.
	otaUpdateAvailable = 0
	otaBusy            = 1
	otaNotAvailable    = 2
	// The BDX status codes whose meaning depends on the stack that sent
	// them (fact note §A.3, §D.1, §D.2).
	bdxBadMessageContent     = 0x16
	bdxTransferFailedUnknown = 0x1F
	// otaBusyRetries is how often a requestor retries a Busy provider
	// (matter.js MAX_BUSY_RETRIES,
	// OtaSoftwareUpdateRequestorServer.ts:63, :678-697; chip
	// kMaxBusyProviderRetryCount, DefaultOTARequestorDriver.h:117,
	// DefaultOTARequestorDriver.cpp:222-229, :363, :517-521 — three each);
	// the Busy answer after the last retry, the fourth in a row, is the
	// finding (chip asks the next provider then, :223-227).
	otaBusyRetries = 3
	// otaRestartGrace is the time after an apply's delay in which a
	// restarted node is expected back (matter.js RebootResubscribeArmer,
	// applyDelay + 3 min, fact note §A.6).
	otaRestartGrace = 3 * time.Minute
	// otaAnnounceAnswer is the time an announcement gets for a query
	// (SoftwareUpdateManager.ts:1390, 15 min, fact note §A.4).
	otaAnnounceAnswer = 15 * time.Minute
	// The UpdateState names the classifier reads.
	otaStateDownloading = "downloading"
	otaStateApplying    = "applying"
	otaStateIdle        = "idle"
)

// otaClassifier reads [KindOTA] reports (fact note §A.10, §D.5): the
// apply and its verification first — they end an update — then the
// transfers, the queries with the deciding side's reason, the lookups,
// and what keeps a device from querying.
type otaClassifier struct{}

func (otaClassifier) Kind() Kind { return KindOTA }

func (otaClassifier) Classify(r *Report) Diagnosis {
	b := r.OTA
	if b == nil {
		d := Describe(CodeInternal)
		d.Evidence = []string{"The ota report has no body."}
		return d
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	code := otaCode(r, b, note)
	if code == "" {
		switch r.Outcome {
		case OutcomeCancelled:
			code = CodeCancelled
		case OutcomeFailed:
			note("The update failed with no signal this release classifies.")
			code = CodeInternal
		default:
			if len(ev) == 0 {
				return Diagnosis{}
			}
			return Diagnosis{Evidence: ev}
		}
	}
	d := Describe(code)
	d.Evidence = ev
	if code == CodeOTAImageRejected && otaImageRejectInferred(b) {
		d.Likely, d.Summary = true, otaImageRejectedLikely
	}
	return d
}

// otaImageRejectedLikely is the summary of an image refusal read from the
// device's BDX status alone (fact note §A.10): what 0x16 stands for is
// the device stack's choice.
const otaImageRejectedLikely = "Likely: the device refused the image as invalid."

// otaImageRejectInferred reports whether b's image refusal rests on the
// device's BDX status alone, not on this node's own image check.
func otaImageRejectInferred(b *OTARecord) bool {
	for i := range b.Events {
		if b.Events[i].Kind == OTAEventImageInvalid {
			return false
		}
	}
	n := len(b.Transfers)
	if n == 0 || b.Side != OTASideProvider {
		return false
	}
	t := &b.Transfers[n-1]
	return t.Status != nil && *t.Status == bdxBadMessageContent && t.StatusBy == "peer"
}

// otaCode is the finding of b, "" for none; note collects the evidence.
func otaCode(r *Report, b *OTARecord, note func(string, ...any)) Code {
	for _, f := range []func(*Report, *OTARecord, func(string, ...any)) Code{
		otaApplyCode, otaTransferCode, otaQueryCode, otaLookupCode, otaQuietCode,
	} {
		if c := f(r, b, note); c != "" {
			return c
		}
	}
	return ""
}

// otaApplyCode reads the apply and what followed it (fact note §A.6).
func otaApplyCode(r *Report, b *OTARecord, note func(string, ...any)) Code {
	for i := len(b.Events) - 1; i >= 0; i-- {
		e := &b.Events[i]
		switch e.Kind {
		case OTAEventDone, OTAEventVersionApplied:
			return ""
		case OTAEventAppliedBelowStartUp, OTAEventAppliedBelowResub, OTAEventAppliedBelowQuery:
			note("At %s the device ran version %d after it was allowed to apply %s (%s).", at(e.At), e.Version, versionText(b.TargetVersion), e.Kind)
			return CodeOTAAppliedVersionUnchanged
		}
	}
	for i := len(b.States) - 1; i >= 0; i-- {
		s := &b.States[i]
		if s.From == otaStateApplying && s.To == otaStateIdle {
			if s.Reason == "failure" {
				note("At %s this node left Applying for Idle with reason Failure: the running version is not the target %s.", at(s.At), versionText(b.TargetVersion))
				return CodeOTAAppliedVersionUnchanged
			}
			break
		}
	}
	if n := len(b.Applies); n > 0 {
		a := &b.Applies[n-1]
		switch a.Action {
		case ApplyDiscontinue:
			note("At %s the apply of version %d was answered Discontinue (reason %s).", at(a.At), a.Version, nonEmpty(a.Reason, "not recorded"))
			return CodeOTAApplyRefused
		case ApplyProceed:
			if b.Side != OTASideProvider || otaEnded(b) {
				return ""
			}
			delay := time.Duration(0)
			if a.DelayS != nil {
				delay = time.Duration(*a.DelayS) * time.Second
			}
			if wait := r.End.Sub(a.At); wait > delay+otaRestartGrace {
				note("At %s the device was allowed to apply version %d with a delay of %s; %s later neither its new version nor a failure was seen (expected within the delay plus %s).",
					at(a.At), a.Version, delay, wait.Round(time.Second), otaRestartGrace)
				note("A device still applying and a device that stays offline look alike here; its reachability report tells them apart.")
				return CodeOTARestartNotObserved
			}
		}
	}
	return ""
}

// otaEnded reports a provider-side update that ended: done, failed or
// cancelled.
func otaEnded(b *OTARecord) bool {
	for i := range b.Events {
		switch b.Events[i].Kind {
		case OTAEventDone, OTAEventFailed, OTAEventCancelled:
			return true
		}
	}
	return false
}

// otaTransferCode reads the last transfer and the requestor's download
// events (fact note §A.3, §A.4, §A.5, §D.1, §D.2).
func otaTransferCode(r *Report, b *OTARecord, note func(string, ...any)) Code {
	for i := len(b.Events) - 1; i >= 0; i-- {
		e := &b.Events[i]
		switch e.Kind {
		case OTAEventImageInvalid:
			note("At %s this node refused the downloaded image: %s.", at(e.At), nonEmpty(e.Text, "its header did not validate"))
			return CodeOTAImageRejected
		case OTAEventStorageFailed:
			note("At %s this node could not store the image: %s.", at(e.At), nonEmpty(e.Text, "a write failed"))
			return CodeOTAStorageFailed
		case OTAEventStalledReset:
			note("At %s the provider reset the update after no progress for its stall bound.", at(e.At))
			return CodeOTADownloadStalled
		}
	}
	n := len(b.Transfers)
	if n == 0 {
		return ""
	}
	t := &b.Transfers[n-1]
	if t.Result == TransferFinished {
		return ""
	}
	moved := fmt.Sprintf("%d bytes in %d blocks", t.Bytes, t.Blocks)
	if t.Length != nil {
		moved = fmt.Sprintf("%d of %d bytes in %d blocks", t.Bytes, *t.Length, t.Blocks)
	}
	if t.Status != nil {
		code := *t.Status
		note("At %s the transfer ended with BDX status 0x%02X sent by the %s, after %s.", at(t.End), code, nonEmpty(t.StatusBy, "peer"), moved)
		if t.StatusBy == "peer" && b.Side == OTASideProvider && (code == bdxBadMessageContent || code == bdxTransferFailedUnknown) {
			if b.PeerState == otaStateDownloading {
				note("The device still reports UpdateState Downloading: a connectedhomeip Linux requestor stays there after such an abort until a restart or its six-hour watchdog, and ignores announcements meanwhile.")
				return CodeOTAPeerStuckDownloading
			}
			if code == bdxBadMessageContent {
				// matter.js: an empty Block, InboundFlow.ts:87-89 at effbe2151, or
				// one above the negotiated size, :90-95 (fact note
				// §D.1); the verdict is inferred, [otaImageRejectInferred].
				note("From a connectedhomeip Linux requestor 0x16 means the image's header did not parse or the image is longer than its header states; other platforms decide in their own image processors. A matter.js requestor sends 0x16 for an empty block or one above the negotiated size, not for a refused image.")
				return CodeOTAImageRejected
			}
			note("From a connectedhomeip Linux requestor 0x1F means a block could not be written; a matter.js requestor that cannot store the image sends no status at all, so the device's stack decides.")
			return CodeOTAStorageFailed
		}
		if code == 0x51 && b.Side == OTASideProvider {
			note("0x51 FileDesignatorUnknown from this provider also means the device's transfer window was closed — a late or repeated download after an apply or a restart.")
		}
		return CodeOTATransferAborted
	}
	last := t.LastBlock
	if last.IsZero() {
		last = t.Start
	}
	end := t.End
	if end.IsZero() {
		end = r.End
	}
	if bound := time.Duration(t.IdleBoundMS) * time.Millisecond; bound > 0 && end.Sub(last) >= bound {
		note("The transfer moved %s; no block for %s from %s (its idle bound is %s).", moved, end.Sub(last).Round(time.Second), at(last), bound)
		note("The signal does not say why: radio range, a sleeping device and a device fault look alike.")
		return CodeOTADownloadStalled
	}
	if t.Result == TransferFailed || t.Result == TransferCancelled {
		note("At %s the transfer was %s after %s: %s.", at(t.End), t.Result, moved, nonEmpty(t.Error, "no status"))
		return CodeOTATransferAborted
	}
	return ""
}

// otaQueryCode reads the queries with the deciding side's reason (fact
// note §A.1, §A.2).
func otaQueryCode(_ *Report, b *OTARecord, note func(string, ...any)) Code {
	n := len(b.Queries)
	if n == 0 {
		return ""
	}
	q := &b.Queries[n-1]
	if q.Status == nil {
		if q.Error != "" && b.Side == OTASideRequestor {
			note("At %s this node's query could not reach the provider: %s.", at(q.At), q.Error)
			// BD-Spec-OTARequestor-QueryFailureReason; matter.js reports
			// Success (OtaSoftwareUpdateRequestorServer.ts:641-650 at
			// effbe2151).
			note("This node's requestor goes Idle with reason Failure after it, which a NotAvailable answer does not; a matter.js requestor reports Success for both.")
			return CodeOTAProviderUnreachable
		}
		return ""
	}
	if b.Consent == "denied" {
		note("The consent to the update was denied.")
		return CodeOTAConsentMissing
	}
	switch *q.Status {
	case otaUpdateAvailable:
		if q.Reason == ReasonConsentImpossible {
			note("At %s the provider offered version %s and left the consent to this node, which cannot obtain one.", at(q.At), versionText(q.Offered))
			return CodeOTAConsentMissing
		}
		return ""
	case otaBusy:
		run := 0
		for i := n - 1; i >= 0 && b.Queries[i].Status != nil && *b.Queries[i].Status == otaBusy; i-- {
			run++
		}
		if q.Reason == ReasonConsentObtaining {
			note("At %s the query was answered Busy while the consent was being obtained.", at(q.At))
			return CodeOTAConsentMissing
		}
		if run <= otaBusyRetries {
			return ""
		}
		note("%d consecutive queries were answered Busy, the last at %s (reason %s).", run, at(q.At), nonEmpty(q.Reason, "not recorded"))
		return CodeOTAProviderBusy
	case otaNotAvailable:
		switch q.Reason {
		case ReasonNoConsent, ReasonConsentDenied, ReasonConsentUnknown:
			note("At %s the query was answered NotAvailable: %s.", at(q.At), q.Reason)
			return CodeOTAConsentMissing
		case ReasonPeerMismatch:
			note("At %s the query was answered NotAvailable: the device's vendor, product or version did not match its Basic Information.", at(q.At))
		default:
		}
		if b.Side == OTASideRequestor {
			note("At %s the provider answered NotAvailable; a provider answers so for no image, a product mismatch and a missing consent alike, and its own report names which.", at(q.At))
		}
		return ""
	default:
		note("At %s the query was answered status %d (%s).", at(q.At), *q.Status, nonEmpty(q.Reason, q.StatusName))
		return ""
	}
}

// otaLookupCode reads the product's lookups (fact note §A.9) behind a
// query answered NotAvailable or an update the check found nothing for.
func otaLookupCode(_ *Report, b *OTARecord, note func(string, ...any)) Code {
	var q *OTAQuery
	if n := len(b.Queries); n > 0 {
		q = &b.Queries[n-1]
	}
	if n := len(b.Lookups); n > 0 {
		l := &b.Lookups[n-1]
		switch l.Outcome {
		case LookupTimeout, LookupError:
			note("At %s the check of product %04X-%04X failed after %d ms: %s.", at(l.At), l.VendorID, l.ProductID, l.DurationMS, nonEmpty(l.Error, l.Outcome))
			note("After a failed check a provider answers NotAvailable as it does when nothing is published; the check itself tells them apart.")
			return CodeOTADCLUnreachable
		case LookupNotApplicable:
			note("At %s the check of product %04X-%04X found newer versions published, none applicable to version %d.", at(l.At), l.VendorID, l.ProductID, l.Current)
			return CodeOTANotApplicable
		}
	}
	if q != nil && q.Status != nil && *q.Status == otaNotAvailable {
		switch {
		case b.Side == OTASideRequestor:
		case q.Reason == ReasonPeerMismatch:
		default:
			note("At %s the query was answered NotAvailable: %s.", at(q.At), nonEmpty(q.Reason, ReasonNoImage))
		}
		return CodeOTANoImage
	}
	return ""
}

// otaQuietCode reads a device that did not query (fact note §A.8): an
// announcement without an answer, or no subscription. Neither tree
// treats an ICD specially, so "asleep" is an inference.
func otaQuietCode(r *Report, b *OTARecord, note func(string, ...any)) Code {
	if b.Side != OTASideProvider {
		return ""
	}
	var announced *OTAEvent
	for i := len(b.Events) - 1; i >= 0; i-- {
		e := &b.Events[i]
		if e.Kind == OTAEventAnnounceUnanswered {
			note("At %s an announcement to the device went unanswered: no query followed within %s.", at(e.At), otaAnnounceAnswer)
			otaQuietEvidence(b, note)
			return CodeOTADeviceNotQuerying
		}
		if e.Kind == OTAEventAnnounced && announced == nil {
			announced = e
		}
	}
	if announced != nil && r.End.Sub(announced.At) >= otaAnnounceAnswer {
		for i := range b.Queries {
			if !b.Queries[i].At.Before(announced.At) {
				return ""
			}
		}
		note("The device was announced the provider at %s and has not queried since (%s).", at(announced.At), r.End.Sub(announced.At).Round(time.Second))
		otaQuietEvidence(b, note)
		return CodeOTADeviceNotQuerying
	}
	if b.Subscribed != nil && !*b.Subscribed && len(b.Queries) == 0 && otaQueued(b) {
		note("The controller holds no active subscription to the device, which an update needs.")
		otaQuietEvidence(b, note)
		return CodeOTADeviceNotQuerying
	}
	return ""
}

func otaQuietEvidence(b *OTARecord, note func(string, ...any)) {
	if b.PeerState != "" && b.PeerState != otaStateIdle {
		note("The device reported UpdateState %s; a device that is not Idle may ignore an announcement.", b.PeerState)
	}
	note("Asleep, unreachable and busy look alike here: the reachability report and the device's ICD data tell them apart.")
}

func otaQueued(b *OTARecord) bool {
	for i := range b.Events {
		if b.Events[i].Kind == OTAEventQueued || b.Events[i].Kind == OTAEventAnnounced {
			return true
		}
	}
	return false
}

// versionText names an optional version.
func versionText(v *uint32) string {
	if v == nil {
		return "the target version"
	}
	return fmt.Sprintf("version %d", *v)
}
