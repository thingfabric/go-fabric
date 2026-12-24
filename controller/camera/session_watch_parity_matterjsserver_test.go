// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The cases of matterjs-server's
// packages/ws-controller/test/WebRtcProviderSessionWatchTest.ts:77-559 at
// 0bd06f2, ported by meaning: MockTime is the fake clock, a microtask wait
// is wait() on the watch's sweeps, a logged message is a slog record
// (notice is Info).

const (
	wCamera     = uint64(5)
	wEndpoint   = uint16(1)
	wServer     = uint64(100)
	wController = uint64(200)
)

// watchFixture is the Fixture of WebRtcProviderSessionWatchTest.ts:25-65,
// matterjs-server at 0bd06f2.
type watchFixture struct {
	mu          sync.Mutex
	sessions    map[uint16][]sessionPeer
	requestor   map[uint16]bool
	reports     []string
	ended       []uint16
	endAttempts int
	endFailure  error
	endGate     chan struct{}
	providers   func() []datatype.EndpointNumber
	onReport    func(ep datatype.EndpointNumber)
	lookups     int
}

func (f *watchFixture) localNodeID() datatype.NodeID { return datatype.NodeID(wServer) }

func (f *watchFixture) providerEndpoints(datatype.NodeID) []datatype.EndpointNumber {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.providers != nil {
		return f.providers()
	}
	var out []datatype.EndpointNumber
	for ep := range f.sessions {
		out = append(out, datatype.EndpointNumber(ep))
	}
	slices.Sort(out)
	return out
}

func (f *watchFixture) currentSessions(t target) ([]sessionPeer, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[uint16(t.endpointID)]
	return slices.Clone(s), ok
}

func (f *watchFixture) requestorSessionIDs(target) map[uint16]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[uint16]bool{}
	for id := range f.requestor {
		out[id] = true
	}
	return out
}

func (f *watchFixture) endSession(_ context.Context, k sessionKey) error {
	f.mu.Lock()
	f.endAttempts++
	gate := f.endGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.endFailure != nil {
		return f.endFailure
	}
	f.ended = append(f.ended, k.id)
	return nil
}

func (f *watchFixture) reported(t target, present map[uint16]bool, restarted bool) {
	ids := make([]int, 0, len(present))
	for id := range present {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.Itoa(id)
	}
	f.mu.Lock()
	f.reports = append(f.reports, fmt.Sprintf("%d/%d [%s] restarted=%v", t.nodeID, t.endpointID, strings.Join(parts, ","), restarted))
	onReport := f.onReport
	f.mu.Unlock()
	if onReport != nil {
		onReport(t.endpointID)
	}
}

func (f *watchFixture) set(ep datatype.EndpointNumber, s []sessionPeer) {
	f.mu.Lock()
	f.sessions[uint16(ep)] = s
	f.mu.Unlock()
}

func (f *watchFixture) snapshot() (reports []string, ended []uint16, attempts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reports), slices.Clone(f.ended), f.endAttempts
}

func ours(ids ...uint16) []sessionPeer {
	out := make([]sessionPeer, len(ids))
	for i, id := range ids {
		out[i] = sessionPeer{id: id, peerNodeID: datatype.NodeID(wServer)}
	}
	return out
}

// recordingHandler keeps every slog record as "LEVEL msg", with its
// webrtc_session_id and count.
type recordingHandler struct {
	mu   *sync.Mutex
	logs *[]string
}

func (h recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h recordingHandler) Handle(_ context.Context, r slog.Record) error {
	line := r.Level.String() + " " + r.Message
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "webrtc_session_id" || a.Key == "count" {
			line += " " + a.Key + "=" + a.Value.String()
		}
		return true
	})
	h.mu.Lock()
	*h.logs = append(*h.logs, line)
	h.mu.Unlock()
	return nil
}

func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h recordingHandler) WithGroup(string) slog.Handler { return h }

