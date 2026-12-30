// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// recordingTable is a [SessionTable] that records its calls.
type recordingTable struct {
	mu      sync.Mutex
	next    datatype.SessionID
	calls   []string
	refuse  error
	onFlush func()
}

func (r *recordingTable) note(format string, args ...any) {
	r.mu.Lock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

func (r *recordingTable) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *recordingTable) Allocate(context.Context) (datatype.SessionID, error) {
	r.mu.Lock()
	r.next++
	id := 0x0400 + r.next
	r.mu.Unlock()
	r.note("allocate %#x", int(id))
	return id, nil
}

func (r *recordingTable) Hold(id datatype.SessionID) error {
	r.note("hold %#x", int(id))
	return r.refuse
}

func (r *recordingTable) Established(s *Session) { r.note("established %#x", int(s.ID())) }

func (r *recordingTable) Closing(_ context.Context, s *Session, flush bool) {
	r.note("closing %#x %v", int(s.ID()), flush)
	if flush && r.onFlush != nil {
		r.onFlush()
	}
}

func (r *recordingTable) Release(id datatype.SessionID) { r.note("release %#x", int(id)) }

// TestSessionTable: the manager takes its ids from the node's table and
// tells it the life of each session, in order.
func TestSessionTable(t *testing.T) {
	t.Parallel()
	want := func(t *testing.T, table *recordingTable, calls ...string) {
		t.Helper()
		if got := table.taken(); !slices.Equal(got, calls) {
			t.Fatalf("calls\n%q\nwant\n%q", got, calls)
		}
	}
	t.Run("a session", func(t *testing.T) {
		t.Parallel()
		table := &recordingTable{}
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
		id, err := m.AllocateSessionID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s, _ := newSecurePair(t, m, uint16(id), false)
		m.ReleaseSessionID(id) // the session holds it: nothing goes back
		s.Close()
		s.Close()
		want(t, table, "allocate 0x401", "hold 0x401", "established 0x401", "closing 0x401 false", "release 0x401")
	})
	t.Run("a handshake without a session", func(t *testing.T) {
		t.Parallel()
		table := &recordingTable{refuse: errors.New("test: refused")}
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
		id, err := m.AllocateSessionID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: id, Route: peerAddr, Channel: newSecureConfig()}); !errors.Is(err, table.refuse) {
			t.Fatalf("NewSecureSession with a refused id: %v", err)
		}
		if m.Session(id) != nil {
			t.Fatal("a session was registered under a refused id")
		}
		m.ReleaseSessionID(id)
		want(t, table, "allocate 0x401", "hold 0x401", "release 0x401")
	})
	t.Run("an establishing session of the initiator", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			table := &recordingTable{}
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
			s, err := newEstablishingSecureSession(m, SecureSessionConfig{ID: 0x0401, Route: peerAddr, Channel: newSecureConfig(), PeerParameters: PeerParameters(nil)})
			if err != nil {
				t.Fatal(err)
			}
			// A message held while the handshake ends is delivered after
			// the table knows the session.
			s.held = append(s.held, func() { table.note("delivered") })
			want(t, table, "hold 0x401")
			s.activate()
			s.activate()
			want(t, table, "hold 0x401", "established 0x401", "delivered")
		})
	})
	t.Run("an establishing session that closed", func(t *testing.T) {
		t.Parallel()
		table := &recordingTable{}
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
		s, err := newEstablishingSecureSession(m, SecureSessionConfig{ID: 0x0401, Route: peerAddr, Channel: newSecureConfig(), PeerParameters: PeerParameters(nil)})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		s.activate()
		want(t, table, "hold 0x401", "closing 0x401 false", "release 0x401")
	})
	t.Run("the peer lost", func(t *testing.T) {
		t.Parallel()
		table := &recordingTable{}
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
		s, _ := newSecurePair(t, m, 0x0401, false)
		s.HandlePeerLoss(errors.New("test: gone"))
		got := table.taken()
		if len(got) < 4 || got[2] != "closing 0x401 false" || got[len(got)-1] != "release 0x401" {
			t.Fatalf("calls %q, want the close announced before the id goes back", got)
		}
	})
	// matter.js packages/protocol/src/session/NodeSession.ts:483-488 at
	// 2fc8945be: the counter's rollover ends the session's subscriptions
	// with a flush.
	t.Run("the counter's rollover", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			table := &recordingTable{}
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), Table: table})
			s, _ := rolloverSession(t, m, 0xFFFFFFFF-100_000)
			table.onFlush = func() {
				// What is owed still goes out on the closing session.
				x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
				if err != nil {
					t.Errorf("an exchange during the flush: %v", err)
					return
				}
				x.Close()
			}
			x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := x.Send(t.Context(), im.OpcodeInvokeRequest, []byte{0x15, 0x18}, SendOptions{SuppressAck: true}); err != nil {
				t.Fatal(err)
			}
			x.Close()
			synctest.Wait()
			got := table.taken()
			if !s.IsClosed() || !slices.Equal(got[:3], []string{"hold 0x371", "established 0x371", "closing 0x371 true"}) || got[len(got)-1] != "release 0x371" {
				t.Fatalf("closed %v, calls %q", s.IsClosed(), got)
			}
		})
	})
}

// TestReceiveAbort: closing Abort ends a wait at once, with an error that
// says nothing of the peer.
func TestReceiveAbort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lost := 0
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: func(*Session, error) { lost++ }})
		s, _ := newSecurePair(t, m, 0x0401, false)
		x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		abort := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := x.Next(context.Background(), ReceiveOptions{Abort: abort})
			done <- err
		}()
		synctest.Wait()
		start := time.Now()
		close(abort)
		if err := <-done; !errors.Is(err, ErrReceiveAborted) || time.Since(start) != 0 {
			t.Fatalf("%v after %s, want ErrReceiveAborted at once", err, time.Since(start))
		}
		if lost != 0 || s.IsClosed() {
			t.Fatalf("an aborted wait lost the peer (%d) or closed its session (%v)", lost, s.IsClosed())
		}
	})
}
