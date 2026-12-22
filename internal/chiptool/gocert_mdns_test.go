// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// The Go TH's mDNS evidence. Mirrors matter.js
// support/chip-testing/src/cert/mdns-probe.ts (at effbe2151): a presence
// or absence verdict rests only on answers received on the wire after the
// check started, never on a cache that outlived the action the check
// judges, and every absence check needs the control of a presence check
// for the same target, run before the action (MdnsControl :96,
// assertProbeOptions :372). matter.js recorded the failures of its earlier
// cache-based checks (support/chip-testing/test/cert/AGENTS.md at
// effbe2151): TC-DD-3.20 step 4's presence check passed off a record
// cached in step 1, 35 ms before the device published it (:2241-2244), and
// recordUnpair's absence check failed on chip-local with a live SRV after
// its 30 s window (:2260-2262). The Go cache path allows both: a
// Scanner reports cached matches before it queries
// (client/discovery/scanner.go FindCommissionable) and a Browse counts
// cached instances at once (browse.go Browse), and a withdrawn record
// leaves a cache only by a goodbye it received or by its TTL.
//
// Go has no probe socket of its own here; a probe is a DNS-SD cache opened
// for that probe alone ([goTH.probeNames]) and closed after it. A fresh
// cache holds no known answers, so every record it reports arrived on the
// wire after it opened — the Go form of matter.js's rule that an answer
// counts only inside a probe's send→grace window (Observation.stateAt
// :176-189). A goodbye (TTL 0) for a name the fresh cache does not hold
// decides nothing, as there.
const (
	// mdnsProbeWindow is one probe: the queries the cache's solicitor sends
	// and the answers to them. matter.js spaces probes PROBE_INTERVAL 2 s
	// apart and waits ANSWER_GRACE 1 s for each (mdns-probe.ts:33, :40);
	// a Go probe also resolves SRV and AAAA before it reports an instance,
	// so it takes the 3 s browse the Go TH used before.
	mdnsProbeWindow = 3 * time.Second
	// mdnsSilentProbes is SILENT_PROBES (mdns-probe.ts:43): unanswered
	// probes in a row that show a target stopped answering.
	mdnsSilentProbes = 2
	// mdnsMinAbsenceWindow is MIN_ABSENCE_WINDOW (mdns-probe.ts:49) for
	// the Go probe: room for mdnsSilentProbes probes.
	mdnsMinAbsenceWindow = mdnsSilentProbes * mdnsProbeWindow
)

// mdnsControl is matter.js's MdnsControl (mdns-probe.ts:96): what a
// presence check proved, for a later absence check of the same target.
// Only a presence check that passed returns one.
type mdnsControl struct {
	target string
}

// operationalTarget and commissionableTarget key a control to the record
// it proved, so an absence check cannot borrow another target's control.
func operationalTarget(instance string) string {
	return "operational " + strings.ToUpper(instance)
}

func commissionableTarget(discriminator uint16) string {
	return fmt.Sprintf("commissionable discriminator %d", discriminator)
}

// errNoCommissionableRecord is a commissionable probe that saw no record
// of the daemon for the discriminator.
var errNoCommissionableRecord = errors.New("no commissionable record")

// assertAbsenceCheck is assertProbeOptions (mdns-probe.ts:372-388): an
// absence check needs a window of at least mdnsMinAbsenceWindow and the
// control of a presence check of the same target run before the action.
func assertAbsenceCheck(target string, control *mdnsControl, d time.Duration) error {
	if d < mdnsMinAbsenceWindow {
		return fmt.Errorf("an mDNS absence check needs a window of at least %s, got %s", mdnsMinAbsenceWindow, d)
	}
	if control == nil {
		return fmt.Errorf("an mDNS absence check for the %s needs the control of a presence check for it, run before the action", target)
	}
	if control.target != target {
		return fmt.Errorf("an mDNS absence check for the %s got the control of the %s", target, control.target)
	}
	return nil
}

