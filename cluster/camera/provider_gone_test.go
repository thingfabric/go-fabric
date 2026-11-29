// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package camera_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/im"
)

// unknownReason is WebRTCEndReasonEnum UnknownReason, the reason the node
// ends a lost peer's sessions with.
const unknownReason = uint8(wpdef.WebRTCEndReasonUnknownReason)

// goneSessions is the table of the PeerGone tests: peer A (7) holds two
// sessions on fabric 1 and one on fabric 2, peer B (8) one on fabric 1.
func goneSessions(t *testing.T, p *camera.Provider) {
	t.Helper()
	video := []uint16{1}
	for _, s := range []camera.ProviderSession{
		{Id: 1, PeerNodeId: 7, FabricIndex: 1, VideoStreams: &video},
		{Id: 2, PeerNodeId: 8, FabricIndex: 1, VideoStreams: &video},
		{Id: 3, PeerNodeId: 7, FabricIndex: 1, VideoStreams: &video},
		{Id: 4, PeerNodeId: 7, FabricIndex: 2, VideoStreams: &video},
	} {
		if err := p.UpsertSession(s); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProviderPeerGoneEndsThePeersSessions (#590 item 2, owner decision
// 612): the port's EndSession runs once for each session of the pair,
// they leave CurrentSessions; another peer's on the fabric and the same
// node id's on another fabric stay. No End command reaches the requestor:
// the peer is not reachable.
func TestProviderPeerGoneEndsThePeersSessions(t *testing.T) {
	t.Parallel()
	p, m := newProvider(t, nil)
	peers := &fakePeers{}
	p.AttachPeerConnector(peers)
	goneSessions(t, p)
	if _, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran {
		t.Fatalf("PeerGone = %v, %v; want ran", ran, err)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4}) {
		t.Errorf("sessions after PeerGone %v, want [2 4]", got)
	}
	m.mu.Lock()
	ended := slices.Clone(m.ended)
	m.mu.Unlock()
	if !slices.Equal(ended, []uint16{1, 3}) {
		t.Errorf("port ended %v, want [1 3]", ended)
	}
	peers.mu.Lock()
	calls := len(peers.calls)
	peers.mu.Unlock()
	if calls != 0 {
		t.Errorf("the requestor was sent %d commands, want 0: no End to a lost peer", calls)
	}
	// A second report of the same loss ends nothing more.
	if _, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran {
		t.Fatalf("PeerGone = %v, %v; want ran", ran, err)
	}
	m.mu.Lock()
	again := len(m.ended)
	m.mu.Unlock()
	if again != 2 {
		t.Errorf("port ended %d sessions after the second PeerGone, want 2", again)
	}
}

// TestProviderPeerGoneRemovesWhateverThePortAnswers: the port's error is
// returned and the session leaves CurrentSessions anyway, as
// MatterDropFabric.
func TestProviderPeerGoneRemovesWhateverThePortAnswers(t *testing.T) {
	t.Parallel()
	p, m := newProvider(t, nil)
	goneSessions(t, p)
	m.mu.Lock()
	m.err = errors.New("stack gone")
	m.mu.Unlock()
	_, _, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil)
	if err == nil || !errors.Is(err, m.err) {
		t.Fatalf("PeerGone = %v, want the port's error", err)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4}) {
		t.Errorf("sessions after PeerGone %v, want [2 4]", got)
	}
}

// blockingAnswerPort holds ProvideAnswer until release closes, and
// records an EndSession that runs while it holds.
type blockingAnswerPort struct {
	*mockProvider
	entered   chan struct{}
	release   chan struct{}
	answering atomic.Bool
	overlap   atomic.Bool
}

func (b *blockingAnswerPort) ProvideAnswer(ctx context.Context, id uint16, sdp string) error {
	b.answering.Store(true)
	close(b.entered)
	<-b.release
	b.answering.Store(false)
	return b.mockProvider.ProvideAnswer(ctx, id, sdp)
}

func (b *blockingAnswerPort) EndSession(ctx context.Context, id uint16, reason uint8) error {
	if b.answering.Load() {
		b.overlap.Store(true)
	}
	return b.mockProvider.EndSession(ctx, id, reason)
}

