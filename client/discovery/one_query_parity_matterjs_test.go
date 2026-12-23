// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestParityDiscovery_OneQueryPerResponse: all that one received packet
// leads to is asked for in one query: what the records themselves leave
// open and, behind it, the host a resolution needs once its service has
// changed. The packets are what matter.js at effbe2151 sends for the three
// record orders, as notes/parity/matter/dnssd-query-packets.ts prints them.
// In matter.js the service's pause before it tells its change begins before
// the solicitor's pause before it gathers
// (packages/general/src/net/dns-sd/IpService.ts:342-355 and
// DnssdSolicitor.ts:213-230).
func TestParityDiscovery_OneQueryPerResponse(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"SRV TXT PTR", "PTR SRV TXT", "TXT SRV PTR"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				s := discovery.NewScanner(l.names)
				defer s.Close()
				svc := l.names.Service(chCFID, chNode)
				defer svc.Close()
				q := svc.Name().QName()
				ctx, cancel := context.WithCancel(t.Context())
				wait := background(func() error { _, err := svc.Resolve(ctx); return err })
				l.take()
				records := map[string]string{"SRV": srv(q, chHostA), "TXT": txt(q, `"SII=500"`), "PTR": ptr(chType, chInstB)}
				var packet []string
				for typ := range strings.FieldsSeq(order) {
					packet = append(packet, records[typ])
				}
				l.receive(packet...)
				wantPackets(t, "after the response", l.take(), []string{chInstB + " SRV", chInstB + " TXT", chHostA + " A", chHostA + " AAAA"})
				cancel()
				if err := wait(); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestParityDiscovery_RetriesDueTogether: the retries of two names whose
// timers are due at one instant ask in one query. A search asks for the
// service type and its own subtype from one call; without jitter their
// timers stay together. matter.js at effbe2151 sends one packet for each
// retry then, 120 runs of 120, as notes/parity/matter/dnssd-query-packets.ts
// prints ("retries", apartMs 0): Node runs the timers that are due in one
// pass, and the solicitor gathers after a pause that begins with the first
// of them (packages/general/src/net/dns-sd/DnssdSolicitor.ts:196-222). For
// timers a millisecond or two apart its answer varies from run to run, with
// Node's timer resolution; here they are two instants and two queries.
func TestParityDiscovery_RetriesDueTogether(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error {
			_, err := s.FindCommissionable(ctx, discovery.ByLongDiscriminator(3840), nil)
			return err
		})
		l.advance(3500 * time.Millisecond)
		both := []string{chType + " PTR", "_L3840._sub." + chType + " PTR"}
		got := l.take()
		wantPackets(t, "the query and two retries", got, both, both, both)
		wantEqual(t, "at", times(got), []time.Duration{0, time.Second, 3 * time.Second})
		cancel()
		if err := wait(); err != nil {
			t.Fatal(err)
		}
	})
}
