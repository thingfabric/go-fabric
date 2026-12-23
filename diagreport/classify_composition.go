// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"time"
)

// The bounds the composition classifier reads by.
const (
	// unusedGrace is how long after a change's delivery the absence of a
	// request for a new endpoint is read as "unused" at all: a wildcard
	// subscriber needs no request (fact note §A.4), so the verdict is a
	// likely one either way.
	unusedGrace = 2 * time.Minute
	// flapTransitions within flapWindow of one endpoint are flapping (the
	// module's own threshold: three round trips in ten minutes).
	flapTransitions = 6
	flapWindow      = 10 * time.Minute
)

// compositionClassifier reads [KindComposition] reports: the newest
// change's identity faults and delivery, the use of what it added and
// removed, then the record's names and Reachable transitions
// (notes/reads/2026-12-14-fact-composition-command-report.md §A.5, §E).
// A delivered change whose added endpoints every delivered fabric uses
// is [CodeCompositionInUse]; a record without a fault is the zero
// diagnosis with its evidence.
type compositionClassifier struct{}

func (compositionClassifier) Kind() Kind { return KindComposition }

func (compositionClassifier) Classify(r *Report) Diagnosis {
	b := r.Composition
	if b == nil {
		d := Describe(CodeInternal)
		d.Evidence = []string{"The composition report has no body."}
		return d
	}
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	code := classifyComposition(r, b, note)
	if code == "" {
		return Diagnosis{Evidence: ev}
	}
	d := Describe(code)
	d.Evidence = ev
	return d
}

// classifyComposition is the verdict on b, its evidence through note.
func classifyComposition(r *Report, b *Composition, note func(string, ...any)) Code {
	if len(b.Changes) > 0 {
		c := &b.Changes[len(b.Changes)-1]
		note("The newest composition change at %s added %v, removed %v and changed %v; the root's ConfigurationVersion went from %d to %d.",
			at(c.At), c.Added, c.Removed, c.Changed, c.ConfigurationVersionBefore, c.ConfigurationVersionAfter)
		if code := compIdentity(c, note); code != "" {
			return code
		}
		if code := compDelivery(c, note); code != "" {
			return code
		}
		if code := compStaleUse(b, note); code != "" {
			return code
		}
		if code := compUse(r, b, c, note); code != "" {
			return code
		}
	} else if code := compStaleUse(b, note); code != "" {
		return code
	}
	if code := compNames(b, note); code != "" {
		return code
	}
	return compFlapping(b, note)
}

// compIdentity is an identity fault of change c: a reused endpoint
// number first, then a changed UniqueID. matter.js gives a returning
// endpoint its stored number again and a new one the next free number
// after the last assigned (packages/node/src/storage/server/ServerEndpointStores.ts:117-123,
// :96-102 at effbe2151), and persists a UniqueID once set
// (packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:93-95);
// either fault is the host's (fact note §A.2, §A.5).
func compIdentity(c *CompChange, note func(string, ...any)) Code {
	var code Code
	for _, id := range c.Identity {
		switch id.Kind {
		case IdentityReused:
			note("Endpoint %d named the device with host key %q before and names the device with host key %q now: a controller may keep the old device's name and room on it.", id.Endpoint, id.Before, id.After)
			code = CodeEndpointReused
		case IdentityUniqueID:
			note("Endpoint %d kept its host key and changed its UniqueID from %q to %q.", id.Endpoint, id.Before, id.After)
			if code == "" {
				code = CodeUniqueIDChanged
			}
		default:
		}
	}
	return code
}

// compDelivery is whether change c reached every fabric.
func compDelivery(c *CompChange, note func(string, ...any)) Code {
	var code Code
	for _, d := range c.Delivery {
		switch d.State {
		case DeliveryNotDelivered:
			note("Fabric %d: its %d subscription(s) ended without acknowledging a report that carried the new PartsList.", d.FabricIndex, d.Subscriptions)
			code = CodeCompositionNotDelivered
		case DeliveryNoSubscription:
			note("Fabric %d: no subscription lived at the change and none was established since; its controller learns the change at its next subscribe.", d.FabricIndex)
			code = CodeCompositionNotDelivered
		case DeliveryPending:
			note("Fabric %d: %d subscription(s) live and none has acknowledged a report with the new PartsList yet.", d.FabricIndex, d.Subscriptions)
		case DeliveryDelivered:
			note("Fabric %d: delivered by %s at %s.", d.FabricIndex, nonEmpty(d.Via, "report"), at(d.At))
			if !d.Wildcard && d.Subscriptions > 0 && d.Via == "report" {
				note("Fabric %d subscribes to concrete endpoints only: it receives a new endpoint's data only once it subscribes to it.", d.FabricIndex)
			}
		default:
		}
	}
	return code
}

