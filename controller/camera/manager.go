// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// deviceCleanupBudget bounds every give-back and end a request leaves
// behind, so one silent camera cannot hold its caller. Mirrors
// matterjs-server packages/ws-controller/src/util/deviceCleanupBudget.ts:13
// at 0bd06f2.
const deviceCleanupBudget = 10 * time.Second

// The WebRTCEndReasonEnum values the controller sends (§11.4.5.2):
// UserHangup when a client stops watching, OutOfResources for a session it
// cannot track, UnknownReason for a leftover. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:234-235 at
// 0bd06f2.
const (
	endReasonUserHangup     = uint8(wpdef.WebRTCEndReasonUserHangup)
	endReasonOutOfResources = uint8(wpdef.WebRTCEndReasonOutOfResources)
	endReasonUnknown        = uint8(wpdef.WebRTCEndReasonUnknownReason)
)

// Provenance says how a stream came to serve a request.
type Provenance string

// The three provenances, spelled as matterjs-server's wire spells them.
const (
	// ProvenanceAllocated: this request allocated the stream.
	ProvenanceAllocated Provenance = "allocated"
	// ProvenanceReused: a stream this controller allocated earlier.
	ProvenanceReused Provenance = "reused"
	// ProvenanceAdopted: a stream another controller, or an earlier run of
	// this one, allocated.
	ProvenanceAdopted Provenance = "adopted"
)

// existingStreamProvenance is the provenance of a stream the camera
// already had. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:220-222 at
// 0bd06f2.
func existingStreamProvenance(allocatedByUs bool) Provenance {
	if allocatedByUs {
		return ProvenanceReused
	}
	return ProvenanceAdopted
}

// StreamEvicted is a stream a request deallocated to make room. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:158-164
// at 0bd06f2.
type StreamEvicted struct {
	NodeID   datatype.NodeID
	Endpoint datatype.EndpointNumber
	Kind     StreamKind
	StreamID uint16
}

// managerEvents hears what the manager did to sessions and streams, called
// outside its locks.
type managerEvents interface {
	sessionEnded(cameraSessionEnded)
	streamEvicted(StreamEvicted)
	// sessionVanished follows sessionEnded for a session a report no longer
	// lists: the local requestor still holds it.
	sessionVanished(managedSession)
}

// manager is matterjs-server's CameraStreamManager over a deviceIO: the
// leases, the per-endpoint lock, the allocation ladders, the session
// registry. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:618-2737 at
// 0bd06f2.
type manager struct {
	io deviceIO
	// provider is the session layer: the manager's offers and EndSessions
	// go through it.
	provider sessionLayer
	events   managerEvents
	clk      clock.Clock
	log      *slog.Logger

	locks    endpointLocks
	leases   leases
	sessions *sessionRegistry
}

// newManager is a manager over the cameras' streams and sessions.
func newManager(io deviceIO, provider sessionLayer, events managerEvents, clk clock.Clock, log *slog.Logger) *manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	clk = clock.Or(clk)
	return &manager{
		io: io, provider: provider, events: events, clk: clk, log: log, leases: leases{clk: clk},
		sessions: newSessionRegistry(events.sessionEnded, func(s managedSession, cause sessionEndCause) {
			log.Info("camera.session.vanished", slog.Uint64("node_id", uint64(s.nodeID)), slog.Int("endpoint", int(s.endpointID)),
				slog.Int("webrtc_session_id", int(s.webRTCSessionID)), slog.String("reason", string(cause)))
			events.sessionVanished(s)
		}),
	}
}

// endpointLock serialises the work on one endpoint; users counts the
// holders and waiters, so the map entry goes with the last of them.
type endpointLock struct {
	ch    chan struct{}
	users int
}

// endpointLocks serialises work per endpoint, so concurrent starts cannot
// both miss a reusable stream and allocate twins. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:652-671 at
// 0bd06f2.
type endpointLocks struct {
	mu sync.Mutex
	m  map[target]*endpointLock
}

