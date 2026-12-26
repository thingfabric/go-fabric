// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/im"
)

// TestSenderWriteIsLogged: a group write leaves one info line that names the
// group, its address and the path, and not the value.
func TestSenderWriteIsLogged(t *testing.T) {
	t.Parallel()
	m, _, _ := senderSetup(t)
	var buf bytes.Buffer
	m.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	s, err := m.Sender(t.Context(), 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	path := im.ConcreteAttributePath{Cluster: 0x0006, Attribute: 0x4001, HasCluster: true, HasAttribute: true}
	if err := s.Write(t.Context(), path, u8List{222}, RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	line := buf.String()
	for _, want := range []string{"level=INFO msg=matter.groups.write", "group_id=257", "address=", "fabric_index=1", "cluster=OnOff", "attribute=0x4001"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
	if strings.Count(line, "\n") != 1 || strings.Contains(line, "222") {
		t.Errorf("want one line without the value, got %q", line)
	}
}