// TestProviderPeerGoneWaitsForACommandInFlight: PeerGone takes the
// provider's op behind a running handler and its port call — no end
// overlaps the port's answer — and returns once the handler did: no
// deadlock.
func TestProviderPeerGoneWaitsForACommandInFlight(t *testing.T) {
	t.Parallel()
	port := &blockingAnswerPort{mockProvider: &mockProvider{}, entered: make(chan struct{}), release: make(chan struct{})}
	p, err := camera.NewProvider(camera.ProviderConfig{Port: port, Streams: cameraStreams()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := peer(1, 0x55)
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	if statusOf(err) != im.StatusSuccess {
		t.Fatalf("solicit: %v", err)
	}
	id := resp.(wpdef.SolicitOfferResponse).WebRtcSessionId
	answered := make(chan error, 1)
	go func() {
		_, err := p.MatterInvoke(ctx, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "a"})
		answered <- err
	}()
	<-port.entered
	gone := make(chan error, 1)
	go func() {
		_, _, err := p.EndLostPeer(context.Background(), 1, 0x55, unknownReason, nil)
		gone <- err
	}()
	for range 1000 {
		runtime.Gosched()
	}
	select {
	case err := <-gone:
		t.Fatalf("PeerGone returned (%v) while a handler held the provider", err)
	default:
	}
	close(port.release)
	if err := <-answered; statusOf(err) != im.StatusSuccess {
		t.Fatalf("answer: %v", err)
	}
	if err := <-gone; err != nil {
		t.Fatal(err)
	}
	if port.overlap.Load() {
		t.Error("EndSession ran while the port's ProvideAnswer was in flight")
	}
	if got := sessionIDs(p); len(got) != 0 {
		t.Errorf("sessions after PeerGone %v, want none", got)
	}
}

// TestProviderPeerGoneCheckFalseEndsNothing (owner decision 632): a check
// that no longer holds ends nothing — no port call, every session stays —
// and PeerGone reports it did not run.
func TestProviderPeerGoneCheckFalseEndsNothing(t *testing.T) {
	t.Parallel()
	p, m := newProvider(t, nil)
	goneSessions(t, p)
	asked := 0
	_, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, func() bool { asked++; return false })
	if err != nil || ran {
		t.Fatalf("PeerGone = %v, %v; want not ran, no error", ran, err)
	}
	if asked != 1 {
		t.Errorf("check asked %d times, want once", asked)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{1, 2, 3, 4}) {
		t.Errorf("sessions %v, want [1 2 3 4]", got)
	}
	m.mu.Lock()
	ended := len(m.ended)
	m.mu.Unlock()
	if ended != 0 {
		t.Errorf("port ended %d sessions, want 0", ended)
	}
}