func newWatchFixture() (*watchFixture, *sessionWatch, *clocktest.Fake, func() []string) {
	f := &watchFixture{sessions: map[uint16][]sessionPeer{wEndpoint: {}}, requestor: map[uint16]bool{}}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var mu sync.Mutex
	var logs []string
	w := newSessionWatch(context.Background(), f, clk, slog.New(recordingHandler{&mu, &logs}))
	return f, w, clk, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(logs)
	}
}

// pastFirstBatch gets the reports of the first batch out of a test's way
// (pastFirstBatch, WebRtcProviderSessionWatchTest.ts:72-75, matterjs-server
// at 0bd06f2).
func pastFirstBatch(f *watchFixture, w *sessionWatch) {
	w.reportCompleted(datatype.NodeID(wCamera))
	w.wait()
	f.mu.Lock()
	f.reports = nil
	f.mu.Unlock()
}

func wantReports(t *testing.T, f *watchFixture, want ...string) {
	t.Helper()
	got, _, _ := f.snapshot()
	if want == nil {
		want = []string{}
	}
	if got == nil {
		got = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("reports = %q, want %q", got, want)
	}
}

func wantEnded(t *testing.T, f *watchFixture, want ...uint16) {
	t.Helper()
	_, got, _ := f.snapshot()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("ended = %v, want %v", got, want)
	}
}