// lock waits for the endpoint, or for ctx.
func (l *endpointLocks) lock(ctx context.Context, t target) (unlock func(), err error) {
	l.mu.Lock()
	el := l.m[t]
	if el == nil {
		if l.m == nil {
			l.m = map[target]*endpointLock{}
		}
		el = &endpointLock{ch: make(chan struct{}, 1)}
		l.m[t] = el
	}
	el.users++
	l.mu.Unlock()
	release := func() {
		l.mu.Lock()
		el.users--
		if el.users == 0 {
			delete(l.m, t)
		}
		l.mu.Unlock()
	}
	select {
	case el.ch <- struct{}{}:
		return func() { <-el.ch; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// withEndpointLock runs work under t's lock.
func withEndpointLock[T any](ctx context.Context, m *manager, t target, work func() (T, error)) (T, error) {
	unlock, err := m.locks.lock(ctx, t)
	if err != nil {
		var zero T
		return zero, err
	}
	defer unlock()
	return work()
}

// cleanupContext is the context a give-back runs under: detached from the
// request, bounded by deviceCleanupBudget on clk. Mirrors
// matterjs-server packages/ws-controller/src/util/deviceCleanupBudget.ts:15-24
// at 0bd06f2.
func cleanupContext(ctx context.Context, clk clock.Clock) (context.Context, context.CancelFunc) {
	return clock.WithTimeout(context.WithoutCancel(ctx), clk, deviceCleanupBudget)
}

// scopedReturn is one device effect of a request and its way back. kept: a
// request that succeeds keeps the effect.
type scopedReturn struct {
	give func(context.Context) error
	kept bool
}

// allocationScope is the device effects of one request, each with its way
// back; settle runs what is due, newest first, so a session ends before its
// streams are deallocated (the camera refuses at ReferenceCount > 0). It
// belongs to the goroutine of the request. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:345-399 at
// 0bd06f2.
type allocationScope struct{ returns []*scopedReturn }

// returnOnFailure gives this back unless the request succeeds.
func (s *allocationScope) returnOnFailure(give func(context.Context) error) {
	s.returns = append(s.returns, &scopedReturn{give: give, kept: true})
}

// returnUnlessSpent gives this back unless the request both spends it and
// succeeds; spend records the spending.
func (s *allocationScope) returnUnlessSpent(give func(context.Context) error) (spend func()) {
	r := &scopedReturn{give: give}
	s.returns = append(s.returns, r)
	return func() { r.kept = true }
}

// settle runs what is due, newest first, on a context detached from the
// request with one deviceCleanupBudget on the manager's clock as its
// deadline, and returns once the chain has ended: a give-back the camera
// does not answer is cut at the deadline, the ones after it start on the
// ended context and send nothing, and nothing of the chain runs after
// settle returned — outside the endpoint lock its caller holds. A failed
// or cut give-back is logged, and a stream left behind stays leased; one
// a cut give-back did deallocate is NotFound to a later release, which
// drops its lease. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:380-398 at
// 0bd06f2 in the order and the budget; matterjs-server abandons the chain
// at the budget and lets it run on, since its invoke takes no abort signal
// (packages/ws-controller/src/util/deviceCleanupBudget.ts:24-26) — Go's
// client invoke returns at its context's deadline
// (client/interaction/invoke_batcher.go, the ctx.Done case), so the chain
// is bounded here, a divergence (review II, R2-P6-conc-2210, decision
// 207). A cut invoke's exchange stops retransmitting once every command of
// its exchange is abandoned; what it already sent can still reach the
// camera after the lock is released, so the late-effect window is narrowed
// to the command in flight, not closed.
func (m *manager) settle(ctx context.Context, s *allocationScope, succeeded bool) {
	var due []*scopedReturn
	for _, r := range slices.Backward(s.returns) {
		if !succeeded || !r.kept {
			due = append(due, r)
		}
	}
	if len(due) == 0 {
		return
	}
	cctx, cancel := cleanupContext(ctx, m.clk)
	defer cancel()
	for _, r := range due {
		if err := r.give(cctx); err != nil {
			m.log.WarnContext(cctx, "camera.cleanup.failed", slog.Any("err", err))
		}
	}
	if cctx.Err() != nil {
		m.log.WarnContext(cctx, "camera.cleanup.cut", slog.Duration("budget", deviceCleanupBudget))
	}
}

// withAllocationScope runs work and, on every exit, gives back what it
// caused but may not keep. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1073-1083 at
// 0bd06f2.
func withAllocationScope[T any](ctx context.Context, m *manager, work func(*allocationScope) (T, error)) (T, error) {
	s := &allocationScope{}
	v, err := work(s)
	m.settle(ctx, s, err == nil)
	return v, err
}

// requireState is the camera's state, or a typed failure when the endpoint
// cannot stream; it reconciles the leases. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:916-929 at
// 0bd06f2.
func (m *manager) requireState(ctx context.Context, t target) (*cameraState, error) {
	st, err := m.io.readCameraState(ctx, t)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, &NotSupportedError{Missing: m.io.missingCameraClusters(ctx, t)}
	}
	m.leases.reconcile(t, st)
	return st, nil
}

// requireStreamingState is requireState for a call that establishes a
// WebRTC session: the clusters are checked first, so a provider-less
// endpoint never gets a stream allocated. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:931-942 at
// 0bd06f2.
func (m *manager) requireStreamingState(ctx context.Context, t target) (*cameraState, error) {
	if missing := m.io.missingCameraClusters(ctx, t); len(missing) > 0 {
		return nil, &NotSupportedError{Missing: missing}
	}
	return m.requireState(ctx, t)
}

// StackError is a failure of the controller's own — a broken device
// answer, a session given up: matterjs-server's error 7, SDKStackError
// (packages/ws-controller/src/types/WebSocketMessageTypes.ts:94 at 0bd06f2), the "any other error" a host maps that code onto.
// Exported so a host matches it with errors.As.
type StackError struct {
	msg string
	// unanswered: the camera accepted a command and left its response out.
	unanswered bool
}

func (e *StackError) Error() string { return "camera: " + e.msg }

func stackError(format string, args ...any) error {
	return &StackError{msg: fmt.Sprintf(format, args...)}
}

// typedError marks this package's own errors, which the ladders pass on as
// they are (matterjs-server's ServerError).
type typedError interface {
	error
	typed()
}

func (*IncompatibleError) typed() {}
func (*ExhaustedError) typed()    {}
func (*NotSupportedError) typed() {}
func (*PrivacyError) typed()      {}
func (*argumentError) typed()     {}
func (*StackError) typed()        {}

func isTyped(err error) bool {
	var own typedError
	return errors.As(err, &own)
}

// unanswered is the failure of a command the camera accepted without the
// response it requires.
func unanswered(format string, args ...any) error {
	return &StackError{msg: fmt.Sprintf(format, args...), unanswered: true}
}

func isUnanswered(err error) bool {
	var e *StackError
	return errors.As(err, &e) && e.unanswered
}

// privacyFailure is the typed privacy refusal behind a device
// INVALID_IN_STATE, or err unchanged. That status has other causes too, so
// the switches, read after the refusal, decide; a failed read keeps the
// device's refusal. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:944-967 at
// 0bd06f2.
func (m *manager) privacyFailure(ctx context.Context, t target, err error, modesOf func(privacyState) []PrivacyMode) error {
	if isTyped(err) {
		return err
	}
	status, ok := deviceStatusOf(err)
	if !ok || status != contract.StatusInvalidInState {
		return err
	}
	st, rerr := m.io.readCameraState(ctx, t)
	if rerr != nil {
		return err
	}
	var modes []PrivacyMode
	if st != nil {
		modes = modesOf(st.privacy)
	}
	if len(modes) == 0 {
		return err
	}
	return &PrivacyError{Modes: modes, DeviceStatus: status}
}

// ladderReaction is the single place a Matter status becomes a ladder
// decision. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:157-172 at
// 0bd06f2.
type ladderReaction uint8

// The reactions: the device cannot serve the window, has no room, or the
// request is malformed; any other answer is passed on.
const (
	reactRethrow ladderReaction = iota
	reactUnservable
	reactCapacity
	reactIncompatible
)

func ladderReactionOf(status contract.Status, ok bool) ladderReaction {
	if !ok {
		return reactRethrow
	}
	switch status {
	case contract.StatusDynamicConstraintError:
		return reactUnservable
	case contract.StatusResourceExhausted:
		return reactCapacity
	case contract.StatusConstraintError:
		return reactIncompatible
	default:
		return reactRethrow
	}
}

// videoCodecNames is the names of codecs, in order.
func videoCodecNamesOf(codecs []csdef.VideoCodecEnum) []string {
	out := make([]string, len(codecs))
	for i, c := range codecs {
		out[i] = VideoCodecName(c)
	}
	return out
}

// occupying is one stream that holds capacity.
func occupying(kind StreamKind, id uint16, refs int) OccupyingStream {
	return OccupyingStream{Kind: kind, StreamID: id, ReferenceCount: refs}
}

// encoderHoldingSnapshotStreams are the snapshot streams holding a
// hardware encoder, which a capacity refusal names. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:323-331 at
// 0bd06f2.
func encoderHoldingSnapshotStreams(streams []allocatedSnapshotStream) []OccupyingStream {
	var out []OccupyingStream
	for _, s := range streams {
		if s.hardwareEncoder {
			out = append(out, occupying(StreamSnapshot, s.snapshotStreamID, s.referenceCount))
		}
	}
	return out
}

// exhausted is error 103 naming the streams in the way.
func exhausted(st *cameraState, allocated []OccupyingStream) *ExhaustedError {
	e := &ExhaustedError{Allocated: allocated}
	if st.maxConcurrentEncoders.set {
		v := int(st.maxConcurrentEncoders.value)
		e.MaxEncoders = &v
	}
	if st.maxEncodedPixelRate.set {
		// Saturated on a 32-bit build (review II, R2-P6-bound-2250).
		v := floorInt(st.maxEncodedPixelRate.value)
		e.MaxPixelRate = &v
	}
	return e
}

// deallocate gives a stream back on a failure path: the lease goes on
// success or NOT_FOUND; any other failure is logged and keeps it, so a
// release can still reach the stream. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2187-2200 at
// 0bd06f2.
func (m *manager) deallocate(ctx context.Context, t target, lease *streamLease) error {
	if err := m.io.deallocate(ctx, t, lease.ref.kind, lease.ref.id); err != nil && !statusIs(err, contract.StatusNotFound) {
		m.log.WarnContext(ctx, "camera.giveback.failed", slog.String("kind", string(lease.ref.kind)), slog.Int("stream_id", int(lease.ref.id)), slog.Any("err", err))
		return nil
	}
	m.leases.dropLease(t, lease)
	return nil
}

// sendEndSession ends a session with UserHangup; only through the
// registry's stop, which counts it as an end of the session. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2202-2211
// at 0bd06f2.
func (m *manager) sendEndSession(t target, id uint16) func(context.Context) error {
	return func(ctx context.Context) error {
		return m.provider.endSession(ctx, t, id, endReasonUserHangup)
	}
}
