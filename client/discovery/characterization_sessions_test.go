// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestCharacterization_SessionOverTheScanner pins a discovery session on
// the DNS-SD scanner, the way a controller pairs by a setup code: the
// device ends the session, and with it the search and its queries; the
// caller's context and the closing cache end one without a device.
func TestCharacterization_SessionOverTheScanner(t *testing.T) {
	t.Parallel()
	reason := errors.New("given up")
	for _, tc := range []struct {
		name string
		end  func(l *lan, cancel context.CancelCauseFunc)
		want error
	}{
		{"found", func(l *lan, _ context.CancelCauseFunc) { l.receive(device(chInstA, chHostA, "fd00::a", 3840)...) }, nil},
		{"another device", func(l *lan, cancel context.CancelCauseFunc) {
			l.receive(device(chInstB, chHostB, "fd00::b", 1)...)
			cancel(reason)
		}, reason},
		{"timeout", func(l *lan, _ context.CancelCauseFunc) { l.advance(time.Minute) }, discovery.ErrDeviceNotDiscovered},
		{"cache closed", func(l *lan, _ context.CancelCauseFunc) { _ = l.names.Close() }, discovery.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				sc := discovery.NewScanner(l.names)
				defer sc.Close()
				l.timersLeft = 1 // the scanner's, where the cache closes first
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				s := discovery.FindInstance(ctx, []discovery.Transport{discovery.IPTransport(sc)}, discovery.SessionOptions{
					Identifier: discovery.ByLongDiscriminator(3840), Timeout: time.Minute, Clock: l.clk,
				})
				wantPackets(t, "the search", l.take(), []string{chType + " PTR", "_L3840._sub." + chType + " PTR"})
				tc.end(l, cancel)
				got, err := s.Wait(context.Background())
				if !errors.Is(err, tc.want) || (err == nil) != (len(got.Device.Addresses) == 1) {
					t.Fatalf("the session ended with %+v, %v; want error %v", got, err, tc.want)
				}
				l.take()
				l.advance(time.Hour)
				wantPackets(t, "after the session", l.take())
			})
		})
	}
}
