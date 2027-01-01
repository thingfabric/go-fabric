// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"time"
)

// reachabilityClassifier reads [KindReachability] reports, both roles,
// into the codes of code_reachability.go. A report whose peer is
// reachable has no diagnosis unless its record explains an incident the
// peer recovered from (a restart, a moved address, a lost session); a
// verdict that rests on a correlation is [Diagnosis].Likely, and where
// the signal cannot tell causes apart the evidence says so — the
// ambiguities listed below are written into it, never guessed away.
type reachabilityClassifier struct{}

func (reachabilityClassifier) Kind() Kind { return KindReachability }

func (reachabilityClassifier) Classify(r *Report) Diagnosis {
	b := r.Reachability
	if b == nil {
		d := Describe(CodeInternal)
		d.Evidence = []string{"The reachability report has no body."}
		return d
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	var (
		code   Code
		likely bool
	)
	if r.Role == RoleDevice {
		code = classifyNodeReach(r, b, note, &likely)
	} else {
		code = classifyControllerReach(r, b, note)
	}
	if code == "" {
		return Diagnosis{Evidence: ev}
	}
	d := Describe(code)
	d.Evidence = ev
	d.Likely = d.Likely || likely
	return d
}

// The ambiguities a reachability report states rather than resolves
// ("Cannot be told apart").
const (
	ambiguityControllerSilent = "From this device, a controller that is off, one that waits out its own backoff (an hour or more) and one that cannot reach this device without even resolving it look the same."
	ambiguitySessionLost      = "From the controller, a device that dropped the session and one that restarted without its StartUp event reaching the controller look the same."
	ambiguityNotOnFabric      = "Why the device no longer holds the fabric is not visible: removal by another administrator, removal at the device, a factory reset and lost storage are the same on the wire."
	ambiguityEcosystem        = "What an ecosystem decides in its cloud or app is not visible to this device."
	ambiguityThread           = "Faults in a Thread mesh behind a border router are not visible from this host."
)

// reachWindow is how far back the churn and the repeat counts look.
const reachWindow = 10 * time.Minute

// events is a filter over a record's events.
type events []ReachEvent

// last is the newest event of kind (any fabric when fabric is 0) at or
// after since, nil for none.
func (es events) last(kind string, fabric uint8, since time.Time) *ReachEvent {
	for i := len(es) - 1; i >= 0; i-- {
		e := &es[i]
		if e.At.Before(since) {
			return nil
		}
		if e.Kind == kind && (fabric == 0 || e.FabricIndex == 0 || e.FabricIndex == fabric) {
			return e
		}
	}
	return nil
}

// count is the number of events of kind (fabric as for last) at or after
// since that match.
func (es events) count(kind string, fabric uint8, since time.Time, match func(*ReachEvent) bool) int {
	n := 0
	for i := range es {
		e := &es[i]
		if e.Kind == kind && !e.At.Before(since) && (fabric == 0 || e.FabricIndex == 0 || e.FabricIndex == fabric) && (match == nil || match(e)) {
			n++
		}
	}
	return n
}

// at formats t for evidence.
func at(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ecosystemText names the fabric's ecosystem from the report's fabrics.
func ecosystemText(r *Report, index uint8, vendor *uint16) string {
	for _, f := range r.Fabrics {
		if f.Index == index && f.Ecosystem != "" {
			return f.Ecosystem
		}
	}
	if vendor != nil {
		if e := EcosystemOf(*vendor); e != "" {
			return e
		}
		return fmt.Sprintf("vendor 0x%04X", *vendor)
	}
	return "an unknown ecosystem"
}

// probeFailed reports whether the report's probe named probe ran and
// failed.
func probeFailed(r *Report, probe string) bool {
	for i := range r.Findings {
		if f := &r.Findings[i]; f.Probe == probe && !f.OK {
			return true
		}
	}
	return false
}

// hostNoIPv6 reports a host without a usable IPv6 interface, when the
// interfaces could be listed.
func hostNoIPv6(r *Report) bool {
	return r.Environment.Error == "" && len(r.Environment.Interfaces) > 0 && !r.Environment.IPv6
}

// The probe names the recorders run.
const (
	// ProbeAddressChange is the reason of an address monitor run started
	// because the session's address left DNS-SD (client/peer
	// ReasonAddressChange).
	ProbeAddressChange = "address-change"
	// ProbeUnacknowledged is the reason of a run started because a message
	// waited for its acknowledgement while DNS-SD named other addresses than
	// the session's (client/peer ReasonUnacknowledged).
	ProbeUnacknowledged = "unacknowledged"
	ProbeOwnRecord      = "own-dns-sd-record"
	ProbeResolve        = "operational-resolve"
	ProbeLiveness       = "liveness"
	ProbeRoute          = "route"
	ProbeIPv6           = "ipv6-addresses"
	ProbeClock          = "clock"
	ProbeQueries        = "dns-sd-queries"
	// ProbeCommissionings asks the controller's nodes for an unfinished
	// commissioning.
	ProbeCommissionings = "unfinished-commissionings"
	// ProbeCertificates compares the validity of the fabric's root and
	// intermediate certificate with the clock.
	ProbeCertificates = "certificates"
	// ProbeCertificateRenewal asks whether the start renewed the controller's
	// own operational key and certificate.
	ProbeCertificateRenewal = "certificate-renewal"
)

// classifyNodeReach is the device side's verdict on one fabric.
func classifyNodeReach(r *Report, b *Reachability, note func(string, ...any), likely *bool) Code {
	es := events(b.Events)
	fab := b.FabricIndex
	if code := nodeLifecycle(r, b, es, note); code != "" {
		return code
	}
	if c := es.count(ReachSessionClosed, fab, r.End.Add(-reachWindow), func(e *ReachEvent) bool { return e.Reason == CloseEvictedPerPeer }); c >= 3 {
		note("%d sessions of this fabric were evicted for the per-peer limit within %s: a controller opens sessions in a loop.", c, reachWindow)
		return CodeControllerSessionChurn
	}
	if b.Reachable {
		note("The fabric has a live subscription: the controller reaches this device.")
		return ""
	}
	if hostNoIPv6(r) {
		note("No interface of this host is up, multicast capable and holds an IPv6 address.")
		return CodeHostNoIPv6
	}
	end := es.last(ReachSubscriptionEnded, fab, time.Time{})
	since := b.Started
	if end != nil {
		since = end.At
		note("The fabric's last subscription (%d) ended at %s: %s.", end.Subscription, at(end.At), nonEmpty(end.Reason, "reason not recorded"))
	}
	if code := nodeHandshake(es, fab, since, note, likely); code != "" {
		return code
	}
	if end != nil {
		if code := nodeSubscriptionEnd(es, fab, end, note); code != "" {
			return code
		}
	}
	if code := nodeDNSSD(r, es, note); code != "" {
		return code
	}
	return nodeSilence(b, es, fab, end, since, note)
}

// nodeLifecycle is the fabric's own lifecycle: removed, rolled back.
func nodeLifecycle(r *Report, b *Reachability, es events, note func(string, ...any)) Code {
	fab := b.FabricIndex
	if e := es.last(ReachFabricRolledBack, fab, time.Time{}); e != nil && !b.FabricPresent {
		note("Fabric %d was added at a pairing and rolled back at %s when the fail-safe expired (no Leave event).", fab, at(e.At))
		return CodeFabricRolledBack
	}
	e := es.last(ReachFabricRemoved, fab, time.Time{})
	if e == nil {
		if !b.FabricPresent {
			note("Fabric %d is not in this device's fabric table, and its removal was not recorded since this device started at %s.", fab, at(b.Started))
			return CodeFabricRemoved
		}
		return ""
	}
	switch {
	case e.Reason == "local":
		note("Fabric %d was removed at %s without a RemoveFabric command: the host removed it or the device was reset.", fab, at(e.At))
	case e.AccessingFabric == fab:
		note("Fabric %d removed itself at %s (RemoveFabric over its own session): %s removed this device, as an app does when the user deletes the device there.", fab, at(e.At), ecosystemText(r, fab, e.VendorID))
		note(ambiguityEcosystem)
	default:
		note("The administrator of fabric %d (%s) removed fabric %d (%s) at %s.", e.AccessingFabric, ecosystemText(r, e.AccessingFabric, e.VendorID), fab, ecosystemText(r, fab, nil), at(e.At))
	}
	return CodeFabricRemoved
}

// own counts the events of kind of fabric exactly (fab, or 0 for the
// ones no fabric can be named for) at or after since.
func (es events) own(kind string, fab uint8, since time.Time) int {
	return es.count(kind, 0, since, func(e *ReachEvent) bool { return e.FabricIndex == fab })
}

// lastOwn is the newest event of kind of fabric exactly at or after since.
func (es events) lastOwn(kind string, fab uint8, since time.Time) *ReachEvent {
	for i := len(es) - 1; i >= 0 && !es[i].At.Before(since); i-- {
		if e := &es[i]; e.Kind == kind && e.FabricIndex == fab {
			return e
		}
	}
	return nil
}

// nodeHandshake reads the CASE handshakes since the last subscription
// ended: our rejections, and Sigma1s that never completed. A Sigma1 the
// responder resolved to this fabric, and a rejection after it, are the
// fabric's; one no fabric can be named for (a NoSharedTrustRoots, a
// Sigma1 that never resolved) is weighed only while no other fabric
// opened a session in the same time — another controller's handshakes
// look the same — and then stated as likely.
func nodeHandshake(es events, fab uint8, since time.Time, note func(string, ...any), likely *bool) Code {
	if es.own(ReachSessionOpened, fab, since) > 0 {
		return ""
	}
	if f := es.lastOwn(ReachCASEFailed, fab, since); f != nil && f.Status != nil && f.Status.Code == scInvalidParam {
		note("At %s this device answered a Sigma of this fabric's controller with InvalidParam: %s.", at(f.At), nonEmpty(f.Text, "reason not recorded"))
		return CodeCASERejectedByUs
	}
	if sigma1 := es.own(ReachSigma1, fab, since); sigma1 >= 2 {
		note("%d Sigma1 for this fabric arrived since %s and were answered, and no session was established: the controller's Sigma3 never came.", sigma1, at(since))
		return CodeHandshakeNotCompleting
	}
	others := es.count(ReachSessionOpened, 0, since, func(e *ReachEvent) bool { return e.FabricIndex != fab })
	if others > 0 {
		if es.own(ReachCASEFailed, 0, since) > 0 || es.own(ReachSigma1, 0, since) > 0 {
			note("Handshakes no fabric can be named for arrived since %s, while controllers of other fabrics opened %d sessions: they are not taken as this fabric's.", at(since), others)
		}
		return ""
	}
	if f := es.lastOwn(ReachCASEFailed, 0, since); f != nil && f.Status != nil {
		switch f.Status.Code {
		case scNoSharedRoot:
			note("At %s this device answered a Sigma1 with NoSharedTrustRoots: the controller holds a fabric this device does not. A Sigma1 for an unknown fabric identifies no controller, and no other fabric's controller connected since %s.", at(f.At), at(since))
			*likely = true
			return CodeSigma1UnknownFabric
		case scInvalidParam:
			note("At %s this device answered a Sigma with InvalidParam before it named a fabric: %s.", at(f.At), nonEmpty(f.Text, "reason not recorded"))
			*likely = true
			return CodeCASERejectedByUs
		}
	}
	if sigma1 := es.own(ReachSigma1, 0, since); sigma1 >= 2 && es.own(ReachCASEFailed, 0, since) == 0 {
		note("%d Sigma1 no fabric can be named for arrived since %s and were answered, and no session was established; no other fabric's controller connected meanwhile.", sigma1, at(since))
		*likely = true
		return CodeHandshakeNotCompleting
	}
	return ""
}

// nodeSubscriptionEnd reads how the last subscription ended.
func nodeSubscriptionEnd(es events, fab uint8, end *ReachEvent, note func(string, ...any)) Code {
	switch end.Reason {
	case EndPeerRefused:
		note("The controller answered a report with an error status, which ends the subscription at once.")
		return CodeSubscriptionRefusedByPeer
	case EndNOCUpdated:
		note("An UpdateNOC closed the fabric's sessions at %s, and its controller did not subscribe again.", at(end.At))
		return CodeFabricNOCUpdated
	case EndSessionClosed, EndFabricRemoved:
		c := closeAt(es, fab, end)
		if c == nil {
			return ""
		}
		switch c.Reason {
		case CloseEvictedPerPeer, CloseEvictedTableFull:
			note("Its session %d was evicted at %s (%s).", c.Session, at(c.At), c.Reason)
			return CodeSessionEvicted
		case CloseNOCUpdated:
			note("Its session %d was closed at %s by UpdateNOC.", c.Session, at(c.At))
			return CodeFabricNOCUpdated
		}
	}
	return ""
}

// closeAt is the close of the session end's subscription ran on, within
// a second of the end: the one of that session, else the nearest one of
// the fabric — not the newest, which may be a later ordinary close.
func closeAt(es events, fab uint8, end *ReachEvent) *ReachEvent {
	var best *ReachEvent
	var bestGap time.Duration
	for i := range es {
		e := &es[i]
		if e.Kind != ReachSessionClosed || e.FabricIndex != fab {
			continue
		}
		gap := e.At.Sub(end.At).Abs()
		if gap > time.Second {
			continue
		}
		if end.Session != 0 && e.Session == end.Session {
			return e
		}
		if best == nil || gap < bestGap {
			best, bestGap = e, gap
		}
	}
	return best
}

// nodeDNSSD reads this device's own DNS-SD: announcements that reached
// no interface, an address change no announcement followed, its own
// record not resolvable.
func nodeDNSSD(r *Report, es events, note func(string, ...any)) Code {
	if a := es.last(ReachDNSSDAnnounce, 0, time.Time{}); a != nil && (a.Reach == SendFailed || a.Reach == SendUntried) {
		reached := es.count(ReachDNSSDAnnounce, 0, a.At.Add(-time.Second), func(e *ReachEvent) bool { return e.Reach.Left() })
		if reached == 0 {
			note("This device's last announcement at %s reached no interface (%s on %s).", at(a.At), a.Reach, nonEmpty(a.Interface, "every interface"))
			return CodeMDNSSendFailed
		}
	}
	// Only a gained address is judged: after a loss the publication carries
	// goodbyes, and announces again only while the interface is still
	// listed, so a missing announcement proves nothing there.
	if c := es.last(ReachAddressChange, 0, time.Time{}); c != nil && AddressChange(c.Reason) == ChangeGained && r.End.Sub(c.At) > 5*time.Second {
		followed := es.count(ReachDNSSDAnnounce, 0, c.At, func(e *ReachEvent) bool { return c.Interface == "" || e.Interface == c.Interface })
		if followed == 0 {
			note("This host's interface %s gained an address at %s and no announcement followed there.", nonEmpty(c.Interface, "(every interface)"), at(c.At))
			return CodeMDNSAnnounceMissing
		}
	}
	if probeFailed(r, ProbeOwnRecord) {
		note("This host's query for its own operational record got no answer over multicast.")
		return CodeMDNSSelfUnresolvable
	}
	return ""
}

// nodeSilence is the verdict when nothing on this side failed: the
// controller is silent, or resolves and does not connect, or nothing
// happened yet.
func nodeSilence(b *Reachability, es events, fab uint8, end *ReachEvent, since time.Time, note func(string, ...any)) Code {
	if end == nil {
		// A restart is shown by a fabric this device held before it
		// started — no AddNOC of it since the start — that no controller
		// connected to since. A fabric added since the start is new, not
		// restarted.
		if b.FabricPresent && es.last(ReachStarted, 0, time.Time{}) != nil &&
			es.own(ReachFabricAdded, fab, b.Started) == 0 && es.own(ReachSessionOpened, fab, b.Started) == 0 {
			note("This device started at %s holding this fabric, and no controller of the fabric has connected since; it announced itself again.", at(b.Started))
			note(ambiguityControllerSilent)
			return CodeNodeRestarted
		}
		note("No subscription of this fabric was observed since %s: nothing to conclude yet (a controller's interval may be up to an hour).", at(since))
		return ""
	}
	switch end.Reason {
	case EndReportUnacknowledged, EndSessionClosed, "":
	default:
		return ""
	}
	queries := es.count(ReachDNSSDQuery, fab, since, nil)
	if b.QueriesObservable && queries >= 2 {
		note("%d queries for this device's operational instance name were answered since %s, and no Sigma1 followed.", queries, at(since))
		note("A query proves a host that resolves the name, not the controller that fails; unicast blocked, an unroutable advertised address or the controller's own backoff look the same.")
		return CodeControllerResolvingNotConnecting
	}
	note("No Sigma1 arrived since %s.", at(since))
	if !b.QueriesObservable {
		note("DNS-SD queries are not observable on this host, so their absence proves nothing.")
	}
	note(ambiguityControllerSilent)
	return CodeControllerSilent
}

// classifyControllerReach is the controller's verdict on one node.
func classifyControllerReach(r *Report, b *Reachability, note func(string, ...any)) Code {
	es := events(b.Events)
	if b.Reachable {
		return controllerRecovered(es, note)
	}
	if b.State != "" {
		note("The node's connection state is %s.", b.State)
	}
	if hostNoIPv6(r) {
		note("No interface of this host is up, multicast capable and holds an IPv6 address.")
		return CodeHostNoIPv6
	}
	opened := es.last(ReachSessionOpened, 0, time.Time{})
	var since time.Time
	if opened != nil {
		since = opened.At
	}
	if code := controllerFabric(es, since, note); code != "" {
		return code
	}
	if code := controllerICD(b, note); code != "" {
		return code
	}
	if busy := es.count(ReachCASEFailed, 0, since, func(e *ReachEvent) bool { return e.Status != nil && e.Status.Code == scBusy }); busy >= 2 {
		note("The node answered Busy %d times since %s.", busy, at(since))
		return CodePeerBusy
	}
	return controllerNetwork(r, b, es, since, note)
}

// controllerRecovered is the info verdict on a node that is reachable
// again: what explains the incident it recovered from. A StartUp event
// is evidence of a restart when it arrived live or after the session was
// lost — the priming data of a first subscription carries the node's
// boot StartUp too.
func controllerRecovered(es events, note func(string, ...any)) Code {
	opened := es.last(ReachSessionOpened, 0, time.Time{})
	if opened == nil {
		return ""
	}
	var lostAt time.Time
	for i := range es {
		if e := &es[i]; e.Kind == ReachPeerLost || (e.Kind == ReachSessionClosed && e.Reason == "lost") {
			lostAt = e.At
		}
	}
	// The incident is the one the last connection recovered from: it
	// began at the last loss before that connection, else at the
	// connection before it. A StartUp of an earlier incident, recovered
	// already, explains nothing of this one.
	incident := lostAt
	if lostAt.IsZero() || lostAt.After(opened.At) {
		incident = time.Time{}
		for i := range es {
			if e := &es[i]; e.Kind == ReachSessionOpened && e.At.Before(opened.At) {
				incident = e.At
			}
		}
	}
	restart := func(e *ReachEvent) bool {
		return e.Reason == "startup" && (e.OK || (!lostAt.IsZero() && !e.At.Before(lostAt)))
	}
	if starts := es.count(ReachPeerEvent, 0, incident, restart); starts > 0 {
		note("The node sent %d StartUp event(s) after the session was lost or on a live subscription; the last connection followed a restart.", starts)
		return CodePeerRestarted
	}
	if p := es.last(ReachProbe, 0, time.Time{}); p != nil && p.OK && (p.Reason == ProbeAddressChange || p.Reason == ProbeUnacknowledged) {
		note("At %s the session's address left DNS-SD, the probe of an alternate address %s answered and the session moved there.", at(p.At), p.Peer)
		return CodePeerAddressChanged
	}
	if !lostAt.IsZero() && lostAt.Before(opened.At) {
		note("The session was lost at %s, and a new session was established at %s without a StartUp event.", at(lostAt), at(opened.At))
		note(ambiguitySessionLost)
		return CodeSessionLost
	}
	return ""
}

// controllerFabric reads the node's statements about our fabric: a Leave,
// NoSharedTrustRoots, InvalidParam.
func controllerFabric(es events, since time.Time, note func(string, ...any)) Code {
	if e := es.last(ReachPeerEvent, 0, since); e != nil && e.Reason == "leave" {
		if e.OK {
			note("The node sent a Leave event for this controller's fabric at %s on a live subscription.", at(e.At))
		} else {
			note("A Leave event for this controller's fabric arrived at %s in priming data.", at(e.At))
		}
		note("Who removed the fabric is never visible to the controller.")
		return CodePeerLeftFabric
	}
	f := es.last(ReachCASEFailed, 0, since)
	if f == nil || f.Status == nil {
		return ""
	}
	switch f.Status.Code {
	case scNoSharedRoot:
		note("At %s the node answered Sigma1 with NoSharedTrustRoots: it is reachable and does not hold this controller's fabric.", at(f.At))
		note(ambiguityNotOnFabric)
		return CodePeerNotOnFabric
	case scInvalidParam:
		note("At %s the node answered the handshake with InvalidParam; an expired or not yet valid certificate and a bad signature look the same on the wire.", at(f.At))
		return CodeCASERejectedByPeer
	}
	return ""
}

// controllerICD reads an intermittently connected peer: never probed, it
// is asleep, overdue or without registration.
func controllerICD(b *Reachability, note func(string, ...any)) Code {
	icd := b.ICD
	if icd == nil || !icd.LIT {
		return ""
	}
	switch {
	case !icd.Registered:
		note("The node is a Long Idle Time ICD and this controller holds no check-in registration with it.")
		return CodeICDNotRegistered
	case icd.CheckInMissed:
		note("The node's expected check-in did not come (last check-in %s).", at(icd.LastCheckIn))
		return CodeICDCheckInMissed
	default:
		note("The node is a Long Idle Time ICD; it was not probed (a failed probe would close a healthy session).")
		return CodeICDAsleep
	}
}

// controllerNetwork reads routing, DNS-SD and the handshake attempts.
func controllerNetwork(r *Report, b *Reachability, es events, since time.Time, note func(string, ...any)) Code {
	if probeFailed(r, ProbeRoute) {
		note("This host has no route to an operational address of the node (the kernel refuses the send).")
		return CodeIPv6RouteMissing
	}
	gone := es.last(ReachRecordDisappeared, 0, time.Time{})
	back := es.last(ReachRecordAppeared, 0, time.Time{})
	if (gone != nil && (back == nil || back.At.Before(gone.At))) || probeFailed(r, ProbeResolve) {
		note("The node's operational record is not in DNS-SD and its last address does not answer.")
		note("A device that is off, on another network or VLAN, or behind a filter of mDNS looks the same.")
		return CodePeerNotAdvertising
	}
	if es.count(ReachCASEUnresponsive, 0, since, nil) > 0 || probeFailed(r, ProbeLiveness) {
		note("The node's record is current, Sigma1 went to its addresses, and nothing answered.")
		note("A firewall, a hung device, a record cached after the device left without a goodbye and silent routing look the same.")
		note(ambiguityThread)
		return CodePeerNoResponse
	}
	if c := es.last(ReachPeerClosedSession, 0, since); c != nil {
		note("The node closed its session with CloseSession at %s.", at(c.At))
		return CodePeerClosedSession
	}
	if probeFailed(r, ProbeOwnRecord) {
		note("This host cannot resolve its own DNS-SD record over multicast.")
		return CodeMDNSSelfUnresolvable
	}
	if b.State == "reconnecting" || b.State == "waiting-for-discovery" {
		note("No attempt failed with a reason this record holds; the controller tries again.")
		return CodeRetryPending
	}
	return ""
}