// TestProviderPeerGoneChecksUnderTheSerialisation (owner decision 632):
// the check is asked only once the command in flight returned — under the
// provider's serialisation, not before the wait — so evidence that
// changed during the wait decides.
func TestProviderPeerGoneChecksUnderTheSerialisation(t *testing.T) {
	t.Parallel()
	port := &blockingAnswerPort{mockProvider: &mockProvider{}, entered: make(chan struct{}), release: make(chan struct{})}
	p, err := camera.NewProvider(camera.ProviderConfig{Port: port, Streams: cameraStreams()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := peer(1, 0x55)
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	if statusOf(err) != im.StatusSuccess {
		t.Fatalf("solicit: %v", err)
	}
	id := resp.(wpdef.SolicitOfferResponse).WebRtcSessionId
	answered := make(chan error, 1)
	go func() {
		_, err := p.MatterInvoke(ctx, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "a"})
		answered <- err
	}()
	<-port.entered
	var duringAnswer atomic.Bool
	type result struct {
		ran bool
		err error
	}
	gone := make(chan result, 1)
	header := make(chan string, 1)
	go func() {
		header <- goroutineHeader()
		_, ran, err := p.EndLostPeer(context.Background(), 1, 0x55, unknownReason, func() bool {
			duringAnswer.Store(port.answering.Load())
			return false
		})
		gone <- result{ran, err}
	}()
	waitGoroutineLocksIn(t, <-header, "camera.(*Provider).EndLostPeer")
	close(port.release)
	if err := <-answered; statusOf(err) != im.StatusSuccess {
		t.Fatalf("answer: %v", err)
	}
	if r := <-gone; r.err != nil || r.ran {
		t.Fatalf("PeerGone = %v, %v; want not ran", r.ran, r.err)
	}
	if duringAnswer.Load() {
		t.Error("the check ran while the port's ProvideAnswer was in flight")
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{id}) {
		t.Errorf("sessions %v, want [%d]", got, id)
	}
}

// goroutineHeader is the calling goroutine's stack header, "goroutine N ".
func goroutineHeader() string {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	head, _, _ := strings.Cut(string(buf), "[")
	return head
}

// waitGoroutineLocksIn yields until the goroutine named by header waits
// for a mutex inside fn, read from the goroutines' stacks: no wall-clock
// wait, and a parallel test's goroutine parked in fn does not count.
func waitGoroutineLocksIn(t *testing.T, header, fn string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for range 1_000_000 {
		stacks := string(buf[:runtime.Stack(buf, true)])
		for _, g := range strings.Split(stacks, "\n\n") {
			if strings.HasPrefix(g, header+"[") && (strings.Contains(g, "sync.(*Mutex).Lock") || strings.Contains(g, "camera.(*opLock).")) && strings.Contains(g, fn) {
				return
			}
		}
		runtime.Gosched()
	}
	t.Fatalf("%sdoes not wait for a lock in %s", header, fn)
}

// TestProviderPeerGoneWaitEndsWithItsContext (R5-conc-5301): PeerGone
// waits for a command in flight only as long as its ctx lasts — a node's
// Stop ends the wait of its peer-gone keeper — and a ctx ended before the
// call ends nothing either: ran false, no error, no port call, every
// session stays.
func TestProviderPeerGoneWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	p, m := newProvider(t, nil)
	goneSessions(t, p)
	if _, ran, err := p.EndLostPeer(ended, 1, 7, unknownReason, nil); err != nil || ran {
		t.Fatalf("PeerGone with an ended ctx = %v, %v; want not ran, no error", ran, err)
	}
	m.mu.Lock()
	n := len(m.ended)
	m.mu.Unlock()
	if n != 0 {
		t.Errorf("port ended %d sessions, want 0", n)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{1, 2, 3, 4}) {
		t.Errorf("sessions %v, want [1 2 3 4]", got)
	}

	port := &blockingAnswerPort{mockProvider: &mockProvider{}, entered: make(chan struct{}), release: make(chan struct{})}
	p, err := camera.NewProvider(camera.ProviderConfig{Port: port, Streams: cameraStreams()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := peer(1, 0x55)
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	if statusOf(err) != im.StatusSuccess {
		t.Fatalf("solicit: %v", err)
	}
	id := resp.(wpdef.SolicitOfferResponse).WebRtcSessionId
	answered := make(chan error, 1)
	go func() {
		_, err := p.MatterInvoke(ctx, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "a"})
		answered <- err
	}()
	<-port.entered
	released := false
	defer func() {
		if !released {
			close(port.release)
		}
	}()
	life, stop := context.WithCancel(context.Background())
	type result struct {
		ran bool
		err error
	}
	gone := make(chan result, 1)
	header := make(chan string, 1)
	go func() {
		header <- goroutineHeader()
		_, ran, err := p.EndLostPeer(life, 1, 0x55, unknownReason, nil)
		gone <- result{ran, err}
	}()
	waitGoroutineLocksIn(t, <-header, "camera.(*Provider).EndLostPeer")
	stop()
	var r result
	got := false
	for range 1_000_000 {
		select {
		case r = <-gone:
			got = true
		default:
		}
		if got {
			break
		}
		runtime.Gosched()
	}
	if !got {
		t.Fatal("PeerGone kept waiting for the command after its ctx ended")
	}
	if r.err != nil || r.ran {
		t.Fatalf("PeerGone = %v, %v; want not ran, no error", r.ran, r.err)
	}
	released = true
	close(port.release)
	if err := <-answered; statusOf(err) != im.StatusSuccess {
		t.Fatalf("answer: %v", err)
	}
	if port.overlap.Load() {
		t.Error("EndSession ran while the port's ProvideAnswer was in flight")
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{id}) {
		t.Errorf("sessions %v, want [%d]", got, id)
	}
}

// TestProviderEndLostPeerCountsTheEndedSessions (review II, R5-doc-5304):
// EndLostPeer reports how many of the pair's sessions it ended — two for
// a peer that held two, none for a pair that holds none, though both ran —
// so a caller reports an end only when one happened.
func TestProviderEndLostPeerCountsTheEndedSessions(t *testing.T) {
	t.Parallel()
	p, _ := newProvider(t, nil)
	p.AttachPeerConnector(&fakePeers{})
	goneSessions(t, p)
	if ended, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran || ended != 2 {
		t.Fatalf("EndLostPeer of a peer with two sessions = %d, %v, %v; want 2, ran", ended, ran, err)
	}
	if ended, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran || ended != 0 {
		t.Fatalf("EndLostPeer of a pair without sessions = %d, %v, %v; want 0, ran", ended, ran, err)
	}
	if ended, ran, err := p.EndLostPeer(context.Background(), 1, 8, unknownReason, func() bool { return false }); err != nil || ran || ended != 0 {
		t.Fatalf("EndLostPeer with gone false = %d, %v, %v; want 0, not ran", ended, ran, err)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4}) {
		t.Errorf("sessions %v, want [2 4]", got)
	}
}

// hookEndPort runs onEnd before it records an EndSession.
type hookEndPort struct {
	*mockProvider
	onEnd func(id uint16)
}

func (h *hookEndPort) EndSession(ctx context.Context, id uint16, reason uint8) error {
	h.onEnd(id)
	return h.mockProvider.EndSession(ctx, id, reason)
}

