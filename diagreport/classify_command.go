// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"slices"
	"time"
)

// The Interaction Model statuses the command classifier reads, as
// contract.Status numbers them (Matter Core §8.10.1); the package keeps
// to the standard library and datatype.
const (
	imFailure                = 0x01
	imUnsupportedAccess      = 0x7e
	imInvalidAction          = 0x80
	imInvalidCommand         = 0x85
	imConstraintError        = 0x87
	imUnsupportedWrite       = 0x88
	imInvalidDataType        = 0x8d
	imDataVersionMismatch    = 0x92
	imTimeout                = 0x94
	imBusy                   = 0x9c
	imAccessRestricted       = 0x9d
	imNeedsTimed             = 0xc6
	imTimedRequestMismatch   = 0xc9
	imDynamicConstraintError = 0xcf
	imInvalidTransportType   = 0xd1
)

// commandClassifier reads [KindCommand] reports: each entry by the layer
// that created its status (fact note §B.1: the number alone does not
// tell), then by its handler's run against the controller's budget and
// by what became of its target attribute (§B.2, §E.4). The newest entry
// with a finding decides; the evidence counts the rest.
type commandClassifier struct{}

func (commandClassifier) Kind() Kind { return KindCommand }

func (commandClassifier) Classify(r *Report) Diagnosis {
	b := r.Command
	if b == nil {
		d := Describe(CodeInternal)
		d.Evidence = []string{"The command report has no body."}
		return d
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	if !b.Since.IsZero() && len(b.Entries) == 0 {
		note("No Invoke or Write for endpoint %d arrived between %s and %s.", b.Endpoint, at(b.Since), at(r.End))
		d := Describe(CodeRequestNotReceived)
		d.Evidence = ev
		return d
	}
	budget := time.Duration(b.BudgetMS) * time.Millisecond
	counts := map[Code]int{}
	var (
		code  Code
		which *CommandEntry
	)
	for i := range b.Entries {
		e := &b.Entries[i]
		c := entryCode(e, budget)
		if c == "" {
			continue
		}
		counts[c]++
		code, which = c, e
	}
	if code == "" {
		note("%d request(s) for endpoint %d, none with a finding.", len(b.Entries), b.Endpoint)
		return Diagnosis{Evidence: ev}
	}
	note("%s", entryEvidence(which, budget))
	keys := make([]Code, 0, len(counts))
	for c := range counts {
		keys = append(keys, c)
	}
	slices.Sort(keys)
	for _, c := range keys {
		note("%s: %d of %d request(s).", c, counts[c], len(b.Entries))
	}
	d := Describe(code)
	if code == CodeACLDenied && which.Status == imAccessRestricted {
		d.Steps = append([]StepHint{hintRestrictedARL}, d.Steps...)
	}
	switch code {
	case CodeHostSlow:
		note("The controller likely reported a timeout; it acknowledges and drops the late answer, and the session stays (fact note §E.2).")
	case CodeHostRefused, CodeHostError:
		note("The controller gets the status only: nothing changed, so no report follows (fact note §B.3, case 2).")
	default:
	}
	d.Evidence = ev
	return d
}

// entryCode is the finding of one entry, "" for none.
func entryCode(e *CommandEntry, budget time.Duration) Code {
	if e.Status == 0 && e.ClusterStatus == nil {
		switch {
		case budget > 0 && time.Duration(e.HandlerMS)*time.Millisecond > budget:
			return CodeHostSlow
		case e.Target != nil && e.Target.Applied == AppliedNo:
			return CodeAcceptedNotApplied
		case e.Target != nil && e.Target.Applied == AppliedReverted:
			return CodeAcceptedThenReverted
		default:
			return ""
		}
	}
	if e.Reachable != nil && !*e.Reachable && (e.Origin == OriginHost || e.Origin == OriginServer) {
		return CodeDeviceUnreachableCommand
	}
	switch e.Origin {
	case OriginACL:
		return CodeACLDenied
	case OriginTimed:
		return timedCode(e.Status)
	case OriginPath:
		if e.Status == imUnsupportedWrite {
			return CodeNotWritable
		}
		return CodePathUnknown
	case OriginValidation:
		if e.Status == imConstraintError || e.Status == imDynamicConstraintError {
			return CodeConstraintRefused
		}
		return CodePayloadInvalid
	case OriginMessage:
		return messageCode(e)
	case OriginServer:
		switch {
		case e.Status == imConstraintError || e.Status == imDynamicConstraintError:
			return CodeConstraintRefused
		case e.Status == imBusy && e.Op == "write":
			return CodeWriteBusy
		default:
			return CodeServerRefused
		}
	case OriginHost:
		if e.HostError {
			return CodeHostError
		}
		return CodeHostRefused
	default:
		return statusOnlyCode(e.Status)
	}
}

// messageCode is the finding of a status the interaction's own checks
// created: the status, not the origin alone, names what was wrong.
func messageCode(e *CommandEntry) Code {
	switch e.Status {
	case imDataVersionMismatch:
		return CodeDataVersionMismatch
	case imBusy:
		if e.Whole {
			return CodeInteractionBusy
		}
		return CodeWriteBusy
	case imUnsupportedAccess:
		return CodeNoAccessingFabric
	case imInvalidTransportType:
		return CodeTransportUnsupported
	default:
		return CodePayloadInvalid
	}
}

// timedCode is the timed finding of status.
func timedCode(status uint8) Code {
	switch status {
	case imNeedsTimed:
		return CodeTimedRequired
	case imTimeout:
		return CodeTimedExpired
	default:
		return CodeTimedMismatch
	}
}

// statusOnlyCode is the finding of a status whose origin was not
// recorded: the status's usual layer.
func statusOnlyCode(status uint8) Code {
	switch status {
	case imUnsupportedAccess, imAccessRestricted:
		return CodeACLDenied
	case imNeedsTimed, imTimeout, imTimedRequestMismatch:
		return timedCode(status)
	case imUnsupportedWrite:
		return CodeNotWritable
	case imConstraintError, imDynamicConstraintError:
		return CodeConstraintRefused
	case imInvalidAction, imInvalidCommand, imInvalidDataType:
		return CodePayloadInvalid
	case imDataVersionMismatch:
		return CodeDataVersionMismatch
	case imBusy:
		return CodeWriteBusy
	case imInvalidTransportType:
		return CodeTransportUnsupported
	case imFailure:
		return CodeHostError
	default:
		if status >= 0x7f && status <= 0x86 || status == 0xc3 {
			return CodePathUnknown
		}
		return CodeServerRefused
	}
}

// entryEvidence is the sentence of the entry that decided.
func entryEvidence(e *CommandEntry, budget time.Duration) string {
	what := fmt.Sprintf("%s of cluster 0x%04X element 0x%X", e.Op, e.Cluster, e.Element)
	if e.Name != "" {
		what = fmt.Sprintf("%s %s (cluster 0x%04X)", e.Op, e.Name, e.Cluster)
	}
	if e.Whole {
		what = e.Op + " request as a whole"
	}
	s := fmt.Sprintf("At %s fabric %d's %s was answered status 0x%02X", at(e.At), e.FabricIndex, what, e.Status)
	if e.ClusterStatus != nil {
		s += fmt.Sprintf(" (cluster status 0x%02X)", *e.ClusterStatus)
	}
	if e.Origin != "" {
		s += ", created by the " + e.Origin + " layer"
	}
	if e.HandlerMS > 0 {
		s += fmt.Sprintf("; the handler ran %d ms against a budget of %s", e.HandlerMS, budget)
	}
	if e.LateByMS > 0 {
		s += fmt.Sprintf("; the action came %d ms after its timed window", e.LateByMS)
	}
	if t := e.Target; t != nil && t.Applied != "" {
		s += fmt.Sprintf("; its target attribute 0x%04X/0x%X was %s within %d ms", t.Cluster, t.Attribute, t.Applied, t.WindowMS)
	}
	if e.Reachable != nil && !*e.Reachable {
		s += "; the bridged device was unreachable"
	}
	return s + "."
}