// probeNames opens a DNS-SD cache for one probe; the caller closes it.
func (th *goTH) probeNames() (*discovery.Names, error) {
	return discovery.Open(nil)
}

// probeOperational is one probe for an operational instance: whether a
// fresh cache's browse of _matter._tcp found it.
func (th *goTH) probeOperational(instance string) (bool, error) {
	names, err := th.probeNames()
	if err != nil {
		return false, err
	}
	defer func() { _ = names.Close() }()
	is, err := th.browse(names, "_matter._tcp.local", mdnsProbeWindow)
	if err != nil {
		// No probe ran; it is no silence.
		return false, err
	}
	if err := th.ctx.Err(); err != nil {
		// The case ended inside the probe's window; no silence either.
		return false, err
	}
	return slices.ContainsFunc(is, func(in discovery.Instance) bool { return strings.EqualFold(in.Name, instance) }), nil
}

// operationalPresent waits up to d for an answer for the operational
// instance (checkMdns with operationalRecords: 1, mdns-check.ts:92) and
// returns the control a later absence check of it needs.
func (th *goTH) operationalPresent(instance string, d time.Duration) (*mdnsControl, error) {
	deadline := time.Now().Add(d)
	for {
		found, err := th.probeOperational(instance)
		if err != nil {
			return nil, err
		}
		if found {
			return &mdnsControl{target: operationalTarget(instance)}, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("no operational record %s answered within %s", instance, d)
		}
	}
}

// operationalAbsent waits up to d for the operational instance to stop
// answering (operationalRecords: 0 with control): mdnsSilentProbes
// probes in a row without its answer, after the presence check whose
// control it takes.
func (th *goTH) operationalAbsent(instance string, control *mdnsControl, d time.Duration) error {
	if err := assertAbsenceCheck(operationalTarget(instance), control, d); err != nil {
		return err
	}
	return th.silentWithin(d, func() (bool, error) { return th.probeOperational(instance) },
		func() error { return fmt.Errorf("the operational record %s still answers after %s", instance, d) })
}

// commissionablePresent is commissionable with its control: the daemon
// on port answers for the long discriminator within d.
func (th *goTH) commissionablePresent(discriminator uint16, port int, instances []string, d time.Duration) (*discovery.Device, *mdnsControl, error) {
	found, err := th.commissionableAmong(discriminator, port, d, instances)
	if err != nil {
		return nil, nil, err
	}
	return found, &mdnsControl{target: commissionableTarget(discriminator)}, nil
}

// commissionableAbsent waits up to d for the daemon on port to stop
// answering for the discriminator within d: mdnsSilentProbes probes in a
// row without its record, after the presence check whose control it
// takes. A commissionable absence check takes no instance names (matter.js
// at effbe2151, mdns-check.ts:128-133): any record of the daemon for the
// discriminator is an answer.
func (th *goTH) commissionableAbsent(discriminator uint16, port int, control *mdnsControl, d time.Duration) error {
	if err := assertAbsenceCheck(commissionableTarget(discriminator), control, d); err != nil {
		return err
	}
	return th.silentWithin(d, func() (bool, error) {
		_, err := th.commissionableAmong(discriminator, port, mdnsProbeWindow, nil)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, errNoCommissionableRecord) && th.ctx.Err() == nil:
			return false, nil
		default:
			return false, err
		}
	}, func() error {
		return fmt.Errorf("a commissionable record for discriminator %d at port %d still answers after %s", discriminator, port, d)
	})
}

// silentWithin runs probe until mdnsSilentProbes of them in a row saw no
// answer, or d is over (then late's error); an answer resets the count.
func (th *goTH) silentWithin(d time.Duration, probe func() (bool, error), late func() error) error {
	deadline := time.Now().Add(d)
	silent := 0
	for time.Now().Before(deadline) {
		answered, err := probe()
		if err != nil {
			return err
		}
		if answered {
			silent = 0
			continue
		}
		silent++
		if silent >= mdnsSilentProbes {
			return nil
		}
	}
	return late()
}
