// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestHostName: the host's name is served until a label is written, is
// capped, persists nothing, and the next assembly's Spec takes over.
func TestHostName(t *testing.T) {
	t.Parallel()
	var written []string
	e := &Endpoint{Version: versiontest.Profile(), FriendlyName: "spec", persistence: hookPersistence{onLabel: func(_ SourceKey, l string) { written = append(written, l) }}}
	if got := e.NodeLabel(); got != "spec" {
		t.Fatalf("NodeLabel %q", got)
	}
	if !e.SetHostName(context.Background(), "host") || e.NodeLabel() != "host" {
		t.Errorf("host name not served: %q", e.NodeLabel())
	}
	if len(written) != 0 {
		t.Errorf("a host name was handed to the persist hook: %v", written)
	}
	if err := e.SetNodeLabel(context.Background(), "written"); err != nil {
		t.Fatalf("SetNodeLabel: %v", err)
	}
	if e.SetHostName(context.Background(), "later") || e.NodeLabel() != "written" {
		t.Errorf("a host name won over a written label: %q", e.NodeLabel())
	}
	long := strings.Repeat("x", 40)
	f := &Endpoint{Version: versiontest.Profile()}
	f.SetHostName(context.Background(), long)
	if got := f.NodeLabel(); len(got) != labelMaxBytes(versiontest.Profile()) {
		t.Errorf("host name not capped: %d bytes", len(got))
	}
	f.bridgedInfo().ClearHostName()
	if f.NodeLabel() != "" {
		t.Errorf("cleared host name still served: %q", f.NodeLabel())
	}
	if labelMaxBytes(versiontest.Profile()) != 32 {
		t.Errorf("labelMaxBytes %d from the generated constraint, want 32", labelMaxBytes(versiontest.Profile()))
	}
	if got := ComposeNodeLabel(versiontest.Profile(), "a", "b"); got != "a (b)" {
		t.Errorf("ComposeNodeLabel %q", got)
	}
}
