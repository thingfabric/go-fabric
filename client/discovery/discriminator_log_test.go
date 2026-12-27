// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestDiscoveryLogsItsDiscriminator: the line of a discovery that starts states
// a long discriminator and a short one under a key each, and none for a
// discovery by something else.
func TestDiscoveryLogsItsDiscriminator(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id   discovery.Identifier
		want string
	}{
		"long":     {discovery.ByLongDiscriminator(3840), " discriminator=3840"},
		"short":    {discovery.ByShortDiscriminator(15), " short_discriminator=15"},
		"instance": {discovery.ByInstanceID("device-a"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				log := &logBuffer{}
				s := discovery.FindAll(context.Background(), []discovery.Transport{newFixed(deviceA)},
					discovery.SessionOptions{Identifier: tc.id, Logger: slog.New(slog.NewTextHandler(log, nil))}, func(context.Context, discovery.Candidate) {})
				synctest.Wait()
				s.Stop()
				_, _ = s.Wait(context.Background())
				line := ""
				for l := range strings.SplitSeq(log.String(), "\n") {
					if strings.Contains(l, "matter.controller.discovery.initiating") {
						line = l
					}
				}
				if line == "" || !strings.HasSuffix(line, tc.want) || (tc.want == "" && strings.Contains(line, "discriminator=")) {
					t.Errorf("line %q, want it to end in %q", line, tc.want)
				}
			})
		})
	}
}