// compStaleUse is a removed endpoint a controller kept using after its
// removal reached it.
func compStaleUse(b *Composition, note func(string, ...any)) Code {
	var code Code
	for _, u := range b.Uses {
		if u.Removed {
			note("Fabric %d named endpoint %d %d time(s) after its removal reached it (last %s, %s), answered UNSUPPORTED_ENDPOINT.", u.FabricIndex, u.Endpoint, u.Count, at(u.Last), nonEmpty(u.Op, "request"))
			code = CodeStaleEndpointUse
		}
	}
	return code
}

// compUse is whether the fabrics change c reached used what it added.
func compUse(r *Report, b *Composition, c *CompChange, note func(string, ...any)) Code {
	if len(c.Added) == 0 {
		return ""
	}
	used, unused := 0, 0
	for _, d := range c.Delivery {
		if d.State != DeliveryDelivered {
			continue
		}
		if usedBy(b, c, d.FabricIndex) {
			used++
			continue
		}
		if r.End.Sub(d.At) < unusedGrace {
			note("Fabric %d: no request for the new endpoints yet, %s after the delivery.", d.FabricIndex, r.End.Sub(d.At).Round(time.Second))
			continue
		}
		note("Fabric %d: no request named a new endpoint %v since the delivery; a wildcard subscriber needs none, so this proves nothing about what its app shows.", d.FabricIndex, c.Added)
		unused++
	}
	switch {
	case unused > 0:
		return CodeCompositionDeliveredUnused
	case used > 0:
		return CodeCompositionInUse
	default:
		return ""
	}
}

// usedBy reports that fabric named an endpoint change c added at or after
// the change.
func usedBy(b *Composition, c *CompChange, fabric uint8) bool {
	for _, u := range b.Uses {
		if u.FabricIndex == fabric && !u.Removed && !u.Last.Before(c.At) {
			for _, ep := range c.Added {
				if ep == u.Endpoint {
					return true
				}
			}
		}
	}
	return false
}

// compNames is a host name the endpoint does not serve because a
// controller wrote its label: connectedhomeip keeps a written label over
// the application's (src/app/clusters/bridged-device-basic-information-server/BridgedDeviceBasicInformationCluster.cpp:264-274
// at 043d5633), and matter.js's stored values overlay the application's
// defaults (packages/node/src/behavior/state/managed/Datasource.ts:746-749
// at effbe2151; fact note §A.5).
func compNames(b *Composition, note func(string, ...any)) Code {
	var code Code
	for i := range b.Events {
		e := &b.Events[i]
		if e.Kind != CompHostName || e.OK {
			continue
		}
		code = CodeStaleName
		writer := uint8(0)
		for j := range b.Events {
			if w := &b.Events[j]; w.Kind == CompLabelWritten && w.Endpoint == e.Endpoint && !w.At.After(e.At) {
				writer = w.FabricIndex
			}
		}
		if writer != 0 {
			note("Endpoint %d: the host named it %q at %s; the label fabric %d wrote keeps being served; a written label outlives the host's name.", e.Endpoint, e.Text, at(e.At), writer)
		} else {
			note("Endpoint %d: the host named it %q at %s; a label written before this record started keeps being served.", e.Endpoint, e.Text, at(e.At))
		}
	}
	return code
}

// compFlapping is an endpoint whose Reachable changed flapTransitions
// times within flapWindow.
func compFlapping(b *Composition, note func(string, ...any)) Code {
	byEndpoint := map[uint16][]time.Time{}
	for i := range b.Events {
		if e := &b.Events[i]; e.Kind == CompReachable {
			byEndpoint[e.Endpoint] = append(byEndpoint[e.Endpoint], e.At)
		}
	}
	var code Code
	for ep, ts := range byEndpoint {
		for i := 0; i+flapTransitions-1 < len(ts); i++ {
			if ts[i+flapTransitions-1].Sub(ts[i]) <= flapWindow {
				note("Endpoint %d changed Reachable %d times between %s and %s; each change is an attribute report and a ReachableChanged event.", ep, flapTransitions, at(ts[i]), at(ts[i+flapTransitions-1]))
				code = CodeReachableFlapping
				break
			}
		}
	}
	return code
}
