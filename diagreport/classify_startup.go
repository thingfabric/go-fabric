// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"strings"
)

// startupClassifier reads [KindStartup] reports
// (notes/reads/2026-12-14-fact-startup-report.md §3): a failed step's
// error classes first — the store before anything else, because nothing
// can be trusted without it, then the socket, the host's wiring and the
// attestation files — and for a start that ran, the degradations in the
// note's order: interfaces, IPv6 and multicast, DNS-SD, then the fabrics.
// The clock and the attestation test chain stay findings.
type startupClassifier struct{}

func (startupClassifier) Kind() Kind { return KindStartup }

func (startupClassifier) Classify(r *Report) Diagnosis {
	b := r.Startup
	if b == nil {
		b = &Startup{}
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	likely := false
	code := startupFailure(r, b, note, &likely)
	if code == "" {
		code = startupDegraded(r, b, note)
	}
	if code == "" {
		return Diagnosis{}
	}
	d := Describe(code)
	d.Evidence = ev
	if likely {
		d.Likely = true
		d.Summary = "Likely: " + strings.ToLower(d.Summary[:1]) + d.Summary[1:]
	}
	return d
}

// startupKinds maps a failed step's error class to its code, in the
// order the classifier tries them.
var startupKinds = []struct {
	kind ErrorKind
	code Code
}{
	{KindStoreLocked, CodeStoreLocked},
	{KindStoreSchemaNewer, CodeStoreSchemaNewer},
	{KindStoreCorrupt, CodeStoreCorrupt},
	{KindStoreForeignKeysOff, CodeStoreForeignKeysOff},
	{KindStoreNoSealer, CodeStoreSealKeyMissing},
	{KindStoreUnseal, CodeStoreSealKeyMismatch},
	{KindStoreBusy, CodeStoreLocked},
	{KindStoreOpen, CodeStoreOpenFailed},
	{KindStoreMigration, CodeStoreMigrationFailed},
	{KindAddressInUse, CodePortInUse},
	{KindAddressUnavailable, CodeListenAddressUnavailable},
	{KindPermissionDenied, CodePortBindDenied},
	{KindPortMissing, CodeHostWiringIncomplete},
	{KindAttestationProduct, CodeAttestationProductMismatch},
	{KindAttestationFiles, CodeAttestationFilesInvalid},
}

// startupFailure is a failed start's code: its failed step's class.
func startupFailure(r *Report, b *Startup, note func(string, ...any), likely *bool) Code {
	if r.Outcome != OutcomeFailed {
		return ""
	}
	st := r.FailedStep()
	if st == nil || st.Error == nil {
		note("The start failed: %s.", nonEmpty(r.Error, "no error recorded"))
		return CodeStartFailed
	}
	note("Step %s failed: %s.", st.Name, st.Error.Text)
	for _, m := range startupKinds {
		if !st.Error.Has(m.kind) {
			continue
		}
		switch m.kind {
		case KindStoreLocked:
			if s := b.Store; s != nil && s.LockedBy != 0 {
				note("The instance lock is held by process %d.", s.LockedBy)
			}
		case KindStoreBusy:
			// Without the instance lock (a handle the host opened) a second
			// writer shows only as SQLite's busy timeout.
			*likely = true
			note("SQLite reported the database busy after its 5 s wait: another connection holds a write lock, which a host-supplied handle cannot tell from a long write.")
		case KindAddressInUse:
			if l := b.Listen; l != nil && l.Configured != "" {
				note("The configured address %s is taken; which process holds it is not recorded.", l.Configured)
			}
		default:
		}
		return m.code
	}
	return CodeStartFailed
}

// startupDegraded is a start's code that ran with degradations.
func startupDegraded(r *Report, b *Startup, note func(string, ...any)) Code {
	env := r.Environment
	listed := env.Error == "" && len(env.Interfaces) > 0
	switch {
	case listed && !env.Multicast:
		note("No interface is up, multicast-capable and not loopback.")
		return CodeHostNoMulticastInterface
	case b.MDNS != nil && b.MDNS.NoInterface && !env.Multicast:
		note("The responder found no multicast interface at start.")
		return CodeHostNoMulticastInterface
	case hostNoIPv6(r):
		note("No usable interface holds an IPv6 address.")
		return CodeHostNoIPv6
	}
	if c := joinsFailed(r, b, note); c != "" {
		return c
	}
	for _, code := range []Code{CodeInterfaceNotFound, CodeInterfaceFiltered, CodeInterfaceNoAddresses} {
		if f := failedFinding(r, code); f != nil {
			ev := f.Diagnosis.Evidence
			for _, e := range ev {
				note("%s", e)
			}
			return code
		}
	}
	if m := b.MDNS; m != nil {
		switch {
		case m.BindError != "":
			note("Neither DNS-SD socket opened: %s.", m.BindError)
			return CodeMDNSPortUnavailable
		case m.PublishError != "":
			note("The publication at start failed: %s.", m.PublishError)
			return CodeMDNSPublishFailed
		case sendsFailed(m.Sends):
			note("Every announcement at start failed on every interface (%d sends).", len(m.Sends))
			return CodeMDNSSendFailed
		}
	}
	for _, code := range []Code{CodeMDNSNameConflict, CodeMDNSSelfUnresolvable} {
		if f := failedFinding(r, code); f != nil {
			for _, e := range f.Diagnosis.Evidence {
				note("%s", e)
			}
			return code
		}
	}
	if c := fabricsDegraded(b.Fabrics, note); c != "" {
		return c
	}
	for i := range r.Steps {
		if st := &r.Steps[i]; st.Result == StepFailed && st.Error != nil {
			note("Step %s failed closed: %s.", st.Name, st.Error.Text)
			return CodeStartIncomplete
		}
	}
	return ""
}

// joinsFailed is [CodeMulticastJoinFailed] when every recorded join was
// refused, or a step failed for want of a multicast interface.
func joinsFailed(r *Report, b *Startup, note func(string, ...any)) Code {
	if m := b.MDNS; m != nil && len(m.Joins) > 0 {
		refused := 0
		for _, j := range m.Joins {
			if !j.OK {
				refused++
			}
		}
		if refused == len(m.Joins) {
			for _, j := range m.Joins {
				note("The %s join on %s was refused: %s.", j.Family, j.Interface, nonEmpty(j.Error, "no error recorded"))
			}
			return CodeMulticastJoinFailed
		}
	}
	for i := range r.Steps {
		if st := &r.Steps[i]; st.Error != nil && st.Error.Has(KindNoMulticastInterface) {
			note("Step %s: %s.", st.Name, st.Error.Text)
			return CodeMulticastJoinFailed
		}
	}
	return ""
}

// sendsFailed reports announcements that all failed.
func sendsFailed(sends []StartSend) bool {
	if len(sends) == 0 {
		return false
	}
	for _, s := range sends {
		if s.Reach != SendFailed {
			return false
		}
	}
	return true
}

// fabricsDegraded is the fabrics' code.
func fabricsDegraded(f *StartFabrics, note func(string, ...any)) Code {
	if f == nil {
		return ""
	}
	switch {
	case f.ListError != "":
		note("The stored fabrics could not be listed: %s.", f.ListError)
		return CodeFabricLoadFailedAll
	case f.Stored > 0 && f.Loaded == 0:
		note("None of the %d stored fabrics loaded.", f.Stored)
		for _, ff := range f.Failed {
			note("Fabric %d: %s.", ff.Index, ff.Error)
		}
		return CodeFabricLoadFailedAll
	case len(f.Failed) > 0:
		note("%d of %d stored fabrics loaded.", f.Loaded, f.Stored)
		for _, ff := range f.Failed {
			note("Fabric %d did not load: %s.", ff.Index, ff.Error)
		}
		return CodeFabricLoadFailed
	}
	return ""
}

// failedFinding is r's failed finding of code, nil without one.
func failedFinding(r *Report, code Code) *Finding {
	for i := range r.Findings {
		if f := &r.Findings[i]; !f.OK && f.Diagnosis.Code == code {
			return f
		}
	}
	return nil
}
