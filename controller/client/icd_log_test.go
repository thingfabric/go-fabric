// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/fabrictest"
)

// syncLog is a debug log several goroutines write.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// TestICDRegistrationIsLogged: a registration, the Check-In that makes a key
// refresh due and the refresh each leave a line that names the peer; the
// refresh's has the counter in force afterwards. Neither key is in the log.
func TestICDRegistrationIsLogged(t *testing.T) {
	t.Parallel()
	log := &syncLog{}
	p := newICDPair(t, icdPairOptions{controller: fabrictest.ControllerOptions{
		Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}})
	p.register(t, uncovered)
	before, _ := p.icd().Registration()
	addr := p.peerAddr(t)
	peer := fmt.Sprintf("fabric_index=%d node_id=%d", addr.FabricIndex, uint64(addr.NodeID))
	line := func(event string, counterStart uint32) string {
		return fmt.Sprintf("level=DEBUG msg=matter.controller.client.%s node=%s %s check_in_node_id=%d monitored_subject=%d client_type=0 counter_start=%d\n",
			event, p.node.ID(), peer, uint64(p.deviceServerRegistrations(t)[0].CheckInNodeID), before.MonitoredSubject, counterStart)
	}
	if want := line("icd_registered", before.CounterStart); !strings.Contains(log.String(), want) {
		t.Errorf("no %q in\n%s", want, log)
	}
	p.requestRefreshOnNextCheckIn(t)
	p.wakeDevice(t)
	p.eventually(t, "the line of the key refresh", func() bool { return strings.Contains(log.String(), "icd_key_refreshed") })
	after, _ := p.icd().Registration()
	if bytes.Equal(before.Key, after.Key) {
		t.Fatal("the key is the old one")
	}
	for _, want := range []string{line("icd_key_refreshed", after.CounterStart), "msg=icd.peer.checkin_accepted " + peer + " counter="} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in\n%s", want, log)
		}
	}
	noKeyLogged(t, log, before.Key, after.Key)
}

// TestICDRefreshFailureNamesThePeer: a refresh whose request got lost leaves a
// line that names the peer, and none that has the key it offered.
func TestICDRefreshFailureNamesThePeer(t *testing.T) {
	t.Parallel()
	log := &syncLog{}
	p := newICDPair(t, icdPairOptions{controller: fabrictest.ControllerOptions{
		Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}})
	p.register(t, uncovered)
	p.requestRefreshOnNextCheckIn(t)
	dev, addr := p.pair.Device.Addr(), p.peerAddr(t)
	pending := func() []byte { r, _ := p.icd().Registration(); return r.PendingKey }
	p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !sameUDP(d.To, dev) || pending() == nil })
	p.wakeDevice(t)
	p.eventually(t, "the pending key", func() bool { return pending() != nil })
	want := fmt.Sprintf(" fabric_index=%d node_id=%d err=", addr.FabricIndex, uint64(addr.NodeID))
	p.eventually(t, "the line of the refresh that failed", func() bool {
		_, line, ok := strings.Cut(log.String(), "msg=matter.controller.client.icd_refresh_retry ")
		return ok && strings.Contains(line, want)
	})
	reg, _ := p.icd().Registration()
	noKeyLogged(t, log, reg.Key, reg.PendingKey)
}

// noKeyLogged holds log to having none of keys, in no notation a log handler
// or a format verb would use.
func noKeyLogged(t *testing.T, log *syncLog, keys ...[]byte) {
	t.Helper()
	got := strings.ToLower(log.String())
	for _, key := range keys {
		for _, form := range []string{string(key), hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), fmt.Sprintf("%d", key), fmt.Sprintf("%q", key)} {
			if strings.Contains(got, strings.ToLower(form)) {
				t.Errorf("a key is in the log as %q", form)
			}
		}
	}
}
