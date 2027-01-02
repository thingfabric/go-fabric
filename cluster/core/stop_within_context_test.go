// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/serverlife"
)

// TestStopEndsWithItsContext: a server whose background work is inside the host's
// code says so when the context of its stop ends, and waits for that work again at
// the next one. A server with nothing under way stops whatever its context says.
func TestStopEndsWithItsContext(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for name, server := range map[string]func() (*serverlife.Life, func(context.Context) error){
		"OTA requestor": func() (*serverlife.Life, func(context.Context) error) {
			r := &OTASoftwareUpdateRequestor{cancelRun: func() {}}
			return &r.work, r.Stop
		},
		"time synchronization": func() (*serverlife.Life, func(context.Context) error) {
			s := &TimeSynchronization{}
			return &s.client.work, s.Stop
		},
		"commissioner control": func() (*serverlife.Life, func(context.Context) error) {
			c := &CommissionerControl{cancel: func() {}}
			return &c.work, c.Close
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			work, stop := server()
			if err := stop(ended); err != nil {
				t.Errorf("an idle server's stop = %v, want nil", err)
			}
			release := make(chan struct{})
			_ = work.Go(func() { <-release })
			for range 2 {
				if err := stop(ended); !errors.Is(err, context.Canceled) {
					t.Errorf("stop beside a blocked host = %v, want the context's error", err)
				}
			}
			close(release)
			if err := stop(t.Context()); err != nil {
				t.Errorf("the stop after the host returned = %v, want nil", err)
			}
		})
	}
}