// TestSessionWatchParityMatterjsServer is describe("WebRtcProviderSessionWatch")
// (WebRtcProviderSessionWatchTest.ts:77-559, matterjs-server at 0bd06f2).
func TestSessionWatchParityMatterjsServer(t *testing.T) {
	t.Run("reports a changed CurrentSessions at the batch end with this server's ids only", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		f.set(datatype.EndpointNumber(wEndpoint), append(ours(3), sessionPeer{id: 4, peerNodeID: datatype.NodeID(wController)}))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		wantReports(t, f)
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [3] restarted=false")
	})
	t.Run("marks the report as a restart when the batch carried a StartUp event, in either order", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.startedUp(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=true", "5/1 [] restarted=false")
	})
	t.Run("marks an endpoint's first change report after the StartUp event as a restart, batches later", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.startedUp(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=true", "5/1 [] restarted=false")
	})
	t.Run("keeps the mark through a report built from node state in the StartUp batch", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(3))
		w.startedUp(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		f.set(datatype.EndpointNumber(wEndpoint), nil)
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [3] restarted=false", "5/1 [] restarted=true")
	})
	t.Run("keeps the mark through a report sweepAgain or endpointAdded builds from node state", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.startedUp(datatype.NodeID(wCamera))
		w.sweepAgain(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.endpointAdded(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=false", "5/1 [] restarted=false", "5/1 [] restarted=true")
	})
	t.Run("forgets a StartUp event ${RESTART_MARK_TIMEOUT} ms after it arrived", func(t *testing.T) {
		f, w, clk, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.startedUp(datatype.NodeID(wCamera))
		clk.Advance(restartMarkTimeout - time.Millisecond)
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.startedUp(datatype.NodeID(wCamera))
		clk.Advance(restartMarkTimeout)
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=true", "5/1 [] restarted=false")
	})
	t.Run("reports and sweeps every endpoint when handling one report throws", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		f.set(2, ours(2))
		f.onReport = func(ep datatype.EndpointNumber) {
			if ep == datatype.EndpointNumber(wEndpoint) {
				panic("listener failed")
			}
		}
		w.startedUp(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantReports(t, f, "5/1 [1] restarted=true", "5/2 [2] restarted=false", "5/1 [1] restarted=false")
		// Each endpoint's sweep runs on its own goroutine: the order across
		// endpoints is not the test's.
		_, ended, _ := f.snapshot()
		slices.Sort(ended)
		if !slices.Equal(ended, []uint16{1, 2}) {
			t.Errorf("ended = %v, want [1 2]", ended)
		}
	})
	t.Run("marks the first report of each endpoint after a StartUp event, in whichever batch it comes", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(2, nil)
		pastFirstBatch(f, w)
		w.startedUp(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), 2})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=true", "5/1 [] restarted=false", "5/2 [] restarted=true")
	})
	t.Run("reports a changed endpoint once: the batch end consumes its change", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=false")
	})
	t.Run("reports nothing for an endpoint whose provider state is gone", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		f.mu.Lock()
		delete(f.sessions, wEndpoint)
		f.mu.Unlock()
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f)
	})
	t.Run("drops the StartUp event of a removed node", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		pastFirstBatch(f, w)
		w.startedUp(datatype.NodeID(wCamera))
		w.nodeRemoved(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=false", "5/1 [] restarted=false")
	})
	t.Run("keeps the sweep done for other nodes when a node is removed", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(15)
		w.nodeRemoved(1)
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		w.endpointAdded(datatype.NodeID(wCamera))
		w.endpointAdded(15)
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(15)
		w.wait()
		wantEnded(t, f)
	})
	t.Run("sweeps an endpoint again after sweepAgain, ending what the requestor does not hold", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		w.reportCompleted(datatype.NodeID(wCamera))
		f.set(datatype.EndpointNumber(wEndpoint), ours(4, 5))
		f.requestor[5] = true
		w.sweepAgain(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 4)
	})
	t.Run("keeps waiting with the sweep while a second establishing call on the endpoint runs", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(7))
		var finished [2]chan error
		gates := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		started := make(chan struct{}, 2)
		for i := range gates {
			finished[i] = make(chan error, 1)
			go func() {
				_, err := establishingDo(w, tTarget5(), func() (struct{}, error) { started <- struct{}{}; <-gates[i]; return struct{}{}, nil })
				finished[i] <- err
			}()
		}
		<-started
		<-started
		close(gates[0])
		<-finished[0]
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f)
		close(gates[1])
		<-finished[1]
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 7)
	})
	t.Run("lets the sweep run again once an establishing call failed", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(7))
		if _, err := establishingDo(w, tTarget5(), func() (struct{}, error) { return struct{}{}, errors.New("refused") }); err == nil {
			t.Fatal("the establishing call did not fail")
		}
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 7)
	})
	t.Run("sweeps an endpoint added after the node's first batch end", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.mu.Lock()
		f.sessions = map[uint16][]sessionPeer{}
		f.mu.Unlock()
		w.reportCompleted(datatype.NodeID(wCamera))
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		w.endpointAdded(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1)
	})
	t.Run("reports nothing for a batch without a CurrentSessions change once the first batch is done", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		wantReports(t, f, "5/1 [] restarted=false")
	})
	t.Run("looks up a node without a camera endpoint once, not at every batch end", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.providers = func() []datatype.EndpointNumber { return nil }
		w.reportCompleted(datatype.NodeID(wCamera))
		w.reportCompleted(datatype.NodeID(wCamera))
		if f.lookups != 1 {
			t.Errorf("lookups = %d, want 1", f.lookups)
		}
	})
	t.Run("ends, once, every session the camera holds for this server that no local record names", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), append(ours(1, 2), sessionPeer{id: 3, peerNodeID: datatype.NodeID(wController)}))
		f.requestor[2] = true
		w.reportCompleted(datatype.NodeID(wCamera))
		w.currentSessionsChanged(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1)
	})
	t.Run("waits with the sweep while a session is being established on that endpoint", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(7))
		gate, started, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			_, _ = establishingDo(w, tTarget5(), func() (struct{}, error) { close(started); <-gate; return struct{}{}, nil })
			close(done)
		}()
		<-started
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f)
		f.mu.Lock()
		f.requestor[7] = true
		f.mu.Unlock()
		close(gate)
		<-done
		f.set(datatype.EndpointNumber(wEndpoint), ours(7, 1))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1)
	})
	sweepOne := func(endFailure error) []string {
		f, w, _, logs := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		f.endFailure = endFailure
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		return logs()
	}
	t.Run("logs each leftover session it ended at notice level", func(t *testing.T) {
		if got := sweepOne(nil); !slices.Equal(got, []string{"INFO camera.sweep.ended webrtc_session_id=1"}) {
			t.Errorf("logged %q", got)
		}
	})
	t.Run("treats a NotFound answer as the session being gone already, and warns on any other failure", func(t *testing.T) {
		if got := sweepOne(statusErr(contract.StatusNotFound)); len(got) != 0 {
			t.Errorf("NotFound logged %q", got)
		}
		if got := sweepOne(statusErr(contract.StatusBusy)); len(got) != 1 || !strings.HasPrefix(got[0], "WARN camera.sweep.end_failed webrtc_session_id=1") {
			t.Errorf("Busy logged %q", got)
		}
	})
	t.Run("sweeps again after a failed EndSession, once the retry delay passed, against the current list", func(t *testing.T) {
		f, w, clk, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		f.endFailure = statusErr(contract.StatusBusy)
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		if _, _, n := f.snapshot(); n != 1 {
			t.Fatalf("attempts = %d", n)
		}
		f.mu.Lock()
		f.endFailure = nil
		f.mu.Unlock()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1, 2))
		clk.Advance(leftoverSweepRetryDelay - time.Millisecond)
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		if _, _, n := f.snapshot(); n != 1 {
			t.Fatalf("attempts before the delay = %d", n)
		}
		clk.Advance(time.Millisecond)
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1, 2)
		clk.Advance(leftoverSweepRetryDelay)
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		if _, _, n := f.snapshot(); n != 3 {
			t.Errorf("attempts = %d, want 3", n)
		}
	})
	t.Run("stops sweeping an endpoint after ${MAX_FAILED_LEFTOVER_SWEEPS} failed sweeps", func(t *testing.T) {
		f, w, clk, logs := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		f.endFailure = statusErr(contract.StatusBusy)
		for range maxFailedLeftoverSweeps + 2 {
			w.reportCompleted(datatype.NodeID(wCamera))
			w.wait()
			clk.Advance(leftoverSweepRetryDelay)
		}
		if _, _, n := f.snapshot(); n != maxFailedLeftoverSweeps {
			t.Fatalf("attempts = %d, want %d", n, maxFailedLeftoverSweeps)
		}
		if got := logs(); got[len(got)-1] != "WARN camera.sweep.given_up count=3" {
			t.Errorf("last log %q", got[len(got)-1])
		}
		w.sweepAgain(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		if _, _, n := f.snapshot(); n != maxFailedLeftoverSweeps+1 {
			t.Errorf("attempts after sweepAgain = %d", n)
		}
	})
	t.Run("lets sweepAgain during a failing EndSession sweep at the next batch end, without the retry delay", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		f.endFailure = statusErr(contract.StatusBusy)
		gate := make(chan struct{})
		f.endGate = gate
		w.reportCompleted(datatype.NodeID(wCamera))
		w.sweepAgain(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		close(gate)
		w.wait()
		f.mu.Lock()
		f.endGate, f.endFailure = nil, nil
		f.mu.Unlock()
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1)
	})
	for _, c := range []struct {
		what  string
		reset func(*sessionWatch)
	}{
		{"sweepAgain", func(w *sessionWatch) {
			w.sweepAgain(target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)})
		}},
		{"a node removal", func(w *sessionWatch) { w.nodeRemoved(datatype.NodeID(wCamera)) }},
	} {
		t.Run("drops the retry delay of a failed sweep on ${what} ("+c.what+")", func(t *testing.T) {
			f, w, _, _ := newWatchFixture()
			f.set(datatype.EndpointNumber(wEndpoint), ours(1))
			f.endFailure = statusErr(contract.StatusBusy)
			w.reportCompleted(datatype.NodeID(wCamera))
			w.wait()
			f.mu.Lock()
			f.endFailure = nil
			f.mu.Unlock()
			c.reset(w)
			w.reportCompleted(datatype.NodeID(wCamera))
			w.wait()
			wantEnded(t, f, 1)
		})
	}
	t.Run("sweeps a node again after it was removed and commissioned anew", func(t *testing.T) {
		f, w, _, _ := newWatchFixture()
		w.reportCompleted(datatype.NodeID(wCamera))
		w.nodeRemoved(datatype.NodeID(wCamera))
		f.set(datatype.EndpointNumber(wEndpoint), ours(1))
		w.reportCompleted(datatype.NodeID(wCamera))
		w.wait()
		wantEnded(t, f, 1)
	})
}

func tTarget5() target { return target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)} }
