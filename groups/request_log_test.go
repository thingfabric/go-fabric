// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"bytes"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/groups"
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
	for _, want := range []string{
		"level=INFO msg=matter.groups.write", "group_id=257", "address=" + s.Address().String(), "port=5540", "fabric_index=1",
		fmt.Sprintf("fabric_id=%d", uint64(senderFabricID)), fmt.Sprintf("session_id=%d", s.SessionID()), "exchange_id=", "cluster=OnOff", "attribute=0x4001",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
	// The time and the drawn exchange id may hold the value's digits.
	fixed := regexp.MustCompile(`\b(time|exchange_id)=\S+`).ReplaceAllString(line, "")
	if strings.Count(line, "\n") != 1 || strings.Contains(fixed, "222") {
		t.Errorf("want one line without the value, got %q", line)
	}
}

// TestSenderInvokeIsLogged: a group invoke leaves one info line with the group,
// where it goes, the fabric, the group session and the exchange the message
// went on, and no field of the command.
func TestSenderInvokeIsLogged(t *testing.T) {
	t.Parallel()
	m, _, _ := senderSetup(t)
	var buf bytes.Buffer
	m.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	s, err := m.Sender(t.Context(), 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Invoke(t.Context(), groups.AddGroupRequest{GroupId: 1, GroupName: "marker-name"}, RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	line := buf.String()
	for _, want := range []string{
		"level=INFO msg=matter.groups.invoke", "group_id=257", "address=" + s.Address().String(), "port=5540", "fabric_index=1",
		fmt.Sprintf("fabric_id=%d", uint64(senderFabricID)), fmt.Sprintf("session_id=%d", s.SessionID()),
		fmt.Sprintf("exchange_id=%d ", m.exchangeID), "cluster=Groups", "command=0x00",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
	if strings.Count(line, "\n") != 1 || strings.Contains(line, "marker-name") {
		t.Errorf("want one line without the fields, got %q", line)
	}
	m.SetTransport(nil)
	buf.Reset()
	if err := s.Invoke(t.Context(), groups.AddGroupRequest{}, RequestOptions{}); err == nil || buf.Len() != 0 {
		t.Errorf("a refused send: err %v, log %q", err, buf.String())
	}
}