// TestProviderEndLostPeerCountsOnlyWhatItRemoved (review II,
// P10-err-6603): a host RemoveSession of one of the pair's two sessions
// while EndLostPeer runs — here from the port's EndSession of the other —
// leaves that session out of the count, and the port is not told its end
// a second time.
func TestProviderEndLostPeerCountsOnlyWhatItRemoved(t *testing.T) {
	t.Parallel()
	hook := &hookEndPort{}
	p, m := newProvider(t, nil, func(cfg *camera.ProviderConfig) {
		hook.mockProvider = cfg.Port.(*mockProvider)
		cfg.Port = hook
	})
	hook.onEnd = func(id uint16) {
		if id == 1 {
			p.RemoveSession(3)
		}
	}
	p.AttachPeerConnector(&fakePeers{})
	goneSessions(t, p)
	if ended, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran || ended != 1 {
		t.Fatalf("EndLostPeer = %d, %v, %v; want 1, ran", ended, ran, err)
	}
	m.mu.Lock()
	got := slices.Clone(m.ended)
	m.mu.Unlock()
	if !slices.Equal(got, []uint16{1}) {
		t.Errorf("port ended %v, want [1]", got)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4}) {
		t.Errorf("sessions %v, want [2 4]", got)
	}
}

// TestProviderPeerGoneKeepsItsBehaviour: the deprecated PeerGone is
// EndLostPeer without the count, for its window (decision 679).
func TestProviderPeerGoneKeepsItsBehaviour(t *testing.T) {
	t.Parallel()
	p, _ := newProvider(t, nil)
	p.AttachPeerConnector(&fakePeers{})
	goneSessions(t, p)
	if ran, err := p.PeerGone(context.Background(), 1, 7, unknownReason, nil); err != nil || !ran { //nolint:staticcheck // the deprecated method's own test
		t.Fatalf("PeerGone = %v, %v; want ran", ran, err)
	}
	if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4}) {
		t.Errorf("sessions after PeerGone %v, want [2 4]", got)
	}
}

// TestProviderEndLostPeerCountsOnlyRemoved (review II, P10S-err-7404): a
// session whose removal the table refuses stays and is not counted as
// ended; an id the host removed and registered again for another
// requestor after the snapshot is not ended.
func TestProviderEndLostPeerCountsOnlyRemoved(t *testing.T) {
	t.Parallel()
	t.Run("refused removal", func(t *testing.T) {
		t.Parallel()
		p, _ := newProvider(t, nil)
		goneSessions(t, p)
		camera.SetProviderCommitRefusalW2B6(p, func() error { return errors.New("refused") })
		ended, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil)
		if !ran || err == nil {
			t.Fatalf("EndLostPeer = %v, %v; want ran with the table's error", ran, err)
		}
		if ended != 0 {
			t.Errorf("ended = %d, want 0: the table kept every session", ended)
		}
		if got := sessionIDs(p); !slices.Equal(got, []uint16{1, 2, 3, 4}) {
			t.Errorf("sessions %v, want [1 2 3 4]", got)
		}
	})
	t.Run("id re-used for another requestor", func(t *testing.T) {
		t.Parallel()
		m := &mockProvider{}
		port := &reuseIDPort{mockProvider: m}
		p, err := camera.NewProvider(camera.ProviderConfig{Port: port})
		if err != nil {
			t.Fatal(err)
		}
		goneSessions(t, p)
		video := []uint16{1}
		port.onEnd = func(id uint16) {
			if id != 1 {
				return
			}
			// Between the snapshot and id 3's turn, the host removes 3
			// and registers it for peer 8.
			p.RemoveSession(3)
			if err := p.UpsertSession(camera.ProviderSession{Id: 3, PeerNodeId: 8, FabricIndex: 1, VideoStreams: &video}); err != nil {
				t.Error(err)
			}
		}
		ended, ran, err := p.EndLostPeer(context.Background(), 1, 7, unknownReason, nil)
		if err != nil || !ran {
			t.Fatalf("EndLostPeer = %v, %v", ran, err)
		}
		if ended != 1 {
			t.Errorf("ended = %d, want 1", ended)
		}
		if got := sessionIDs(p); !slices.Equal(got, []uint16{2, 4, 3}) {
			t.Errorf("sessions %v, want [2 4 3]: peer 8's session 3 stays", got)
		}
		m.mu.Lock()
		got := slices.Clone(m.ended)
		m.mu.Unlock()
		if !slices.Equal(got, []uint16{1}) {
			t.Errorf("port ended %v, want [1]", got)
		}
	})
}

// reuseIDPort is a mockProvider that calls onEnd after recording each
// EndSession.
type reuseIDPort struct {
	*mockProvider
	onEnd func(id uint16)
}

func (r *reuseIDPort) EndSession(ctx context.Context, id uint16, reason uint8) error {
	err := r.mockProvider.EndSession(ctx, id, reason)
	if r.onEnd != nil {
		r.onEnd(id)
	}
	return err
}
